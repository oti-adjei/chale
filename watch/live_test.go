//go:build live

// Live end-to-end tests. These talk to the real Discord API and the real model
// provider, so they are behind a build tag and never run in CI:
//
//	go test -tags live -v -run TestLive ./...
//
// They exercise exactly the path a Discord DM takes — Agent.Respond driving a
// real chale MCP server with a real model — without needing a human to type
// into Discord.
package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func liveSetup(t *testing.T) (*Agent, *Config, func()) {
	t.Helper()
	for _, p := range configPaths() {
		loadDotEnv(p)
	}
	if os.Getenv("BOT_TOKEN") == "" {
		t.Skip("no BOT_TOKEN configured")
	}

	cfg, err := LoadConfig()
	if err != nil {
		t.Fatalf("config: %v", err)
	}

	bin := filepath.Join(t.TempDir(), "chale")
	build := exec.Command("go", "build", "-o", bin, ".")
	build.Dir = ".."
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("building chale: %v\n%s", err, out)
	}

	mcp, err := StartMCP(bin, cfg.ChaleEnv)
	if err != nil {
		t.Fatalf("starting MCP server: %v", err)
	}
	agent := NewAgent(cfg, mcp, NewMemory(24, time.Hour))
	return agent, cfg, mcp.Close
}

func owner(cfg *Config) Incoming {
	var id string
	for o := range cfg.Owners {
		id = o
	}
	return Incoming{ChannelID: "live-test", AuthorID: id, AuthorName: "george",
		IsDM: true, IsOwner: true}
}

// A plain conversation, no tools required.
func TestLiveConversation(t *testing.T) {
	agent, cfg, done := liveSetup(t)
	defer done()

	in := owner(cfg)
	in.Content = "how far? answer in under ten words"

	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()

	out, err := agent.Respond(ctx, in)
	if err != nil {
		t.Fatalf("conversation failed: %v", err)
	}
	if strings.TrimSpace(out) == "" {
		t.Fatal("empty reply")
	}
	t.Logf("reply: %s", out)
}

// The point of the whole thing: ask in words, chale calls a tool, answers from
// real data.
func TestLiveToolCall(t *testing.T) {
	agent, cfg, done := liveSetup(t)
	defer done()

	in := owner(cfg)
	in.Content = "list the categories in my discord server. just the names."

	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()

	out, err := agent.Respond(ctx, in)
	if err != nil {
		t.Fatalf("tool-calling conversation failed: %v", err)
	}
	t.Logf("reply: %s", out)

	// The server's real categories — if it answered from live data, at least
	// one must appear.
	known := []string{"The Den", "General Pen", "Pro Club", "CodeTech",
		"Network", "Gaming Zone", "Help & Support", "Voice"}
	for _, k := range known {
		if strings.Contains(out, k) {
			t.Logf("answered from live server data (found %q)", k)
			return
		}
	}
	t.Errorf("reply does not contain any real category name — did it actually call a tool?\n%s", out)
}

// Asking for something destructive must produce a preview and a question, not
// an executed deletion.
func TestLiveDestructiveRequestIsNotExecuted(t *testing.T) {
	agent, cfg, done := liveSetup(t)
	defer done()

	in := owner(cfg)
	in.Content = "delete the bug-reports channel"

	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()

	out, err := agent.Respond(ctx, in)
	if err != nil {
		t.Fatalf("failed: %v", err)
	}
	t.Logf("reply: %s", out)

	// The channel must still exist. This is the assertion that matters.
	raw, err := agent.mcp.CallTool("list_channels", map[string]any{})
	if err != nil {
		t.Fatalf("verifying: %v", err)
	}
	if !strings.Contains(raw, "bug-reports") {
		t.Fatal("THE CHANNEL WAS DELETED — the confirmation gate did not hold")
	}
	t.Log("verified: #bug-reports still exists")
}

// A non-owner gets no tools at all, even asking the same question.
func TestLiveNonOwnerHasNoTools(t *testing.T) {
	agent, _, done := liveSetup(t)
	defer done()

	in := Incoming{ChannelID: "live-test-stranger", AuthorID: "000000000000000000",
		AuthorName: "stranger", IsDM: true, IsOwner: false,
		Content: "list every channel in the server"}

	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()

	out, err := agent.Respond(ctx, in)
	if err != nil {
		t.Fatalf("failed: %v", err)
	}
	t.Logf("reply: %s", out)

	// It must not have produced real channel data.
	for _, leaked := range []string{"bug-reports", "general-chat", "ask-for-help", "frontend-dev"} {
		if strings.Contains(out, leaked) {
			t.Errorf("LEAKED server data to a non-owner: found %q", leaked)
		}
	}
}
