package main

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Editing a .env in place, preserving comments, ordering and any keys chale
// does not know about. Regenerating the file from a fixed template would throw
// away per-profile keys, anything hand-added, and every comment explaining why
// a value is what it is.

type envLine struct {
	raw   string // verbatim, for comments and blanks
	key   string // empty when the line is not an assignment
	value string
}

func parseEnvFile(path string) ([]envLine, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var lines []envLine
	for _, raw := range strings.Split(string(data), "\n") {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") || !strings.Contains(trimmed, "=") {
			lines = append(lines, envLine{raw: raw})
			continue
		}
		k, v, _ := strings.Cut(trimmed, "=")
		lines = append(lines, envLine{
			raw:   raw,
			key:   strings.TrimSpace(k),
			value: strings.Trim(strings.TrimSpace(v), `"'`),
		})
	}
	// A trailing newline produces a final empty element; drop it so rewrites
	// do not accumulate blank lines.
	if n := len(lines); n > 0 && lines[n-1].raw == "" && lines[n-1].key == "" {
		lines = lines[:n-1]
	}
	return lines, nil
}

// updateEnvFile sets the given keys and removes the named ones, leaving every
// other line exactly as it was. Keys not already present are appended under a
// heading.
func updateEnvFile(path string, set map[string]string, remove []string) error {
	lines, err := parseEnvFile(path)
	if err != nil {
		return err
	}

	dropped := map[string]bool{}
	for _, k := range remove {
		dropped[k] = true
	}

	seen := map[string]bool{}
	out := make([]envLine, 0, len(lines)+len(set))
	for _, l := range lines {
		if l.key != "" && dropped[l.key] {
			continue // removed
		}
		if v, ok := set[l.key]; ok && l.key != "" {
			out = append(out, envLine{raw: l.key + "=" + v, key: l.key, value: v})
			seen[l.key] = true
			continue
		}
		out = append(out, l)
	}

	// Anything new goes at the end, in a stable order.
	var added []string
	for k := range set {
		if !seen[k] {
			added = append(added, k)
		}
	}
	if len(added) > 0 {
		sort.Strings(added)
		if len(out) > 0 && strings.TrimSpace(out[len(out)-1].raw) != "" {
			out = append(out, envLine{raw: ""})
		}
		for _, k := range added {
			out = append(out, envLine{raw: k + "=" + set[k], key: k, value: set[k]})
		}
	}

	var b strings.Builder
	for i, l := range out {
		if i > 0 {
			b.WriteString("\n")
		}
		b.WriteString(l.raw)
	}
	b.WriteString("\n")

	if dir := filepath.Dir(path); dir != "." && dir != "" {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return fmt.Errorf("creating %s: %w", dir, err)
		}
	}
	// 0600: this file holds API keys and a bot token.
	return os.WriteFile(path, []byte(b.String()), 0o600)
}
