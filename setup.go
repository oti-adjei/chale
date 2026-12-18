package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"sort"
	"strconv"
	"strings"
)

// Discord application flags that report whether a privileged intent is on.
// Each intent has a normal flag and a "limited" flag; the limited one is what a
// bot in fewer than 100 servers gets, and it works exactly the same.
const (
	flagPresence            = 1 << 12
	flagPresenceLimited     = 1 << 13
	flagGuildMembers        = 1 << 14
	flagGuildMembersLimited = 1 << 15
	flagMessageContent      = 1 << 18
	flagMessageContentLtd   = 1 << 19
)

// Permission bits for the invite URL.
const (
	permViewChannels   = 1 << 10
	permSendMessages   = 1 << 11
	permManageChannels = 1 << 4
	permReadHistory    = 1 << 16
	permManageRoles    = 1 << 28
	permKickMembers    = 1 << 1
	permBanMembers     = 1 << 2
)

type application struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	VerifyKey string `json:"verify_key"`
	Flags     int    `json:"flags"`
	Owner     struct {
		ID       string `json:"id"`
		Username string `json:"username"`
	} `json:"owner"`
	Bot struct {
		ID       string `json:"id"`
		Username string `json:"username"`
	} `json:"bot"`
}

type guildSummary struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Owner bool   `json:"owner"`
}

// fetchApplication reads everything the token can tell us about itself. This is
// the whole point of `setup`: the application ID, the interaction public key and
// the owner's user ID are all derivable, so there is no reason to make anyone
// copy them out of the Developer Portal by hand.
func fetchApplication(d *Discord) (*application, error) {
	raw, err := d.get("/oauth2/applications/@me", nil)
	if err != nil {
		return nil, err
	}
	var app application
	if err := json.Unmarshal(raw, &app); err != nil {
		return nil, err
	}
	return &app, nil
}

func fetchGuilds(d *Discord) ([]guildSummary, error) {
	raw, err := d.get("/users/@me/guilds", nil)
	if err != nil {
		return nil, err
	}
	var guilds []guildSummary
	if err := json.Unmarshal(raw, &guilds); err != nil {
		return nil, err
	}
	sort.Slice(guilds, func(i, j int) bool { return guilds[i].Name < guilds[j].Name })
	return guilds, nil
}

type intentState struct {
	Name    string
	On      bool
	Limited bool
	Needed  string
}

func intents(app *application) []intentState {
	return []intentState{
		{
			Name:    "Message Content",
			On:      app.Flags&(flagMessageContent|flagMessageContentLtd) != 0,
			Limited: app.Flags&flagMessageContentLtd != 0,
			Needed:  "chale-watch receives empty messages without it",
		},
		{
			Name:    "Server Members",
			On:      app.Flags&(flagGuildMembers|flagGuildMembersLimited) != 0,
			Limited: app.Flags&flagGuildMembersLimited != 0,
			Needed:  "list_members fails with a 403 without it",
		},
		{
			Name:    "Presence",
			On:      app.Flags&(flagPresence|flagPresenceLimited) != 0,
			Limited: app.Flags&flagPresenceLimited != 0,
			Needed:  "not used by chale",
		},
	}
}

func inviteURL(appID string, perms int64) string {
	return fmt.Sprintf(
		"https://discord.com/oauth2/authorize?client_id=%s&permissions=%d&scope=bot+applications.commands",
		appID, perms)
}

// --- interactive setup ------------------------------------------------------

func cmdSetup() error {
	in := bufio.NewReader(os.Stdin)

	fmt.Println("chale setup")
	fmt.Println("───────────")
	fmt.Println()

	token := strings.TrimSpace(os.Getenv("BOT_TOKEN"))
	if token != "" {
		fmt.Println("Using BOT_TOKEN from the environment.")
	} else {
		fmt.Println("Create an application at https://discord.com/developers/applications,")
		fmt.Println("open the Bot tab, press Reset Token, and paste it here.")
		fmt.Println()
		token, err := promptSecret("Bot token: ")
		if err != nil {
			return err
		}
		if token == "" {
			return fmt.Errorf("no token given")
		}
		os.Setenv("BOT_TOKEN", token)
	}
	token = strings.TrimSpace(os.Getenv("BOT_TOKEN"))

	d := newDiscord(token)
	app, err := fetchApplication(d)
	if err != nil {
		return fmt.Errorf("that token did not work: %w", err)
	}

	botName := app.Bot.Username
	if botName == "" {
		botName = app.Name
	}
	fmt.Println()
	fmt.Printf("  ✓ %s  (application %s)\n", botName, app.ID)
	if app.Owner.Username != "" {
		fmt.Printf("  ✓ owner: %s (%s)\n", app.Owner.Username, app.Owner.ID)
	}

	fmt.Println()
	for _, i := range intents(app) {
		if i.Needed == "not used by chale" {
			continue
		}
		if i.On {
			note := ""
			if i.Limited {
				note = " (limited — correct for a bot in under 100 servers)"
			}
			fmt.Printf("  ✓ %s intent: on%s\n", i.Name, note)
		} else {
			fmt.Printf("  ✗ %s intent: OFF — %s\n", i.Name, i.Needed)
		}
	}

	// Server selection.
	guilds, err := fetchGuilds(d)
	if err != nil {
		return fmt.Errorf("listing servers: %w", err)
	}

	var guildID string
	var allowed []string
	fmt.Println()
	if len(guilds) == 0 {
		fmt.Println("  chale has not been invited to any server yet.")
		fmt.Println()
		fmt.Println("  Invite it with this link, then run `chale setup` again:")
		fmt.Println()
		fmt.Println("    " + inviteURL(app.ID, permViewChannels|permReadHistory|permSendMessages))
		fmt.Println()
		fmt.Println("  (that link grants read + post; see README for wider permissions)")
		return nil
	}

	fmt.Println("  Servers chale is in:")
	for i, g := range guilds {
		owner := ""
		if g.Owner {
			owner = "  (you own it)"
		}
		fmt.Printf("    %d) %s%s\n", i+1, g.Name, owner)
	}
	fmt.Println()

	if len(guilds) == 1 {
		guildID = guilds[0].ID
		allowed = []string{guildID}
		fmt.Printf("  Using %s.\n", guilds[0].Name)
	} else {
		fmt.Print("  Which one should chale act on by default? [1] ")
		line, _ := in.ReadString('\n')
		choice := 1
		if n, err := strconv.Atoi(strings.TrimSpace(line)); err == nil {
			choice = n
		}
		if choice < 1 || choice > len(guilds) {
			return fmt.Errorf("pick a number between 1 and %d", len(guilds))
		}
		guildID = guilds[choice-1].ID
		allowed = []string{guildID}

		fmt.Print("  Allow chale to act on the others too? [y/N] ")
		line, _ = in.ReadString('\n')
		if strings.HasPrefix(strings.ToLower(strings.TrimSpace(line)), "y") {
			allowed = allowed[:0]
			for _, g := range guilds {
				allowed = append(allowed, g.ID)
			}
		}
	}

	// Write the file.
	fmt.Println()
	env := buildEnv(token, app, guildID, allowed)
	if err := writeEnv(".env", env, in); err != nil {
		return err
	}

	fmt.Println()
	fmt.Println("  Next:")
	fmt.Println("    ./chale call list_channels        see the server")
	fmt.Println("    ./chale doctor                   re-check this setup any time")
	fmt.Println()
	fmt.Println("  To add or widen permissions, re-invite with:")
	fmt.Println("    " + inviteURL(app.ID,
		permViewChannels|permReadHistory|permSendMessages|
			permManageChannels|permManageRoles|permKickMembers|permBanMembers))
	fmt.Println()
	fmt.Println("  Add an LLM_API_KEY and LLM_MODEL to .env to talk to chale in Discord.")
	return nil
}

func buildEnv(token string, app *application, guildID string, allowed []string) string {
	var b strings.Builder
	b.WriteString("# Written by `chale setup`. Secrets live here — never commit this file.\n")
	b.WriteString("# Everything below except the token was discovered from the token itself.\n\n")

	b.WriteString("# --- Discord ---\n")
	fmt.Fprintf(&b, "BOT_TOKEN=%s\n", token)
	fmt.Fprintf(&b, "GUILD_ID=%s\n", guildID)
	if len(allowed) > 1 {
		fmt.Fprintf(&b, "CHALE_GUILDS=%s\n", strings.Join(allowed, ","))
	} else {
		b.WriteString("# CHALE_GUILDS=        # widen beyond GUILD_ID, or \"all\"\n")
	}
	b.WriteString("\n")

	b.WriteString("# --- chale-watch (the gateway bot you DM) ---\n")
	fmt.Fprintf(&b, "CHALE_OWNERS=%s\n", app.Owner.ID)
	b.WriteString("CHALE_DM_POLICY=owners-only\n\n")

	b.WriteString("# --- Slash commands, only if you deploy bot/ ---\n")
	fmt.Fprintf(&b, "DISCORD_APP_ID=%s\n", app.ID)
	fmt.Fprintf(&b, "DISCORD_PUBLIC_KEY=%s\n\n", app.VerifyKey)

	b.WriteString("# --- Model provider: any OpenAI-compatible API, or anthropic ---\n")
	b.WriteString("# Base URLs: OpenAI https://api.openai.com/v1 · z.ai https://api.z.ai/api/paas/v4\n")
	b.WriteString("#            Groq https://api.groq.com/openai/v1 · Ollama http://localhost:11434/v1\n")
	b.WriteString("# A ChatGPT or Claude subscription does NOT include API access; you need a key.\n")
	b.WriteString("LLM_PROVIDER=openai\n")
	b.WriteString("LLM_BASE_URL=\n")
	b.WriteString("LLM_API_KEY=\n")
	b.WriteString("LLM_MODEL=\n")
	return b.String()
}

func writeEnv(path, content string, in *bufio.Reader) error {
	if _, err := os.Stat(path); err == nil {
		fmt.Printf("  %s already exists. Overwrite? [y/N] ", path)
		line, _ := in.ReadString('\n')
		if !strings.HasPrefix(strings.ToLower(strings.TrimSpace(line)), "y") {
			fmt.Println("  Left it alone.")
			return nil
		}
	}
	// 0600: this file holds a bot token.
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		return fmt.Errorf("writing %s: %w", path, err)
	}
	fmt.Printf("  ✓ wrote %s (mode 0600)\n", path)
	return nil
}

// promptSecret reads a line without echoing it, so a token never lands in the
// terminal scrollback. Falls back to visible input where stty is unavailable.
func promptSecret(prompt string) (string, error) {
	fmt.Print(prompt)
	hidden := exec.Command("stty", "-echo")
	hidden.Stdin = os.Stdin
	echoOff := hidden.Run() == nil
	if !echoOff {
		fmt.Print("(input will be visible) ")
	}

	line, err := bufio.NewReader(os.Stdin).ReadString('\n')

	if echoOff {
		restore := exec.Command("stty", "echo")
		restore.Stdin = os.Stdin
		_ = restore.Run()
		fmt.Println()
	}
	return strings.TrimSpace(line), err
}

// --- doctor -----------------------------------------------------------------

// cmdDoctor diagnoses an existing setup without changing anything.
func cmdDoctor() error {
	loadDotEnv(".env")
	quietConfig = true

	fmt.Println("chale doctor")
	fmt.Println("────────────")
	fmt.Println()

	problems := 0
	report := func(ok bool, label, detail string) {
		mark := "✓"
		if !ok {
			mark = "✗"
			problems++
		}
		if detail != "" {
			fmt.Printf("  %s %s — %s\n", mark, label, detail)
			return
		}
		fmt.Printf("  %s %s\n", mark, label)
	}

	token := strings.TrimSpace(os.Getenv("BOT_TOKEN"))
	if token == "" {
		report(false, "BOT_TOKEN", "not set; run `chale setup`")
		return fmt.Errorf("1 problem found")
	}
	report(true, "BOT_TOKEN", "set")

	d := newDiscord(token)
	app, err := fetchApplication(d)
	if err != nil {
		report(false, "Discord accepts the token", err.Error())
		return fmt.Errorf("%d problem(s) found", problems)
	}
	botName := app.Bot.Username
	if botName == "" {
		botName = app.Name
	}
	report(true, "Discord accepts the token", botName)

	for _, i := range intents(app) {
		if i.Needed == "not used by chale" {
			continue
		}
		detail := i.Needed
		if i.On && i.Limited {
			detail = "on (limited, correct under 100 servers)"
		} else if i.On {
			detail = "on"
		}
		report(i.On, i.Name+" intent", detail)
	}

	// Config that other components depend on.
	checks := []struct {
		key, why string
		optional bool
	}{
		{"GUILD_ID", "default server for tools", false},
		{"CHALE_OWNERS", "who may instruct chale-watch", false},
		{"DISCORD_APP_ID", "only needed to deploy bot/", true},
		{"DISCORD_PUBLIC_KEY", "only needed to deploy bot/", true},
		{"LLM_API_KEY", "needed to talk to chale in Discord", true},
		{"LLM_MODEL", "needed to talk to chale in Discord", true},
	}
	fmt.Println()
	for _, c := range checks {
		set := strings.TrimSpace(os.Getenv(c.key)) != ""
		if !set && c.optional {
			fmt.Printf("  · %s — not set (%s)\n", c.key, c.why)
			continue
		}
		report(set, c.key, c.why)
	}

	// Does the configured server actually resolve?
	guilds, err := fetchGuilds(d)
	if err != nil {
		report(false, "listing servers", err.Error())
	} else {
		fmt.Println()
		cfg, cfgErr := loadConfig()
		fmt.Printf("  chale is in %d server(s):\n", len(guilds))
		for _, g := range guilds {
			state := "not allowlisted"
			if cfgErr == nil && cfg.Allowed(g.ID) {
				state = "allowlisted"
			}
			fmt.Printf("    %-28s %s   [%s]\n", g.Name, g.ID, state)
		}
		if len(guilds) == 0 {
			report(false, "server membership",
				"chale is not in any server; invite it with "+inviteURL(app.ID,
					permViewChannels|permReadHistory|permSendMessages))
		}
	}

	fmt.Println()
	if problems == 0 {
		fmt.Println("  No problems found.")
		return nil
	}
	return fmt.Errorf("%d problem(s) found", problems)
}
