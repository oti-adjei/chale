// Package handler serves Discord's interaction webhook on Vercel.
//
// Discord POSTs here when someone uses a chale slash command. No gateway, no
// websocket, nothing running when idle — which is why this can live next to a
// static landing page instead of on a server.
package handler

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/oti-adjei/chale/web/internal/discord"
	"github.com/oti-adjei/chale/web/internal/llm"
)

// Discord's message length ceiling.
const maxDiscordMessage = 2000

type interaction struct {
	Type  int    `json:"type"`
	ID    string `json:"id"`
	Token string `json:"token"`
	// GuildID is empty in a direct message. That distinction decides whether
	// server-reading tools are available at all — see askPrompt.
	GuildID   string `json:"guild_id"`
	ChannelID string `json:"channel_id"`
	Data      struct {
		Name    string `json:"name"`
		Options []struct {
			Name    string          `json:"name"`
			Value   json.RawMessage `json:"value"`
			Options []struct {
				Name  string          `json:"name"`
				Value json.RawMessage `json:"value"`
			} `json:"options"`
		} `json:"options"`
	} `json:"data"`
	Member struct {
		User struct {
			Username string `json:"username"`
			ID       string `json:"id"`
		} `json:"user"`
	} `json:"member"`
	User struct {
		Username string `json:"username"`
		ID       string `json:"id"`
	} `json:"user"`
}

// who returns the asker's display name. In a guild the user sits under
// `member`; in a DM it is top-level.
func (i *interaction) who() string {
	if i.Member.User.Username != "" {
		return i.Member.User.Username
	}
	if i.User.Username != "" {
		return i.User.Username
	}
	return "someone"
}

func (i *interaction) isDM() bool { return i.GuildID == "" }

// option digs a named string option out of the command payload, looking one
// level into subcommands.
func (i *interaction) option(name string) string {
	var out string
	for _, o := range i.Data.Options {
		if o.Name == name {
			_ = json.Unmarshal(o.Value, &out)
			return strings.TrimSpace(out)
		}
		for _, sub := range o.Options {
			if sub.Name == name {
				_ = json.Unmarshal(sub.Value, &out)
				return strings.TrimSpace(out)
			}
		}
	}
	return ""
}

// subcommand returns the invoked subcommand name, if any.
func (i *interaction) subcommand() string {
	for _, o := range i.Data.Options {
		if len(o.Options) > 0 {
			return o.Name
		}
	}
	return ""
}

func Handler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "this endpoint only accepts POST from Discord", http.StatusMethodNotAllowed)
		return
	}

	body := make([]byte, 0, 4096)
	buf := make([]byte, 4096)
	for {
		n, err := r.Body.Read(buf)
		body = append(body, buf[:n]...)
		if err != nil {
			break
		}
		if len(body) > 1<<20 {
			http.Error(w, "request too large", http.StatusRequestEntityTooLarge)
			return
		}
	}

	// Discord probes this endpoint with deliberately bad signatures and will
	// not accept the URL unless they are rejected with 401.
	pubKey := strings.TrimSpace(os.Getenv("DISCORD_PUBLIC_KEY"))
	if pubKey == "" {
		logf("DISCORD_PUBLIC_KEY is not set; refusing every request")
		http.Error(w, "server is not configured", http.StatusInternalServerError)
		return
	}
	if err := discord.Verify(pubKey,
		r.Header.Get("X-Signature-Ed25519"),
		r.Header.Get("X-Signature-Timestamp"),
		body); err != nil {
		http.Error(w, "invalid request signature", http.StatusUnauthorized)
		return
	}

	var in interaction
	if err := json.Unmarshal(body, &in); err != nil {
		http.Error(w, "malformed interaction payload", http.StatusBadRequest)
		return
	}

	switch in.Type {
	case discord.TypePing:
		writeJSON(w, map[string]any{"type": discord.RespPong})
		return

	case discord.TypeApplicationCommand:
		// Discord gives us three seconds to respond. An LLM call does not fit,
		// so acknowledge now and edit the placeholder once the reply is ready.
		writeJSON(w, map[string]any{"type": discord.RespDeferredMessage})
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		followUp(&in)
		return

	default:
		writeJSON(w, map[string]any{
			"type": discord.RespMessage,
			"data": map[string]any{"content": "chale only handles slash commands for now."},
		})
	}
}

// followUp does the slow work and edits the deferred reply in place.
func followUp(in *interaction) {
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()

	reply, err := answer(ctx, in)
	if err != nil {
		logf("answering %s: %v", in.Data.Name, err)
		reply = "chale couldn't answer that: " + err.Error()
	}
	if reply == "" {
		reply = "chale had nothing to say."
	}
	if len(reply) > maxDiscordMessage {
		reply = reply[:maxDiscordMessage-1] + "…"
	}

	appID := strings.TrimSpace(os.Getenv("DISCORD_APP_ID"))
	if appID == "" {
		logf("DISCORD_APP_ID is not set; cannot deliver the reply")
		return
	}

	// The interaction token authenticates this edit — no bot token needed.
	url := fmt.Sprintf("https://discord.com/api/v10/webhooks/%s/%s/messages/@original", appID, in.Token)
	payload, _ := json.Marshal(map[string]any{
		"content": reply,
		// A reply must never be able to ping the whole server, whatever the
		// model wrote.
		"allowed_mentions": map[string]any{"parse": []string{"users"}},
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPatch, url, strings.NewReader(string(payload)))
	if err != nil {
		logf("building follow-up: %v", err)
		return
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := (&http.Client{Timeout: 15 * time.Second}).Do(req)
	if err != nil {
		logf("delivering follow-up: %v", err)
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		logf("Discord rejected the follow-up: %d", resp.StatusCode)
	}
}

func answer(ctx context.Context, in *interaction) (string, error) {
	client, err := llm.FromEnv()
	if err != nil {
		return "", err
	}

	switch cmd := in.subcommand(); cmd {
	case "", "ask":
		prompt := in.option("message")
		if prompt == "" {
			return "Ask chale something: `/chale ask message:<your question>`", nil
		}
		return client.Chat(ctx, systemPrompt(in), []llm.Turn{{Role: "user", Content: prompt}})

	case "catchup":
		// Reading is scoped to the channel the command was invoked in, where
		// Discord has already established the asker can see it. chale's token
		// can reach channels the asker cannot, so widening this would turn the
		// bot into a privilege-escalation path.
		if in.isDM() {
			return "`catchup` only works inside a server channel — there's no channel history to read in a DM.", nil
		}
		transcript, err := recentMessages(ctx, in.ChannelID, 40)
		if err != nil {
			return "", err
		}
		if transcript == "" {
			return "Nothing recent to catch up on in this channel.", nil
		}
		return client.Chat(ctx, systemPrompt(in)+
			"\n\nSummarise the conversation below for someone who has been away. "+
			"Lead with what was decided or asked, then anything still open. Be brief.",
			[]llm.Turn{{Role: "user", Content: transcript}})

	default:
		return "", fmt.Errorf("unknown command %q", cmd)
	}
}

func systemPrompt(in *interaction) string {
	base := "You are chale — Ghanaian Pidgin for \"friend\" or \"mate\". You live in a Discord " +
		"server and talk like a regular person in the chat: warm, direct, no corporate filler. " +
		"Keep replies short enough to read on a phone; a couple of sentences is usually plenty. " +
		"Use Discord markdown when it helps. If you don't know something, say so plainly."

	if in.isDM() {
		return base + fmt.Sprintf("\n\nYou are in a direct message with %s. You cannot see any "+
			"server channels from here — if they ask about channel contents, tell them to run the "+
			"command in the channel itself.", in.who())
	}
	return base + fmt.Sprintf("\n\n%s is talking to you in a server channel.", in.who())
}

// recentMessages reads a channel's recent history. Needs a bot token with
// View Channels and Read Message History.
func recentMessages(ctx context.Context, channelID string, limit int) (string, error) {
	token := strings.TrimSpace(os.Getenv("BOT_TOKEN"))
	if token == "" {
		return "", fmt.Errorf("BOT_TOKEN is not set, so chale cannot read channel history")
	}

	url := fmt.Sprintf("https://discord.com/api/v10/channels/%s/messages?limit=%d", channelID, limit)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bot "+token)

	resp, err := (&http.Client{Timeout: 15 * time.Second}).Do(req)
	if err != nil {
		return "", fmt.Errorf("reading the channel: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusForbidden {
		return "", fmt.Errorf("chale cannot read this channel — it needs View Channels and Read Message History here")
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return "", fmt.Errorf("Discord returned %d when reading the channel", resp.StatusCode)
	}

	var msgs []struct {
		Content string `json:"content"`
		Author  struct {
			Username string `json:"username"`
			Bot      bool   `json:"bot"`
		} `json:"author"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&msgs); err != nil {
		return "", err
	}

	// Discord returns newest first; a transcript reads better oldest first.
	var b strings.Builder
	for i := len(msgs) - 1; i >= 0; i-- {
		m := msgs[i]
		if m.Content == "" || m.Author.Bot {
			continue
		}
		fmt.Fprintf(&b, "%s: %s\n", m.Author.Username, m.Content)
	}
	return strings.TrimSpace(b.String()), nil
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(v); err != nil {
		logf("writing response: %v", err)
	}
}

func logf(format string, a ...any) {
	fmt.Fprintf(os.Stderr, "chale-interactions: "+format+"\n", a...)
}
