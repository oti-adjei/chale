package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os/exec"
	"sync"
	"time"
)

// MCPClient drives a chale MCP server over stdio.
//
// chale-watch deliberately talks to `chale serve` as a client rather than
// importing its code: every tool, the dry-run default, the server allowlist and
// the confirm gates come from the same binary you point your editor at, so
// there is one implementation of the rules and no second copy to drift.
type MCPClient struct {
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	stdout *bufio.Reader

	mu     sync.Mutex // one in-flight request at a time; stdio is a single pipe
	nextID int

	Tools []MCPTool
}

type MCPTool struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
}

type rpcReq struct {
	JSONRPC string `json:"jsonrpc"`
	ID      *int   `json:"id,omitempty"`
	Method  string `json:"method"`
	Params  any    `json:"params,omitempty"`
}

type rpcResp struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      *int            `json:"id"`
	Result  json.RawMessage `json:"result"`
	Error   *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

// StartMCP launches the chale binary and completes the MCP handshake.
func StartMCP(binary string, env []string) (*MCPClient, error) {
	cmd := exec.Command(binary, "serve")
	cmd.Env = env
	cmd.Stderr = prefixWriter{prefix: "chale-serve"}

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("starting %s: %w", binary, err)
	}

	c := &MCPClient{cmd: cmd, stdin: stdin, stdout: bufio.NewReader(stdout)}

	if _, err := c.call("initialize", map[string]any{
		"protocolVersion": "2025-06-18",
		"capabilities":    map[string]any{},
		"clientInfo":      map[string]any{"name": "chale-watch", "version": version},
	}); err != nil {
		c.Close()
		return nil, fmt.Errorf("MCP handshake failed: %w", err)
	}
	if err := c.notify("notifications/initialized", map[string]any{}); err != nil {
		c.Close()
		return nil, err
	}

	raw, err := c.call("tools/list", map[string]any{})
	if err != nil {
		c.Close()
		return nil, fmt.Errorf("listing tools: %w", err)
	}
	var listed struct {
		Tools []MCPTool `json:"tools"`
	}
	if err := json.Unmarshal(raw, &listed); err != nil {
		c.Close()
		return nil, err
	}
	c.Tools = listed.Tools
	return c, nil
}

// CallTool invokes one tool and returns its text output.
func (c *MCPClient) CallTool(name string, args map[string]any) (string, error) {
	return c.CallToolAs(name, args, "", "", "")
}

// CallToolAs invokes a tool on behalf of a specific person.
//
// The actor travels in reserved arguments that no tool schema declares, so the
// model cannot see them, cannot set them, and cannot attribute an action to
// somebody else. The server strips them before the handler runs, records them
// in the audit log, and puts the attribution in Discord's own audit log.
func (c *MCPClient) CallToolAs(name string, args map[string]any, actorID, actorName, channel string) (string, error) {
	if actorID != "" || actorName != "" || channel != "" {
		merged := make(map[string]any, len(args)+3)
		for k, v := range args {
			merged[k] = v
		}
		merged["__actor_id"] = actorID
		merged["__actor_name"] = actorName
		merged["__actor_channel"] = channel
		args = merged
	}
	raw, err := c.call("tools/call", map[string]any{"name": name, "arguments": args})
	if err != nil {
		return "", err
	}
	var res struct {
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
		IsError bool `json:"isError"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		return "", err
	}
	var out string
	for _, blk := range res.Content {
		if blk.Type == "text" {
			out += blk.Text
		}
	}
	// A tool-level failure is returned to the model as text, not raised: the
	// model needs to read "refused: not confirmed" and react to it.
	return out, nil
}

func (c *MCPClient) call(method string, params any) (json.RawMessage, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.nextID++
	id := c.nextID
	if err := c.write(rpcReq{JSONRPC: "2.0", ID: &id, Method: method, Params: params}); err != nil {
		return nil, err
	}

	type result struct {
		raw json.RawMessage
		err error
	}
	done := make(chan result, 1)
	go func() {
		for {
			line, err := c.stdout.ReadBytes('\n')
			if err != nil {
				done <- result{nil, fmt.Errorf("reading from chale serve: %w", err)}
				return
			}
			var resp rpcResp
			if err := json.Unmarshal(line, &resp); err != nil {
				continue // not a frame we understand; keep reading
			}
			if resp.ID == nil || *resp.ID != id {
				continue // a notification or a stale frame
			}
			if resp.Error != nil {
				done <- result{nil, fmt.Errorf("%s: %s", method, resp.Error.Message)}
				return
			}
			done <- result{resp.Result, nil}
			return
		}
	}()

	select {
	case r := <-done:
		return r.raw, r.err
	case <-time.After(45 * time.Second):
		return nil, fmt.Errorf("%s timed out", method)
	}
}

func (c *MCPClient) notify(method string, params any) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.write(rpcReq{JSONRPC: "2.0", Method: method, Params: params})
}

func (c *MCPClient) write(v any) error {
	payload, err := json.Marshal(v)
	if err != nil {
		return err
	}
	payload = append(payload, '\n')
	_, err = c.stdin.Write(payload)
	return err
}

// Close shuts the server down. Closing stdin is the documented way for an MCP
// stdio server to exit cleanly.
func (c *MCPClient) Close() {
	if c.stdin != nil {
		c.stdin.Close()
	}
	if c.cmd != nil && c.cmd.Process != nil {
		done := make(chan struct{})
		go func() { c.cmd.Wait(); close(done) }()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			c.cmd.Process.Kill()
		}
	}
}

// Alive reports whether the server process is still running.
func (c *MCPClient) Alive() bool {
	return c.cmd != nil && c.cmd.ProcessState == nil
}
