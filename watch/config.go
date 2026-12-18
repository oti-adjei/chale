package main

import (
	"fmt"
	"os"
	"strconv"
	"strings"
)

// Config for the gateway bot.
type Config struct {
	BotToken string
	ChaleBin string
	Owners   map[string]bool // Discord user IDs allowed to give instructions
	DMPolicy string          // owners-only | chat | ignore
	MaxTurns int             // tool-calling iterations before giving up
	LLM      *LLM
	ChaleEnv []string // environment passed through to `chale serve`
}

// LoadConfig reads configuration from the environment.
//
//	BOT_TOKEN        Discord bot token (required)
//	CHALE_OWNERS     comma-separated Discord user IDs that may instruct chale (required)
//	CHALE_BIN        path to the chale binary (default "chale")
//	CHALE_DM_POLICY  owners-only (default) | chat | ignore
//	CHALE_MAX_TURNS  tool-calling rounds per message (default 8)
//	LLM_*            provider settings, as for the slash command
func LoadConfig() (*Config, error) {
	token := strings.TrimSpace(os.Getenv("BOT_TOKEN"))
	if token == "" {
		return nil, fmt.Errorf("BOT_TOKEN is not set")
	}

	owners := map[string]bool{}
	for _, id := range strings.Split(os.Getenv("CHALE_OWNERS"), ",") {
		if id = strings.TrimSpace(id); id != "" {
			owners[id] = true
		}
	}
	if len(owners) == 0 {
		return nil, fmt.Errorf("CHALE_OWNERS is not set — without it nobody can instruct chale. " +
			"Enable Developer Mode in Discord, right-click yourself and Copy User ID")
	}

	policy := strings.ToLower(strings.TrimSpace(os.Getenv("CHALE_DM_POLICY")))
	if policy == "" {
		policy = "owners-only"
	}
	switch policy {
	case "owners-only", "chat", "ignore":
	default:
		return nil, fmt.Errorf("CHALE_DM_POLICY must be owners-only, chat or ignore; got %q", policy)
	}

	maxTurns := 8
	if v := strings.TrimSpace(os.Getenv("CHALE_MAX_TURNS")); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			return nil, fmt.Errorf("CHALE_MAX_TURNS must be a positive integer, got %q", v)
		}
		maxTurns = n
	}

	provider := strings.ToLower(strings.TrimSpace(os.Getenv("LLM_PROVIDER")))
	if provider == "" {
		provider = "openai"
	}
	if provider != "openai" && provider != "anthropic" {
		return nil, fmt.Errorf("LLM_PROVIDER must be \"openai\" or \"anthropic\", got %q", provider)
	}
	key := strings.TrimSpace(os.Getenv("LLM_API_KEY"))
	if key == "" {
		return nil, fmt.Errorf("LLM_API_KEY is not set")
	}
	model := strings.TrimSpace(os.Getenv("LLM_MODEL"))
	if model == "" {
		return nil, fmt.Errorf("LLM_MODEL is not set (e.g. gpt-4o-mini, glm-4.6, claude-opus-5)")
	}
	base := strings.TrimRight(strings.TrimSpace(os.Getenv("LLM_BASE_URL")), "/")
	if base == "" {
		if provider == "anthropic" {
			base = "https://api.anthropic.com"
		} else {
			base = "https://api.openai.com/v1"
		}
	}
	maxTokens := 1500
	if v := strings.TrimSpace(os.Getenv("LLM_MAX_TOKENS")); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			return nil, fmt.Errorf("LLM_MAX_TOKENS must be a positive integer, got %q", v)
		}
		maxTokens = n
	}

	bin := strings.TrimSpace(os.Getenv("CHALE_BIN"))
	if bin == "" {
		bin = "chale"
	}

	// `chale serve` needs the Discord token and its own server allowlist. Pass
	// the whole environment through so CHALE_GUILDS and GUILD_ID are honoured
	// there exactly as they would be for an editor.
	return &Config{
		BotToken: token,
		ChaleBin: bin,
		Owners:   owners,
		DMPolicy: policy,
		MaxTurns: maxTurns,
		ChaleEnv: os.Environ(),
		LLM: &LLM{
			Provider: provider, BaseURL: base, APIKey: key,
			Model: model, MaxTokens: maxTokens, HTTP: newHTTP(),
		},
	}, nil
}

// IsOwner reports whether a Discord user may instruct chale.
func (c *Config) IsOwner(userID string) bool { return c.Owners[userID] }
