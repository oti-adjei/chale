// Package discord handles Discord's interaction webhook contract.
package discord

import (
	"crypto/ed25519"
	"encoding/hex"
	"errors"
)

// Interaction type values Discord sends.
const (
	TypePing               = 1
	TypeApplicationCommand = 2
	TypeMessageComponent   = 3
	TypeAutocomplete       = 4
	TypeModalSubmit        = 5
)

// Response type values chale sends back.
const (
	RespPong            = 1
	RespMessage         = 4
	RespDeferredMessage = 5 // "thinking…", reply follows via a webhook edit
)

var ErrBadSignature = errors.New("signature verification failed")

// Verify checks an interaction request's Ed25519 signature.
//
// Discord signs timestamp+body with its application key and REQUIRES that
// unsigned requests be rejected with 401 — it probes the endpoint with
// deliberately invalid signatures when you save the URL, and refuses to accept
// the endpoint if those are not rejected. It is also the only thing standing
// between the endpoint and anyone who learns its URL.
func Verify(publicKeyHex, signatureHex, timestamp string, body []byte) error {
	pub, err := hex.DecodeString(publicKeyHex)
	if err != nil || len(pub) != ed25519.PublicKeySize {
		return errors.New("DISCORD_PUBLIC_KEY is not a valid hex-encoded Ed25519 key")
	}
	sig, err := hex.DecodeString(signatureHex)
	if err != nil || len(sig) != ed25519.SignatureSize {
		return ErrBadSignature
	}
	signed := make([]byte, 0, len(timestamp)+len(body))
	signed = append(signed, timestamp...)
	signed = append(signed, body...)

	if !ed25519.Verify(ed25519.PublicKey(pub), signed, sig) {
		return ErrBadSignature
	}
	return nil
}
