package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// decodeArgs mirrors how mcp.go parses tools/call arguments.
func decodeArgs(t *testing.T, raw string) map[string]any {
	t.Helper()
	var out map[string]any
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	return out
}

// A 64-bit snowflake sent as a JSON *number* must survive byte-for-byte.
// A float64 round-trip would corrupt anything above 2^53.
func TestSnowflakePrecision(t *testing.T) {
	const id = "1234567890123456789" // 19 digits, > 2^53

	t.Run("sent as number", func(t *testing.T) {
		args := decodeArgs(t, `{"channel_id": `+id+`}`)
		if got := argStr(args, "channel_id"); got != id {
			t.Fatalf("snowflake corrupted: got %s, want %s", got, id)
		}
	})

	t.Run("sent as string", func(t *testing.T) {
		args := decodeArgs(t, `{"channel_id": "`+id+`"}`)
		if got := argStr(args, "channel_id"); got != id {
			t.Fatalf("got %s, want %s", got, id)
		}
	})

	t.Run("float64 path is the lossy one we avoid", func(t *testing.T) {
		// Proves the bug is real: without UseNumber, this ID does not survive.
		var lossy map[string]any
		if err := json.Unmarshal([]byte(`{"channel_id": `+id+`}`), &lossy); err != nil {
			t.Fatal(err)
		}
		if got := argStr(lossy, "channel_id"); got == id {
			t.Skip("float64 happened to round-trip; precision loss not demonstrable here")
		} else {
			t.Logf("confirmed: float64 path yields %s instead of %s", got, id)
		}
	})
}

// Destructive tools must refuse to act unless confirm=true, and must not
// reach the network when they refuse.
func TestDestructiveToolsRequireConfirm(t *testing.T) {
	var calls int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.Write([]byte(`{}`))
	}))
	defer srv.Close()

	d := newDiscord("test-token")
	tools := buildTools(d, testConfig("999"))

	destructive := map[string]map[string]any{
		"delete_channel":     {"channel_id": "1", "dry_run": false},
		"delete_message":     {"channel_id": "1", "message_id": "2", "dry_run": false},
		"kick_member":        {"user_id": "1", "dry_run": false},
		"ban_member":         {"user_id": "1", "dry_run": false},
		"remove_member_role": {"user_id": "1", "role_id": "2", "dry_run": false},
		"delete_role":        {"role_id": "2", "dry_run": false},
	}

	for _, tool := range tools {
		args, isDestructive := destructive[tool.Name]
		if !isDestructive {
			continue
		}
		t.Run(tool.Name, func(t *testing.T) {
			before := calls
			_, err := tool.Handler(args)
			if err == nil {
				t.Fatal("expected refusal without confirm, got success")
			}
			if !strings.Contains(err.Error(), "not confirmed") {
				t.Fatalf("expected a confirmation refusal, got: %v", err)
			}
			if calls != before {
				t.Fatal("refused call still hit the network")
			}
			// confirm must be in the schema's required list.
			req, _ := tool.InputSchema["required"].([]string)
			found := false
			for _, r := range req {
				if r == "confirm" {
					found = true
				}
			}
			if !found {
				t.Error("confirm missing from required schema fields")
			}
		})
	}
}

// send_message must never be able to trigger @everyone / @here / role pings.
func TestSendMessageSuppressesMassMentions(t *testing.T) {
	var body map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		json.Unmarshal(raw, &body)
		w.Write([]byte(`{"id":"123"}`))
	}))
	defer srv.Close()

	d := newDiscord("t")
	d.http = srv.Client()
	// Redirect the client at the test server.
	transport := srv.Client().Transport
	d.http.Transport = roundTripTo(srv.URL, transport)

	tools := buildTools(d, testConfig("999"))
	for _, tool := range tools {
		if tool.Name != "send_message" {
			continue
		}
		if _, err := tool.Handler(map[string]any{
			"channel_id": "1", "content": "@everyone hello", "dry_run": false,
		}); err != nil {
			t.Fatalf("send failed: %v", err)
		}
	}

	am, ok := body["allowed_mentions"].(map[string]any)
	if !ok {
		t.Fatal("allowed_mentions not sent — mass pings would be possible")
	}
	parse, _ := am["parse"].([]any)
	for _, p := range parse {
		if p == "everyone" || p == "roles" {
			t.Fatalf("allowed_mentions permits %v", p)
		}
	}
}

// roundTripTo rewrites outbound requests to the test server's host.
type rewriter struct {
	base string
	next http.RoundTripper
}

func roundTripTo(base string, next http.RoundTripper) http.RoundTripper {
	return &rewriter{base: base, next: next}
}

func (rw *rewriter) RoundTrip(r *http.Request) (*http.Response, error) {
	u := *r.URL
	target := strings.TrimPrefix(rw.base, "http://")
	u.Scheme, u.Host = "http", target
	r2 := r.Clone(r.Context())
	r2.URL = &u
	r2.Host = target
	return rw.next.RoundTrip(r2)
}

// The MCP layer must honour a client's protocol revision rather than forcing
// one client's version on everybody.
func TestProtocolNegotiation(t *testing.T) {
	s := newServer(nil)
	for _, tc := range []struct{ requested, want string }{
		{"2024-11-05", "2024-11-05"},
		{"2025-03-26", "2025-03-26"},
		{"2025-06-18", "2025-06-18"},
		{"1999-01-01", preferredProtocol},
		{"", preferredProtocol},
	} {
		req := &rpcRequest{
			JSONRPC: "2.0",
			ID:      json.RawMessage("1"),
			Method:  "initialize",
			Params:  json.RawMessage(`{"protocolVersion":"` + tc.requested + `"}`),
		}
		resp := s.handle(req)
		got := resp.Result.(map[string]any)["protocolVersion"]
		if got != tc.want {
			t.Errorf("requested %q: got %v, want %v", tc.requested, got, tc.want)
		}
	}
}

// Notifications must never produce a response frame.
func TestNotificationsGetNoResponse(t *testing.T) {
	s := newServer(nil)
	var out bytes.Buffer
	in := strings.NewReader(
		`{"jsonrpc":"2.0","method":"notifications/initialized"}` + "\n" +
			`{"jsonrpc":"2.0","id":7,"method":"ping"}` + "\n")
	if err := s.serveStdio(in, &out); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 1 {
		t.Fatalf("expected exactly 1 response (ping only), got %d: %q", len(lines), out.String())
	}
	var resp rpcResponse
	if err := json.Unmarshal([]byte(lines[0]), &resp); err != nil {
		t.Fatal(err)
	}
	if string(resp.ID) != "7" {
		t.Fatalf("responded to the wrong frame: id %s", resp.ID)
	}
}

// testConfig builds a Config allowing exactly one server, without touching the
// environment.
func testConfig(guildID string) *Config {
	return &Config{
		Token:        "test-token",
		DefaultGuild: guildID,
		allowed:      map[string]bool{guildID: true},
	}
}

// Every mutating tool must preview by default and leave the server untouched.
// A single-shot write that nobody asked to apply is the failure this prevents.
func TestMutatingToolsDryRunByDefault(t *testing.T) {
	var calls int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			calls++ // only mutations count
		}
		w.Write([]byte(`{"id":"1","name":"general","type":0}`))
	}))
	defer srv.Close()

	d := newDiscord("t")
	d.http = srv.Client()
	d.http.Transport = roundTripTo(srv.URL, srv.Client().Transport)

	mutating := map[string]map[string]any{
		"send_message":       {"channel_id": "1", "content": "hi"},
		"create_channel":     {"name": "new-channel"},
		"create_role":        {"name": "VIP"},
		"add_member_role":    {"user_id": "1", "role_id": "2"},
		"move_role":          {"role_id": "2", "position": 3},
		"remove_member_role": {"user_id": "1", "role_id": "2", "confirm": true},
		"delete_channel":     {"channel_id": "1", "confirm": true},
		"delete_message":     {"channel_id": "1", "message_id": "2", "confirm": true},
		"kick_member":        {"user_id": "1", "confirm": true},
		"ban_member":         {"user_id": "1", "confirm": true},
	}

	seen := 0
	for _, tool := range buildTools(d, testConfig("999")) {
		args, ok := mutating[tool.Name]
		if !ok {
			continue
		}
		seen++
		t.Run(tool.Name, func(t *testing.T) {
			before := calls
			out, err := tool.Handler(args)
			if err != nil {
				t.Fatalf("dry run should succeed, got: %v", err)
			}
			if !strings.HasPrefix(out, "DRY RUN") {
				t.Errorf("expected a dry-run preview, got: %.80s", out)
			}
			if !strings.Contains(out, "dry_run=false") {
				t.Error("preview does not say how to apply the change")
			}
			if calls != before {
				t.Error("dry run performed a mutating request")
			}
			// dry_run must be advertised, or a caller cannot opt out.
			props, _ := tool.InputSchema["properties"].(map[string]any)
			if _, ok := props["dry_run"]; !ok {
				t.Error("dry_run missing from schema")
			}
		})
	}
	if seen != len(mutating) {
		t.Fatalf("checked %d tools, expected %d", seen, len(mutating))
	}
}

// Read-only tools must NOT be gated behind dry_run — previewing a read is
// pointless and would make the server unusable.
func TestReadToolsAreNotGated(t *testing.T) {
	d := newDiscord("t")
	readOnly := map[string]bool{
		"get_server": true, "list_channels": true, "read_messages": true,
		"list_roles": true, "list_members": true, "list_servers": true,
		"bot_invite_url": true,
	}
	for _, tool := range buildTools(d, testConfig("999")) {
		if !readOnly[tool.Name] {
			continue
		}
		props, _ := tool.InputSchema["properties"].(map[string]any)
		if _, gated := props["dry_run"]; gated {
			t.Errorf("%s is read-only but advertises dry_run", tool.Name)
		}
	}
}

// The allowlist is the "select repositories" fence: a server that was not
// granted must be refused before any request goes out.
func TestGuildAllowlist(t *testing.T) {
	cfg := &Config{
		DefaultGuild: "100",
		allowed:      map[string]bool{"100": true, "200": true},
	}

	t.Run("allowlisted server resolves", func(t *testing.T) {
		for _, id := range []string{"100", "200"} {
			if got, err := cfg.Resolve(id); err != nil || got != id {
				t.Errorf("Resolve(%s) = %q, %v", id, got, err)
			}
		}
	})

	t.Run("unlisted server is refused", func(t *testing.T) {
		_, err := cfg.Resolve("999")
		if err == nil {
			t.Fatal("expected refusal for an unlisted server")
		}
		if !strings.Contains(err.Error(), "not allowlisted") {
			t.Errorf("unhelpful error: %v", err)
		}
		if !strings.Contains(err.Error(), "CHALE_GUILDS") {
			t.Error("error should say how to permit the server")
		}
	})

	t.Run("empty falls back to the default server", func(t *testing.T) {
		if got, _ := cfg.Resolve(""); got != "100" {
			t.Errorf("got %q, want the default 100", got)
		}
	})

	t.Run("allowAll permits anything", func(t *testing.T) {
		open := &Config{allowAll: true, allowed: map[string]bool{}}
		if _, err := open.Resolve("424242"); err != nil {
			t.Errorf("allowAll should permit any server: %v", err)
		}
	})

	t.Run("no configuration reaches nothing", func(t *testing.T) {
		empty := &Config{allowed: map[string]bool{}}
		if _, err := empty.Resolve(""); err == nil {
			t.Error("expected an error when nothing is configured")
		}
		if _, err := empty.Resolve("123"); err == nil {
			t.Error("unconfigured chale must refuse every server")
		}
	})
}

// A tool call against an unlisted server must fail at the fence, before the
// network.
func TestAllowlistBlocksBeforeNetwork(t *testing.T) {
	var calls int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.Write([]byte(`{}`))
	}))
	defer srv.Close()

	d := newDiscord("t")
	d.http = srv.Client()
	d.http.Transport = roundTripTo(srv.URL, srv.Client().Transport)

	for _, tool := range buildTools(d, testConfig("100")) {
		if tool.Name != "list_channels" {
			continue
		}
		if _, err := tool.Handler(map[string]any{"guild_id": "999"}); err == nil {
			t.Fatal("expected refusal for an unlisted server")
		}
		if calls != 0 {
			t.Error("refused call still reached the network")
		}
	}
}

// An exported-but-empty environment variable must not shadow a value in .env.
// It looks identical to "not configured" and sends you hunting in the wrong
// place — a shell profile, a CI job, or `docker -e FOO=` all produce it.
func TestEmptyEnvVarDoesNotShadowDotEnv(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, ".env")
	if err := os.WriteFile(path, []byte("LLM_API_KEY=from-file\nLLM_MODEL=from-file\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	t.Run("empty var is overridden by the file", func(t *testing.T) {
		t.Setenv("LLM_API_KEY", "") // exported, but empty
		loadDotEnv(path)
		if got := os.Getenv("LLM_API_KEY"); got != "from-file" {
			t.Errorf("got %q, want the file's value", got)
		}
	})

	t.Run("whitespace-only var is also overridden", func(t *testing.T) {
		t.Setenv("LLM_MODEL", "   ")
		loadDotEnv(path)
		if got := os.Getenv("LLM_MODEL"); got != "from-file" {
			t.Errorf("got %q, want the file's value", got)
		}
	})

	t.Run("a real value still wins over the file", func(t *testing.T) {
		t.Setenv("LLM_API_KEY", "from-environment")
		loadDotEnv(path)
		if got := os.Getenv("LLM_API_KEY"); got != "from-environment" {
			t.Errorf("got %q — a set variable must outrank the file", got)
		}
	})
}

// chale must find its settings when installed on PATH and run from an
// unrelated directory, not only from the directory it was built in.
func TestConfigPathPrecedence(t *testing.T) {
	home := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", home)

	paths := configPaths()
	if len(paths) < 2 {
		t.Fatalf("expected at least ./.env and a user-wide path, got %v", paths)
	}
	if paths[0] != ".env" {
		t.Errorf("a project directory must take precedence, got %q first", paths[0])
	}
	want := filepath.Join(home, "chale", ".env")
	if paths[len(paths)-1] != want {
		t.Errorf("user-wide path = %q, want %q", paths[len(paths)-1], want)
	}

	t.Run("CHALE_ENV overrides everything", func(t *testing.T) {
		t.Setenv("CHALE_ENV", "/tmp/explicit.env")
		if got := configPaths()[0]; got != "/tmp/explicit.env" {
			t.Errorf("got %q, want the explicit override first", got)
		}
	})
}

// A project checkout configures itself locally; anywhere else writes user-wide,
// so an installed chale puts its config somewhere it can find again.
func TestConfigTarget(t *testing.T) {
	home := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", home)

	t.Run("outside a checkout, writes user-wide", func(t *testing.T) {
		dir := t.TempDir()
		cwd, _ := os.Getwd()
		t.Cleanup(func() { os.Chdir(cwd) })
		os.Chdir(dir)

		want := filepath.Join(home, "chale", ".env")
		if got := configTarget(); got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	})

	t.Run("inside a checkout, writes locally", func(t *testing.T) {
		dir := t.TempDir()
		os.WriteFile(filepath.Join(dir, "go.mod"),
			[]byte("module github.com/oti-adjei/chale\n\ngo 1.27.1\n"), 0o644)
		cwd, _ := os.Getwd()
		t.Cleanup(func() { os.Chdir(cwd) })
		os.Chdir(dir)

		if got := configTarget(); got != ".env" {
			t.Errorf("got %q, want .env", got)
		}
	})

	t.Run("an existing file is reused wherever it is", func(t *testing.T) {
		dir := t.TempDir()
		cwd, _ := os.Getwd()
		t.Cleanup(func() { os.Chdir(cwd) })
		os.Chdir(dir)
		os.WriteFile(".env", []byte("BOT_TOKEN=x\n"), 0o600)

		if got := configTarget(); got != ".env" {
			t.Errorf("got %q — an existing .env must be reused", got)
		}
	})
}

// Arguments reach tools from several directions — a JSON decoder (json.Number),
// a decoder without UseNumber (float64), a CLI string, or Go code calling
// in-process (int). All must be read consistently.
func TestArgIntAcceptsEveryNumericForm(t *testing.T) {
	cases := []struct {
		name string
		val  any
		want int
	}{
		{"int", 42, 42},
		{"int64", int64(42), 42},
		{"float64", float64(42), 42},
		{"json.Number", json.Number("42"), 42},
		{"string", "42", 42},
		{"missing falls back to the default", nil, 7},
		{"unparseable string falls back", "not-a-number", 7},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			args := map[string]any{}
			if c.val != nil {
				args["n"] = c.val
			}
			if got := argInt(args, "n", 7); got != c.want {
				t.Errorf("argInt(%T %v) = %d, want %d", c.val, c.val, got, c.want)
			}
		})
	}
}

// Editing settings must never cost someone their comments, their ordering, or
// keys chale does not know about — a config file is something people hand-edit.
func TestUpdateEnvFilePreservesEverythingElse(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, ".env")
	original := `# Discord
BOT_TOKEN=keep-me
GUILD_ID=123

# a provider someone added by hand
LLM_PROFILES=groq
LLM_GROQ_API_KEY=old-key
SOMETHING_CHALE_DOES_NOT_KNOW=preserve
`
	if err := os.WriteFile(path, []byte(original), 0o600); err != nil {
		t.Fatal(err)
	}

	err := updateEnvFile(path,
		map[string]string{"LLM_GROQ_API_KEY": "new-key", "LLM_GROQ_MODEL": "a-model"},
		[]string{"GUILD_ID"})
	if err != nil {
		t.Fatal(err)
	}

	got, _ := os.ReadFile(path)
	s := string(got)

	for _, want := range []string{
		"# Discord",                              // comments survive
		"BOT_TOKEN=keep-me",                      // untouched keys survive
		"SOMETHING_CHALE_DOES_NOT_KNOW=preserve", // unknown keys survive
		"# a provider someone added by hand",
		"LLM_GROQ_API_KEY=new-key", // updated in place
		"LLM_GROQ_MODEL=a-model",   // appended
	} {
		if !strings.Contains(s, want) {
			t.Errorf("missing %q from:\n%s", want, s)
		}
	}
	if strings.Contains(s, "GUILD_ID") {
		t.Errorf("GUILD_ID should have been removed:\n%s", s)
	}
	if strings.Contains(s, "old-key") {
		t.Errorf("the old value should be gone:\n%s", s)
	}
	// Updating in place, not appending a duplicate.
	if strings.Count(s, "LLM_GROQ_API_KEY=") != 1 {
		t.Errorf("key duplicated:\n%s", s)
	}

	t.Run("mode stays 0600", func(t *testing.T) {
		fi, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode().Perm() != 0o600 {
			t.Errorf("mode = %v, want 0600 — this file holds secrets", fi.Mode().Perm())
		}
	})

	t.Run("creates a missing file", func(t *testing.T) {
		fresh := filepath.Join(t.TempDir(), "sub", ".env")
		if err := updateEnvFile(fresh, map[string]string{"A": "1"}, nil); err != nil {
			t.Fatal(err)
		}
		b, err := os.ReadFile(fresh)
		if err != nil || !strings.Contains(string(b), "A=1") {
			t.Errorf("got %q, %v", b, err)
		}
	})
}

// Connecting a named provider must migrate away from the flat single-provider
// variables. Leaving both would create two sources of truth, with the flat set
// silently ignored once LLM_PROFILES exists.
func TestSaveProfileMigratesFlatConfig(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("CHALE_ENV", filepath.Join(dir, ".env"))
	path := filepath.Join(dir, ".env")

	if err := os.WriteFile(path, []byte(
		"BOT_TOKEN=keep\nLLM_PROVIDER=openai\nLLM_BASE_URL=https://old\nLLM_API_KEY=old\nLLM_MODEL=old-model\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	t.Setenv("LLM_PROFILES", "")
	t.Setenv("LLM_API_KEY", "old")
	if !usingFlatConfig() {
		t.Fatal("precondition: should be using flat config")
	}

	if err := saveProfile("groq", "openai", "https://api.groq.com/openai/v1", "newkey", "newmodel"); err != nil {
		t.Fatal(err)
	}

	b, _ := os.ReadFile(path)
	s := string(b)
	for _, want := range []string{"BOT_TOKEN=keep", "LLM_PROFILES=groq",
		"LLM_GROQ_API_KEY=newkey", "LLM_GROQ_MODEL=newmodel"} {
		if !strings.Contains(s, want) {
			t.Errorf("missing %q from:\n%s", want, s)
		}
	}
	for _, gone := range []string{"LLM_API_KEY=old", "LLM_MODEL=old-model", "LLM_BASE_URL=https://old"} {
		if strings.Contains(s, gone) {
			t.Errorf("flat key %q should have been migrated away:\n%s", gone, s)
		}
	}
}

// Removing the implicit flat profile must delete the flat keys, not look for
// prefixed ones that never existed.
func TestRemoveFlatProfile(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("CHALE_ENV", filepath.Join(dir, ".env"))
	path := filepath.Join(dir, ".env")
	os.WriteFile(path, []byte("BOT_TOKEN=keep\nLLM_API_KEY=k\nLLM_MODEL=m\n"), 0o600)

	t.Setenv("LLM_PROFILES", "")
	t.Setenv("LLM_API_KEY", "k")

	if err := removeProfile("default"); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(path)
	s := string(b)
	if !strings.Contains(s, "BOT_TOKEN=keep") {
		t.Error("unrelated settings must survive")
	}
	if strings.Contains(s, "LLM_API_KEY") || strings.Contains(s, "LLM_MODEL") {
		t.Errorf("flat provider keys should be gone:\n%s", s)
	}
}

// The server-side half of the same rule: a destructive action must have been
// previewed earlier in this session. This holds for ANY MCP client, not just
// chale-watch, so a different agent harness gets the protection too.
func TestServerRequiresPriorPreview(t *testing.T) {
	previewMu.Lock()
	previewed = map[string]bool{}
	previewMu.Unlock()

	orig := requirePreview
	requirePreview = true
	t.Cleanup(func() { requirePreview = orig })

	args := map[string]any{"channel_id": "123", "confirm": true}

	t.Run("applying before previewing is refused", func(t *testing.T) {
		if err := needsPriorPreview("delete_channel", args); err == nil {
			t.Fatal("expected refusal")
		}
	})

	t.Run("after previewing the same action it is allowed", func(t *testing.T) {
		recordPreview("delete_channel", args)
		if err := needsPriorPreview("delete_channel", args); err != nil {
			t.Fatalf("should be allowed: %v", err)
		}
	})

	t.Run("the gate flags are not part of the identity", func(t *testing.T) {
		// Previewing with confirm absent must still authorise an apply that
		// sets confirm and dry_run, since the target is the same.
		recordPreview("delete_role", map[string]any{"role_id": "9"})
		err := needsPriorPreview("delete_role",
			map[string]any{"role_id": "9", "confirm": true, "dry_run": false})
		if err != nil {
			t.Errorf("same target should match regardless of gate flags: %v", err)
		}
	})

	t.Run("a different target is not authorised", func(t *testing.T) {
		recordPreview("delete_channel", map[string]any{"channel_id": "AAA"})
		if err := needsPriorPreview("delete_channel", map[string]any{"channel_id": "BBB"}); err == nil {
			t.Fatal("previewing AAA must not authorise BBB")
		}
	})

	t.Run("a different tool on the same target is not authorised", func(t *testing.T) {
		recordPreview("delete_channel", map[string]any{"channel_id": "777"})
		if err := needsPriorPreview("delete_message", map[string]any{"channel_id": "777"}); err == nil {
			t.Fatal("previewing delete_channel must not authorise delete_message")
		}
	})

	t.Run("the CLI is not gated", func(t *testing.T) {
		// `chale call` is a human typing a command; each invocation is its own
		// process, so a session requirement would simply break it.
		requirePreview = false
		if err := needsPriorPreview("ban_member", map[string]any{"user_id": "1"}); err != nil {
			t.Errorf("CLI mode must not be gated: %v", err)
		}
	})
}

// Models send null for optional parameters they are not using, and providers
// that validate tool arguments reject it as a schema violation — failing the
// entire request, not just dropping the field. Optional parameters must
// therefore accept null; required ones must not.
func TestOptionalParamsAcceptNull(t *testing.T) {
	d := newDiscord("t")
	tools := buildTools(d, testConfig("100"))

	checked := 0
	for _, tool := range tools {
		props, _ := tool.InputSchema["properties"].(map[string]any)
		required, _ := tool.InputSchema["required"].([]string)
		isRequired := map[string]bool{}
		for _, r := range required {
			isRequired[r] = true
		}

		for name, raw := range props {
			spec, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			checked++
			switch typ := spec["type"].(type) {
			case string:
				if !isRequired[name] {
					t.Errorf("%s.%s is optional but declares a bare %q type — a model sending null breaks the whole call",
						tool.Name, name, typ)
				}
			case []string:
				hasNull := false
				for _, v := range typ {
					if v == "null" {
						hasNull = true
					}
				}
				if isRequired[name] && hasNull {
					t.Errorf("%s.%s is required but accepts null", tool.Name, name)
				}
				if !isRequired[name] && !hasNull {
					t.Errorf("%s.%s is optional but does not accept null", tool.Name, name)
				}
			}
		}
	}
	if checked == 0 {
		t.Fatal("no properties inspected — the test is not testing anything")
	}
	t.Logf("checked %d parameters across %d tools", checked, len(tools))
}

// A null argument must read as absent, not as a literal.
func TestNullArgumentsReadAsAbsent(t *testing.T) {
	args := map[string]any{"guild_id": nil, "limit": nil, "confirm": nil}
	if got := argStr(args, "guild_id"); got != "" {
		t.Errorf("argStr on null = %q, want empty", got)
	}
	if got := argInt(args, "limit", 42); got != 42 {
		t.Errorf("argInt on null = %d, want the default", got)
	}
	if argBool(args, "confirm") {
		t.Error("argBool on null must be false")
	}
}

// A model cannot tell from "optional when a default is configured" whether one
// actually is, so it asks the user for an ID chale already holds — which reads
// as the bot being broken. The description must state the real situation.
func TestGuildArgDescriptionReflectsConfiguration(t *testing.T) {
	d := newDiscord("t")

	withDefault := buildTools(d, &Config{DefaultGuild: "100", allowed: map[string]bool{"100": true}})
	noDefault := buildTools(d, &Config{allowed: map[string]bool{}})

	describe := func(tools []Tool, tool string) string {
		for _, tl := range tools {
			if tl.Name != tool {
				continue
			}
			props, _ := tl.InputSchema["properties"].(map[string]any)
			spec, _ := props["guild_id"].(map[string]any)
			s, _ := spec["description"].(string)
			return s
		}
		return ""
	}

	// Assert on intent, not exact wording — these descriptions are sent on
	// every request, so they get shortened, and a test pinned to phrasing just
	// breaks every time that happens.
	got := strings.ToLower(describe(withDefault, "list_channels"))
	if !strings.Contains(got, "omit") {
		t.Errorf("with a default configured, the description should tell the model to omit it; got: %s", got)
	}
	if !strings.Contains(got, "ask") {
		t.Errorf("the description should stop the model asking for an ID chale has; got: %s", got)
	}

	got = strings.ToLower(describe(noDefault, "list_channels"))
	if !strings.Contains(got, "required") {
		t.Errorf("with no default, the description should say it is required; got: %s", got)
	}
}

// The actor must not be forgeable. It travels in reserved arguments that no
// tool schema declares, so a model cannot see them or set them — and they must
// never reach a handler as if they were real parameters.
func TestActorIsNotForgeable(t *testing.T) {
	d := newDiscord("t")
	tools := buildTools(d, testConfig("100"))

	t.Run("no schema exposes an actor field", func(t *testing.T) {
		for _, tool := range tools {
			props, _ := tool.InputSchema["properties"].(map[string]any)
			for name := range props {
				if strings.HasPrefix(name, "__") {
					t.Errorf("%s exposes reserved parameter %q to the model", tool.Name, name)
				}
			}
		}
	})

	t.Run("reserved arguments are stripped, not passed through", func(t *testing.T) {
		args := map[string]any{
			"channel_id":   "1",
			"__actor_id":   "123",
			"__actor_name": "george",
		}
		id := stripReserved(args, "__actor_id")
		name := stripReserved(args, "__actor_name")
		if id != "123" || name != "george" {
			t.Errorf("not read correctly: %q %q", id, name)
		}
		if _, still := args["__actor_id"]; still {
			t.Error("the reserved argument reached the handler")
		}
		if _, ok := args["channel_id"]; !ok {
			t.Error("a real argument was removed")
		}
	})

	t.Run("the audit summary never includes reserved fields", func(t *testing.T) {
		got := summarise(map[string]any{
			"channel_id": "1", actorKey: Actor{ID: "x"}, "__actor_id": "x",
		})
		if strings.Contains(got, "actor") || strings.Contains(got, "__") {
			t.Errorf("summary leaks internals: %q", got)
		}
	})
}

// Attribution has to survive into Discord's own audit log, which is where a
// server admin looks — not into chale's log alone.
func TestAuditReason(t *testing.T) {
	a := Actor{ID: "768467355667267604", Name: "Hungry"}
	got := a.Reason("delete_channel")
	for _, want := range []string{"delete_channel", "Hungry", "768467355667267604"} {
		if !strings.Contains(got, want) {
			t.Errorf("reason should mention %q: %s", want, got)
		}
	}

	t.Run("the CLI is identified as such", func(t *testing.T) {
		if got := (Actor{}).Reason("delete_role"); !strings.Contains(got, "command line") {
			t.Errorf("got %q", got)
		}
	})

	t.Run("the header stays valid", func(t *testing.T) {
		// Newlines would break the header; Discord caps it at 512.
		got := sanitiseReason("line one\nline two\x00" + strings.Repeat("x", 600))
		if strings.ContainsAny(got, "\n\x00") {
			t.Error("control characters survived into a header value")
		}
		if len(got) > 512 {
			t.Errorf("reason is %d chars, over Discord's limit", len(got))
		}
	})
}

// A dry run must be recorded as a preview, never as a change.
func TestAuditOutcomeClassification(t *testing.T) {
	cases := []struct{ tool, out, want string }{
		{"delete_channel", "DRY RUN — nothing was changed.\n\nWould…", "preview"},
		{"delete_channel", "Deleted #x (1). This cannot be undone.", "applied"},
		{"list_channels", "46 channels in 8 categories.", "read"},
		{"send_message", "Sent to channel 1 (message ID 2).", "applied"},
	}
	for _, c := range cases {
		if got := outcomeOf(c.tool, nil, c.out); got != c.want {
			t.Errorf("%s %q => %q, want %q", c.tool, c.out[:20], got, c.want)
		}
	}
	if got := outcomeFor(fmt.Errorf("refused: not confirmed")); got != "refused" {
		t.Errorf("a refusal should be recorded as refused, got %q", got)
	}
}

// Re-inviting a bot already in a server is a different operation from inviting
// a new one, and the link looks identical either way. The difference must be
// visible before clicking, not discovered from a 403 afterwards.
func TestPermissionDiff(t *testing.T) {
	const (
		view    = 1 << 10
		send    = 1 << 11
		history = 1 << 16
		audit   = 1 << 7
		manageC = 1 << 4
		manageR = 1 << 28
	)

	t.Run("names what would be lost", func(t *testing.T) {
		current := int64(view | send | history | manageC | manageR)
		requested := int64(view | send | history | audit)

		d := diffPermissions(current, requested)
		if len(d.Dropped) != 2 {
			t.Fatalf("expected 2 dropped, got %v", d.Dropped)
		}
		if d.Dropped[0] != "manage_channels" || d.Dropped[1] != "manage_roles" {
			t.Errorf("wrong permissions reported as dropped: %v", d.Dropped)
		}
		if len(d.Added) != 1 || d.Added[0] != "view_audit_log" {
			t.Errorf("added = %v, want [view_audit_log]", d.Added)
		}
	})

	t.Run("a superset drops nothing", func(t *testing.T) {
		current := int64(view | send)
		d := diffPermissions(current, int64(view|send|audit))
		if len(d.Dropped) != 0 {
			t.Errorf("nothing should be dropped, got %v", d.Dropped)
		}
		if len(d.Added) != 1 {
			t.Errorf("added = %v", d.Added)
		}
	})

	t.Run("an identical set changes nothing", func(t *testing.T) {
		same := int64(view | send | history)
		d := diffPermissions(same, same)
		if len(d.Dropped) != 0 || len(d.Added) != 0 {
			t.Errorf("expected no change, got +%v -%v", d.Added, d.Dropped)
		}
		var b strings.Builder
		d.render(&b)
		if !strings.Contains(b.String(), "nothing would change") {
			t.Errorf("should say nothing changes: %s", b.String())
		}
	})

	t.Run("a loss is reported before anything else", func(t *testing.T) {
		d := diffPermissions(int64(manageR|view), int64(view|audit))
		var b strings.Builder
		d.render(&b)
		out := b.String()
		warn := strings.Index(out, "WARNING")
		add := strings.Index(out, "Would add")
		if warn < 0 {
			t.Fatal("a dropped permission must produce a warning")
		}
		if add >= 0 && add < warn {
			t.Error("the warning must come before the additions")
		}
		if !strings.Contains(out, "403") {
			t.Error("the warning should say what the symptom will be")
		}
	})
}
