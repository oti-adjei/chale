package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// An append-only record of everything chale was asked to do.
//
// Discord's own audit log records what the bot did, and with the
// X-Audit-Log-Reason header it now records who asked. But it cannot record
// what chale REFUSED, or what was previewed and never applied — and those are
// exactly the entries you want when working out what happened. So chale keeps
// its own.
//
// Written as JSON lines, one event per line, append-only: a log you can
// rewrite is not evidence.

type AuditEvent struct {
	At      time.Time `json:"at"`
	Actor   string    `json:"actor"`             // Discord user ID, or "cli"
	Name    string    `json:"name,omitempty"`    // display name at the time
	Channel string    `json:"channel,omitempty"` // where it was asked
	Guild   string    `json:"guild,omitempty"`
	Tool    string    `json:"tool"`
	Args    string    `json:"args,omitempty"`
	// Outcome is one of: preview, applied, refused, error.
	Outcome string `json:"outcome"`
	Detail  string `json:"detail,omitempty"`
}

var (
	auditMu   sync.Mutex
	auditPath string
	auditOn   bool
)

// auditFile returns where the log lives. CHALE_AUDIT_LOG overrides it; an
// empty value switches auditing off entirely.
func auditFile() string {
	if v, set := os.LookupEnv("CHALE_AUDIT_LOG"); set {
		return strings.TrimSpace(v)
	}
	if dir := userStateDir(); dir != "" {
		return filepath.Join(dir, "audit.jsonl")
	}
	return ""
}

func userStateDir() string {
	if xdg := os.Getenv("XDG_STATE_HOME"); xdg != "" {
		return filepath.Join(xdg, "chale")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".local", "state", "chale")
}

func initAudit() {
	auditPath = auditFile()
	auditOn = auditPath != ""
}

// record appends one event. A failure to write is logged but never blocks the
// action: losing an audit line is bad, refusing to work because of it is worse.
func record(e AuditEvent) {
	if !auditOn {
		return
	}
	e.At = time.Now().UTC()

	auditMu.Lock()
	defer auditMu.Unlock()

	if dir := filepath.Dir(auditPath); dir != "." && dir != "" {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			logf("audit: cannot create %s: %v", dir, err)
			return
		}
	}
	f, err := os.OpenFile(auditPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		logf("audit: cannot open %s: %v", auditPath, err)
		return
	}
	defer f.Close()

	line, err := json.Marshal(e)
	if err != nil {
		return
	}
	if _, err := f.Write(append(line, '\n')); err != nil {
		logf("audit: write failed: %v", err)
	}
}

// --- reading it back -------------------------------------------------------

func cmdAudit(argv []string) error {
	initAudit()
	if auditPath == "" {
		return fmt.Errorf("auditing is switched off (CHALE_AUDIT_LOG is empty)")
	}

	var filterActor, filterTool, filterOutcome string
	limit := 40
	for _, arg := range argv {
		key, val, found := strings.Cut(arg, "=")
		if !found {
			return fmt.Errorf("arguments are key=value: actor=, tool=, outcome=, limit=")
		}
		switch key {
		case "actor":
			filterActor = val
		case "tool":
			filterTool = val
		case "outcome":
			filterOutcome = val
		case "limit":
			fmt.Sscanf(val, "%d", &limit)
		default:
			return fmt.Errorf("unknown filter %q (actor, tool, outcome, limit)", key)
		}
	}

	data, err := os.ReadFile(auditPath)
	if err != nil {
		if os.IsNotExist(err) {
			fmt.Printf("No audit log yet at %s.\nIt is written the first time chale is asked to do something.\n", auditPath)
			return nil
		}
		return err
	}

	var events []AuditEvent
	for _, line := range strings.Split(string(data), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var e AuditEvent
		if json.Unmarshal([]byte(line), &e) != nil {
			continue // a corrupt line must not hide the rest
		}
		if filterActor != "" && e.Actor != filterActor && !strings.EqualFold(e.Name, filterActor) {
			continue
		}
		if filterTool != "" && e.Tool != filterTool {
			continue
		}
		if filterOutcome != "" && e.Outcome != filterOutcome {
			continue
		}
		events = append(events, e)
	}

	if len(events) == 0 {
		fmt.Println("Nothing matches.")
		return nil
	}
	if len(events) > limit {
		events = events[len(events)-limit:]
	}

	mark := map[string]string{
		"applied": "✓", "preview": "·", "refused": "✗", "error": "!", "read": "–",
	}
	fmt.Printf("%s\n\n", auditPath)
	for _, e := range events {
		who := e.Name
		if who == "" {
			who = e.Actor
		}
		m := mark[e.Outcome]
		if m == "" {
			m = "?"
		}
		fmt.Printf("  %s %s  %-18s %-16s %s\n",
			e.At.Local().Format("2006-01-02 15:04"), m, who, e.Tool, e.Args)
		if e.Detail != "" {
			fmt.Printf("  %s   %s\n", strings.Repeat(" ", 16), clipAudit(e.Detail, 90))
		}
	}

	// A count by outcome is the quickest answer to "did anything actually change".
	counts := map[string]int{}
	for _, e := range events {
		counts[e.Outcome]++
	}
	keys := make([]string, 0, len(counts))
	for k := range counts {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var summary []string
	for _, k := range keys {
		summary = append(summary, fmt.Sprintf("%d %s", counts[k], k))
	}
	fmt.Printf("\n  %d shown — %s\n", len(events), strings.Join(summary, ", "))
	return nil
}

func clipAudit(s string, n int) string {
	s = strings.ReplaceAll(strings.TrimSpace(s), "\n", " ")
	if len(s) > n {
		return s[:n] + "…"
	}
	return s
}
