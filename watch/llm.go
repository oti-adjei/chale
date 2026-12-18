package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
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
}

// Msg is one entry of conversation history, in provider-native form.
type Msg struct {
	Role string // user | assistant | tool
	Any  any    // the provider-shaped payload
}

type LLM struct {
	Provider  string
	BaseURL   string
	APIKey    string
	Model     string
	MaxTokens int
	HTTP      *http.Client
}

func (l *LLM) Complete(ctx context.Context, system string, history []Msg, tools []LLMTool) (*Reply, error) {
	if l.Provider == "anthropic" {
		return l.completeAnthropic(ctx, system, history, tools)
	}
	return l.completeOpenAI(ctx, system, history, tools)
}

func (l *LLM) post(ctx context.Context, url string, headers map[string]string, body any, out any) error {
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
		return fmt.Errorf("calling %s: %w", l.Provider, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return fmt.Errorf("%s returned %d: %s", l.Provider, resp.StatusCode, clip(raw, 300))
	}
	return json.Unmarshal(raw, out)
}

// --- OpenAI-compatible -----------------------------------------------------

func (l *LLM) completeOpenAI(ctx context.Context, system string, history []Msg, tools []LLMTool) (*Reply, error) {
	msgs := make([]any, 0, len(history)+1)
	if system != "" {
		msgs = append(msgs, map[string]any{"role": "system", "content": system})
	}
	for _, m := range history {
		msgs = append(msgs, m.Any)
	}

	body := map[string]any{
		"model":      l.Model,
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
	if err := l.post(ctx, l.BaseURL+"/chat/completions",
		map[string]string{"Authorization": "Bearer " + l.APIKey}, body, &out); err != nil {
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
	return reply, nil
}

// OpenAIToolResults returns each result as its own role:"tool" message.
func OpenAIToolResults(calls []ToolCall, results map[string]string) []Msg {
	out := make([]Msg, 0, len(calls))
	for _, c := range calls {
		out = append(out, Msg{Role: "tool", Any: map[string]any{
			"role":         "tool",
			"tool_call_id": c.ID,
			"content":      results[c.ID],
		}})
	}
	return out
}

// --- Anthropic -------------------------------------------------------------

func (l *LLM) completeAnthropic(ctx context.Context, system string, history []Msg, tools []LLMTool) (*Reply, error) {
	msgs := make([]any, 0, len(history))
	for _, m := range history {
		msgs = append(msgs, m.Any)
	}

	body := map[string]any{
		"model":      l.Model,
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
	if err := l.post(ctx, l.BaseURL+"/v1/messages", map[string]string{
		"x-api-key":         l.APIKey,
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
	return []Msg{{Role: "user", Any: map[string]any{"role": "user", "content": blocks}}}
}

// ToolResults dispatches to the right shape for the configured provider.
func (l *LLM) ToolResults(calls []ToolCall, results map[string]string) []Msg {
	if l.Provider == "anthropic" {
		return AnthropicToolResults(calls, results)
	}
	return OpenAIToolResults(calls, results)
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
