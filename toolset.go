package main

import (
	"fmt"
	"os"
	"sort"
	"strings"
)

// Tool schemas are sent to the model on EVERY request, so the size of the tool
// surface is a fixed tax on every message. All 18 come to roughly 2,900 tokens
// — more than a third of a free provider tier's per-minute budget before the
// user has said anything.
//
// CHALE_TOOLS narrows the set. Someone who only wants chale to read and chat
// pays a fraction of the tax, and gets a bot that cannot delete anything no
// matter what it is asked — a smaller surface is cheaper AND safer.
//
//	read    read-only tools
//	write   read + non-destructive writes (the DEFAULT)
//	all     everything, including the six irreversible tools
//
// A comma-separated list of tool names also works, for an exact set.
//
// "write" is the default rather than "all" because the irreversible tools —
// delete_channel, delete_message, delete_role, remove_member_role,
// kick_member, ban_member — should be a deliberate choice, not something you
// get by not having an opinion. Under "write" they are not gated, they are
// absent: there is no sequence of messages that reaches them.
//
// It is not "read" because a default everyone immediately overrides protects
// nobody. Posting and creating are what chale is for, they are reversible by
// hand, and they already sit behind the dry-run and confirmation rules.

var readOnlyTools = map[string]bool{
	"list_servers": true, "get_server": true, "list_channels": true,
	"read_messages": true, "list_roles": true, "list_members": true,
	"bot_invite_url": true, "read_audit_log": true,
}

var writeTools = map[string]bool{
	"send_message": true, "create_channel": true, "create_role": true,
	"add_member_role": true, "move_role": true,
}

// selectTools filters the tool set according to CHALE_TOOLS.
func selectTools(all []Tool) ([]Tool, string, error) {
	spec := strings.TrimSpace(os.Getenv("CHALE_TOOLS"))
	if spec == "" {
		spec = "write"
	}

	var keep func(name string) bool
	label := spec

	switch strings.ToLower(spec) {
	case "all":
		return all, "all", nil
	case "read":
		keep = func(n string) bool { return readOnlyTools[n] }
	case "write":
		keep = func(n string) bool { return readOnlyTools[n] || writeTools[n] }
	default:
		// An explicit list of names.
		wanted := map[string]bool{}
		for _, n := range strings.Split(spec, ",") {
			if n = strings.TrimSpace(n); n != "" {
				wanted[n] = true
			}
		}
		known := map[string]bool{}
		for _, t := range all {
			known[t.Name] = true
		}
		var unknown []string
		for n := range wanted {
			if !known[n] {
				unknown = append(unknown, n)
			}
		}
		if len(unknown) > 0 {
			sort.Strings(unknown)
			return nil, "", fmt.Errorf("CHALE_TOOLS names unknown tools: %s", strings.Join(unknown, ", "))
		}
		keep = func(n string) bool { return wanted[n] }
		label = fmt.Sprintf("%d named", len(wanted))
	}

	out := make([]Tool, 0, len(all))
	for _, t := range all {
		if keep(t.Name) {
			out = append(out, t)
		}
	}
	if len(out) == 0 {
		return nil, "", fmt.Errorf("CHALE_TOOLS=%q selects no tools", spec)
	}
	return out, label, nil
}

// ExcludedTools names what the current selection leaves out, so the model can
// say why it cannot do something and how to enable it — rather than failing in
// a way that looks like a bug.
func ExcludedTools(all, selected []Tool) []string {
	have := map[string]bool{}
	for _, t := range selected {
		have[t.Name] = true
	}
	var missing []string
	for _, t := range all {
		if !have[t.Name] {
			missing = append(missing, t.Name)
		}
	}
	sort.Strings(missing)
	return missing
}
