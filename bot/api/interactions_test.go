package handler

import (
	"crypto/ed25519"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func signed(t *testing.T, priv ed25519.PrivateKey, body string) *http.Request {
	t.Helper()
	ts := "1700000000"
	sig := hex.EncodeToString(ed25519.Sign(priv, append([]byte(ts), body...)))
	r := httptest.NewRequest(http.MethodPost, "/api/interactions", strings.NewReader(body))
	r.Header.Set("X-Signature-Ed25519", sig)
	r.Header.Set("X-Signature-Timestamp", ts)
	return r
}

func keypair(t *testing.T) (string, ed25519.PrivateKey) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(pub), priv
}

// Discord validates a new endpoint by sending a signed PING and expecting PONG,
// and by sending bad signatures expecting 401. Both must hold or the endpoint
// cannot be registered at all.
func TestPingPong(t *testing.T) {
	pub, priv := keypair(t)
	t.Setenv("DISCORD_PUBLIC_KEY", pub)

	w := httptest.NewRecorder()
	Handler(w, signed(t, priv, `{"type":1}`))

	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", w.Code)
	}
	var out map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out["type"] != float64(1) {
		t.Fatalf("expected a PONG (type 1), got %v", out["type"])
	}
}

func TestRejectsBadSignature(t *testing.T) {
	pub, _ := keypair(t)
	_, other := keypair(t) // signs with a key Discord does not know
	t.Setenv("DISCORD_PUBLIC_KEY", pub)

	w := httptest.NewRecorder()
	Handler(w, signed(t, other, `{"type":1}`))

	if w.Code != http.StatusUnauthorized {
		t.Fatalf("an unsigned request must get 401, got %d", w.Code)
	}
}

func TestRejectsUnsignedRequest(t *testing.T) {
	pub, _ := keypair(t)
	t.Setenv("DISCORD_PUBLIC_KEY", pub)

	r := httptest.NewRequest(http.MethodPost, "/api/interactions", strings.NewReader(`{"type":1}`))
	w := httptest.NewRecorder()
	Handler(w, r) // no signature headers at all

	if w.Code != http.StatusUnauthorized {
		t.Fatalf("a request with no signature must get 401, got %d", w.Code)
	}
}

// A missing public key must fail closed, not fall open.
func TestUnconfiguredFailsClosed(t *testing.T) {
	t.Setenv("DISCORD_PUBLIC_KEY", "")
	_, priv := keypair(t)

	w := httptest.NewRecorder()
	Handler(w, signed(t, priv, `{"type":1}`))

	if w.Code == http.StatusOK {
		t.Fatal("an unconfigured endpoint must not accept interactions")
	}
}

func TestGETIsRejected(t *testing.T) {
	w := httptest.NewRecorder()
	Handler(w, httptest.NewRequest(http.MethodGet, "/api/interactions", nil))
	if w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405, got %d", w.Code)
	}
}

// DM vs guild decides whether server-reading tools exist at all. chale's token
// can reach channels the asker cannot, so this distinction is a security
// boundary, not a cosmetic one.
func TestDMDetectionAndScoping(t *testing.T) {
	dm := &interaction{}
	dm.User.Username = "kojo"
	guild := &interaction{GuildID: "820144"}
	guild.Member.User.Username = "ama"

	if !dm.isDM() {
		t.Error("an interaction with no guild_id is a DM")
	}
	if guild.isDM() {
		t.Error("an interaction with a guild_id is not a DM")
	}
	if dm.who() != "kojo" {
		t.Errorf("DM asker should come from user, got %q", dm.who())
	}
	if guild.who() != "ama" {
		t.Errorf("guild asker should come from member.user, got %q", guild.who())
	}

	// The DM prompt must tell the model it cannot see channels, so it declines
	// rather than inventing contents.
	p := systemPrompt(dm)
	if !strings.Contains(p, "cannot see any server channels") {
		t.Error("the DM system prompt must state that no channels are visible")
	}
	if strings.Contains(systemPrompt(guild), "cannot see any server channels") {
		t.Error("the in-server prompt should not claim channels are invisible")
	}
}

// catchup must refuse in a DM before it ever reaches the Discord API.
func TestCatchupRefusedInDM(t *testing.T) {
	t.Setenv("LLM_API_KEY", "x")
	t.Setenv("LLM_MODEL", "test-model")

	in := &interaction{}
	in.Data.Name = "chale"
	in.Data.Options = []struct {
		Name    string          `json:"name"`
		Value   json.RawMessage `json:"value"`
		Options []struct {
			Name  string          `json:"name"`
			Value json.RawMessage `json:"value"`
		} `json:"options"`
	}{{Name: "catchup", Options: []struct {
		Name  string          `json:"name"`
		Value json.RawMessage `json:"value"`
	}{{Name: "ignored"}}}}

	out, err := answer(t.Context(), in)
	if err != nil {
		t.Fatalf("expected a polite refusal, got error: %v", err)
	}
	if !strings.Contains(out, "only works inside a server channel") {
		t.Fatalf("expected a DM refusal, got %q", out)
	}
}

// Option parsing must reach into subcommands, which is where Discord puts them.
func TestOptionParsing(t *testing.T) {
	var in interaction
	payload := `{"data":{"name":"chale","options":[{"name":"ask","options":[
	  {"name":"message","value":"how far?"}]}]}}`
	if err := json.Unmarshal([]byte(payload), &in); err != nil {
		t.Fatal(err)
	}
	if got := in.subcommand(); got != "ask" {
		t.Errorf("subcommand = %q, want ask", got)
	}
	if got := in.option("message"); got != "how far?" {
		t.Errorf("option = %q, want \"how far?\"", got)
	}
	if got := in.option("nope"); got != "" {
		t.Errorf("missing option should be empty, got %q", got)
	}
}
