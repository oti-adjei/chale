package main

import (
	"fmt"
	"os"
	"strings"
)

// Config holds which servers chale may touch and how it resolves an unnamed
// target.
//
// Discord already restricts a bot to servers it was invited to. This is the
// second, narrower fence: of those, which ones do you actually want reachable
// from here. Same idea as granting a token a subset of your repositories.
type Config struct {
	Token        string
	DefaultGuild string

	allowAll bool
	allowed  map[string]bool
}

// loadConfig reads configuration from the environment.
//
//	BOT_TOKEN     required
//	GUILD_ID      default target when a tool omits guild_id
//	CHALE_GUILDS  "all", or a comma-separated allowlist of server IDs.
//	              Unset means: only GUILD_ID is reachable.
//
// quietConfig suppresses loadConfig's informational logging, so `doctor` can
// render one clean report and tool output stays unpolluted.
var quietConfig bool

func loadConfig() (*Config, error) {
	token := strings.TrimSpace(os.Getenv("BOT_TOKEN"))
	if token == "" {
		return nil, fmt.Errorf("BOT_TOKEN is not set — put it in the environment or a .env file (see .env.example)")
	}

	c := &Config{
		Token:        token,
		DefaultGuild: strings.TrimSpace(os.Getenv("GUILD_ID")),
		allowed:      map[string]bool{},
	}

	raw := strings.TrimSpace(os.Getenv("CHALE_GUILDS"))
	switch {
	case strings.EqualFold(raw, "all"):
		c.allowAll = true
		clogf("CHALE_GUILDS=all — every server the bot was invited to is reachable")
	case raw != "":
		for _, id := range strings.Split(raw, ",") {
			if id = strings.TrimSpace(id); id != "" {
				c.allowed[id] = true
			}
		}
		// The default target must itself be permitted, or every unqualified
		// call fails confusingly.
		if c.DefaultGuild != "" {
			c.allowed[c.DefaultGuild] = true
		}
		clogf("%d server(s) allowlisted", len(c.allowed))
	case c.DefaultGuild != "":
		c.allowed[c.DefaultGuild] = true
		clogf("restricted to the single server in GUILD_ID (set CHALE_GUILDS to widen)")
	default:
		clogf("warning: neither GUILD_ID nor CHALE_GUILDS is set — no server is reachable")
	}

	return c, nil
}

// Allowed reports whether tools may act on a server.
func (c *Config) Allowed(guildID string) bool {
	if c.allowAll {
		return true
	}
	return c.allowed[guildID]
}

// AllowedList returns the allowlisted IDs, for display.
func (c *Config) AllowedList() []string {
	out := make([]string, 0, len(c.allowed))
	for id := range c.allowed {
		out = append(out, id)
	}
	return out
}

// Resolve picks the target server for a call and enforces the allowlist.
func (c *Config) Resolve(explicit string) (string, error) {
	id := strings.TrimSpace(explicit)
	if id == "" {
		id = c.DefaultGuild
	}
	if id == "" {
		return "", fmt.Errorf("no guild_id given and no default configured — set GUILD_ID, or pass guild_id explicitly")
	}
	if !c.Allowed(id) {
		return "", fmt.Errorf("server %s is not allowlisted. chale may only act on: %s. "+
			"To permit it, add the ID to CHALE_GUILDS (comma-separated) or set CHALE_GUILDS=all",
			id, describeAllowed(c))
	}
	return id, nil
}

func describeAllowed(c *Config) string {
	if c.allowAll {
		return "every invited server"
	}
	if len(c.allowed) == 0 {
		return "(none configured)"
	}
	return strings.Join(c.AllowedList(), ", ")
}

// clogf logs configuration notes unless suppressed.
func clogf(format string, a ...any) {
	if quietConfig {
		return
	}
	logf(format, a...)
}
