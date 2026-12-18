package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
)

// ---------------------------------------------------------------------------
// JSON-RPC 2.0 types (MCP's wire format)
// ---------------------------------------------------------------------------

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"` // absent => notification
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// JSON-RPC reserved error codes.
const (
	errParse          = -32700
	errInvalidRequest = -32600
	errMethodNotFound = -32601
	errInvalidParams  = -32602
	errInternal       = -32603
)

// ---------------------------------------------------------------------------
// Protocol version negotiation
//
// Deliberately NOT hardcoded to one client's revision. We echo back the
// client's requested version when we know it, so clients pinned to older
// revisions keep working. Unknown version => we answer with our preferred one
// and let the client decide whether it can proceed.
// ---------------------------------------------------------------------------

const preferredProtocol = "2025-06-18"

var supportedProtocols = map[string]bool{
	"2024-11-05": true,
	"2025-03-26": true,
	"2025-06-18": true,
}

func negotiateProtocol(requested string) string {
	if supportedProtocols[requested] {
		return requested
	}
	return preferredProtocol
}

// ---------------------------------------------------------------------------
// Server — transport-agnostic.
//
// handle() maps one request to one response (or nil for notifications). stdio
// is just one driver over it; an HTTP/SSE driver can reuse handle() untouched.
// ---------------------------------------------------------------------------

type Server struct {
	tools map[string]Tool
	order []string // stable tools/list ordering
}

func newServer(tools []Tool) *Server {
	s := &Server{tools: make(map[string]Tool, len(tools))}
	for _, t := range tools {
		s.tools[t.Name] = t
		s.order = append(s.order, t.Name)
	}
	return s
}

func (s *Server) handle(req *rpcRequest) *rpcResponse {
	isNotification := len(req.ID) == 0

	reply := func(result any, rpcErr *rpcError) *rpcResponse {
		if isNotification {
			return nil // notifications never get a response
		}
		return &rpcResponse{JSONRPC: "2.0", ID: req.ID, Result: result, Error: rpcErr}
	}

	switch req.Method {
	case "initialize":
		var p struct {
			ProtocolVersion string `json:"protocolVersion"`
			ClientInfo      struct {
				Name    string `json:"name"`
				Version string `json:"version"`
			} `json:"clientInfo"`
		}
		_ = json.Unmarshal(req.Params, &p)
		if p.ClientInfo.Name != "" {
			logf("client connected: %s %s (protocol %s)", p.ClientInfo.Name, p.ClientInfo.Version, p.ProtocolVersion)
		}
		return reply(map[string]any{
			"protocolVersion": negotiateProtocol(p.ProtocolVersion),
			"capabilities":    map[string]any{"tools": map[string]any{}},
			"serverInfo":      map[string]any{"name": "chale", "version": version},
		}, nil)

	case "notifications/initialized", "notifications/cancelled":
		return nil

	case "ping":
		return reply(map[string]any{}, nil)

	case "tools/list":
		list := make([]map[string]any, 0, len(s.order))
		for _, name := range s.order {
			t := s.tools[name]
			list = append(list, map[string]any{
				"name":        t.Name,
				"description": t.Description,
				"inputSchema": t.InputSchema,
			})
		}
		return reply(map[string]any{"tools": list}, nil)

	case "tools/call":
		var p struct {
			Name      string         `json:"name"`
			Arguments map[string]any `json:"arguments"`
		}
		// UseNumber keeps 64-bit Discord IDs exact: a plain decode would turn
		// them into float64 and quietly corrupt any ID above 2^53.
		dec := json.NewDecoder(bytes.NewReader(req.Params))
		dec.UseNumber()
		if err := dec.Decode(&p); err != nil {
			return reply(nil, &rpcError{Code: errInvalidParams, Message: "invalid tools/call params: " + err.Error()})
		}
		tool, ok := s.tools[p.Name]
		if !ok {
			return reply(nil, &rpcError{Code: errMethodNotFound, Message: "no such tool: " + p.Name})
		}
		if p.Arguments == nil {
			p.Arguments = map[string]any{}
		}

		// Who asked. Injected by the MCP client (chale-watch knows the Discord
		// user); never part of a tool schema, so the model cannot see it or set
		// it, and cannot attribute an action to someone else.
		actor := Actor{
			ID:      stripReserved(p.Arguments, "__actor_id"),
			Name:    stripReserved(p.Arguments, "__actor_name"),
			Channel: stripReserved(p.Arguments, "__actor_channel"),
		}

		out, err := tool.Handler(withActor(p.Arguments, actor))
		if err != nil {
			record(AuditEvent{Actor: actor.Ref(), Name: actor.Name, Channel: actor.Channel,
				Tool: p.Name, Args: summarise(p.Arguments), Outcome: outcomeFor(err),
				Detail: err.Error()})
			// Tool-level failures are reported in-band (isError), not as RPC
			// errors, so the model can read and react to them.
			return reply(toolResult(err.Error(), true), nil)
		}
		record(AuditEvent{Actor: actor.Ref(), Name: actor.Name, Channel: actor.Channel,
			Tool: p.Name, Args: summarise(p.Arguments),
			Outcome: outcomeOf(p.Name, p.Arguments, out)})
		return reply(toolResult(out, false), nil)

	default:
		return reply(nil, &rpcError{Code: errMethodNotFound, Message: "unsupported method: " + req.Method})
	}
}

func toolResult(text string, isError bool) map[string]any {
	return map[string]any{
		"content": []map[string]any{{"type": "text", "text": text}},
		"isError": isError,
	}
}

// serveStdio runs the newline-delimited JSON-RPC loop that MCP's stdio
// transport specifies. stdout carries protocol only — all logging goes to
// stderr (see logf), or we would corrupt the stream.
func (s *Server) serveStdio(in io.Reader, out io.Writer) error {
	dec := json.NewDecoder(in)
	enc := json.NewEncoder(out)

	for {
		var req rpcRequest
		if err := dec.Decode(&req); err != nil {
			if err == io.EOF {
				return nil // client closed the pipe; clean exit
			}
			// Malformed JSON: report and keep serving.
			if encErr := enc.Encode(rpcResponse{
				JSONRPC: "2.0",
				ID:      json.RawMessage("null"),
				Error:   &rpcError{Code: errParse, Message: "parse error: " + err.Error()},
			}); encErr != nil {
				return encErr
			}
			continue
		}

		if req.JSONRPC != "2.0" || req.Method == "" {
			if len(req.ID) > 0 {
				if err := enc.Encode(rpcResponse{
					JSONRPC: "2.0",
					ID:      req.ID,
					Error:   &rpcError{Code: errInvalidRequest, Message: "not a valid JSON-RPC 2.0 request"},
				}); err != nil {
					return err
				}
			}
			continue
		}

		resp := s.handle(&req)
		if resp == nil {
			continue
		}
		if err := enc.Encode(resp); err != nil {
			return fmt.Errorf("writing response: %w", err)
		}
	}
}
