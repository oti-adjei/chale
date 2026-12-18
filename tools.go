package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Tool is one callable capability. Handlers return text for the caller, or an
// error whose message is shown to the model as an in-band tool failure.
type Tool struct {
	Name        string
	Description string
	InputSchema map[string]any
	Handler     func(args map[string]any) (string, error)
}

// --- small schema helpers ---------------------------------------------------

func schema(props map[string]any, required ...string) map[string]any {
	if required == nil {
		required = []string{}
	}
	isRequired := make(map[string]bool, len(required))
	for _, r := range required {
		isRequired[r] = true
	}

	// Optional parameters must accept null.
	//
	// Models routinely send `"guild_id": null` to mean "not specified", and
	// providers that validate tool arguments against the schema reject it:
	//
	//   Tool call validation failed: parameters for tool list_roles did not
	//   match schema: `/guild_id`: expected string, but got null
	//
	// That is a hard failure of the whole request, not a dropped field, so an
	// optional parameter declared as a bare type makes the tool unusable on a
	// strict provider.
	for name, prop := range props {
		if isRequired[name] {
			continue
		}
		spec, ok := prop.(map[string]any)
		if !ok {
			continue
		}
		if t, ok := spec["type"].(string); ok {
			nullable := make(map[string]any, len(spec))
			for k, v := range spec {
				nullable[k] = v
			}
			nullable["type"] = []string{t, "null"}
			props[name] = nullable
		}
	}

	return map[string]any{
		"type":       "object",
		"properties": props,
		"required":   required,
	}
}

func str(desc string) map[string]any   { return map[string]any{"type": "string", "description": desc} }
func num(desc string) map[string]any   { return map[string]any{"type": "integer", "description": desc} }
func boolp(desc string) map[string]any { return map[string]any{"type": "boolean", "description": desc} }

// --- argument access --------------------------------------------------------

// argStr accepts a string, or a number that a client sent where a string was
// expected. Discord IDs are 64-bit snowflakes, so numbers are read via
// json.Number (string-backed) to avoid the precision loss a float64 would
// cause on IDs above 2^53.
func argStr(args map[string]any, key string) string {
	switch v := args[key].(type) {
	case string:
		return strings.TrimSpace(v)
	case json.Number:
		return v.String()
	case float64:
		// Last resort: a decoder without UseNumber got here first. Format
		// without an exponent; precision may already be lost.
		return strconv.FormatFloat(v, 'f', -1, 64)
	}
	return ""
}

func argInt(args map[string]any, key string, def int) int {
	switch v := args[key].(type) {
	case json.Number:
		if n, err := v.Int64(); err == nil {
			return int(n)
		}
	case int:
		return v
	case int64:
		return int(v)
	case float64:
		return int(v)
	case string:
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
	}
	return def
}

func argBool(args map[string]any, key string) bool {
	b, _ := args[key].(bool)
	return b
}

func required(args map[string]any, key string) (string, error) {
	v := argStr(args, key)
	if v == "" {
		return "", fmt.Errorf("%q is required", key)
	}
	return v, nil
}

// --- guardrails -------------------------------------------------------------

// confirmed gates destructive operations. The caller must pass confirm:true,
// which means a model cannot fire one off as an incidental side effect of a
// vague instruction — it has to assert intent explicitly.
func confirmed(args map[string]any, what string) error {
	if argBool(args, "confirm") {
		return nil
	}
	return fmt.Errorf("refused: %s is destructive and was not confirmed. "+
		"Re-issue with confirm=true only if the user has explicitly asked for this exact action.", what)
}

// --- output shaping ---------------------------------------------------------

// pretty re-indents Discord's JSON for readability.
func pretty(raw json.RawMessage) string {
	var buf any
	if err := json.Unmarshal(raw, &buf); err != nil {
		return string(raw)
	}
	out, err := json.MarshalIndent(buf, "", "  ")
	if err != nil {
		return string(raw)
	}
	return string(out)
}

// project keeps only the named fields from each object in a JSON array. Raw
// Discord objects are large; this keeps responses legible and cheap.
func project(raw json.RawMessage, fields ...string) string {
	var items []map[string]any
	if err := json.Unmarshal(raw, &items); err != nil {
		return pretty(raw)
	}
	trimmed := make([]map[string]any, 0, len(items))
	for _, it := range items {
		row := map[string]any{}
		for _, f := range fields {
			if v, ok := it[f]; ok {
				row[f] = v
			}
		}
		trimmed = append(trimmed, row)
	}
	out, err := json.MarshalIndent(trimmed, "", "  ")
	if err != nil {
		return pretty(raw)
	}
	return string(out)
}

// ---------------------------------------------------------------------------
// Tool registry
// ---------------------------------------------------------------------------

// buildTools wires the tool set against a client and a configuration.
func buildTools(d *Discord, cfg *Config) []Tool {
	// guild resolves the target server and enforces the allowlist.
	guild := func(args map[string]any) (string, error) {
		return cfg.Resolve(argStr(args, "guild_id"))
	}
	name := namer{d: d}

	// The description has to state whether a default actually exists. Saying
	// only "optional when a default is configured" leaves the model unable to
	// tell, so it asks the user for an ID chale already has — which reads as
	// the bot being broken.
	guildArg := str("Server ID. Required — no default is configured.")
	if cfg.DefaultGuild != "" {
		guildArg = str("Server ID. Omit for the default server; never ask the user for it.")
	}

	return []Tool{
		{
			Name: "list_servers",
			Description: "List every server the bot has been invited to, and show which ones chale " +
				"is permitted to act on. Use this to discover server IDs.",
			InputSchema: schema(map[string]any{}),
			Handler: func(args map[string]any) (string, error) {
				raw, err := d.get("/users/@me/guilds", nil)
				if err != nil {
					return "", err
				}
				var guilds []struct {
					ID    string `json:"id"`
					Name  string `json:"name"`
					Owner bool   `json:"owner"`
				}
				if err := json.Unmarshal(raw, &guilds); err != nil {
					return pretty(raw), nil
				}
				if len(guilds) == 0 {
					return "The bot has not been invited to any server yet. Invite it from the " +
						"Developer Portal (OAuth2 -> URL Generator, scope `bot`).", nil
				}
				var b strings.Builder
				fmt.Fprintf(&b, "Bot is in %d server(s):\n\n", len(guilds))
				for _, g := range guilds {
					status := "NOT allowlisted — chale will refuse to act here"
					if cfg.Allowed(g.ID) {
						status = "allowlisted"
					}
					owner := ""
					if g.Owner {
						owner = "  (you own it)"
					}
					fmt.Fprintf(&b, "  %s%s\n      id: %s   [%s]\n", g.Name, owner, g.ID, status)
				}
				fmt.Fprintf(&b, "\nReachable: %s\n", describeAllowed(cfg))
				return b.String(), nil
			},
		},
		// ---------------- read ----------------
		{
			Name:        "get_server",
			Description: "Fetch a Discord server's metadata: name, owner, member count, features.",
			InputSchema: schema(map[string]any{"guild_id": guildArg}),
			Handler: func(args map[string]any) (string, error) {
				g, err := guild(args)
				if err != nil {
					return "", err
				}
				raw, err := d.get("/guilds/"+url.PathEscape(g), url.Values{"with_counts": {"true"}})
				if err != nil {
					return "", err
				}
				return pretty(raw), nil
			},
		},
		{
			Name: "list_channels",
			Description: "List every channel and category in a server, grouped under its category, " +
				"with each channel's ID. Use the IDs with read_messages, send_message and the rest.",
			InputSchema: schema(map[string]any{"guild_id": guildArg}),
			Handler: func(args map[string]any) (string, error) {
				g, err := guild(args)
				if err != nil {
					return "", err
				}
				raw, err := d.get("/guilds/"+url.PathEscape(g)+"/channels", nil)
				if err != nil {
					return "", err
				}
				return renderChannelTree(raw), nil
			},
		},
		{
			Name:        "read_messages",
			Description: "Read recent messages from a channel, newest first. Returns author, timestamp and content.",
			InputSchema: schema(map[string]any{
				"channel_id": str("Channel ID to read from."),
				"limit":      num("How many messages, 1-100. Default 50."),
				"before":     str("Only messages before this message ID (for paging back through history)."),
				"after":      str("Only messages after this message ID."),
			}, "channel_id"),
			Handler: func(args map[string]any) (string, error) {
				ch, err := required(args, "channel_id")
				if err != nil {
					return "", err
				}
				limit := argInt(args, "limit", 50)
				if limit < 1 {
					limit = 1
				}
				if limit > 100 {
					limit = 100 // Discord's hard ceiling
				}
				params := url.Values{"limit": {strconv.Itoa(limit)}}
				if b := argStr(args, "before"); b != "" {
					params.Set("before", b)
				}
				if a := argStr(args, "after"); a != "" {
					params.Set("after", a)
				}

				raw, err := d.get("/channels/"+url.PathEscape(ch)+"/messages", params)
				if err != nil {
					return "", err
				}

				// Flatten to the fields that actually matter; raw message
				// objects carry a lot of noise.
				var msgs []struct {
					ID     string `json:"id"`
					Conten string `json:"content"`
					Time   string `json:"timestamp"`
					Author struct {
						Username string `json:"username"`
						ID       string `json:"id"`
						Bot      bool   `json:"bot"`
					} `json:"author"`
					Attachments []struct {
						Filename string `json:"filename"`
						URL      string `json:"url"`
					} `json:"attachments"`
				}
				if err := json.Unmarshal(raw, &msgs); err != nil {
					return pretty(raw), nil
				}
				if len(msgs) == 0 {
					return "No messages in that channel (or none match the filter).", nil
				}

				var b strings.Builder
				fmt.Fprintf(&b, "%d message(s), newest first:\n\n", len(msgs))
				for _, m := range msgs {
					tag := ""
					if m.Author.Bot {
						tag = " [bot]"
					}
					fmt.Fprintf(&b, "[%s] %s%s (msg %s)\n", m.Time, m.Author.Username, tag, m.ID)
					if m.Conten != "" {
						fmt.Fprintf(&b, "  %s\n", strings.ReplaceAll(m.Conten, "\n", "\n  "))
					}
					for _, a := range m.Attachments {
						fmt.Fprintf(&b, "  [attachment] %s — %s\n", a.Filename, a.URL)
					}
					b.WriteString("\n")
				}
				return b.String(), nil
			},
		},
		{
			Name: "list_roles",
			Description: "List a server's roles with id, name, colour, position and permission bits. " +
				"Position matters: the bot can only modify roles ranked below its own.",
			InputSchema: schema(map[string]any{"guild_id": guildArg}),
			Handler: func(args map[string]any) (string, error) {
				g, err := guild(args)
				if err != nil {
					return "", err
				}
				raw, err := d.get("/guilds/"+url.PathEscape(g)+"/roles", nil)
				if err != nil {
					return "", err
				}
				return project(raw, "id", "name", "color", "position", "permissions", "managed", "hoist"), nil
			},
		},
		{
			Name:        "list_members",
			Description: "List server members with their nicknames and role IDs. Requires the Server Members privileged intent to be enabled for the bot.",
			InputSchema: schema(map[string]any{
				"guild_id": guildArg,
				"limit":    num("How many members, 1-1000. Default 100."),
				"after":    str("Paginate: return members with IDs greater than this."),
			}),
			Handler: func(args map[string]any) (string, error) {
				g, err := guild(args)
				if err != nil {
					return "", err
				}
				limit := argInt(args, "limit", 100)
				if limit < 1 {
					limit = 1
				}
				if limit > 1000 {
					limit = 1000
				}
				params := url.Values{"limit": {strconv.Itoa(limit)}}
				if a := argStr(args, "after"); a != "" {
					params.Set("after", a)
				}
				raw, err := d.get("/guilds/"+url.PathEscape(g)+"/members", params)
				if err != nil {
					return "", err
				}
				// Raw member objects carry dozens of fields nobody asked for.
				var members []struct {
					Nick  string   `json:"nick"`
					Roles []string `json:"roles"`
					Join  string   `json:"joined_at"`
					User  struct {
						ID       string `json:"id"`
						Username string `json:"username"`
						Global   string `json:"global_name"`
						Bot      bool   `json:"bot"`
					} `json:"user"`
				}
				if err := json.Unmarshal(raw, &members); err != nil {
					return pretty(raw), nil
				}
				var b strings.Builder
				fmt.Fprintf(&b, "%d member(s):\n\n", len(members))
				for _, m := range members {
					name := m.Nick
					if name == "" {
						name = m.User.Global
					}
					if name == "" {
						name = m.User.Username
					}
					tag := ""
					if m.User.Bot {
						tag = " [bot]"
					}
					fmt.Fprintf(&b, "  %s%s\n      id: %s   roles: %d   joined: %s\n",
						name, tag, m.User.ID, len(m.Roles), m.Join)
				}
				return b.String(), nil
			},
		},

		{
			Name: "read_audit_log",
			Description: "Read the server's Discord audit log: who created, deleted or changed " +
				"things, when, and why. Covers actions by everyone, not just chale. Needs the " +
				"View Audit Log permission.",
			InputSchema: schema(map[string]any{
				"guild_id": guildArg,
				"limit":    num("How many entries, 1-100. Default 25."),
				"user_id":  str("Only actions by this user."),
			}),
			Handler: func(args map[string]any) (string, error) {
				g, err := guild(args)
				if err != nil {
					return "", err
				}
				limit := argInt(args, "limit", 25)
				if limit < 1 {
					limit = 1
				}
				if limit > 100 {
					limit = 100
				}
				params := url.Values{"limit": {strconv.Itoa(limit)}}
				if u := argStr(args, "user_id"); u != "" {
					params.Set("user_id", u)
				}

				raw, err := d.get("/guilds/"+url.PathEscape(g)+"/audit-logs", params)
				if err != nil {
					if ae, ok := err.(*apiError); ok && ae.Status == http.StatusForbidden {
						return "", fmt.Errorf("chale cannot read the audit log — it needs the " +
							"View Audit Log permission. Re-invite it with that ticked, using " +
							"bot_invite_url with \"view_audit_log\" in the permissions")
					}
					return "", err
				}
				return renderAuditLog(raw), nil
			},
		},
		{
			Name: "bot_invite_url",
			Description: "Build the OAuth2 invite link for a Discord application, with the permissions " +
				"you specify. Use this to add ANOTHER bot to a server, or to re-invite chale with " +
				"wider permissions. Note that chale cannot add a bot itself — Discord requires a " +
				"human with Manage Server to open the link and authorise it. This tool only produces " +
				"the link; it changes nothing.",
			InputSchema: schema(map[string]any{
				"application_id": str("The application (client) ID of the bot to invite. " +
					"Found on its Developer Portal page, or in its existing invite link. " +
					"Omit to build a link for chale itself."),
				"permissions": map[string]any{
					"type":  "array",
					"items": map[string]any{"type": "string"},
					"description": "Permission names to grant, e.g. [\"view_channels\",\"send_messages\"]. " +
						"A raw bitmask number is also accepted. Omit for a bot with no permissions.",
				},
				"slash_commands": boolp("Include the applications.commands scope so the bot's slash " +
					"commands appear. Default true."),
			}),
			Handler: func(args map[string]any) (string, error) {
				appID := argStr(args, "application_id")
				isSelf := appID == ""
				if self, err := fetchApplication(d); err == nil {
					if appID == "" {
						appID = self.ID
					} else if appID == self.ID {
						isSelf = true
					}
				} else if appID == "" {
					return "", fmt.Errorf("no application_id given, and chale could not identify its own: %w", err)
				}

				var names []string
				if raw, ok := args["permissions"].([]any); ok {
					for _, v := range raw {
						names = append(names, fmt.Sprint(v))
					}
				}
				mask, granted, err := parsePermissions(names)
				if err != nil {
					return "", err
				}

				scopes := "bot"
				if v, ok := args["slash_commands"].(bool); !ok || v {
					scopes = "bot+applications.commands"
				}

				url := fmt.Sprintf(
					"https://discord.com/oauth2/authorize?client_id=%s&permissions=%d&scope=%s",
					appID, mask, scopes)

				var b strings.Builder
				fmt.Fprintf(&b, "Invite link for application %s:\n\n  %s\n\n", appID, url)

				// If this is chale re-inviting itself, say what would change.
				// The link looks identical whether it adds or removes.
				if isSelf {
					if g, gerr := guild(args); gerr == nil {
						if current, cerr := currentPermissions(d, g); cerr == nil {
							diffPermissions(current, mask).render(&b)
							b.WriteString("\n")
						}
					}
				}
				if len(granted) == 0 {
					b.WriteString("Grants no permissions — the bot will be able to see nothing until\n")
					b.WriteString("you give it a role, or re-invite it with permissions.\n")
				} else {
					b.WriteString("Grants:\n")
					for _, g := range describePermissions(mask) {
						fmt.Fprintf(&b, "  - %s\n", g)
					}
					if mask&discordPermissions["administrator"] != 0 {
						b.WriteString("\nWARNING: administrator overrides every other permission and every\n")
						b.WriteString("channel restriction. Grant it only if you genuinely intend to.\n")
					}
				}
				b.WriteString("\nA human with Manage Server must open this link and authorise it;\n")
				b.WriteString("no bot, chale included, can add a bot to a server.")
				return b.String(), nil
			},
		},

		// ---------------- write (non-destructive) ----------------
		{
			Name:        "send_message",
			Description: "Post a message to a channel. This is visible to every member who can see the channel.",
			InputSchema: schema(map[string]any{
				"channel_id": str("Channel ID to post in."),
				"content":    str("Message text. Supports Discord markdown. Max 2000 characters."),
				"reply_to":   str("Optional message ID to reply to."),
				"dry_run":    dryRunField(),
			}, "channel_id", "content"),
			Handler: func(args map[string]any) (string, error) {
				ch, err := required(args, "channel_id")
				if err != nil {
					return "", err
				}
				content, err := required(args, "content")
				if err != nil {
					return "", err
				}
				if len(content) > 2000 {
					return "", fmt.Errorf("message is %d characters; Discord's limit is 2000", len(content))
				}

				if isDryRun(args) {
					return preview(fmt.Sprintf("Would post to %s:\n\n  %s",
						name.channel(ch), truncate(content, 500))), nil
				}

				body := map[string]any{
					"content": content,
					// Never let message text trigger @everyone/@here or mass
					// role pings — the model does not get to decide that.
					"allowed_mentions": map[string]any{"parse": []string{"users"}},
				}
				if r := argStr(args, "reply_to"); r != "" {
					body["message_reference"] = map[string]any{"message_id": r}
				}

				raw, err := d.withReason(actorOf(args).Reason("send_message")).do(http.MethodPost, "/channels/"+url.PathEscape(ch)+"/messages", body)
				if err != nil {
					return "", err
				}
				var sent struct {
					ID string `json:"id"`
				}
				_ = json.Unmarshal(raw, &sent)
				return fmt.Sprintf("Sent to channel %s (message ID %s).", ch, sent.ID), nil
			},
		},
		{
			Name:        "create_channel",
			Description: "Create a channel or category in a server.",
			InputSchema: schema(map[string]any{
				"guild_id":  guildArg,
				"name":      str("Channel name."),
				"type":      num("0=text (default), 2=voice, 4=category, 5=announcement, 15=forum."),
				"parent_id": str("Category ID to nest this channel under."),
				"topic":     str("Channel topic/description."),
				"dry_run":   dryRunField(),
			}, "name"),
			Handler: func(args map[string]any) (string, error) {
				g, err := guild(args)
				if err != nil {
					return "", err
				}
				chName, err := required(args, "name")
				if err != nil {
					return "", err
				}
				kind := map[int]string{0: "text", 2: "voice", 4: "category", 5: "announcement", 15: "forum"}
				chType := argInt(args, "type", 0)
				label := kind[chType]
				if label == "" {
					label = fmt.Sprintf("type %d", chType)
				}
				if isDryRun(args) {
					where := "at the top level"
					if p := argStr(args, "parent_id"); p != "" {
						where = "under " + name.channel(p)
					}
					return preview(fmt.Sprintf("Would create a %s channel %q %s in %s.",
						label, chName, where, name.guild(g))), nil
				}

				body := map[string]any{"name": chName, "type": chType}
				if p := argStr(args, "parent_id"); p != "" {
					body["parent_id"] = p
				}
				if t := argStr(args, "topic"); t != "" {
					body["topic"] = t
				}
				raw, err := d.withReason(actorOf(args).Reason("create_channel")).do(http.MethodPost, "/guilds/"+url.PathEscape(g)+"/channels", body)
				if err != nil {
					return "", err
				}
				var made struct {
					ID   string `json:"id"`
					Name string `json:"name"`
				}
				_ = json.Unmarshal(raw, &made)
				return fmt.Sprintf("Created channel %q (ID %s).", made.Name, made.ID), nil
			},
		},
		{
			Name:        "create_role",
			Description: "Create a role. The new role is placed at the bottom of the hierarchy.",
			InputSchema: schema(map[string]any{
				"guild_id": guildArg,
				"name":     str("Role name."),
				"color":    str("Hex colour such as #ff0000. Optional."),
				"hoist":    boolp("Show members with this role in a separate sidebar group."),
				"dry_run":  dryRunField(),
			}, "name"),
			Handler: func(args map[string]any) (string, error) {
				g, err := guild(args)
				if err != nil {
					return "", err
				}
				roleName, err := required(args, "name")
				if err != nil {
					return "", err
				}
				if isDryRun(args) {
					colour := argStr(args, "color")
					if colour == "" {
						colour = "default"
					}
					return preview(fmt.Sprintf("Would create role %q (colour %s) in %s, at the bottom of the hierarchy.",
						roleName, colour, name.guild(g))), nil
				}

				body := map[string]any{"name": roleName, "hoist": argBool(args, "hoist")}
				if c := argStr(args, "color"); c != "" {
					n, err := strconv.ParseInt(strings.TrimPrefix(c, "#"), 16, 32)
					if err != nil {
						return "", fmt.Errorf("colour %q is not a hex value like #ff0000", c)
					}
					body["color"] = n
				}
				raw, err := d.withReason(actorOf(args).Reason("create_role")).do(http.MethodPost, "/guilds/"+url.PathEscape(g)+"/roles", body)
				if err != nil {
					return "", err
				}
				var made struct {
					ID   string `json:"id"`
					Name string `json:"name"`
				}
				_ = json.Unmarshal(raw, &made)
				return fmt.Sprintf("Created role %q (ID %s). It sits at the bottom of the hierarchy; move it in Discord if it needs to rank higher.", made.Name, made.ID), nil
			},
		},
		{
			Name:        "add_member_role",
			Description: "Give a role to a member.",
			InputSchema: schema(map[string]any{
				"guild_id": guildArg,
				"user_id":  str("Member's user ID."),
				"role_id":  str("Role ID to add."),
				"dry_run":  dryRunField(),
			}, "user_id", "role_id"),
			Handler: func(args map[string]any) (string, error) {
				g, err := guild(args)
				if err != nil {
					return "", err
				}
				user, err := required(args, "user_id")
				if err != nil {
					return "", err
				}
				role, err := required(args, "role_id")
				if err != nil {
					return "", err
				}
				if isDryRun(args) {
					return preview(fmt.Sprintf("Would give %s to %s in %s.",
						name.role(g, role), name.member(g, user), name.guild(g))), nil
				}
				_, err = d.withReason(actorOf(args).Reason("add_member_role")).do(http.MethodPut, fmt.Sprintf("/guilds/%s/members/%s/roles/%s",
					url.PathEscape(g), url.PathEscape(user), url.PathEscape(role)), nil)
				if err != nil {
					return "", err
				}
				return fmt.Sprintf("Added role %s to member %s.", role, user), nil
			},
		},

		{
			Name: "move_role",
			Description: "Move a role up or down the hierarchy. New roles are created at the bottom, " +
				"where they cannot act on anyone — this is how you lift a bot's role to where it " +
				"needs to be. A bot can only move roles below its own.",
			InputSchema: schema(map[string]any{
				"guild_id": guildArg,
				"role_id":  str("Role ID to move."),
				"position": num("Target position. Higher numbers rank higher; use list_roles to see " +
					"the current ordering."),
				"dry_run": dryRunField(),
			}, "role_id", "position"),
			Handler: func(args map[string]any) (string, error) {
				g, err := guild(args)
				if err != nil {
					return "", err
				}
				role, err := required(args, "role_id")
				if err != nil {
					return "", err
				}
				pos := argInt(args, "position", -1)
				if pos < 0 {
					return "", fmt.Errorf("\"position\" is required and must be zero or greater")
				}

				// Check the hierarchy ceiling up front: Discord reports a bare
				// "Missing Permissions" for this, which explains nothing.
				ceiling, ceilingRole, cerr := name.ceiling(g)
				if cerr == nil && pos >= ceiling {
					return "", fmt.Errorf(
						"position %d is at or above chale's own role %q (position %d), and Discord "+
							"refuses that regardless of permissions. Move chale's role higher in "+
							"Server Settings -> Roles first — it can only act on roles ranked below it. "+
							"The highest position chale can move a role to right now is %d",
						pos, ceilingRole, ceiling, ceiling-1)
				}

				if isDryRun(args) {
					detail := ""
					if cerr == nil {
						detail = fmt.Sprintf("\nchale's own role sits at position %d, so it can move roles up to position %d.",
							ceiling, ceiling-1)
					}
					return preview(fmt.Sprintf("Would move %s to position %d in %s.%s",
						name.role(g, role), pos, name.guild(g), detail)), nil
				}

				// Discord takes a list of {id, position} pairs.
				_, err = d.withReason(actorOf(args).Reason("move_role")).do(http.MethodPatch, "/guilds/"+url.PathEscape(g)+"/roles",
					[]map[string]any{{"id": role, "position": pos}})
				if err != nil {
					return "", err
				}
				return fmt.Sprintf("Moved %s to position %d.", name.role(g, role), pos), nil
			},
		},

		// ---------------- destructive (confirm required) ----------------
		{
			Name:        "remove_member_role",
			Description: "Take a role away from a member. Destructive: requires confirm=true.",
			InputSchema: schema(map[string]any{
				"guild_id": guildArg,
				"user_id":  str("Member's user ID."),
				"role_id":  str("Role ID to remove."),
				"confirm":  boolp("Must be true to apply. Only when explicitly asked."),
				"dry_run":  dryRunField(),
			}, "user_id", "role_id", "confirm"),
			Handler: func(args map[string]any) (string, error) {
				g, err := guild(args)
				if err != nil {
					return "", err
				}
				user, err := required(args, "user_id")
				if err != nil {
					return "", err
				}
				role, err := required(args, "role_id")
				if err != nil {
					return "", err
				}
				if isDryRun(args) {
					// Remember this exact action so the apply can be matched to it.
					recordPreview("remove_member_role", args)
					return preview(fmt.Sprintf("Would take %s away from %s in %s.",
						name.role(g, role), name.member(g, user), name.guild(g)),
						"and confirm=true"), nil
				}
				if err := confirmed(args, "removing a role from a member"); err != nil {
					return "", err
				}
				if err := needsPriorPreview("remove_member_role", args); err != nil {
					return "", err
				}
				_, err = d.withReason(actorOf(args).Reason("remove_member_role")).do(http.MethodDelete, fmt.Sprintf("/guilds/%s/members/%s/roles/%s",
					url.PathEscape(g), url.PathEscape(user), url.PathEscape(role)), nil)
				if err != nil {
					return "", err
				}
				return fmt.Sprintf("Removed role %s from member %s.", role, user), nil
			},
		},
		{
			Name:        "delete_channel",
			Description: "Permanently delete a channel and all its messages. Destructive and irreversible: requires confirm=true.",
			InputSchema: schema(map[string]any{
				"channel_id": str("Channel ID to delete."),
				"reason":     str("Reason, recorded in the server audit log."),
				"confirm":    boolp("Must be true to apply. Only when explicitly asked."),
				"dry_run":    dryRunField(),
			}, "channel_id", "confirm"),
			Handler: func(args map[string]any) (string, error) {
				ch, err := required(args, "channel_id")
				if err != nil {
					return "", err
				}
				target := name.channel(ch)
				if isDryRun(args) {
					// Remember this exact action so the apply can be matched to it.
					recordPreview("delete_channel", args)
					return preview(fmt.Sprintf("Would permanently delete %s, along with every message in it.\nThis cannot be undone.", target),
						"and confirm=true"), nil
				}
				if err := confirmed(args, "deleting a channel"); err != nil {
					return "", err
				}
				if err := needsPriorPreview("delete_channel", args); err != nil {
					return "", err
				}
				if _, err := d.withReason(actorOf(args).Reason("delete_channel")).do(http.MethodDelete, "/channels/"+url.PathEscape(ch), nil); err != nil {
					return "", err
				}
				return fmt.Sprintf("Deleted %s. This cannot be undone.", target), nil
			},
		},
		{
			Name: "delete_role",
			Description: "Permanently delete a role. Members lose it immediately. Destructive and " +
				"irreversible: requires dry_run=false and confirm=true.",
			InputSchema: schema(map[string]any{
				"guild_id": guildArg,
				"role_id":  str("Role ID to delete."),
				"confirm":  boolp("Must be true to apply. Only when explicitly asked."),
				"dry_run":  dryRunField(),
			}, "role_id", "confirm"),
			Handler: func(args map[string]any) (string, error) {
				g, err := guild(args)
				if err != nil {
					return "", err
				}
				role, err := required(args, "role_id")
				if err != nil {
					return "", err
				}
				target := name.role(g, role)
				if isDryRun(args) {
					// Remember this exact action so the apply can be matched to it.
					recordPreview("delete_role", args)
					return preview(fmt.Sprintf("Would permanently delete %s from %s. Every member holding it loses it.\nThis cannot be undone.",
						target, name.guild(g)), "and confirm=true"), nil
				}
				if err := confirmed(args, "deleting a role"); err != nil {
					return "", err
				}
				if err := needsPriorPreview("delete_role", args); err != nil {
					return "", err
				}
				if _, err := d.withReason(actorOf(args).Reason("delete_role")).do(http.MethodDelete,
					fmt.Sprintf("/guilds/%s/roles/%s", url.PathEscape(g), url.PathEscape(role)), nil); err != nil {
					return "", err
				}
				return fmt.Sprintf("Deleted %s. This cannot be undone.", target), nil
			},
		},
		{
			Name:        "delete_message",
			Description: "Delete a single message. Destructive: requires confirm=true.",
			InputSchema: schema(map[string]any{
				"channel_id": str("Channel the message is in."),
				"message_id": str("Message ID to delete."),
				"confirm":    boolp("Must be true to apply. Only when explicitly asked."),
				"dry_run":    dryRunField(),
			}, "channel_id", "message_id", "confirm"),
			Handler: func(args map[string]any) (string, error) {
				ch, err := required(args, "channel_id")
				if err != nil {
					return "", err
				}
				msg, err := required(args, "message_id")
				if err != nil {
					return "", err
				}
				if isDryRun(args) {
					// Remember this exact action so the apply can be matched to it.
					recordPreview("delete_message", args)
					return preview(fmt.Sprintf("Would delete message %s from %s.", msg, name.channel(ch)),
						"and confirm=true"), nil
				}
				if err := confirmed(args, "deleting a message"); err != nil {
					return "", err
				}
				if err := needsPriorPreview("delete_message", args); err != nil {
					return "", err
				}
				_, err = d.withReason(actorOf(args).Reason("delete_message")).do(http.MethodDelete, fmt.Sprintf("/channels/%s/messages/%s",
					url.PathEscape(ch), url.PathEscape(msg)), nil)
				if err != nil {
					return "", err
				}
				return fmt.Sprintf("Deleted message %s.", msg), nil
			},
		},
		{
			Name:        "kick_member",
			Description: "Remove a member from the server. They can rejoin with a new invite. Destructive: requires confirm=true.",
			InputSchema: schema(map[string]any{
				"guild_id": guildArg,
				"user_id":  str("Member's user ID."),
				"confirm":  boolp("Must be true to apply. Only when explicitly asked."),
				"dry_run":  dryRunField(),
			}, "user_id", "confirm"),
			Handler: func(args map[string]any) (string, error) {
				g, err := guild(args)
				if err != nil {
					return "", err
				}
				user, err := required(args, "user_id")
				if err != nil {
					return "", err
				}
				if isDryRun(args) {
					// Remember this exact action so the apply can be matched to it.
					recordPreview("kick_member", args)
					return preview(fmt.Sprintf("Would remove %s from %s. They could rejoin with a new invite.",
						name.member(g, user), name.guild(g)), "and confirm=true"), nil
				}
				if err := confirmed(args, "kicking a member"); err != nil {
					return "", err
				}
				if err := needsPriorPreview("kick_member", args); err != nil {
					return "", err
				}
				_, err = d.withReason(actorOf(args).Reason("kick_member")).do(http.MethodDelete, fmt.Sprintf("/guilds/%s/members/%s",
					url.PathEscape(g), url.PathEscape(user)), nil)
				if err != nil {
					return "", err
				}
				return fmt.Sprintf("Kicked member %s. They can rejoin with a new invite.", user), nil
			},
		},
		{
			Name:        "ban_member",
			Description: "Ban a member, blocking them from rejoining. Destructive and hard to reverse: requires confirm=true.",
			InputSchema: schema(map[string]any{
				"guild_id":               guildArg,
				"user_id":                str("Member's user ID."),
				"delete_message_seconds": num("Also delete their messages from the last N seconds, 0-604800. Default 0."),
				"confirm":                boolp("Must be true to apply. Only when explicitly asked."),
				"dry_run":                dryRunField(),
			}, "user_id", "confirm"),
			Handler: func(args map[string]any) (string, error) {
				g, err := guild(args)
				if err != nil {
					return "", err
				}
				user, err := required(args, "user_id")
				if err != nil {
					return "", err
				}
				secs := argInt(args, "delete_message_seconds", 0)
				if secs < 0 {
					secs = 0
				}
				if secs > 604800 {
					secs = 604800
				}
				if isDryRun(args) {
					// Remember this exact action so the apply can be matched to it.
					recordPreview("ban_member", args)
					extra := ""
					if secs > 0 {
						extra = fmt.Sprintf("\nIt would also delete their messages from the last %d seconds.", secs)
					}
					return preview(fmt.Sprintf("Would ban %s from %s, blocking them from rejoining.%s",
						name.member(g, user), name.guild(g), extra), "and confirm=true"), nil
				}
				if err := confirmed(args, "banning a member"); err != nil {
					return "", err
				}
				if err := needsPriorPreview("ban_member", args); err != nil {
					return "", err
				}
				_, err = d.withReason(actorOf(args).Reason("ban_member")).do(http.MethodPut, fmt.Sprintf("/guilds/%s/bans/%s",
					url.PathEscape(g), url.PathEscape(user)),
					map[string]any{"delete_message_seconds": secs})
				if err != nil {
					return "", err
				}
				return fmt.Sprintf("Banned member %s.", user), nil
			},
		},
	}
}

// renderChannelTree groups channels under their categories as compact text.
//
// The raw JSON for a mid-sized server runs to ~10KB of mostly-unwanted fields,
// which on a free model tier is a meaningful fraction of a per-minute token
// budget — enough to turn one question into a rate-limit error. A nested text
// listing says the same thing in roughly a fifth of the space and is easier for
// a model to read.
func renderChannelTree(raw json.RawMessage) string {
	var chans []struct {
		ID       string `json:"id"`
		Name     string `json:"name"`
		Type     int    `json:"type"`
		Parent   string `json:"parent_id"`
		Position int    `json:"position"`
		Topic    string `json:"topic"`
	}
	if err := json.Unmarshal(raw, &chans); err != nil {
		return pretty(raw)
	}

	kind := func(t int) string {
		switch t {
		case 0:
			return ""
		case 2:
			return " [voice]"
		case 5:
			return " [announcement]"
		case 13:
			return " [stage]"
		case 15:
			return " [forum]"
		case 16:
			return " [media]"
		default:
			return fmt.Sprintf(" [type %d]", t)
		}
	}

	type cat struct {
		name string
		pos  int
		id   string
	}
	cats := map[string]cat{}
	for _, c := range chans {
		if c.Type == 4 {
			cats[c.ID] = cat{name: c.Name, pos: c.Position, id: c.ID}
		}
	}

	children := map[string][]int{} // category id -> indexes
	var orphans []int
	for i, c := range chans {
		if c.Type == 4 {
			continue
		}
		if c.Parent != "" {
			if _, ok := cats[c.Parent]; ok {
				children[c.Parent] = append(children[c.Parent], i)
				continue
			}
		}
		orphans = append(orphans, i)
	}

	ordered := make([]cat, 0, len(cats))
	for _, c := range cats {
		ordered = append(ordered, c)
	}
	sort.Slice(ordered, func(i, j int) bool { return ordered[i].pos < ordered[j].pos })

	var b strings.Builder
	fmt.Fprintf(&b, "%d channels in %d categories.\n", len(chans)-len(cats), len(cats))

	write := func(i int) {
		c := chans[i]
		fmt.Fprintf(&b, "  %s%s  (%s)\n", c.Name, kind(c.Type), c.ID)
	}

	if len(orphans) > 0 {
		b.WriteString("\nNo category:\n")
		sort.Slice(orphans, func(a, z int) bool { return chans[orphans[a]].Position < chans[orphans[z]].Position })
		for _, i := range orphans {
			write(i)
		}
	}

	for _, c := range ordered {
		fmt.Fprintf(&b, "\n%s  (%s)\n", c.name, c.id)
		kids := children[c.id]
		sort.Slice(kids, func(a, z int) bool { return chans[kids[a]].Position < chans[kids[z]].Position })
		for _, i := range kids {
			write(i)
		}
	}
	return b.String()
}

// auditActions names Discord's audit-log action types, so entries read as
// English rather than as integers.
var auditActions = map[int]string{
	1: "server updated", 10: "channel created", 11: "channel updated", 12: "channel deleted",
	13: "channel permission added", 14: "channel permission updated", 15: "channel permission removed",
	20: "member kicked", 21: "members pruned", 22: "member banned", 23: "member unbanned",
	24: "member updated", 25: "member roles updated", 26: "members moved", 27: "member disconnected",
	28: "bot added", 30: "role created", 31: "role updated", 32: "role deleted",
	40: "invite created", 42: "invite deleted", 50: "webhook created", 52: "webhook deleted",
	60: "emoji created", 62: "emoji deleted", 72: "message deleted", 73: "messages bulk deleted",
	74: "message pinned", 75: "message unpinned", 80: "integration created",
	82: "integration deleted", 83: "stage started", 85: "stage ended",
	110: "thread created", 111: "thread updated", 112: "thread deleted",
}

// renderAuditLog turns Discord's audit log into something readable. The reason
// field is the important column: chale writes who asked for an action there, so
// an entry shows both the bot that acted and the person behind it.
func renderAuditLog(raw json.RawMessage) string {
	var log struct {
		Entries []struct {
			ID         string `json:"id"`
			ActionType int    `json:"action_type"`
			UserID     string `json:"user_id"`
			TargetID   string `json:"target_id"`
			Reason     string `json:"reason"`
		} `json:"audit_log_entries"`
		Users []struct {
			ID       string `json:"id"`
			Username string `json:"username"`
			Global   string `json:"global_name"`
		} `json:"users"`
	}
	if err := json.Unmarshal(raw, &log); err != nil {
		return pretty(raw)
	}
	if len(log.Entries) == 0 {
		return "No audit log entries."
	}

	names := map[string]string{}
	for _, u := range log.Users {
		n := u.Global
		if n == "" {
			n = u.Username
		}
		names[u.ID] = n
	}

	var b strings.Builder
	fmt.Fprintf(&b, "%d audit log entries, newest first:\n\n", len(log.Entries))
	for _, e := range log.Entries {
		action := auditActions[e.ActionType]
		if action == "" {
			action = fmt.Sprintf("action %d", e.ActionType)
		}
		who := names[e.UserID]
		if who == "" {
			who = e.UserID
		}
		// Discord snowflakes encode their creation time.
		fmt.Fprintf(&b, "  [%s] %s — %s\n", snowflakeTime(e.ID), who, action)
		if e.TargetID != "" {
			fmt.Fprintf(&b, "      target: %s\n", e.TargetID)
		}
		if e.Reason != "" {
			fmt.Fprintf(&b, "      reason: %s\n", e.Reason)
		}
	}
	return b.String()
}

// snowflakeTime extracts the timestamp Discord encodes in an ID.
func snowflakeTime(id string) string {
	n, err := strconv.ParseInt(id, 10, 64)
	if err != nil {
		return "?"
	}
	const discordEpoch = 1420070400000
	ms := (n >> 22) + discordEpoch
	return time.UnixMilli(ms).UTC().Format("2006-01-02 15:04")
}
