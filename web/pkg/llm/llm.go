// Package llm talks to chat-completion APIs without binding chale to one
// vendor.
//
// NOTE: this lives under pkg/ rather than internal/ deliberately. Vercel's Go
// builder copies the handler into a module named `handler`, so the api package
// compiles as `handler/api` — outside this module. A `web/internal/...` import
// is then a cross-module internal import and the build fails, even though it
// compiles fine locally. Do not rename this directory to internal/.
//
// Two wire shapes cover essentially the whole market:
//
//   - "openai": the /chat/completions shape. OpenAI, z.ai, Groq, OpenRouter,
//     DeepSeek, Together, Mistral, Fireworks, and local servers (Ollama,
//     llama.cpp, LM Studio, vLLM) all speak it. Switching between them is a
//     base URL, a key and a model name.
//   - "anthropic": served by the official Anthropic Go SDK (see
//     anthropic.go), so Claude-specific behaviour — retries, typed errors,
//     thinking, effort — comes from the vendor rather than being reimplemented.
//
// The OpenAI-compatible path is hand-rolled over net/http; it is a stable,
// widely-cloned shape with nothing vendor-specific to track.
package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"
)

// Turn is one message in a conversation.
type Turn struct {
	Role    string // "user" or "assistant"
	Content string
}

// Client calls a chat-completion API.
type Client struct {
	Provider  string // "openai" or "anthropic"
	BaseURL   string
	APIKey    string
	Model     string
	MaxTokens int
	HTTP      *http.Client
}

// Config names the environment variables chale reads. Deliberately generic:
// nothing here says "Anthropic" or "OpenAI".
//
//	LLM_PROVIDER    openai (default) | anthropic
//	LLM_BASE_URL    API root; defaults per provider
//	LLM_API_KEY     the key
//	LLM_MODEL       model name, e.g. gpt-4o-mini, glm-4.6, claude-sonnet-5
//	LLM_MAX_TOKENS  reply ceiling (default 700 — Discord caps messages at 2000 chars)
func FromEnv() (*Client, error) {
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

	base := strings.TrimRight(strings.TrimSpace(os.Getenv("LLM_BASE_URL")), "/")
	if base == "" {
		switch provider {
		case "anthropic":
			base = "https://api.anthropic.com"
		default:
			base = "https://api.openai.com/v1"
		}
	}

	model := strings.TrimSpace(os.Getenv("LLM_MODEL"))
	if model == "" {
		return nil, fmt.Errorf("LLM_MODEL is not set (e.g. gpt-4o-mini, glm-4.6, claude-sonnet-5)")
	}

	maxTokens := 700
	if v := strings.TrimSpace(os.Getenv("LLM_MAX_TOKENS")); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			return nil, fmt.Errorf("LLM_MAX_TOKENS must be a positive integer, got %q", v)
		}
		maxTokens = n
	}

	return &Client{
		Provider:  provider,
		BaseURL:   base,
		APIKey:    key,
		Model:     model,
		MaxTokens: maxTokens,
		HTTP:      &http.Client{Timeout: 60 * time.Second},
	}, nil
}

// Chat sends a conversation and returns the reply text.
func (c *Client) Chat(ctx context.Context, system string, turns []Turn) (string, error) {
	if c.Provider == "anthropic" {
		return c.chatAnthropic(ctx, system, turns)
	}
	return c.chatOpenAI(ctx, system, turns)
}

func (c *Client) post(ctx context.Context, url string, headers map[string]string, body any) ([]byte, error) {
	payload, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}

	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, fmt.Errorf("calling %s: %w", c.Provider, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return nil, fmt.Errorf("%s returned %d: %s", c.Provider, resp.StatusCode, snippet(raw))
	}
	return raw, nil
}

// --- OpenAI-compatible -----------------------------------------------------

func (c *Client) chatOpenAI(ctx context.Context, system string, turns []Turn) (string, error) {
	msgs := make([]map[string]string, 0, len(turns)+1)
	if system != "" {
		msgs = append(msgs, map[string]string{"role": "system", "content": system})
	}
	for _, t := range turns {
		msgs = append(msgs, map[string]string{"role": t.Role, "content": t.Content})
	}

	raw, err := c.post(ctx, c.BaseURL+"/chat/completions",
		map[string]string{"Authorization": "Bearer " + c.APIKey},
		map[string]any{
			"model":      c.Model,
			"messages":   msgs,
			"max_tokens": c.MaxTokens,
		})
	if err != nil {
		return "", err
	}

	var out struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return "", fmt.Errorf("could not parse the reply: %w", err)
	}
	if len(out.Choices) == 0 {
		return "", fmt.Errorf("the model returned no choices")
	}
	return strings.TrimSpace(out.Choices[0].Message.Content), nil
}

func snippet(b []byte) string {
	s := strings.TrimSpace(string(b))
	if len(s) > 300 {
		return s[:300] + "…"
	}
	return s
}
