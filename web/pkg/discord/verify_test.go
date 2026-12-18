package discord

import (
	"crypto/ed25519"
	"encoding/hex"
	"testing"
)

// Discord probes a new endpoint with invalid signatures and will not accept it
// unless those are rejected. These tests pin that behaviour.
func TestVerify(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	pubHex := hex.EncodeToString(pub)
	body := []byte(`{"type":1}`)
	ts := "1700000000"
	good := hex.EncodeToString(ed25519.Sign(priv, append([]byte(ts), body...)))

	t.Run("valid signature passes", func(t *testing.T) {
		if err := Verify(pubHex, good, ts, body); err != nil {
			t.Fatalf("expected success, got %v", err)
		}
	})

	t.Run("tampered body fails", func(t *testing.T) {
		if err := Verify(pubHex, good, ts, []byte(`{"type":2}`)); err == nil {
			t.Fatal("a modified body must not verify")
		}
	})

	t.Run("replayed with a different timestamp fails", func(t *testing.T) {
		if err := Verify(pubHex, good, "1700000001", body); err == nil {
			t.Fatal("the timestamp is signed; changing it must not verify")
		}
	})

	t.Run("wrong key fails", func(t *testing.T) {
		other, _, _ := ed25519.GenerateKey(nil)
		if err := Verify(hex.EncodeToString(other), good, ts, body); err == nil {
			t.Fatal("a signature from another key must not verify")
		}
	})

	t.Run("garbage signature fails without panicking", func(t *testing.T) {
		for _, bad := range []string{"", "zz", "abcd", hex.EncodeToString(make([]byte, 64))} {
			if err := Verify(pubHex, bad, ts, body); err == nil {
				t.Errorf("signature %q must not verify", bad)
			}
		}
	})

	t.Run("malformed public key is reported clearly", func(t *testing.T) {
		err := Verify("not-hex", good, ts, body)
		if err == nil {
			t.Fatal("expected an error")
		}
		if err == ErrBadSignature {
			t.Error("a bad config key should not look like a bad signature")
		}
	})
}
