package main

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
)

// discordPermissions maps readable names to Discord's permission bits, so an
// invite can be described as ["view_channels","send_messages"] rather than as
// an opaque integer nobody can check.
var discordPermissions = map[string]int64{
	"create_instant_invite":    1 << 0,
	"kick_members":             1 << 1,
	"ban_members":              1 << 2,
	"administrator":            1 << 3,
	"manage_channels":          1 << 4,
	"manage_guild":             1 << 5,
	"add_reactions":            1 << 6,
	"view_audit_log":           1 << 7,
	"view_channels":            1 << 10,
	"send_messages":            1 << 11,
	"manage_messages":          1 << 13,
	"embed_links":              1 << 14,
	"attach_files":             1 << 15,
	"read_message_history":     1 << 16,
	"mention_everyone":         1 << 17,
	"use_external_emojis":      1 << 18,
	"connect":                  1 << 20,
	"speak":                    1 << 21,
	"mute_members":             1 << 22,
	"deafen_members":           1 << 23,
	"move_members":             1 << 24,
	"change_nickname":          1 << 26,
	"manage_nicknames":         1 << 27,
	"manage_roles":             1 << 28,
	"manage_webhooks":          1 << 29,
	"manage_expressions":       1 << 30,
	"use_application_commands": 1 << 31,
	"manage_threads":           1 << 34,
	"create_public_threads":    1 << 35,
	"create_private_threads":   1 << 36,
	"send_messages_in_threads": 1 << 38,
	"moderate_members":         1 << 40,
}

// permissionNames lists the accepted names, for error messages and docs.
func permissionNames() []string {
	out := make([]string, 0, len(discordPermissions))
	for k := range discordPermissions {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// parsePermissions turns a list of names (or a raw bitmask string) into a
// bitmask. Unknown names are an error rather than being silently dropped — a
// quietly-missing permission produces a bot that mysteriously cannot act.
func parsePermissions(values []string) (int64, []string, error) {
	var mask int64
	var granted []string

	for _, raw := range values {
		v := strings.ToLower(strings.TrimSpace(raw))
		if v == "" {
			continue
		}
		// Accept a raw bitmask so an exact value from Discord's own UI works.
		if n, err := strconv.ParseInt(v, 10, 64); err == nil {
			mask |= n
			granted = append(granted, fmt.Sprintf("bitmask %d", n))
			continue
		}
		v = strings.ReplaceAll(v, " ", "_")
		v = strings.ReplaceAll(v, "-", "_")
		bit, ok := discordPermissions[v]
		if !ok {
			return 0, nil, fmt.Errorf("unknown permission %q. Valid names: %s",
				raw, strings.Join(permissionNames(), ", "))
		}
		mask |= bit
		granted = append(granted, v)
	}
	return mask, granted, nil
}

// describePermissions names every bit set in a mask.
func describePermissions(mask int64) []string {
	var out []string
	for name, bit := range discordPermissions {
		if mask&bit != 0 {
			out = append(out, name)
		}
	}
	sort.Strings(out)
	return out
}
