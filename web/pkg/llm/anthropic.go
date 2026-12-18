package llm

import (
	"context"
	"fmt"
	"strings"

	"github.com/anthropics/anthropic-sdk-go"
	"github.com/anthropics/anthropic-sdk-go/option"
)

// chatAnthropic uses the official SDK rather than hand-rolled HTTP, so retry
// behaviour, typed errors and Claude-specific features come from the vendor.
func (c *Client) chatAnthropic(ctx context.Context, system string, turns []Turn) (string, error) {
	opts := []option.RequestOption{option.WithAPIKey(c.APIKey)}
	// Only override the base URL when the caller pointed at a gateway or proxy;
	// otherwise let the SDK use its own default.
	if c.BaseURL != "" && c.BaseURL != "https://api.anthropic.com" {
		opts = append(opts, option.WithBaseURL(c.BaseURL))
	}
	client := anthropic.NewClient(opts...)

	msgs := make([]anthropic.MessageParam, 0, len(turns))
	for _, t := range turns {
		block := anthropic.NewTextBlock(t.Content)
		if t.Role == "assistant" {
			msgs = append(msgs, anthropic.NewAssistantMessage(block))
			continue
		}
		msgs = append(msgs, anthropic.NewUserMessage(block))
	}

	params := anthropic.MessageNewParams{
		Model:     anthropic.Model(c.Model),
		MaxTokens: int64(c.MaxTokens),
		Messages:  msgs,
	}
	if system != "" {
		params.System = []anthropic.TextBlockParam{{Text: system}}
	}

	resp, err := client.Messages.New(ctx, params)
	if err != nil {
		return "", fmt.Errorf("calling Claude: %w", err)
	}

	// A policy decline is a successful HTTP response with no usable text, so
	// check the stop reason before reading content.
	if resp.StopReason == anthropic.StopReasonRefusal {
		return "", fmt.Errorf("the model declined to answer that (%s)", resp.StopDetails.Category)
	}

	var b strings.Builder
	for _, block := range resp.Content {
		if text, ok := block.AsAny().(anthropic.TextBlock); ok {
			b.WriteString(text.Text)
		}
	}
	out := strings.TrimSpace(b.String())
	if out == "" {
		return "", fmt.Errorf("the model returned an empty reply")
	}
	return out, nil
}
