// Command chale-watch is the always-on half of chale: a Discord gateway bot you
// can talk to like a person.
//
// DM it, or mention it in a channel, and it answers. When the sender is an
// owner it can also act in your servers — it does that by driving `chale serve`
// as an MCP client, so every tool, the dry-run default and the confirm gates
// are the same ones your editor sees.
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/bwmarrin/discordgo"
)

// version is set at build time; see the note in the root module's main.go.
var version = "0.1.6-dev"

// Incoming is one message to respond to, normalised away from discordgo.
type Incoming struct {
	ChannelID  string
	AuthorID   string
	AuthorName string
	Content    string
	IsDM       bool
	IsOwner    bool
}

func main() {
	// A long-running process still needs to answer "which version are you?"
	// without being started.
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "version", "-v", "--version":
			fmt.Println("chale-watch " + version)
			return
		case "help", "-h", "--help":
			fmt.Fprint(os.Stderr, `chale-watch — the Discord gateway bot you can DM

Usage:
  chale-watch            connect and serve (reads settings from .env or
                         ~/.config/chale/.env; see `+"`chale setup`"+`)
  chale-watch version

Requires BOT_TOKEN, CHALE_OWNERS, LLM_API_KEY and LLM_MODEL, plus the
Message Content intent enabled in Discord's Developer Portal.
`)
			return
		default:
			fmt.Fprintf(os.Stderr, "chale-watch: unknown argument %q (try `chale-watch help`)\n", os.Args[1])
			os.Exit(2)
		}
	}

	if err := run(); err != nil {
		logf("%v", err)
		os.Exit(1)
	}
}

func run() error {
	// Same precedence as the chale binary, so one config serves both:
	// $CHALE_ENV, then ./.env, then ../.env (running from watch/), then
	// ~/.config/chale/.env for an installed copy run from anywhere.
	for _, p := range configPaths() {
		loadDotEnv(p)
	}

	cfg, err := LoadConfig()
	if err != nil {
		return err
	}

	// chale serve carries the tools; start it before connecting so a
	// misconfiguration fails before the bot appears online.
	mcp, err := StartMCP(cfg.ChaleBin, cfg.ChaleEnv)
	if err != nil {
		return fmt.Errorf("could not start the chale MCP server: %w "+
			"(set CHALE_BIN if the binary is not on PATH)", err)
	}
	defer mcp.Close()
	logf("MCP server up with %d tools", len(mcp.Tools))

	// 24 messages or ~12KB of conversation, whichever binds first, and forgotten
	// after two hours of silence. Tool results are never stored — they are used
	// within the turn and discarded.
	mem := NewMemory(24, 12_000, 2*time.Hour)
	agent := NewAgent(cfg, mcp, mem)

	session, err := discordgo.New("Bot " + cfg.BotToken)
	if err != nil {
		return err
	}
	// DirectMessages carries DMs; MessageContent is privileged and must be
	// enabled in the Developer Portal or every message arrives empty.
	session.Identify.Intents = discordgo.IntentsGuildMessages |
		discordgo.IntentsDirectMessages |
		discordgo.IntentMessageContent

	session.AddHandler(func(s *discordgo.Session, m *discordgo.MessageCreate) {
		handleMessage(s, m, cfg, agent)
	})
	session.AddHandler(func(s *discordgo.Session, r *discordgo.Ready) {
		logf("connected as %s#%s — %d server(s)", r.User.Username, r.User.Discriminator, len(r.Guilds))
	})

	if err := session.Open(); err != nil {
		return fmt.Errorf("connecting to Discord: %w", err)
	}
	defer session.Close()

	logf("chale-watch %s ready — DM policy %q, %d owner(s)", version, cfg.DMPolicy, len(cfg.Owners))

	// Wait for a clean shutdown signal; systemd and Docker both send SIGTERM.
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGINT, syscall.SIGTERM)
	<-stop
	logf("shutting down")
	return nil
}

func handleMessage(s *discordgo.Session, m *discordgo.MessageCreate, cfg *Config, agent *Agent) {
	if m.Author == nil || m.Author.Bot {
		return // never answer other bots, or ourselves
	}

	isDM := m.GuildID == ""
	isOwner := cfg.IsOwner(m.Author.ID)
	mentioned := false
	for _, u := range m.Mentions {
		if s.State != nil && s.State.User != nil && u.ID == s.State.User.ID {
			mentioned = true
			break
		}
	}
	// In a channel, only respond when actually addressed.
	if !isDM && !mentioned {
		return
	}

	if isDM && !isOwner {
		switch cfg.DMPolicy {
		case "ignore":
			return
		case "owners-only":
			reply(s, m.ChannelID, "chale only takes instructions from the server owner. "+
				"In a channel you can use `/chale ask` and `/chale catchup`.")
			return
		case "chat":
			// fall through — chat with no tools
		}
	}

	content := strings.TrimSpace(stripMentions(m.Content))
	if content == "" {
		return
	}

	// A simple escape hatch for a conversation that has gone sideways.
	if strings.EqualFold(content, "reset") || strings.EqualFold(content, "forget") {
		agent.mem.Forget(m.ChannelID)
		reply(s, m.ChannelID, "Cleared — starting fresh.")
		return
	}

	// Picking up a settings change without restarting the process. Owners only:
	// it re-reads files and respawns the tool server.
	if isOwner && strings.EqualFold(content, "reload") {
		_ = s.ChannelTyping(m.ChannelID)
		out, err := agent.Reload()
		if err != nil {
			logf("reload failed: %v", err)
			out = "Reload failed: " + err.Error()
		}
		reply(s, m.ChannelID, out)
		return
	}

	// Typing indicator: tool loops take a while and silence looks broken.
	_ = s.ChannelTyping(m.ChannelID)

	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()

	out, err := agent.Respond(ctx, Incoming{
		ChannelID:  m.ChannelID,
		AuthorID:   m.Author.ID,
		AuthorName: displayName(m),
		Content:    content,
		IsDM:       isDM,
		IsOwner:    isOwner,
	})
	if err != nil {
		logf("responding in %s: %v", m.ChannelID, err)
		out = "chale hit a problem: " + err.Error()
	}
	reply(s, m.ChannelID, out)
}

// reply sends a message, splitting at Discord's 2000-character limit.
func reply(s *discordgo.Session, channelID, text string) {
	const limit = 2000
	for len(text) > 0 {
		chunk := text
		if len(chunk) > limit {
			// Prefer a line break near the limit so code and lists survive.
			cut := strings.LastIndex(chunk[:limit], "\n")
			if cut < limit/2 {
				cut = limit
			}
			chunk, text = chunk[:cut], strings.TrimLeft(text[cut:], "\n")
		} else {
			text = ""
		}
		if _, err := s.ChannelMessageSendComplex(channelID, &discordgo.MessageSend{
			Content: chunk,
			// Nothing chale says can ping the whole server.
			AllowedMentions: &discordgo.MessageAllowedMentions{
				Parse: []discordgo.AllowedMentionType{discordgo.AllowedMentionTypeUsers},
			},
		}); err != nil {
			logf("sending to %s: %v", channelID, err)
			return
		}
	}
}

// displayName prefers what the person actually goes by: server nickname, then
// their global display name, then the raw username.
func displayName(m *discordgo.MessageCreate) string {
	if m.Member != nil && m.Member.Nick != "" {
		return m.Member.Nick
	}
	if m.Author.GlobalName != "" {
		return m.Author.GlobalName
	}
	return m.Author.Username
}

func stripMentions(content string) string {
	for {
		open := strings.Index(content, "<@")
		if open < 0 {
			break
		}
		close := strings.Index(content[open:], ">")
		if close < 0 {
			break
		}
		content = content[:open] + content[open+close+1:]
	}
	return strings.TrimSpace(content)
}

func loadDotEnv(path string) {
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
		key = strings.TrimSpace(key)
		val = strings.Trim(strings.TrimSpace(val), `"'`)
		// Only a NON-EMPTY environment variable wins. An exported-but-empty
		// var (a shell profile, a CI job, `docker -e FOO=`) would otherwise
		// shadow the file and look exactly like "not configured".
		if existing, exists := os.LookupEnv(key); !exists || strings.TrimSpace(existing) == "" {
			os.Setenv(key, val)
		}
	}
}

func logf(format string, a ...any) {
	fmt.Fprintf(os.Stderr, "chale-watch: "+format+"\n", a...)
}

type prefixWriter struct{ prefix string }

func (p prefixWriter) Write(b []byte) (int, error) {
	for _, line := range strings.Split(strings.TrimRight(string(b), "\n"), "\n") {
		if line != "" {
			fmt.Fprintf(os.Stderr, "[%s] %s\n", p.prefix, line)
		}
	}
	return len(b), nil
}
