package main

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sort"
	"strings"
	"sync"
)

// The server requires a destructive action to be previewed before it is
// applied, which stops a one-call deletion. It does not require a *person* to
// be involved: a model can preview and then apply within the same reply, having
// convinced itself.
//
// In a conversation there is a stronger rule available, and it is the one that
// matters: a destructive action may not be applied in the same turn it was
// previewed. The preview must be shown, the person must say something, and
// only then can it be applied. The model cannot manufacture that message.
//
// Observed behaviour this defends against: asked to delete a channel, the model
// called delete_channel with confirm=true on its own initiative, in the same
// turn, without being told to.

type turnGate struct {
	mu      sync.Mutex
	pending map[string]map[string]int // channel -> fingerprint -> turn previewed
	turn    map[string]int            // channel -> current turn number
}

func newTurnGate() *turnGate {
	return &turnGate{
		pending: map[string]map[string]int{},
		turn:    map[string]int{},
	}
}

// destructiveTools are the ones that cannot be undone from chale.
var destructiveTools = map[string]bool{
	"delete_channel":     true,
	"delete_message":     true,
	"delete_role":        true,
	"remove_member_role": true,
	"kick_member":        true,
	"ban_member":         true,
}

// BeginTurn advances the conversation for a channel. Called once per incoming
// human message — which is precisely why a model cannot fake it.
func (g *turnGate) BeginTurn(channelID string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.turn[channelID]++
}

func fingerprint(tool string, args map[string]any) string {
	keys := make([]string, 0, len(args))
	for k := range args {
		if k == "dry_run" || k == "confirm" {
			continue
		}
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	b.WriteString(tool)
	for _, k := range keys {
		fmt.Fprintf(&b, "\x00%s=%v", k, args[k])
	}
	sum := sha256.Sum256([]byte(b.String()))
	return hex.EncodeToString(sum[:8])
}

// NotePreview records that an action was previewed in the current turn.
func (g *turnGate) NotePreview(channelID, tool string, args map[string]any) {
	if !destructiveTools[tool] {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.pending[channelID] == nil {
		g.pending[channelID] = map[string]int{}
	}
	g.pending[channelID][fingerprint(tool, args)] = g.turn[channelID]
}

// Allow reports whether an apply may proceed, and why not when it may not.
func (g *turnGate) Allow(channelID, tool string, args map[string]any) error {
	if !destructiveTools[tool] {
		return nil
	}
	// Only an apply is gated; a preview changes nothing.
	if v, ok := args["dry_run"].(bool); !ok || v {
		return nil
	}

	g.mu.Lock()
	defer g.mu.Unlock()

	previewedAt, ok := g.pending[channelID][fingerprint(tool, args)]
	if !ok {
		return fmt.Errorf("refused: this exact action has not been previewed. "+
			"Call %s with dry_run=true first, show the user what it would do, and wait for "+
			"their answer", tool)
	}
	if previewedAt == g.turn[channelID] {
		return fmt.Errorf("refused: %s was previewed in this same message. Show the user the "+
			"preview and wait for them to agree — you cannot approve a destructive action on "+
			"their behalf within one reply", tool)
	}
	return nil
}

// IsApply reports whether a tool call is a destructive apply rather than a
// preview, for logging.
func IsApply(tool string, args map[string]any) bool {
	if !destructiveTools[tool] {
		return false
	}
	v, ok := args["dry_run"].(bool)
	return ok && !v
}
