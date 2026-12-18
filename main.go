// Command chale is a Discord bot exposed over the Model Context Protocol.
//
// It speaks standard MCP, so any MCP-capable client can drive it — Claude
// Code, Claude Desktop, Cursor, Zed, Continue, or anything built on an MCP
// SDK. It is deliberately not coupled to any one client.
//
// Subcommands:
//
//	chale serve   MCP server over stdio (the usual mode)
//	chale call    invoke one tool straight from a shell, no MCP client needed
//	chale tools   list available tools
//	chale watch   always-on gateway bot (not built yet)
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
)

// version is overwritten at build time by the release workflow:
//
//	go build -ldflags="-X main.version=0.1.2"
//
// The literal here is the fallback for a plain `go build`, and is what a
// development build reports. It drifted once — a release shipped reporting the
// previous version — which is why the release now injects it rather than
// trusting this line to be updated.
var version = "0.1.5-dev"

// logf writes diagnostics to stderr. Never use stdout: under the stdio
// transport stdout carries JSON-RPC frames and nothing else.
func logf(format string, a ...any) {
	fmt.Fprintf(os.Stderr, "chale: "+format+"\n", a...)
}

func main() {
	cmd := "serve"
	if len(os.Args) > 1 {
		cmd = os.Args[1]
	}

	var err error
	switch cmd {
	case "setup":
		err = cmdSetup()
	case "doctor":
		err = cmdDoctor()
	case "providers":
		err = cmdProviders(os.Args[2:])
	case "audit":
		err = cmdAudit(os.Args[2:])
	case "serve":
		err = cmdServe()
	case "call":
		err = cmdCall(os.Args[2:])
	case "tools":
		err = cmdTools()
	case "watch":
		err = fmt.Errorf("`watch` (always-on gateway bot) is not built yet — only `serve` exists so far")
	case "version", "-v", "--version":
		fmt.Println("chale " + version)
	case "help", "-h", "--help":
		usage()
	default:
		usage()
		os.Exit(2)
	}

	if err != nil {
		logf("%v", err)
		os.Exit(1)
	}
}

func usage() {
	fmt.Fprint(os.Stderr, `chale — a Discord bot over the Model Context Protocol

Usage:
  chale setup              Set everything up from just a bot token
  chale doctor             Check an existing setup and report problems
  chale providers          Connect, test, reorder or remove model providers
  chale audit              Who asked chale to do what, and what happened
  chale serve              Run as an MCP server over stdio
  chale tools              List available tools
  chale call <tool> [k=v]  Invoke one tool directly, no MCP client needed
  chale version

Configuration (environment, or a .env file in the working directory):
  BOT_TOKEN   Discord bot token (required)
  GUILD_ID    Default server ID (optional; tools accept guild_id explicitly)

Examples:
  chale setup
  chale call list_channels
  chale call read_messages channel_id=123456789 limit=20
  chale call send_message channel_id=123456789 content="chale, I dey here"
`)
}

// --- configuration ----------------------------------------------------------

// loadDotEnv reads simple KEY=VALUE lines from .env if present. Real
// environment variables always win, so deployments need no file at all.
func loadDotEnv(path string) {
	data, err := os.ReadFile(path)
	if err != nil {
		return
	}
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, val, found := strings.Cut(line, "=")
		if !found {
			continue
		}
		key = strings.TrimSpace(key)
		val = strings.Trim(strings.TrimSpace(val), `"'`)
		// Only a NON-EMPTY environment variable wins. An exported-but-empty
		// var (a shell profile, a CI job, `docker -e FOO=`) would otherwise
		// shadow the file and look exactly like "not configured".
		if existing, exists := os.LookupEnv(key); !exists || strings.TrimSpace(existing) == "" {
			os.Setenv(key, val)
		}
	}
}

// setup resolves configuration and builds the tool set.
func setup() (*Discord, []Tool, error) {
	loadConfigFiles()
	initAudit()

	cfg, err := loadConfig()
	if err != nil {
		return nil, nil, err
	}
	d := newDiscord(cfg.Token)
	all := buildTools(d, cfg)
	tools, label, err := selectTools(all)
	if err != nil {
		return nil, nil, err
	}
	if label == "all" {
		clogf("all %d tools enabled, including irreversible ones", len(tools))
	} else {
		clogf("tool set: %s (%d of %d) — set CHALE_TOOLS=all to include the rest",
			label, len(tools), len(all))
	}
	return d, tools, nil
}

// --- subcommands ------------------------------------------------------------

func cmdServe() error {
	_, tools, err := setup()
	if err != nil {
		return err
	}
	// A model drives the tools here, so a destructive action must have been
	// previewed earlier in this session before it can be applied. `chale call`
	// deliberately does not set this: there each invocation is its own process
	// and the human typed the command, which is the confirmation.
	requirePreview = true
	logf("serving %d tools over stdio", len(tools))
	return newServer(tools).serveStdio(os.Stdin, os.Stdout)
}

func cmdTools() error {
	_, tools, err := setup()
	if err != nil {
		return err
	}
	for _, t := range tools {
		req, _ := t.InputSchema["required"].([]string)
		fmt.Printf("%-20s %s\n", t.Name, t.Description)
		if len(req) > 0 {
			fmt.Printf("%-20s   required: %s\n", "", strings.Join(req, ", "))
		}
	}
	return nil
}

// cmdCall runs a single tool from the command line, so chale is usable from a
// shell script or CI with no MCP client in the picture.
func cmdCall(argv []string) error {
	if len(argv) == 0 {
		return fmt.Errorf("usage: chale call <tool> [key=value ...]")
	}
	_, tools, err := setup()
	if err != nil {
		return err
	}

	name := argv[0]
	var tool *Tool
	for i := range tools {
		if tools[i].Name == name {
			tool = &tools[i]
			break
		}
	}
	if tool == nil {
		return fmt.Errorf("no such tool: %s (run `chale tools` to list them)", name)
	}

	args := map[string]any{}
	for _, kv := range argv[1:] {
		key, val, found := strings.Cut(kv, "=")
		if !found {
			return fmt.Errorf("arguments must be key=value, got %q", kv)
		}
		// Let JSON literals through so numbers and booleans arrive typed —
		// confirm=true must be a real boolean, not the string "true".
		var parsed any
		dec := json.NewDecoder(strings.NewReader(val))
		dec.UseNumber() // keep snowflake IDs exact
		if dec.Decode(&parsed) == nil {
			args[key] = parsed
		} else {
			args[key] = val
		}
	}

	// The CLI changes real things, so it is audited too — with actor "cli",
	// since there is no Discord user behind it. A command that can delete a
	// channel while leaving no record is the wrong shape.
	initAudit()
	actor := Actor{Name: "cli"}
	out, err := tool.Handler(withActor(args, actor))
	if err != nil {
		record(AuditEvent{Actor: actor.Ref(), Name: "cli", Tool: name,
			Args: summarise(args), Outcome: outcomeFor(err), Detail: err.Error()})
		return err
	}
	record(AuditEvent{Actor: actor.Ref(), Name: "cli", Tool: name,
		Args: summarise(args), Outcome: outcomeOf(name, args, out)})
	fmt.Println(out)
	return nil
}
