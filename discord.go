package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const apiBase = "https://discord.com/api/v10"

// Discord is a minimal REST client. No gateway, no websocket, no dependencies.
type Discord struct {
	token  string
	http   *http.Client
	reason string // X-Audit-Log-Reason for mutating calls
}

func newDiscord(token string) *Discord {
	return &Discord{
		token: token,
		http:  &http.Client{Timeout: 20 * time.Second},
	}
}

// apiError carries a non-2xx response so handlers can surface Discord's own message.
type apiError struct {
	Status int
	Body   string
}

func (e *apiError) Error() string {
	msg := e.Body
	// Discord returns {"message": "...", "code": N} — pull the human part out.
	var parsed struct {
		Message string `json:"message"`
		Code    int    `json:"code"`
	}
	if json.Unmarshal([]byte(e.Body), &parsed) == nil && parsed.Message != "" {
		msg = fmt.Sprintf("%s (code %d)", parsed.Message, parsed.Code)
	}
	switch e.Status {
	case http.StatusUnauthorized:
		return "Discord rejected the bot token (401). Check BOT_TOKEN."
	case http.StatusForbidden:
		return fmt.Sprintf("Discord refused this action (403): %s. The bot likely lacks the permission, "+
			"or the target role sits above the bot's own role in the hierarchy.", msg)
	case http.StatusNotFound:
		return fmt.Sprintf("Not found (404): %s. Check the ID, and that the bot is in that server.", msg)
	default:
		return fmt.Sprintf("Discord returned %d: %s", e.Status, msg)
	}
}

// reason is attached to the next mutating request as X-Audit-Log-Reason, so
// Discord's OWN audit log records who asked for an action rather than just
// recording that the bot did it. Any server admin can then see attribution in
// Discord itself, without access to chale or its logs.
func (d *Discord) withReason(reason string) *Discord {
	clone := *d
	clone.reason = sanitiseReason(reason)
	return &clone
}

// sanitiseReason keeps the header valid: printable ASCII, within Discord's
// 512-character limit.
func sanitiseReason(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r >= 0x20 && r < 0x7f {
			b.WriteRune(r)
		} else {
			b.WriteByte(' ')
		}
	}
	out := strings.TrimSpace(b.String())
	if len(out) > 400 {
		out = out[:400] + "…"
	}
	return out
}

// do performs a request, retrying on 429 using Discord's own retry_after.
func (d *Discord) do(method, path string, body any) (json.RawMessage, error) {
	var payload []byte
	if body != nil {
		var err error
		payload, err = json.Marshal(body)
		if err != nil {
			return nil, fmt.Errorf("encoding request body: %w", err)
		}
	}

	const maxAttempts = 3
	for attempt := 1; ; attempt++ {
		var rdr io.Reader
		if payload != nil {
			rdr = bytes.NewReader(payload)
		}
		req, err := http.NewRequest(method, apiBase+path, rdr)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", "Bot "+d.token)
		req.Header.Set("User-Agent", "chale/"+version+" (https://github.com/oti-adjei/chale)")
		if d.reason != "" && method != http.MethodGet {
			req.Header.Set("X-Audit-Log-Reason", d.reason)
		}
		if payload != nil {
			req.Header.Set("Content-Type", "application/json")
		}

		resp, err := d.http.Do(req)
		if err != nil {
			return nil, fmt.Errorf("calling Discord: %w", err)
		}
		raw, readErr := io.ReadAll(resp.Body)
		resp.Body.Close()
		if readErr != nil {
			return nil, fmt.Errorf("reading Discord response: %w", readErr)
		}

		if resp.StatusCode == http.StatusTooManyRequests && attempt < maxAttempts {
			var rl struct {
				RetryAfter float64 `json:"retry_after"`
			}
			wait := time.Second
			if json.Unmarshal(raw, &rl) == nil && rl.RetryAfter > 0 {
				wait = time.Duration(rl.RetryAfter * float64(time.Second))
			}
			logf("rate limited, waiting %s (attempt %d/%d)", wait, attempt, maxAttempts)
			time.Sleep(wait)
			continue
		}

		if resp.StatusCode < 200 || resp.StatusCode > 299 {
			return nil, &apiError{Status: resp.StatusCode, Body: strings.TrimSpace(string(raw))}
		}
		if len(raw) == 0 {
			return json.RawMessage("null"), nil
		}
		return json.RawMessage(raw), nil
	}
}

// get is a convenience wrapper that appends query parameters.
func (d *Discord) get(path string, params url.Values) (json.RawMessage, error) {
	if len(params) > 0 {
		path += "?" + params.Encode()
	}
	return d.do(http.MethodGet, path, nil)
}
