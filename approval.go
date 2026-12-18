package main

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sort"
	"strings"
	"sync"
)

// Destructive actions must be previewed before they can be applied.
//
// A dry-run default and a `confirm` flag are not a rule — they are a default
// and an instruction, and a model will set `confirm` on its own judgement.
// Observed: asked to delete a channel, the model issued
// delete_channel(channel_id=…, confirm=true) unprompted. Only `dry_run`
// defaulting to true prevented the deletion; had it set both flags in one call
// the channel would have been gone.
//
// So the server now requires that the exact same action was previewed earlier
// in this session before it will apply it. A model cannot destroy anything in
// a single call, whatever flags it sets.
//
// This applies to `chale serve`, where a model drives the tools. It does not
// apply to `chale call`, where each invocation is a separate process and the
// human typed the command themselves — that IS the confirmation.

var (
	previewMu      sync.Mutex
	previewed      = map[string]bool{}
	requirePreview bool // set true by `serve`
)

// actionFingerprint identifies an action independently of its gate flags, so a
// preview of "delete channel A" cannot authorise "delete channel B".
func actionFingerprint(tool string, args map[string]any) string {
	keys := make([]string, 0, len(args))
	for k := range args {
		switch k {
		case "dry_run", "confirm":
			continue // the gates themselves are not part of the identity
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

// recordPreview notes that an action was previewed.
func recordPreview(tool string, args map[string]any) {
	previewMu.Lock()
	defer previewMu.Unlock()
	previewed[actionFingerprint(tool, args)] = true
}

// previewRequired reports whether applying this action must be refused because
// it was never previewed.
func previewRequired(tool string, args map[string]any) bool {
	if !requirePreview {
		return false
	}
	previewMu.Lock()
	defer previewMu.Unlock()
	return !previewed[actionFingerprint(tool, args)]
}

// needsPriorPreview wraps a destructive handler's gate checks.
func needsPriorPreview(tool string, args map[string]any) error {
	if !previewRequired(tool, args) {
		return nil
	}
	return fmt.Errorf("refused: %s has not been previewed. Call it first with dry_run=true "+
		"(the default) to see exactly what would happen, show that to the user, and apply it "+
		"only after they agree. A destructive action cannot be applied in a single call",
		tool)
}
