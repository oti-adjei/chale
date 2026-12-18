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

	maxTokens := 1500
	if v := strings.TrimSpace(os.Getenv("LLM_MAX_TOKENS")); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			return nil, fmt.Errorf("LLM_MAX_TOKENS must be a positive integer, got %q", v)
		}
		maxTokens = n
	}

	profiles, err := loadProfiles()
	if err != nil {
		return nil, err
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
		LLM:      &LLM{Profiles: profiles, MaxTokens: maxTokens, HTTP: newHTTP()},
	}, nil
}

// IsOwner reports whether a Discord user may instruct chale.
func (c *Config) IsOwner(userID string) bool { return c.Owners[userID] }

// loadProfiles reads the ordered list of model providers.
//
// Several providers can be configured and are tried in order, so one being
// rate-limited or out of credit does not take the bot offline:
//
//	LLM_PROFILES=groq,zai
//	LLM_GROQ_BASE_URL=https://api.groq.com/openai/v1
//	LLM_GROQ_API_KEY=...
//	LLM_GROQ_MODEL=...
//	LLM_ZAI_BASE_URL=...        (and so on)
//
// Per profile, LLM_<NAME>_PROVIDER selects the wire shape (openai, the
// default, or anthropic). With LLM_PROFILES unset the single flat LLM_* set is
// used as a one-entry chain, so existing configs keep working untouched.
//
// Environment variables rather than a separate file, because they already work
// everywhere chale runs: a .env, docker -e, a systemd EnvironmentFile.
func loadProfiles() ([]Profile, error) {
	names := []string{}
	for _, n := range strings.Split(os.Getenv("LLM_PROFILES"), ",") {
		if n = strings.TrimSpace(n); n != "" {
			names = append(names, n)
		}
	}

	// No named profiles: fall back to the flat single-provider variables.
	if len(names) == 0 {
		p, err := profileFromEnv("", "LLM")
		if err != nil {
			return nil, err
		}
		return []Profile{p}, nil
	}

	profiles := make([]Profile, 0, len(names))
	for _, n := range names {
		prefix := "LLM_" + strings.ToUpper(strings.ReplaceAll(n, "-", "_"))
		p, err := profileFromEnv(n, prefix)
		if err != nil {
			return nil, fmt.Errorf("profile %q: %w", n, err)
		}
		profiles = append(profiles, p)
	}
	return profiles, nil
}

func profileFromEnv(name, prefix string) (Profile, error) {
	get := func(suffix string) string {
		return strings.TrimSpace(os.Getenv(prefix + "_" + suffix))
	}
	if name == "" {
		name = "default"
	}

	shape := strings.ToLower(get("PROVIDER"))
	if shape == "" {
		shape = "openai"
	}
	if shape != "openai" && shape != "anthropic" {
		return Profile{}, fmt.Errorf("%s_PROVIDER must be \"openai\" or \"anthropic\", got %q", prefix, shape)
	}

	key := get("API_KEY")
	if key == "" {
		return Profile{}, fmt.Errorf("%s_API_KEY is not set", prefix)
	}
	model := get("MODEL")
	if model == "" {
		return Profile{}, fmt.Errorf("%s_MODEL is not set", prefix)
	}
	base := strings.TrimRight(get("BASE_URL"), "/")
	if base == "" {
		if shape == "anthropic" {
			base = "https://api.anthropic.com"
		} else {
			base = "https://api.openai.com/v1"
		}
	}
	return Profile{Name: name, Provider: shape, BaseURL: base, APIKey: key, Model: model}, nil
}
