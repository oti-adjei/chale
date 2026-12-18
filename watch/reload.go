package main

import (
	"fmt"
	"os"
	"strings"
)

// "Set CHALE_TOOLS=all and restart me" is useless advice if you do not know
// how this instance was started. Two answers to that: tell people the right
// command for how it is actually running, and — better — make most changes not
// need a restart at all.

// runtimeHint returns the correct restart command for however chale-watch was
// started, instead of a vague "restart me".
func runtimeHint() string {
	if _, err := os.Stat("/.dockerenv"); err == nil {
		return "docker restart <container>"
	}
	// systemd sets these for units it supervises.
	if os.Getenv("INVOCATION_ID") != "" || os.Getenv("JOURNAL_STREAM") != "" {
		return "sudo systemctl restart chale-watch"
	}
	return "stop it with Ctrl-C and run chale-watch again"
}

// Reload re-reads the settings files and restarts the MCP server, so changes
// to CHALE_TOOLS, CHALE_GUILDS or the model provider take effect without the
// process being restarted.
//
// Anything read once at startup — the bot token, the owner list — still needs
// a real restart, and Reload says so rather than pretending otherwise.
func (a *Agent) Reload() (string, error) {
	before := len(a.mcp.Tools)

	// On reload the FILE must win. loadDotEnv deliberately lets a non-empty
	// environment variable outrank it, which is right at startup and wrong
	// here: nothing would ever change.
	for _, p := range configPaths() {
		forceLoadDotEnv(p)
	}

	cfg, err := LoadConfig()
	if err != nil {
		return "", fmt.Errorf("the settings are not valid, so nothing was changed: %w", err)
	}

	fresh, err := StartMCP(cfg.ChaleBin, cfg.ChaleEnv)
	if err != nil {
		return "", fmt.Errorf("could not restart the tool server, so nothing was changed: %w", err)
	}

	old := a.mcp
	a.mcp = fresh
	a.cfg.LLM = cfg.LLM
	old.Close()

	var b strings.Builder
	fmt.Fprintf(&b, "Reloaded. %d tools now", len(fresh.Tools))
	switch {
	case len(fresh.Tools) > before:
		fmt.Fprintf(&b, " (was %d — more are available)", before)
	case len(fresh.Tools) < before:
		fmt.Fprintf(&b, " (was %d — some were switched off)", before)
	}
	b.WriteString(".")

	// Owners and the bot token are read once at connect time.
	b.WriteString("\nBOT_TOKEN and CHALE_OWNERS still need a full restart: " + runtimeHint() + ".")
	return b.String(), nil
}

// forceLoadDotEnv applies a settings file over the current environment.
func forceLoadDotEnv(path string) {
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
		os.Setenv(strings.TrimSpace(key),
			strings.Trim(strings.TrimSpace(val), `"'`))
	}
}
