package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// chale-watch's whole design rests on it being a real MCP client of the real
// chale binary. This builds the server and drives it over stdio, so that claim
// is verified rather than asserted.
func TestDrivesRealChaleServer(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a binary; skipped under -short")
	}
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("go toolchain not on PATH")
	}

	bin := filepath.Join(t.TempDir(), "chale")
	build := exec.Command("go", "build", "-o", bin, ".")
	build.Dir = ".." // the MCP server lives in the parent module
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("building chale: %v\n%s", err, out)
	}

	// A fake token is fine: the handshake and tool listing never call Discord.
	env := append(os.Environ(), "BOT_TOKEN=integration-test", "GUILD_ID=100", "CHALE_GUILDS=100")

	mcp, err := StartMCP(bin, env)
	if err != nil {
		t.Fatalf("handshake failed: %v", err)
	}
	defer mcp.Close()

	if len(mcp.Tools) == 0 {
		t.Fatal("no tools returned — the client is not really talking to the server")
	}
	t.Logf("negotiated %d tools over stdio", len(mcp.Tools))

	byName := map[string]MCPTool{}
	for _, tool := range mcp.Tools {
		byName[tool.Name] = tool
	}
	for _, want := range []string{"list_servers", "list_channels", "send_message", "delete_channel"} {
		if _, ok := byName[want]; !ok {
			t.Errorf("tool %q missing from the server's advertised set", want)
		}
	}

	// The dry-run default must reach the bot through the protocol, not just
	// exist inside the server: a write tool invoked with no dry_run argument
	// has to come back as a preview.
	t.Run("writes preview through the protocol", func(t *testing.T) {
		out, err := mcp.CallTool("send_message", map[string]any{
			"channel_id": "123456789012345678",
			"content":    "integration test",
		})
		if err != nil {
			t.Fatalf("tool call failed: %v", err)
		}
		if !strings.HasPrefix(out, "DRY RUN") {
			t.Errorf("expected a dry-run preview, got: %.120s", out)
		}
	})

	// The allowlist must also hold across the protocol boundary.
	t.Run("allowlist holds across the protocol", func(t *testing.T) {
		out, err := mcp.CallTool("list_channels", map[string]any{"guild_id": "999999"})
		if err != nil {
			t.Fatalf("tool call failed: %v", err)
		}
		if !strings.Contains(out, "not allowlisted") {
			t.Errorf("expected an allowlist refusal, got: %.120s", out)
		}
	})

	// Destructive tools need confirm even when dry_run is off.
	t.Run("confirm gate holds across the protocol", func(t *testing.T) {
		out, err := mcp.CallTool("delete_channel", map[string]any{
			"channel_id": "123456789012345678",
			"dry_run":    false,
		})
		if err != nil {
			t.Fatalf("tool call failed: %v", err)
		}
		if !strings.Contains(out, "not confirmed") {
			t.Errorf("expected a confirmation refusal, got: %.120s", out)
		}
	})
}
