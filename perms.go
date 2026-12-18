package main

import (
	"encoding/json"
	"fmt"
	"net/url"
	"sort"
	"strconv"
	"strings"
)

// Re-inviting a bot that is already in a server is a different operation from
// inviting a new one, and the difference is invisible at the point of clicking:
// the permission list in the link is what the bot ends up with, so anything
// left out may be taken away. The link looks the same either way.
//
// So when the target is chale itself, the invite tool shows what would change
// before you click, instead of leaving you to discover it from a 403 later.

// currentPermissions returns the permission bits chale currently holds in a
// guild, combined across every role it has.
func currentPermissions(d *Discord, guildID string) (int64, error) {
	raw, err := d.get("/users/@me", nil)
	if err != nil {
		return 0, err
	}
	var me struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(raw, &me); err != nil {
		return 0, err
	}

	raw, err = d.get(fmt.Sprintf("/guilds/%s/members/%s",
		url.PathEscape(guildID), url.PathEscape(me.ID)), nil)
	if err != nil {
		return 0, err
	}
	var member struct {
		Roles []string `json:"roles"`
	}
	if err := json.Unmarshal(raw, &member); err != nil {
		return 0, err
	}

	raw, err = d.get("/guilds/"+url.PathEscape(guildID)+"/roles", nil)
	if err != nil {
		return 0, err
	}
	var roles []struct {
		ID          string `json:"id"`
		Permissions string `json:"permissions"` // a decimal string, not a number
	}
	if err := json.Unmarshal(raw, &roles); err != nil {
		return 0, err
	}

	held := map[string]bool{}
	for _, id := range member.Roles {
		held[id] = true
	}
	var total int64
	for _, r := range roles {
		if !held[r.ID] {
			continue
		}
		if n, err := strconv.ParseInt(r.Permissions, 10, 64); err == nil {
			total |= n
		}
	}
	return total, nil
}

// permissionDiff describes how a requested permission set compares to what is
// held now.
type permissionDiff struct {
	Kept    []string
	Added   []string
	Dropped []string
}

func diffPermissions(current, requested int64) permissionDiff {
	var d permissionDiff
	for name, bit := range discordPermissions {
		has, wants := current&bit != 0, requested&bit != 0
		switch {
		case has && wants:
			d.Kept = append(d.Kept, name)
		case !has && wants:
			d.Added = append(d.Added, name)
		case has && !wants:
			d.Dropped = append(d.Dropped, name)
		}
	}
	sort.Strings(d.Kept)
	sort.Strings(d.Added)
	sort.Strings(d.Dropped)
	return d
}

// render writes the diff, leading with anything that would be lost.
func (d permissionDiff) render(b *strings.Builder) {
	if len(d.Dropped) > 0 {
		b.WriteString("\nWARNING — chale is already in this server, and this link does NOT\n")
		b.WriteString("include permissions it currently has:\n")
		for _, p := range d.Dropped {
			fmt.Fprintf(b, "  - %s\n", p)
		}
		b.WriteString("\nThe permissions in the link are what the bot ends up with, so authorising\n")
		b.WriteString("this may take those away and the matching tools will start failing with\n")
		b.WriteString("403. Build the link with everything you want it to keep, not only the\n")
		b.WriteString("parts you are adding.\n")
	}
	if len(d.Added) > 0 {
		b.WriteString("\nWould add:\n")
		for _, p := range d.Added {
			fmt.Fprintf(b, "  + %s\n", p)
		}
	}
	if len(d.Dropped) == 0 && len(d.Added) == 0 {
		b.WriteString("\nThis matches what chale already has — nothing would change.\n")
	}
}
