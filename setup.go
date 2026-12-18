package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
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

	// Read whatever is already configured so re-running fills gaps instead of
	// resetting everything. `chale setup` is meant to be safe to repeat.
	loadConfigFiles()
	env := map[string]string{}
	for _, k := range envKeys {
		if v := strings.TrimSpace(os.Getenv(k)); v != "" {
			env[k] = v
		}
	}
	existing := len(env) > 0

	fmt.Println("chale setup")
	fmt.Println("───────────")
	fmt.Println()
	if existing {
		fmt.Println("Found existing settings; keeping them and filling in what's missing.")
		fmt.Println()
	}

	// --- token -------------------------------------------------------------
	if env["BOT_TOKEN"] == "" {
		fmt.Println("Create an application at https://discord.com/developers/applications,")
		fmt.Println("open the Bot tab, press Reset Token, and paste it here.")
		fmt.Println()
		tok, err := promptSecret("Bot token: ")
		if err != nil {
			return err
		}
		if tok == "" {
			return fmt.Errorf("no token given")
		}
		env["BOT_TOKEN"] = tok
	} else {
		fmt.Println("  · bot token: already set")
	}

	d := newDiscord(env["BOT_TOKEN"])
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

	// Values derivable from the token are always refreshed: they cannot be
	// wrong, and a stale copy is worse than none.
	env["DISCORD_APP_ID"] = app.ID
	env["DISCORD_PUBLIC_KEY"] = app.VerifyKey
	if env["CHALE_OWNERS"] == "" && app.Owner.ID != "" {
		env["CHALE_OWNERS"] = app.Owner.ID
	}
	if env["CHALE_DM_POLICY"] == "" {
		env["CHALE_DM_POLICY"] = "owners-only"
	}

	// --- server ------------------------------------------------------------
	guilds, err := fetchGuilds(d)
	if err != nil {
		return fmt.Errorf("listing servers: %w", err)
	}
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

	if env["GUILD_ID"] != "" {
		name := env["GUILD_ID"]
		for _, g := range guilds {
			if g.ID == env["GUILD_ID"] {
				name = g.Name
			}
		}
		fmt.Printf("  · default server: %s\n", name)
	} else {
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
			env["GUILD_ID"] = guilds[0].ID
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
			env["GUILD_ID"] = guilds[choice-1].ID

			fmt.Print("  Allow chale to act on the others too? [y/N] ")
			line, _ = in.ReadString('\n')
			if strings.HasPrefix(strings.ToLower(strings.TrimSpace(line)), "y") {
				ids := make([]string, 0, len(guilds))
				for _, g := range guilds {
					ids = append(ids, g.ID)
				}
				env["CHALE_GUILDS"] = strings.Join(ids, ",")
			}
		}
	}

	// --- model provider ------------------------------------------------------
	fmt.Println()
	if env["LLM_API_KEY"] != "" && env["LLM_MODEL"] != "" {
		fmt.Printf("  · model provider: %s, %s\n", env["LLM_PROVIDER"], env["LLM_MODEL"])
		fmt.Print("  Reconfigure it? [y/N] ")
		line, _ := in.ReadString('\n')
		if strings.HasPrefix(strings.ToLower(strings.TrimSpace(line)), "y") {
			fmt.Println()
			configureProvider(in, env)
		}
	} else {
		fmt.Println("  A model provider lets you talk to chale inside Discord.")
		fmt.Println("  Skip this and the MCP tools still work.")
		fmt.Println()
		configureProvider(in, env)
	}

	// --- write ---------------------------------------------------------------
	fmt.Println()
	if err := writeEnv(configTarget(), renderEnv(env), in); err != nil {
		return err
	}

	fmt.Println()
	fmt.Println("  Next:")
	fmt.Println("    ./chale call list_channels        see the server")
	fmt.Println("    ./chale doctor                   re-check this setup any time")
	if env["LLM_API_KEY"] != "" {
		fmt.Println("    ./watch/chale-watch              start the bot you can DM")
	}
	fmt.Println()
	fmt.Println("  To widen permissions, re-invite with:")
	fmt.Println("    " + inviteURL(app.ID,
		permViewChannels|permReadHistory|permSendMessages|
			permManageChannels|permManageRoles|permKickMembers|permBanMembers))
	return nil
}

// envKeys is every setting chale reads, in the order they are written.
var envKeys = []string{
	"BOT_TOKEN", "GUILD_ID", "CHALE_GUILDS",
	"CHALE_OWNERS", "CHALE_DM_POLICY",
	"DISCORD_APP_ID", "DISCORD_PUBLIC_KEY",
	"LLM_PROVIDER", "LLM_BASE_URL", "LLM_API_KEY", "LLM_MODEL",
}

func renderEnv(env map[string]string) string {
	var b strings.Builder
	b.WriteString("# Written by `chale setup`. Secrets live here — never commit this file.\n")
	b.WriteString("# Everything except the token and the model provider was discovered\n")
	b.WriteString("# from the token itself. Re-run `chale setup` any time; it keeps what\n")
	b.WriteString("# is already here and only fills in what is missing.\n\n")

	section := func(title string, keys ...string) {
		b.WriteString("# --- " + title + " ---\n")
		for _, k := range keys {
			if v := env[k]; v != "" {
				fmt.Fprintf(&b, "%s=%s\n", k, v)
			} else {
				fmt.Fprintf(&b, "# %s=\n", k)
			}
		}
		b.WriteString("\n")
	}

	section("Discord", "BOT_TOKEN", "GUILD_ID", "CHALE_GUILDS")
	section("chale-watch (the gateway bot you DM)", "CHALE_OWNERS", "CHALE_DM_POLICY")
	section("Slash commands, only if you deploy bot/", "DISCORD_APP_ID", "DISCORD_PUBLIC_KEY")

	b.WriteString("# --- Model provider: any OpenAI-compatible API, or anthropic ---\n")
	b.WriteString("# A ChatGPT or Claude subscription does NOT include API access.\n")
	for _, k := range []string{"LLM_PROVIDER", "LLM_BASE_URL", "LLM_API_KEY", "LLM_MODEL"} {
		if v := env[k]; v != "" {
			fmt.Fprintf(&b, "%s=%s\n", k, v)
		} else {
			fmt.Fprintf(&b, "%s=\n", k)
		}
	}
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
	if dir := filepath.Dir(path); dir != "." && dir != "" {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return fmt.Errorf("creating %s: %w", dir, err)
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
	loadConfigFiles()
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

	// Everything is checked even when something earlier fails: a diagnostic
	// that stops at the first problem hides the other three.
	var app *application
	var d *Discord

	token := strings.TrimSpace(os.Getenv("BOT_TOKEN"))
	if token == "" {
		report(false, "BOT_TOKEN", "not set; run `chale setup`")
	} else {
		report(true, "BOT_TOKEN", "set")
		d = newDiscord(token)
		var err error
		if app, err = fetchApplication(d); err != nil {
			report(false, "Discord accepts the token", err.Error())
			app = nil
		}
	}

	if app != nil {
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
	// With named profiles the flat LLM_* variables are unused, so reporting
	// them as missing is noise that points at the wrong thing.
	usingProfiles := strings.TrimSpace(os.Getenv("LLM_PROFILES")) != ""
	fmt.Println()
	for _, c := range checks {
		if usingProfiles && strings.HasPrefix(c.key, "LLM_") {
			continue
		}
		set := strings.TrimSpace(os.Getenv(c.key)) != ""
		switch {
		case set:
			// Don't print a value's purpose next to a tick — it reads like a
			// complaint about a setting that is perfectly fine.
			report(true, c.key, "")
		case c.optional:
			fmt.Printf("  · %s — not set (%s)\n", c.key, c.why)
		default:
			report(false, c.key, c.why)
		}
	}

	// A configured provider that cannot serve a request is the most common
	// reason chale is silent in Discord, so check it rather than just checking
	// the variables are present.
	profiles := configuredProfiles()
	if len(profiles) > 0 {
		fmt.Println()
		working := 0
		for _, pr := range profiles {
			label := fmt.Sprintf("provider %s (%s)", pr.Name, pr.Model)
			switch {
			case pr.Model == "":
				report(false, label, "no model set")
			case pr.Key == "":
				report(false, label, "no API key set")
			default:
				if err := testCompletion(pr.Shape, pr.BaseURL, pr.Key, pr.Model); err != nil {
					report(false, label, err.Error())
				} else {
					report(true, label, "replied to a test message")
					working++
				}
			}
		}
		if len(profiles) > 1 {
			fmt.Printf("\n  %d of %d providers working; chale tries them in order.\n", working, len(profiles))
		}
		// One failing provider out of several is not a problem — that is the
		// entire point of configuring more than one.
		if working > 0 {
			problems = 0
		}
	}

	// Does the configured server actually resolve?
	if d == nil || app == nil {
		fmt.Println()
		fmt.Println("  (skipping the server listing — Discord did not accept the token)")
	} else if guilds, err := fetchGuilds(d); err != nil {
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

// configuredProfile mirrors chale-watch's provider configuration for reporting.
type configuredProfile struct {
	Name    string
	Shape   string
	BaseURL string
	Key     string
	Model   string
}

// configuredProfiles reads the ordered provider list the same way chale-watch
// does, so doctor reports on exactly what the bot will use.
func configuredProfiles() []configuredProfile {
	var names []string
	for _, n := range strings.Split(os.Getenv("LLM_PROFILES"), ",") {
		if n = strings.TrimSpace(n); n != "" {
			names = append(names, n)
		}
	}

	read := func(name, prefix string) configuredProfile {
		get := func(sfx string) string { return strings.TrimSpace(os.Getenv(prefix + "_" + sfx)) }
		shape := strings.ToLower(get("PROVIDER"))
		if shape == "" {
			shape = "openai"
		}
		base := strings.TrimRight(get("BASE_URL"), "/")
		if base == "" {
			if shape == "anthropic" {
				base = "https://api.anthropic.com"
			} else {
				base = "https://api.openai.com/v1"
			}
		}
		return configuredProfile{Name: name, Shape: shape, BaseURL: base,
			Key: get("API_KEY"), Model: get("MODEL")}
	}

	if len(names) == 0 {
		p := read("default", "LLM")
		if p.Key == "" && p.Model == "" {
			return nil
		}
		return []configuredProfile{p}
	}

	out := make([]configuredProfile, 0, len(names))
	for _, n := range names {
		out = append(out, read(n, "LLM_"+strings.ToUpper(strings.ReplaceAll(n, "-", "_"))))
	}
	return out
}
