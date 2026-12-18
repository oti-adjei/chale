package main

import (
	"fmt"
	"sort"
	"strings"
)

// Actor is who asked for something. It arrives through reserved arguments that
// no tool schema declares, so a model cannot see them, set them, or attribute
// an action to a different person.
type Actor struct {
	ID      string
	Name    string
	Channel string
}

const actorKey = "__actor"

func (a Actor) Ref() string {
	if a.ID != "" {
		return a.ID
	}
	return "cli"
}

// Reason renders the X-Audit-Log-Reason Discord stores against the action, so
// attribution shows up in Discord's own audit log.
func (a Actor) Reason(tool string) string {
	if a.ID == "" {
		return fmt.Sprintf("chale: %s (run from the command line)", tool)
	}
	who := a.Name
	if who == "" {
		who = a.ID
	}
	return fmt.Sprintf("chale: %s, requested by %s (%s)", tool, who, a.ID)
}

// stripReserved removes a reserved argument and returns its value, so it never
// reaches a tool handler as if it were a real parameter.
func stripReserved(args map[string]any, key string) string {
	v, ok := args[key]
	if !ok {
		return ""
	}
	delete(args, key)
	s, _ := v.(string)
	return strings.TrimSpace(s)
}

func withActor(args map[string]any, a Actor) map[string]any {
	args[actorKey] = a
	return args
}

// actorOf reads the caller out of a handler's arguments.
func actorOf(args map[string]any) Actor {
	a, _ := args[actorKey].(Actor)
	return a
}

// summarise renders arguments for the audit log: short, no secrets, stable
// ordering so entries are comparable.
func summarise(args map[string]any) string {
	keys := make([]string, 0, len(args))
	for k := range args {
		if k == actorKey || strings.HasPrefix(k, "__") {
			continue
		}
		keys = append(keys, k)
	}
	sort.Strings(keys)

	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		v := fmt.Sprint(args[k])
		if len(v) > 48 {
			v = v[:48] + "…"
		}
		parts = append(parts, k+"="+v)
	}
	return strings.Join(parts, " ")
}

// outcomeOf classifies a successful call: a dry run changed nothing, anything
// else did.
func outcomeOf(tool string, args map[string]any, out string) string {
	if strings.HasPrefix(out, "DRY RUN") {
		return "preview"
	}
	if strings.HasPrefix(out, "refused:") {
		return "refused"
	}
	if isReadOnlyTool(tool) {
		return "read"
	}
	return "applied"
}

func outcomeFor(err error) string {
	if strings.HasPrefix(err.Error(), "refused:") {
		return "refused"
	}
	return "error"
}

func isReadOnlyTool(name string) bool { return readOnlyTools[name] }
