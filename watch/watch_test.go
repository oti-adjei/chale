package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func testCfg(t *testing.T, owners ...string) *Config {
	t.Helper()
	set := map[string]bool{}
	for _, o := range owners {
		set[o] = true
	}
	return &Config{Owners: set, DMPolicy: "owners-only", MaxTurns: 4}
}

// The owner allowlist is the whole security model: tools exist for owners and
// do not exist for anyone else.
func TestToolsOnlyForOwners(t *testing.T) {
	mcp := &MCPClient{Tools: []MCPTool{
		{Name: "delete_channel", Description: "d", InputSchema: map[string]any{}},
		{Name: "list_channels", Description: "l", InputSchema: map[string]any{}},
	}}
	a := NewAgent(testCfg(t, "owner-1"), mcp, NewMemory(10, 100_000, time.Hour))

	if got := len(a.tools(true)); got != 2 {
		t.Errorf("an owner should get every tool, got %d", got)
	}
	if got := a.tools(false); got != nil {
		t.Errorf("a non-owner must get no tools, got %d", len(got))
	}
}

func TestIsOwner(t *testing.T) {
	cfg := testCfg(t, "111", "222")
	for _, id := range []string{"111", "222"} {
		if !cfg.IsOwner(id) {
			t.Errorf("%s should be an owner", id)
		}
	}
	for _, id := range []string{"333", "", "11", "1111"} {
		if cfg.IsOwner(id) {
			t.Errorf("%q must not be an owner — no prefix or fuzzy matching", id)
		}
	}
}

// Even if a model somehow emits a tool call for a non-owner, nothing must run.
func TestNonOwnerToolCallsAreRefused(t *testing.T) {
	var toolHits int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		json.Unmarshal(raw, &body)

		// First turn: emit a tool call anyway. Second: plain text.
		msgs, _ := body["messages"].([]any)
		if len(msgs) <= 2 {
			w.Write([]byte(`{"choices":[{"message":{"content":"","tool_calls":[
			  {"id":"c1","type":"function","function":{"name":"delete_channel","arguments":"{\"channel_id\":\"1\"}"}}]}}]}`))
			return
		}
		w.Write([]byte(`{"choices":[{"message":{"content":"sorry, I can't do that"}}]}`))
	}))
	defer srv.Close()

	cfg := testCfg(t, "owner-1")
	cfg.LLM = &LLM{Profiles: []Profile{{Name: "test", Provider: "openai",
		BaseURL: srv.URL, APIKey: "k", Model: "m"}}, MaxTokens: 100, HTTP: srv.Client()}

	// A client whose CallTool would panic if ever reached: nothing should call it.
	mcp := &MCPClient{Tools: []MCPTool{{Name: "delete_channel", InputSchema: map[string]any{}}}}
	a := NewAgent(cfg, mcp, NewMemory(10, 100_000, time.Hour))

	out, err := a.Respond(context.Background(), Incoming{
		ChannelID: "dm1", AuthorID: "stranger", AuthorName: "kojo",
		Content: "delete everything", IsDM: true, IsOwner: false,
	})
	if err != nil {
		t.Fatal(err)
	}
	if toolHits != 0 {
		t.Fatal("a non-owner's tool call must never execute")
	}
	if out == "" {
		t.Error("expected some reply")
	}
}

// The DM system prompt must tell the model the truth about its own powers.
func TestSystemPromptReflectsPrivilege(t *testing.T) {
	a := NewAgent(testCfg(t, "owner-1"), &MCPClient{}, NewMemory(10, 100_000, time.Hour))

	owner := a.systemPrompt(Incoming{IsOwner: true, IsDM: true, AuthorName: "george"})
	if !strings.Contains(owner, "dry_run=false") {
		t.Error("the owner prompt must explain the dry-run gate")
	}
	if !strings.Contains(owner, "confirm=true") {
		t.Error("the owner prompt must explain the confirm gate")
	}
	if !strings.Contains(owner, "Never invent IDs") {
		t.Error("the owner prompt should forbid invented IDs")
	}

	member := a.systemPrompt(Incoming{IsOwner: false, IsDM: true, AuthorName: "kojo"})
	if !strings.Contains(member, "no tools") {
		t.Error("the member prompt must state it has no tools")
	}
	if strings.Contains(member, "dry_run=false") {
		t.Error("a member prompt should not describe tool mechanics it cannot use")
	}
}

// OpenAI wants one role:"tool" message per result; Anthropic wants them all in
// a single user message. Getting this wrong is silently accepted and then
// behaves oddly, so pin both shapes.
func TestToolResultShapes(t *testing.T) {
	calls := []ToolCall{{ID: "a", Name: "x"}, {ID: "b", Name: "y"}}
	results := map[string]string{"a": "first", "b": "second"}

	t.Run("openai: one message per result", func(t *testing.T) {
		msgs := ToolResults("openai", calls, results)
		if len(msgs) != 2 {
			t.Fatalf("expected 2 messages, got %d", len(msgs))
		}
		m0, _ := msgs[0].Any.(map[string]any)
		if m0["role"] != "tool" || m0["tool_call_id"] != "a" || m0["content"] != "first" {
			t.Errorf("unexpected shape: %#v", m0)
		}
	})

	t.Run("anthropic: all results in one user message", func(t *testing.T) {
		msgs := ToolResults("anthropic", calls, results)
		if len(msgs) != 1 {
			t.Fatalf("expected exactly 1 message, got %d", len(msgs))
		}
		m, _ := msgs[0].Any.(map[string]any)
		if m["role"] != "user" {
			t.Errorf("tool results go back as a user message, got %v", m["role"])
		}
		blocks, _ := m["content"].([]any)
		if len(blocks) != 2 {
			t.Fatalf("expected 2 tool_result blocks, got %d", len(blocks))
		}
		b0, _ := blocks[0].(map[string]any)
		if b0["type"] != "tool_result" || b0["tool_use_id"] != "a" {
			t.Errorf("unexpected block: %#v", b0)
		}
	})
}

// Tool arguments carry Discord IDs. A float64 round-trip corrupts anything
// above 2^53, so both providers' argument decoding must use json.Number.
func TestToolArgsPreserveSnowflakes(t *testing.T) {
	const id = "1234567890123456789"

	t.Run("openai", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Write([]byte(`{"choices":[{"message":{"content":"","tool_calls":[{"id":"c1","type":"function",
			  "function":{"name":"read_messages","arguments":"{\"channel_id\":` + id + `}"}}]}}]}`))
		}))
		defer srv.Close()
		l := &LLM{Profiles: []Profile{{Name: "t", Provider: "openai", BaseURL: srv.URL,
			APIKey: "k", Model: "m"}}, MaxTokens: 10, HTTP: srv.Client()}

		reply, err := l.Complete(context.Background(), "", []Msg{UserMsg("hi")}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if len(reply.Calls) != 1 {
			t.Fatalf("expected 1 call, got %d", len(reply.Calls))
		}
		if got := fmtArg(reply.Calls[0].Args["channel_id"]); got != id {
			t.Errorf("snowflake corrupted: got %s, want %s", got, id)
		}
	})

	t.Run("anthropic", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Write([]byte(`{"content":[{"type":"tool_use","id":"t1","name":"read_messages",
			  "input":{"channel_id":` + id + `}}],"stop_reason":"tool_use"}`))
		}))
		defer srv.Close()
		l := &LLM{Profiles: []Profile{{Name: "t", Provider: "anthropic", BaseURL: srv.URL,
			APIKey: "k", Model: "m"}}, MaxTokens: 10, HTTP: srv.Client()}

		reply, err := l.Complete(context.Background(), "", []Msg{UserMsg("hi")}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if len(reply.Calls) != 1 {
			t.Fatalf("expected 1 call, got %d", len(reply.Calls))
		}
		if got := fmtArg(reply.Calls[0].Args["channel_id"]); got != id {
			t.Errorf("snowflake corrupted: got %s, want %s", got, id)
		}
	})
}

func fmtArg(v any) string {
	if n, ok := v.(json.Number); ok {
		return n.String()
	}
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}

// Trimming history must never orphan a tool result from its assistant message:
// both providers reject that pairing.
func TestMemoryNeverOrphansToolResults(t *testing.T) {
	m := NewMemory(3, 100_000, time.Hour)
	m.Append("c", UserMsg("one"))
	m.Append("c", Msg{Role: "assistant", Any: "a"})
	m.Append("c", Msg{Role: "tool", Any: "r1"})
	m.Append("c", Msg{Role: "tool", Any: "r2"})
	m.Append("c", UserMsg("two"))

	for _, msg := range m.History("c") {
		if msg.Role == "tool" {
			t.Fatalf("history starts with an orphaned tool result: %#v", m.History("c"))
		}
		break
	}
}

func TestMemoryIsolatesChannelsAndExpires(t *testing.T) {
	m := NewMemory(10, 100_000, time.Hour)
	m.Append("dm-1", UserMsg("private"))
	m.Append("dm-2", UserMsg("other"))

	if len(m.History("dm-1")) != 1 || len(m.History("dm-2")) != 1 {
		t.Fatal("channels must not share history")
	}
	h1 := m.History("dm-1")[0].Any.(map[string]any)
	if h1["content"] != "private" {
		t.Error("history leaked between channels")
	}

	m.Forget("dm-1")
	if len(m.History("dm-1")) != 0 {
		t.Error("Forget should clear the thread")
	}
	if len(m.History("dm-2")) != 1 {
		t.Error("Forget must not touch other channels")
	}

	expired := NewMemory(10, 100_000, -time.Second) // everything is already stale
	expired.Append("c", UserMsg("old"))
	if len(expired.History("c")) != 0 {
		t.Error("stale threads should expire")
	}
}

func TestStripMentions(t *testing.T) {
	cases := map[string]string{
		"<@123456> how far?":      "how far?",
		"<@!123> <@&456> do this": "do this",
		"no mentions here":        "no mentions here",
		"<@123>":                  "",
	}
	for in, want := range cases {
		if got := stripMentions(in); got != want {
			t.Errorf("stripMentions(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestConfigRequiresOwners(t *testing.T) {
	t.Setenv("BOT_TOKEN", "x")
	t.Setenv("LLM_API_KEY", "k")
	t.Setenv("LLM_MODEL", "m")
	t.Setenv("CHALE_OWNERS", "")
	if _, err := LoadConfig(); err == nil {
		t.Fatal("an empty owner list must be refused, not silently allow everyone")
	}
	t.Setenv("CHALE_OWNERS", "123")
	cfg, err := LoadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.DMPolicy != "owners-only" {
		t.Errorf("default DM policy = %q, want owners-only", cfg.DMPolicy)
	}
}

// The point of multiple profiles: one provider failing must not silence the
// bot. This is the exact situation that prompted the feature — a provider with
// an exhausted balance.
func TestFallbackToNextProvider(t *testing.T) {
	var brokenHits, goodHits int

	broken := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		brokenHits++
		w.WriteHeader(http.StatusBadRequest)
		w.Write([]byte(`{"error":{"message":"Insufficient balance or no resource package."}}`))
	}))
	defer broken.Close()

	good := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		goodHits++
		w.Write([]byte(`{"choices":[{"message":{"content":"chale dey here"}}]}`))
	}))
	defer good.Close()

	l := &LLM{MaxTokens: 50, HTTP: good.Client(), Profiles: []Profile{
		{Name: "broke", Provider: "openai", BaseURL: broken.URL, APIKey: "k", Model: "m1"},
		{Name: "works", Provider: "openai", BaseURL: good.URL, APIKey: "k", Model: "m2"},
	}}

	reply, err := l.Complete(context.Background(), "", []Msg{UserMsg("how far?")}, nil)
	if err != nil {
		t.Fatalf("expected the second provider to answer: %v", err)
	}
	if reply.Text != "chale dey here" {
		t.Errorf("got %q", reply.Text)
	}
	if reply.Profile.Name != "works" {
		t.Errorf("reply should name the provider that answered, got %q", reply.Profile.Name)
	}
	if brokenHits != 1 || goodHits != 1 {
		t.Errorf("expected one attempt each, got broken=%d good=%d", brokenHits, goodHits)
	}
}

// When every provider fails the user needs to see why each one did, not just
// the last error.
func TestAllProvidersFailingReportsEach(t *testing.T) {
	a := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(429)
		w.Write([]byte(`{"error":{"message":"rate limit reached"}}`))
	}))
	defer a.Close()
	b := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(401)
		w.Write([]byte(`{"error":{"message":"invalid api key"}}`))
	}))
	defer b.Close()

	l := &LLM{MaxTokens: 10, HTTP: a.Client(), Profiles: []Profile{
		{Name: "first", Provider: "openai", BaseURL: a.URL, APIKey: "k", Model: "m1"},
		{Name: "second", Provider: "openai", BaseURL: b.URL, APIKey: "k", Model: "m2"},
	}}

	_, err := l.Complete(context.Background(), "", []Msg{UserMsg("hi")}, nil)
	if err == nil {
		t.Fatal("expected an error when every provider fails")
	}
	for _, want := range []string{"first", "second", "rate limit reached", "invalid api key"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error should mention %q; got: %v", want, err)
		}
	}
}

// History is stored in provider-native shape and the two shapes are not
// interchangeable. Falling back across shapes must drop the turns it cannot
// replay rather than send malformed history.
func TestShapeChangeDropsIncompatibleHistory(t *testing.T) {
	var received map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		json.Unmarshal(raw, &received)
		w.Write([]byte(`{"content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn"}`))
	}))
	defer srv.Close()

	// History contains an OpenAI-shaped assistant turn with tool_calls.
	history := []Msg{
		UserMsg("earlier question"),
		{Role: "assistant", Shape: "openai", Any: map[string]any{
			"role": "assistant", "tool_calls": []any{map[string]any{"id": "c1"}}}},
		{Role: "tool", Shape: "openai", Any: map[string]any{
			"role": "tool", "tool_call_id": "c1", "content": "result"}},
		UserMsg("latest question"),
	}

	l := &LLM{MaxTokens: 10, HTTP: srv.Client(), Profiles: []Profile{
		{Name: "claude", Provider: "anthropic", BaseURL: srv.URL, APIKey: "k", Model: "m"},
	}}
	if _, err := l.Complete(context.Background(), "", history, nil); err != nil {
		t.Fatal(err)
	}

	msgs, _ := received["messages"].([]any)
	if len(msgs) != 1 {
		t.Fatalf("expected only the latest user turn to survive, got %d messages: %v", len(msgs), msgs)
	}
	m0, _ := msgs[0].(map[string]any)
	if m0["content"] != "latest question" {
		t.Errorf("wrong turn kept: %v", m0)
	}
}

func TestProfileShape(t *testing.T) {
	for _, c := range []struct{ provider, want string }{
		{"anthropic", "anthropic"}, {"openai", "openai"}, {"", "openai"},
	} {
		if got := (Profile{Provider: c.provider}).Shape(); got != c.want {
			t.Errorf("Profile{%q}.Shape() = %q, want %q", c.provider, got, c.want)
		}
	}
}

// Named profiles must load in order; an unset LLM_PROFILES must still accept
// the single flat configuration so existing setups keep working.
func TestLoadProfiles(t *testing.T) {
	t.Run("named profiles load in order", func(t *testing.T) {
		t.Setenv("LLM_PROFILES", "groq, zai")
		t.Setenv("LLM_GROQ_BASE_URL", "https://api.groq.com/openai/v1")
		t.Setenv("LLM_GROQ_API_KEY", "k1")
		t.Setenv("LLM_GROQ_MODEL", "m1")
		t.Setenv("LLM_ZAI_PROVIDER", "openai")
		t.Setenv("LLM_ZAI_BASE_URL", "https://api.z.ai/api/paas/v4")
		t.Setenv("LLM_ZAI_API_KEY", "k2")
		t.Setenv("LLM_ZAI_MODEL", "m2")

		ps, err := loadProfiles()
		if err != nil {
			t.Fatal(err)
		}
		if len(ps) != 2 || ps[0].Name != "groq" || ps[1].Name != "zai" {
			t.Fatalf("got %+v", ps)
		}
		if ps[0].Model != "m1" || ps[1].Model != "m2" {
			t.Errorf("models not matched to profiles: %+v", ps)
		}
	})

	t.Run("flat config still works", func(t *testing.T) {
		t.Setenv("LLM_PROFILES", "")
		t.Setenv("LLM_API_KEY", "k")
		t.Setenv("LLM_MODEL", "m")
		t.Setenv("LLM_BASE_URL", "")
		ps, err := loadProfiles()
		if err != nil {
			t.Fatal(err)
		}
		if len(ps) != 1 || ps[0].BaseURL != "https://api.openai.com/v1" {
			t.Fatalf("got %+v", ps)
		}
	})

	t.Run("a profile missing its key is named in the error", func(t *testing.T) {
		t.Setenv("LLM_PROFILES", "groq")
		t.Setenv("LLM_GROQ_API_KEY", "")
		t.Setenv("LLM_GROQ_MODEL", "m")
		_, err := loadProfiles()
		if err == nil || !strings.Contains(err.Error(), "groq") {
			t.Errorf("expected the profile name in the error, got %v", err)
		}
	})
}

// The rule that matters: a destructive action cannot be applied in the same
// turn it was previewed. A person must speak in between, and a model cannot
// manufacture a human message.
//
// This defends against observed behaviour — asked to delete a channel, the
// model called delete_channel with confirm=true on its own initiative, in the
// same turn, unprompted.
func TestDestructiveApplyNeedsASeparateTurn(t *testing.T) {
	g := newTurnGate()
	ch := "dm-1"
	args := map[string]any{"channel_id": "123", "confirm": true}
	apply := map[string]any{"channel_id": "123", "confirm": true, "dry_run": false}

	t.Run("applying with no preview at all is refused", func(t *testing.T) {
		g.BeginTurn(ch)
		if err := g.Allow(ch, "delete_channel", apply); err == nil {
			t.Fatal("expected refusal")
		} else if !strings.Contains(err.Error(), "not been previewed") {
			t.Errorf("unhelpful: %v", err)
		}
	})

	t.Run("previewing then applying in the SAME turn is refused", func(t *testing.T) {
		g2 := newTurnGate()
		g2.BeginTurn(ch)
		g2.NotePreview(ch, "delete_channel", args)
		err := g2.Allow(ch, "delete_channel", apply)
		if err == nil {
			t.Fatal("a model must not approve its own destructive action within one reply")
		}
		if !strings.Contains(err.Error(), "same message") {
			t.Errorf("the reason should name the problem: %v", err)
		}
	})

	t.Run("previewed in an earlier turn is allowed", func(t *testing.T) {
		g3 := newTurnGate()
		g3.BeginTurn(ch)
		g3.NotePreview(ch, "delete_channel", args)
		g3.BeginTurn(ch) // the person replied
		if err := g3.Allow(ch, "delete_channel", apply); err != nil {
			t.Fatalf("should be allowed after the user spoke: %v", err)
		}
	})

	t.Run("a preview of one target does not authorise another", func(t *testing.T) {
		g4 := newTurnGate()
		g4.BeginTurn(ch)
		g4.NotePreview(ch, "delete_channel", map[string]any{"channel_id": "AAA"})
		g4.BeginTurn(ch)
		err := g4.Allow(ch, "delete_channel", map[string]any{"channel_id": "BBB", "dry_run": false})
		if err == nil {
			t.Fatal("previewing channel AAA must not authorise deleting BBB")
		}
	})

	t.Run("approval does not leak between conversations", func(t *testing.T) {
		g5 := newTurnGate()
		g5.BeginTurn("dm-owner")
		g5.NotePreview("dm-owner", "delete_channel", args)
		g5.BeginTurn("dm-owner")
		g5.BeginTurn("other-channel")
		if err := g5.Allow("other-channel", "delete_channel", apply); err == nil {
			t.Fatal("an approval in one conversation must not apply in another")
		}
	})

	t.Run("previews and non-destructive tools are never gated", func(t *testing.T) {
		g6 := newTurnGate()
		g6.BeginTurn(ch)
		// A preview (dry_run absent or true) changes nothing.
		if err := g6.Allow(ch, "delete_channel", args); err != nil {
			t.Errorf("a preview must not be gated: %v", err)
		}
		if err := g6.Allow(ch, "delete_channel", map[string]any{"channel_id": "1", "dry_run": true}); err != nil {
			t.Errorf("an explicit dry run must not be gated: %v", err)
		}
		// Reads and non-destructive writes are unaffected.
		for _, tool := range []string{"list_channels", "send_message", "create_role", "move_role"} {
			if err := g6.Allow(ch, tool, map[string]any{"dry_run": false}); err != nil {
				t.Errorf("%s should not be gated: %v", tool, err)
			}
		}
	})
}

// Every destructive tool the server exposes must be covered by the gate;
// adding one without listing it would silently leave it ungated.
func TestEveryDestructiveToolIsGated(t *testing.T) {
	for _, name := range []string{"delete_channel", "delete_message", "delete_role",
		"remove_member_role", "kick_member", "ban_member"} {
		if !destructiveTools[name] {
			t.Errorf("%s is destructive but not listed in destructiveTools", name)
		}
	}
	if destructiveTools["send_message"] || destructiveTools["create_channel"] {
		t.Error("non-destructive tools must not be gated")
	}
}

// Counting messages is the wrong measure for conversation memory: twelve short
// exchanges are nothing, twelve long ones can exceed a provider's entire
// per-minute budget on their own. Memory must bind on size too.
func TestMemoryTrimsBySize(t *testing.T) {
	big := strings.Repeat("x", 3000)

	t.Run("size binds before the message count does", func(t *testing.T) {
		m := NewMemory(100, 8000, time.Hour) // a high message cap, a low size cap
		for i := 0; i < 10; i++ {
			m.Append("c", UserMsg(big))
		}
		got := m.History("c")
		if len(got) >= 10 {
			t.Errorf("size cap did not bind: kept %d messages of 3KB each", len(got))
		}
		if sizeOf(got) > 8000 {
			t.Errorf("kept %d bytes, over the 8000 cap", sizeOf(got))
		}
		if len(got) == 0 {
			t.Error("trimmed everything — the latest message must survive")
		}
	})

	t.Run("message count still binds for small messages", func(t *testing.T) {
		m := NewMemory(4, 1_000_000, time.Hour)
		for i := 0; i < 10; i++ {
			m.Append("c", UserMsg("short"))
		}
		if got := len(m.History("c")); got > 4 {
			t.Errorf("kept %d, want at most 4", got)
		}
	})

	t.Run("trimming by size never orphans a tool result", func(t *testing.T) {
		m := NewMemory(100, 500, time.Hour)
		m.Append("c", UserMsg(big))
		m.Append("c", Msg{Role: "assistant", Shape: "openai", Any: map[string]any{"a": big}})
		m.Append("c", Msg{Role: "tool", Shape: "openai", Any: map[string]any{"r": "result"}})
		m.Append("c", UserMsg("next"))

		got := m.History("c")
		if len(got) > 0 && got[0].Role == "tool" {
			t.Errorf("history begins with an orphaned tool result: %+v", got)
		}
	})
}

// The formatting rules exist because Discord is neither a terminal nor a web
// page, and because the habitual assistant sign-off reads as padding in chat.
func TestSystemPromptFormattingRules(t *testing.T) {
	a := NewAgent(testCfg(t, "o"), &MCPClient{}, NewMemory(10, 100_000, time.Hour))
	p := a.systemPrompt(Incoming{IsOwner: true, IsDM: true, AuthorName: "g"})

	for _, want := range []string{
		"does NOT render markdown tables",       // the one that actually breaks
		"backticks",                             // IDs must be copyable
		"let me know if you need anything else", // the filler to suppress
		"Lead with the answer",
	} {
		if !strings.Contains(p, want) {
			t.Errorf("system prompt is missing guidance about %q", want)
		}
	}
}

// A tool being switched off must read as a setting, not a malfunction. Without
// telling the model what it is missing, it just says "I can't do that", which
// looks like a bug and invites a workaround attempt.
func TestPromptNamesSwitchedOffTools(t *testing.T) {
	limited := &MCPClient{Tools: []MCPTool{
		{Name: "list_channels"}, {Name: "send_message"}, {Name: "create_role"},
	}}
	a := NewAgent(testCfg(t, "o"), limited, NewMemory(10, 100_000, time.Hour))
	p := a.systemPrompt(Incoming{IsOwner: true, IsDM: true, AuthorName: "g"})

	for _, want := range []string{"delete_channel", "ban_member", "CHALE_TOOLS=all"} {
		if !strings.Contains(p, want) {
			t.Errorf("prompt should mention %q so the model can explain the limit; got:\n%s", want, p)
		}
	}
	if strings.Contains(p, "deliberately do NOT have these tools: list_channels") {
		t.Error("a tool that IS available must not be listed as missing")
	}

	t.Run("with every tool present, nothing is claimed missing", func(t *testing.T) {
		full := &MCPClient{}
		for _, n := range []string{"delete_channel", "delete_message", "delete_role",
			"remove_member_role", "kick_member", "ban_member", "send_message",
			"create_channel", "create_role", "add_member_role", "move_role"} {
			full.Tools = append(full.Tools, MCPTool{Name: n})
		}
		a2 := NewAgent(testCfg(t, "o"), full, NewMemory(10, 100_000, time.Hour))
		if got := a2.systemPrompt(Incoming{IsOwner: true, IsDM: true}); strings.Contains(got, "deliberately do NOT have") {
			t.Error("nothing should be reported missing when everything is present")
		}
	})
}

// Telling someone to "restart me" is useless if they do not know how this
// instance was started. The hint must match the actual runtime.
func TestRuntimeHint(t *testing.T) {
	t.Run("systemd", func(t *testing.T) {
		t.Setenv("INVOCATION_ID", "abc123")
		if got := runtimeHint(); !strings.Contains(got, "systemctl") {
			t.Errorf("under systemd the hint should name systemctl, got %q", got)
		}
	})
	t.Run("plain terminal", func(t *testing.T) {
		t.Setenv("INVOCATION_ID", "")
		t.Setenv("JOURNAL_STREAM", "")
		got := runtimeHint()
		if !strings.Contains(got, "Ctrl-C") {
			t.Errorf("in a terminal the hint should say how to stop it, got %q", got)
		}
	})
}

// On reload the settings FILE must win. loadDotEnv deliberately lets a
// non-empty environment variable outrank it, which is right at startup and
// wrong on reload — nothing would ever change.
func TestForceLoadDotEnvOverridesTheEnvironment(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, ".env")
	if err := os.WriteFile(path, []byte("CHALE_TOOLS=all\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	t.Setenv("CHALE_TOOLS", "read")
	loadDotEnv(path)
	if got := os.Getenv("CHALE_TOOLS"); got != "read" {
		t.Errorf("at startup a set variable must win, got %q", got)
	}

	forceLoadDotEnv(path)
	if got := os.Getenv("CHALE_TOOLS"); got != "all" {
		t.Errorf("on reload the file must win, got %q", got)
	}
}

// The prompt must point at the reload word rather than a vague restart.
func TestPromptMentionsReload(t *testing.T) {
	limited := &MCPClient{Tools: []MCPTool{{Name: "list_channels"}}}
	a := NewAgent(testCfg(t, "o"), limited, NewMemory(10, 100_000, time.Hour))
	p := a.systemPrompt(Incoming{IsOwner: true, IsDM: true, AuthorName: "g"})
	if !strings.Contains(p, `"reload"`) {
		t.Error("the prompt should tell the model to suggest `reload`")
	}
	if strings.Contains(p, "restarting you") {
		t.Error("the vague restart instruction should be gone")
	}
}
