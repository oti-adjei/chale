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
//	write   read + non-destructive writes (post, create)
//	all     everything, including destructive (default)
//
// A comma-separated list of tool names also works, for an exact set.

var readOnlyTools = map[string]bool{
	"list_servers": true, "get_server": true, "list_channels": true,
	"read_messages": true, "list_roles": true, "list_members": true,
	"bot_invite_url": true,
}

var writeTools = map[string]bool{
	"send_message": true, "create_channel": true, "create_role": true,
	"add_member_role": true, "move_role": true,
}

// selectTools filters the tool set according to CHALE_TOOLS.
func selectTools(all []Tool) ([]Tool, string, error) {
	spec := strings.TrimSpace(os.Getenv("CHALE_TOOLS"))
	if spec == "" {
		spec = "all"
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
