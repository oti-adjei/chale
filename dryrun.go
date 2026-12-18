package main

import (
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
)

// ---------------------------------------------------------------------------
// Dry run
//
// Every mutating tool previews by default. A caller must pass dry_run=false to
// actually change anything, which makes "do the thing" a two-step exchange:
// see what would happen, then apply it.
//
// This is the default rather than an opt-in because a wrong single-shot write
// is already visible to your members by the time you notice.
// ---------------------------------------------------------------------------

// isDryRun defaults to true: absence of the flag means preview, never act.
func isDryRun(args map[string]any) bool {
	if v, ok := args["dry_run"].(bool); ok {
		return v
	}
	return true
}

// preview formats what would have happened. The wording is deliberately
// uniform so it is obvious nothing was written.
func preview(whatWouldHappen string, followUp ...string) string {
	var b strings.Builder
	b.WriteString("DRY RUN — nothing was changed.\n\n")
	b.WriteString(whatWouldHappen)
	b.WriteString("\n\nTo apply this, re-issue the same call with dry_run=false")
	if len(followUp) > 0 && followUp[0] != "" {
		b.WriteString(" " + followUp[0])
	}
	b.WriteString(".")
	return b.String()
}

// dryRunField is the schema entry shared by every mutating tool.
func dryRunField() map[string]any {
	return map[string]any{
		"type": "boolean",
		"description": "Defaults to true. While true, the call only reports what it would do and " +
			"changes nothing. Pass false to actually apply it.",
	}
}

// ---------------------------------------------------------------------------
// Name resolution — previews name the target, not just its ID, so a wrong ID
// is visible before it is acted on rather than after.
// ---------------------------------------------------------------------------

type namer struct{ d *Discord }

func (n namer) channel(id string) string {
	raw, err := n.d.get("/channels/"+url.PathEscape(id), nil)
	if err != nil {
		return fmt.Sprintf("channel %s (could not resolve: %v)", id, err)
	}
	var c struct {
		Name string `json:"name"`
		Type int    `json:"type"`
	}
	if json.Unmarshal(raw, &c) != nil || c.Name == "" {
		return "channel " + id
	}
	kind := "#"
	if c.Type == 2 {
		kind = "🔊 "
	} else if c.Type == 4 {
		kind = "category "
	}
	return fmt.Sprintf("%s%s (%s)", kind, c.Name, id)
}

func (n namer) member(guildID, userID string) string {
	raw, err := n.d.get(fmt.Sprintf("/guilds/%s/members/%s", url.PathEscape(guildID), url.PathEscape(userID)), nil)
	if err != nil {
		return fmt.Sprintf("member %s (could not resolve: %v)", userID, err)
	}
	var m struct {
		Nick string `json:"nick"`
		User struct {
			Username string `json:"username"`
			GlobalNm string `json:"global_name"`
		} `json:"user"`
	}
	if json.Unmarshal(raw, &m) != nil {
		return "member " + userID
	}
	name := m.Nick
	if name == "" {
		name = m.User.GlobalNm
	}
	if name == "" {
		name = m.User.Username
	}
	if name == "" {
		return "member " + userID
	}
	return fmt.Sprintf("%s (%s)", name, userID)
}

func (n namer) role(guildID, roleID string) string {
	raw, err := n.d.get("/guilds/"+url.PathEscape(guildID)+"/roles", nil)
	if err != nil {
		return "role " + roleID
	}
	var roles []struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	}
	if json.Unmarshal(raw, &roles) != nil {
		return "role " + roleID
	}
	for _, r := range roles {
		if r.ID == roleID {
			return fmt.Sprintf("@%s (%s)", r.Name, roleID)
		}
	}
	return fmt.Sprintf("role %s (not found in this server)", roleID)
}

func (n namer) guild(id string) string {
	raw, err := n.d.get("/guilds/"+url.PathEscape(id), nil)
	if err != nil {
		return "server " + id
	}
	var g struct {
		Name string `json:"name"`
	}
	if json.Unmarshal(raw, &g) != nil || g.Name == "" {
		return "server " + id
	}
	return fmt.Sprintf("%s (%s)", g.Name, id)
}

// truncate keeps message previews readable.
func truncate(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return s[:max] + "…"
}

// ceiling reports the highest role position the bot itself holds in a guild.
//
// Discord forbids a bot from moving, assigning or deleting any role ranked at
// or above its own, whatever permissions it has. Knowing the ceiling turns an
// opaque "Missing Permissions" into an explanation, and lets a dry run refuse
// before the call is ever made.
func (n namer) ceiling(guildID string) (int, string, error) {
	me, err := n.d.get("/users/@me", nil)
	if err != nil {
		return 0, "", err
	}
	var self struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(me, &self); err != nil {
		return 0, "", err
	}

	raw, err := n.d.get(fmt.Sprintf("/guilds/%s/members/%s",
		url.PathEscape(guildID), url.PathEscape(self.ID)), nil)
	if err != nil {
		return 0, "", err
	}
	var member struct {
		Roles []string `json:"roles"`
	}
	if err := json.Unmarshal(raw, &member); err != nil {
		return 0, "", err
	}

	rolesRaw, err := n.d.get("/guilds/"+url.PathEscape(guildID)+"/roles", nil)
	if err != nil {
		return 0, "", err
	}
	var roles []struct {
		ID       string `json:"id"`
		Name     string `json:"name"`
		Position int    `json:"position"`
	}
	if err := json.Unmarshal(rolesRaw, &roles); err != nil {
		return 0, "", err
	}

	held := map[string]bool{}
	for _, id := range member.Roles {
		held[id] = true
	}
	best, bestName := 0, ""
	for _, r := range roles {
		if held[r.ID] && r.Position > best {
			best, bestName = r.Position, r.Name
		}
	}
	return best, bestName, nil
}
