package main

import (
	"bufio"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
)

// `chale providers` — the connection manager.
//
// Shows every provider chale knows about alongside the ones already
// configured, with live status, and lets them be connected, re-tested,
// reordered or removed. Order is not cosmetic: it is the fallback order.

type providerRow struct {
	Name       string // profile name in config, or the catalogue label
	Label      string // human name
	Configured bool
	Shape      string
	BaseURL    string
	Key        string
	Model      string
	Status     string // "", "ok", "failing"
	Detail     string
	Order      int // position in the fallback chain, -1 if unconfigured
}

// providerRows merges what is configured with the known catalogue, so the list
// answers both "what do I have" and "what could I add" at once.
func providerRows() []providerRow {
	var rows []providerRow
	byBase := map[string]int{}

	for i, p := range configuredProfiles() {
		rows = append(rows, providerRow{
			Name: p.Name, Label: catalogueLabel(p.BaseURL, p.Name),
			Configured: true, Shape: p.Shape, BaseURL: p.BaseURL,
			Key: p.Key, Model: p.Model, Order: i,
		})
		byBase[strings.TrimRight(p.BaseURL, "/")] = i
	}

	// Anything in the catalogue not already configured is offered.
	for _, c := range providerChoices {
		if c.BaseURL == "" {
			continue // "something else" is an action, not a row
		}
		if _, exists := byBase[strings.TrimRight(c.BaseURL, "/")]; exists {
			continue
		}
		rows = append(rows, providerRow{
			Name: suggestedName(c.Label), Label: c.Label,
			Shape: c.Provider, BaseURL: c.BaseURL, Order: -1,
		})
	}
	return rows
}

func catalogueLabel(baseURL, fallback string) string {
	base := strings.TrimRight(baseURL, "/")
	for _, c := range providerChoices {
		if c.BaseURL != "" && strings.TrimRight(c.BaseURL, "/") == base {
			return c.Label
		}
	}
	return fallback
}

// suggestedName turns a catalogue label into a config-safe profile name.
func suggestedName(label string) string {
	n := strings.ToLower(label)
	for _, cut := range []string{" (local)", " ", ".", "-"} {
		n = strings.ReplaceAll(n, cut, "")
	}
	return n
}

// checkRows tests each configured provider. This costs one tiny request per
// provider, which is the only way to distinguish "configured" from "working".
func checkRows(rows []providerRow) []providerRow {
	for i := range rows {
		if !rows[i].Configured {
			continue
		}
		switch {
		case rows[i].Key == "":
			rows[i].Status, rows[i].Detail = "failing", "no API key set"
		case rows[i].Model == "":
			rows[i].Status, rows[i].Detail = "failing", "no model set"
		default:
			if err := testCompletion(rows[i].Shape, rows[i].BaseURL, rows[i].Key, rows[i].Model); err != nil {
				rows[i].Status, rows[i].Detail = "failing", err.Error()
			} else {
				rows[i].Status, rows[i].Detail = "ok", rows[i].Model
			}
		}
	}
	return rows
}

func printRows(rows []providerRow) {
	fmt.Println()
	fmt.Println("  Model providers")
	fmt.Println("  ───────────────")
	connected := 0
	for i, r := range rows {
		mark, detail := "·", "not connected"
		switch r.Status {
		case "ok":
			mark, detail = "✓", "connected — "+r.Detail
			connected++
		case "failing":
			mark, detail = "✗", "connected but failing — "+clipLine(r.Detail, 60)
		default:
			if r.Configured {
				mark, detail = "?", "configured, not checked"
			}
		}
		order := "   "
		if r.Order >= 0 {
			order = fmt.Sprintf("#%d ", r.Order+1)
		}
		fmt.Printf("   %2d) %s %s%-16s %s\n", i+1, mark, order, r.Label, detail)
	}
	fmt.Println()
	if connected > 0 {
		fmt.Printf("  %d working. chale tries them in the order shown (#1 first).\n", connected)
	} else {
		fmt.Println("  Nothing working yet — chale cannot reply in Discord until one is connected.")
	}
}

func clipLine(s string, n int) string {
	s = strings.ReplaceAll(strings.TrimSpace(s), "\n", " ")
	if len(s) > n {
		return s[:n] + "…"
	}
	return s
}

func cmdProviders(argv []string) error {
	loadConfigFiles()
	in := bufio.NewReader(os.Stdin)

	// Non-interactive forms, for scripts and for a quick look.
	if len(argv) > 0 {
		switch argv[0] {
		case "list":
			printRows(providerRows())
			return nil
		case "test":
			fmt.Println("  Testing each configured provider…")
			printRows(checkRows(providerRows()))
			return nil
		default:
			return fmt.Errorf("unknown argument %q (try `chale providers`, `list`, or `test`)", argv[0])
		}
	}

	fmt.Println("chale providers")
	fmt.Println("───────────────")
	fmt.Println("  Checking what is connected…")
	rows := checkRows(providerRows())

	for {
		printRows(rows)
		fmt.Println()
		fmt.Println("  Pick a number to connect, reconnect or remove it.")
		fmt.Println("  Or: [t] re-test everything   [o] reorder   [q] done")
		fmt.Print("  > ")

		line, _ := in.ReadString('\n')
		choice := strings.ToLower(strings.TrimSpace(line))

		switch choice {
		case "q", "":
			fmt.Println()
			return nil
		case "t":
			fmt.Println("  Testing…")
			rows = checkRows(providerRows())
			continue
		case "o":
			if err := reorderProfiles(in); err != nil {
				fmt.Printf("  %v\n", err)
			}
			rows = checkRows(providerRows())
			continue
		}

		n, err := strconv.Atoi(choice)
		if err != nil || n < 1 || n > len(rows) {
			fmt.Println("  Not a listed option.")
			continue
		}
		row := rows[n-1]

		if row.Configured {
			// A flat-config row has no real name yet; name it after the
			// provider so it becomes a proper profile when rewritten.
			if row.Name == "default" && usingFlatConfig() {
				row.Name = suggestedName(row.Label)
			}
			fmt.Printf("\n  %s is configured (model %s).\n", row.Label, row.Model)
			fmt.Print("  [r] reconnect with a new key/model   [x] remove   [enter] cancel: ")
			act, _ := in.ReadString('\n')
			switch strings.ToLower(strings.TrimSpace(act)) {
			case "r":
				if err := connectProvider(in, row); err != nil {
					fmt.Printf("  %v\n", err)
				}
			case "x":
				if err := removeProfile(row.Name); err != nil {
					fmt.Printf("  %v\n", err)
				} else {
					fmt.Printf("  Removed %s.\n", row.Label)
				}
			}
		} else if err := connectProvider(in, row); err != nil {
			fmt.Printf("  %v\n", err)
		}

		loadConfigFiles()
		rows = checkRows(providerRows())
	}
}

// connectProvider prompts for a key and model, verifies them, and saves.
func connectProvider(in *bufio.Reader, row providerRow) error {
	fmt.Printf("\n  Connecting %s\n", row.Label)
	if hint := catalogueHint(row.BaseURL); hint != "" {
		fmt.Printf("  %s\n", hint)
	}

	key, err := promptSecret("  API key (Enter to cancel): ")
	if err != nil || key == "" {
		fmt.Println("  Cancelled.")
		return nil
	}

	fmt.Print("  Checking the key… ")
	models, lerr := listModels(row.Shape, row.BaseURL, key)
	if lerr != nil {
		fmt.Println("✗")
		fmt.Printf("    %v\n", lerr)
	} else {
		fmt.Printf("✓ %d models available\n", len(models))
		shown := models
		if len(shown) > 12 {
			shown = shown[:12]
		}
		fmt.Println()
		for _, m := range shown {
			fmt.Printf("    %s\n", m)
		}
		if len(models) > len(shown) {
			fmt.Printf("    … and %d more\n", len(models)-len(shown))
		}
		fmt.Println()
	}

	fmt.Print("  Model: ")
	l, _ := in.ReadString('\n')
	model := strings.TrimSpace(l)
	if model == "" {
		fmt.Println("  No model given — cancelled.")
		return nil
	}

	// A model list proves nothing about whether a completion will be served.
	fmt.Print("  Sending a test message… ")
	if err := testCompletion(row.Shape, row.BaseURL, key, model); err != nil {
		fmt.Println("✗")
		fmt.Printf("    %v\n", err)
		fmt.Print("  Save it anyway? [y/N] ")
		a, _ := in.ReadString('\n')
		if !strings.HasPrefix(strings.ToLower(strings.TrimSpace(a)), "y") {
			fmt.Println("  Not saved.")
			return nil
		}
	} else {
		fmt.Println("✓ it replied")
	}

	return saveProfile(row.Name, row.Shape, row.BaseURL, key, model)
}

func catalogueHint(baseURL string) string {
	base := strings.TrimRight(baseURL, "/")
	for _, c := range providerChoices {
		if c.BaseURL != "" && strings.TrimRight(c.BaseURL, "/") == base {
			return c.Hint
		}
	}
	return ""
}

func profilePrefix(name string) string {
	return "LLM_" + strings.ToUpper(strings.ReplaceAll(name, "-", "_"))
}

// flatKeys are the single-provider variables used when LLM_PROFILES is unset.
var flatKeys = []string{"LLM_PROVIDER", "LLM_BASE_URL", "LLM_API_KEY", "LLM_MODEL"}

// usingFlatConfig reports whether settings use the unnamed single-provider
// form rather than named profiles.
func usingFlatConfig() bool {
	return strings.TrimSpace(os.Getenv("LLM_PROFILES")) == "" &&
		strings.TrimSpace(os.Getenv("LLM_API_KEY")) != ""
}

// saveProfile writes one provider and appends it to the fallback order.
//
// Writing any named profile migrates away from the flat single-provider
// variables: leaving both would mean two sources of truth, with the flat set
// silently ignored.
func saveProfile(name, shape, baseURL, key, model string) error {
	var removeFlat []string
	if usingFlatConfig() {
		removeFlat = flatKeys
	}
	prefix := profilePrefix(name)
	set := map[string]string{
		prefix + "_PROVIDER": shape,
		prefix + "_BASE_URL": baseURL,
		prefix + "_API_KEY":  key,
		prefix + "_MODEL":    model,
	}

	order := profileOrder()
	if !contains(order, name) {
		order = append(order, name)
	}
	set["LLM_PROFILES"] = strings.Join(order, ",")

	path := configTarget()
	if err := updateEnvFile(path, set, removeFlat); err != nil {
		return err
	}
	fmt.Printf("  ✓ saved to %s (position #%d in the fallback order)\n", path, len(order))
	if len(removeFlat) > 0 {
		fmt.Println("  (migrated the single-provider settings into a named profile)")
	}
	return nil
}

func removeProfile(name string) error {
	// The implicit "default" profile is the flat variable set, which has no
	// prefixed keys to delete.
	if name == "default" && usingFlatConfig() {
		return updateEnvFile(configTarget(), nil, flatKeys)
	}
	prefix := profilePrefix(name)
	var order []string
	for _, n := range profileOrder() {
		if n != name {
			order = append(order, n)
		}
	}
	set := map[string]string{"LLM_PROFILES": strings.Join(order, ",")}
	remove := []string{
		prefix + "_PROVIDER", prefix + "_BASE_URL",
		prefix + "_API_KEY", prefix + "_MODEL",
	}
	return updateEnvFile(configTarget(), set, remove)
}

func profileOrder() []string {
	var out []string
	for _, n := range strings.Split(os.Getenv("LLM_PROFILES"), ",") {
		if n = strings.TrimSpace(n); n != "" {
			out = append(out, n)
		}
	}
	return out
}

func reorderProfiles(in *bufio.Reader) error {
	order := profileOrder()
	if len(order) < 2 {
		return fmt.Errorf("reordering needs at least two connected providers")
	}
	fmt.Println("\n  Current order (first is tried first):")
	for i, n := range order {
		fmt.Printf("    %d) %s\n", i+1, n)
	}
	fmt.Print("  New order as numbers, e.g. \"2,1\": ")
	l, _ := in.ReadString('\n')

	var seen = map[int]bool{}
	var next []string
	for _, part := range strings.Split(strings.TrimSpace(l), ",") {
		n, err := strconv.Atoi(strings.TrimSpace(part))
		if err != nil || n < 1 || n > len(order) || seen[n] {
			return fmt.Errorf("expected each number from 1 to %d exactly once", len(order))
		}
		seen[n] = true
		next = append(next, order[n-1])
	}
	if len(next) != len(order) {
		return fmt.Errorf("list every provider: expected %d numbers, got %d", len(order), len(next))
	}

	if err := updateEnvFile(configTarget(), map[string]string{"LLM_PROFILES": strings.Join(next, ",")}, nil); err != nil {
		return err
	}
	fmt.Printf("  ✓ order is now %s\n", strings.Join(next, " → "))
	return nil
}

func contains(xs []string, s string) bool {
	for _, x := range xs {
		if x == s {
			return true
		}
	}
	return false
}

var _ = sort.Strings
