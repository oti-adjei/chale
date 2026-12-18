package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// This is the provider-agnostic chat layer, extended with tool calling.
//
// The two wire shapes differ in more than naming, which is why this is not a
// thin rename:
//
//	OpenAI     assistant message carries `tool_calls[]`; each result goes back
//	           as its OWN message with role "tool" and a tool_call_id.
//	Anthropic  assistant content carries `tool_use` blocks; ALL results go back
//	           in ONE user message as `tool_result` blocks.
//
// Splitting Anthropic's results across several messages, or merging OpenAI's
// into one, is silently wrong rather than an error — so each shape gets its own
// round-trip code.

// maxRateLimitWait caps how long a single rate-limit wait may be. Beyond this
// the next provider (or an error) beats leaving someone staring at a typing
// indicator.
const maxRateLimitWait = 30 * time.Second

// LLMTool is a tool offered to the model, independent of provider.
type LLMTool struct {
	Name        string
	Description string
	Schema      map[string]any
}

// ToolCall is a model's request to run one tool.
type ToolCall struct {
	ID   string // provider-assigned; must be echoed back with the result
	Name string
	Args map[string]any
}

// Reply is one model turn: text, tool calls, or both.
type Reply struct {
	Text  string
	Calls []ToolCall
	// Raw is the provider's own assistant message, kept verbatim so it can be
	// replayed in the next request without lossy reconstruction.
	Raw any
	// Profile names which provider actually answered, after any fallback.
	Profile Profile
	// Shape is the wire shape Raw is expressed in.
	Shape string
}

// Msg is one entry of conversation history, in provider-native form.
type Msg struct {
	Role string // user | assistant | tool
	Any  any    // the provider-shaped payload
	// Shape records which wire shape this payload was built for, so a fallback
	// across shapes can discard turns it cannot replay. Empty means neutral —
	// a plain user message, which both shapes accept.
	Shape string
}

// Profile is one configured model provider. Several can be configured; chale
// tries them in order, so a provider that is rate-limited or out of credit does
// not take the bot offline.
type Profile struct {
	Name     string // how it is referred to in config and logs
	Provider string // openai | anthropic — the WIRE SHAPE, not the vendor
	BaseURL  string
	APIKey   string
	Model    string
}

type LLM struct {
	Profiles  []Profile
	MaxTokens int
	HTTP      *http.Client
}

// Shape returns the wire shape a profile speaks.
func (p Profile) Shape() string {
	if p.Provider == "anthropic" {
		return "anthropic"
	}
	return "openai"
}

// Complete tries each profile in order and returns the first reply.
//
// Any failure moves to the next profile: a rate limit, an exhausted balance, a
// rejected key, a model that no longer exists. The point is that the bot keeps
// answering; if every profile fails, the error names what each one said so the
// cause is still visible.
func (l *LLM) Complete(ctx context.Context, system string, history []Msg, tools []LLMTool) (*Reply, error) {
	if len(l.Profiles) == 0 {
		return nil, fmt.Errorf("no model provider is configured")
	}

	var failures []string
	for _, p := range l.Profiles {
		// History is stored in provider-native shape and the two shapes are
		// not interchangeable. Replaying OpenAI tool_calls to the Anthropic
		// endpoint (or the reverse) is silently malformed, so when falling
		// back across shapes the prior turns are dropped rather than corrupted.
		usable := history
		if mixedShape(history, p.Shape()) {
			usable = lastUserTurn(history)
			logf("falling back to %q, which speaks a different wire shape — dropping earlier turns", p.Name)
		}

		call := func() (*Reply, error) {
			if p.Shape() == "anthropic" {
				return l.completeAnthropic(ctx, p, system, usable, tools)
			}
			return l.completeOpenAI(ctx, p, system, usable, tools)
		}

		reply, err := call()

		// A rate limit is not a broken provider — it is the provider saying
		// when to come back, and free tiers hit it routinely. Waiting the
		// stated delay once is almost always better than failing over, which on
		// a single-provider setup means not answering at all.
		var rl *rateLimited
		if errors.As(err, &rl) && rl.after > 0 && rl.after <= maxRateLimitWait {
			logf("%s is rate limited; waiting %s as it asked", p.Name, rl.after.Round(time.Second))
			select {
			case <-time.After(rl.after + 500*time.Millisecond):
				reply, err = call()
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}

		if err == nil {
			reply.Profile = p
			return reply, nil
		}

		failures = append(failures, fmt.Sprintf("%s (%s): %v", p.Name, p.Model, err))
		if len(l.Profiles) > 1 {
			logf("provider %q failed, trying the next: %v", p.Name, err)
		}
		// A cancelled context will not succeed anywhere; stop immediately.
		if ctx.Err() != nil {
			break
		}
	}
	return nil, fmt.Errorf("every model provider failed:\n  - %s", strings.Join(failures, "\n  - "))
}

// mixedShape reports whether history contains turns built for a different wire
// shape than the one about to be used.
func mixedShape(history []Msg, shape string) bool {
	for _, m := range history {
		if m.Shape != "" && m.Shape != shape {
			return true
		}
	}
	return false
}

// lastUserTurn keeps only the most recent plain user message, which both shapes
// accept identically.
func lastUserTurn(history []Msg) []Msg {
	for i := len(history) - 1; i >= 0; i-- {
		if history[i].Role == "user" && history[i].Shape == "" {
			return []Msg{history[i]}
		}
	}
	return nil
}

// rateLimited carries a provider's "come back in N seconds".
type rateLimited struct {
	after   time.Duration
	message string
}

func (e *rateLimited) Error() string { return e.message }

// retryAfter reads the delay a provider asks for, from the standard header or
// from the message body. Returns 0 when none is given.
func retryAfter(resp *http.Response, raw []byte) time.Duration {
	if v := resp.Header.Get("Retry-After"); v != "" {
		if secs, err := strconv.ParseFloat(v, 64); err == nil && secs > 0 {
			return time.Duration(secs * float64(time.Second))
		}
	}
	// Groq and others put it in prose: "Please try again in 16.3575s".
	if m := retryPattern.FindSubmatch(raw); m != nil {
		if secs, err := strconv.ParseFloat(string(m[1]), 64); err == nil && secs > 0 {
			return time.Duration(secs * float64(time.Second))
		}
	}
	return 0
}

var retryPattern = regexp.MustCompile(`try again in ([0-9.]+)s`)

func (l *LLM) post(ctx context.Context, provider, url string, headers map[string]string, body any, out any) error {
	payload, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := l.HTTP.Do(req)
	if err != nil {
		return fmt.Errorf("calling %s: %w", provider, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}
	if resp.StatusCode == http.StatusTooManyRequests {
		return &rateLimited{
			after:   retryAfter(resp, raw),
			message: providerError(resp.StatusCode, raw),
		}
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return fmt.Errorf("%s", providerError(resp.StatusCode, raw))
	}
	return json.Unmarshal(raw, out)
}

// --- OpenAI-compatible -----------------------------------------------------

func (l *LLM) completeOpenAI(ctx context.Context, p Profile, system string, history []Msg, tools []LLMTool) (*Reply, error) {
	msgs := make([]any, 0, len(history)+1)
	if system != "" {
		msgs = append(msgs, map[string]any{"role": "system", "content": system})
	}
	for _, m := range history {
		msgs = append(msgs, m.Any)
	}

	body := map[string]any{
		"model":      p.Model,
		"messages":   msgs,
		"max_tokens": l.MaxTokens,
	}
	if len(tools) > 0 {
		defs := make([]any, 0, len(tools))
		for _, t := range tools {
			defs = append(defs, map[string]any{
				"type": "function",
				"function": map[string]any{
					"name":        t.Name,
					"description": t.Description,
					"parameters":  t.Schema,
				},
			})
		}
		body["tools"] = defs
	}

	var out struct {
		Choices []struct {
			Message struct {
				Content   string `json:"content"`
				ToolCalls []struct {
					ID       string `json:"id"`
					Function struct {
						Name string `json:"name"`
						Args string `json:"arguments"` // a JSON *string*
					} `json:"function"`
				} `json:"tool_calls"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := l.post(ctx, p.Name, p.BaseURL+"/chat/completions",
		map[string]string{"Authorization": "Bearer " + p.APIKey}, body, &out); err != nil {
		return nil, err
	}
	if len(out.Choices) == 0 {
		return nil, fmt.Errorf("the model returned no choices")
	}
	m := out.Choices[0].Message

	reply := &Reply{Text: strings.TrimSpace(m.Content)}

	// Rebuild the assistant message for replay.
	assistant := map[string]any{"role": "assistant", "content": m.Content}
	if len(m.ToolCalls) > 0 {
		calls := make([]any, 0, len(m.ToolCalls))
		for _, tc := range m.ToolCalls {
			args := map[string]any{}
			// Arguments arrive as a JSON string; decode with UseNumber so
			// 64-bit Discord IDs survive (float64 would corrupt them).
			dec := json.NewDecoder(strings.NewReader(tc.Function.Args))
			dec.UseNumber()
			_ = dec.Decode(&args)

			reply.Calls = append(reply.Calls, ToolCall{ID: tc.ID, Name: tc.Function.Name, Args: args})
			calls = append(calls, map[string]any{
				"id":   tc.ID,
				"type": "function",
				"function": map[string]any{
					"name":      tc.Function.Name,
					"arguments": tc.Function.Args,
				},
			})
		}
		assistant["tool_calls"] = calls
	}
	reply.Raw = assistant
	reply.Shape = "openai"
	return reply, nil
}

// OpenAIToolResults returns each result as its own role:"tool" message.
func OpenAIToolResults(calls []ToolCall, results map[string]string) []Msg {
	out := make([]Msg, 0, len(calls))
	for _, c := range calls {
		out = append(out, Msg{Role: "tool", Shape: "openai", Any: map[string]any{
			"role":         "tool",
			"tool_call_id": c.ID,
			"content":      results[c.ID],
		}})
	}
	return out
}

// --- Anthropic -------------------------------------------------------------

func (l *LLM) completeAnthropic(ctx context.Context, p Profile, system string, history []Msg, tools []LLMTool) (*Reply, error) {
	msgs := make([]any, 0, len(history))
	for _, m := range history {
		msgs = append(msgs, m.Any)
	}

	body := map[string]any{
		"model":      p.Model,
		"messages":   msgs,
		"max_tokens": l.MaxTokens,
	}
	if system != "" {
		body["system"] = system
	}
	if len(tools) > 0 {
		defs := make([]any, 0, len(tools))
		for _, t := range tools {
			defs = append(defs, map[string]any{
				"name":         t.Name,
				"description":  t.Description,
				"input_schema": t.Schema,
			})
		}
		body["tools"] = defs
	}

	var out struct {
		Content []struct {
			Type  string          `json:"type"`
			Text  string          `json:"text"`
			ID    string          `json:"id"`
			Name  string          `json:"name"`
			Input json.RawMessage `json:"input"`
		} `json:"content"`
		StopReason string `json:"stop_reason"`
	}
	if err := l.post(ctx, p.Name, p.BaseURL+"/v1/messages", map[string]string{
		"x-api-key":         p.APIKey,
		"anthropic-version": "2023-06-01",
	}, body, &out); err != nil {
		return nil, err
	}
	if out.StopReason == "refusal" {
		return nil, fmt.Errorf("the model declined to answer that")
	}

	reply := &Reply{}
	content := make([]any, 0, len(out.Content))
	for _, blk := range out.Content {
		switch blk.Type {
		case "text":
			reply.Text += blk.Text
			content = append(content, map[string]any{"type": "text", "text": blk.Text})
		case "tool_use":
			args := map[string]any{}
			dec := json.NewDecoder(bytes.NewReader(blk.Input))
			dec.UseNumber() // keep 64-bit IDs exact
			_ = dec.Decode(&args)

			reply.Calls = append(reply.Calls, ToolCall{ID: blk.ID, Name: blk.Name, Args: args})
			content = append(content, map[string]any{
				"type": "tool_use", "id": blk.ID, "name": blk.Name,
				"input": json.RawMessage(blk.Input),
			})
		}
	}
	reply.Text = strings.TrimSpace(reply.Text)
	reply.Raw = map[string]any{"role": "assistant", "content": content}
	reply.Shape = "anthropic"
	return reply, nil
}

// AnthropicToolResults returns ALL results in a single user message, which is
// what the Messages API requires.
func AnthropicToolResults(calls []ToolCall, results map[string]string) []Msg {
	blocks := make([]any, 0, len(calls))
	for _, c := range calls {
		blocks = append(blocks, map[string]any{
			"type":        "tool_result",
			"tool_use_id": c.ID,
			"content":     results[c.ID],
		})
	}
	return []Msg{{Role: "user", Shape: "anthropic", Any: map[string]any{"role": "user", "content": blocks}}}
}

// ToolResults dispatches to the shape of the profile that produced the calls.
func ToolResults(shape string, calls []ToolCall, results map[string]string) []Msg {
	if shape == "anthropic" {
		return AnthropicToolResults(calls, results)
	}
	return OpenAIToolResults(calls, results)
}

// providerError extracts the provider's own wording, which is far more useful
// than a status code — "insufficient balance" rather than "HTTP 400".
func providerError(status int, raw []byte) string {
	var e struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
		Message string `json:"message"`
	}
	msg := clip(raw, 200)
	if json.Unmarshal(raw, &e) == nil {
		if e.Error.Message != "" {
			msg = e.Error.Message
		} else if e.Message != "" {
			msg = e.Message
		}
	}
	return fmt.Sprintf("HTTP %d: %s", status, msg)
}

// UserMsg builds a plain user turn in provider-native shape. Both providers
// accept a bare string here.
func UserMsg(text string) Msg {
	return Msg{Role: "user", Any: map[string]any{"role": "user", "content": text}}
}

func clip(b []byte, n int) string {
	s := strings.TrimSpace(string(b))
	if len(s) > n {
		return s[:n] + "…"
	}
	return s
}

func newHTTP() *http.Client { return &http.Client{Timeout: 90 * time.Second} }
