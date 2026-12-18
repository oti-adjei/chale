package main

import (
	"encoding/json"
	"sync"
	"time"
)

// Memory keeps a bounded, expiring conversation per Discord channel, so a DM
// reads as a thread rather than a series of unrelated messages.
//
// Deliberately in-process: conversation context is cheap to lose (the next
// message just starts fresh) and not worth a database. A restart forgets, which
// is the correct tradeoff for something you also want to be easy to self-host.
type Memory struct {
	mu       sync.Mutex
	threads  map[string]*thread
	maxTurns int
	maxChars int
	ttl      time.Duration
}

type thread struct {
	msgs []Msg
	seen time.Time
}

func NewMemory(maxTurns, maxChars int, ttl time.Duration) *Memory {
	return &Memory{threads: map[string]*thread{}, maxTurns: maxTurns,
		maxChars: maxChars, ttl: ttl}
}

// sizeOf estimates a thread's cost. Rendering to JSON is what actually gets
// sent, so it is the honest measure.
func sizeOf(msgs []Msg) int {
	n := 0
	for _, m := range msgs {
		if b, err := json.Marshal(m.Any); err == nil {
			n += len(b)
		}
	}
	return n
}

// History returns the remembered messages for a channel.
func (m *Memory) History(channelID string) []Msg {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.expire()
	t := m.threads[channelID]
	if t == nil {
		return nil
	}
	out := make([]Msg, len(t.msgs))
	copy(out, t.msgs)
	return out
}

// Append adds messages and trims the thread to its cap.
func (m *Memory) Append(channelID string, msgs ...Msg) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.expire()

	t := m.threads[channelID]
	if t == nil {
		t = &thread{}
		m.threads[channelID] = t
	}
	t.msgs = append(t.msgs, msgs...)
	t.seen = time.Now()

	// Trim from the front, but never leave a tool result whose originating
	// assistant message has been dropped — both providers reject that.
	// Trim by message count AND by size. Counting messages alone is the wrong
	// measure: twelve short exchanges are nothing, twelve long ones can exceed
	// a provider's whole per-minute budget on their own.
	cut := 0
	if len(t.msgs) > m.maxTurns {
		cut = len(t.msgs) - m.maxTurns
	}
	for m.maxChars > 0 && cut < len(t.msgs) && sizeOf(t.msgs[cut:]) > m.maxChars {
		cut++
	}
	// Never leave a tool result whose originating assistant message was
	// dropped — both providers reject that pairing.
	for cut < len(t.msgs) && t.msgs[cut].Role == "tool" {
		cut++
	}
	if cut > 0 {
		t.msgs = append([]Msg(nil), t.msgs[cut:]...)
	}
}

// Forget drops a channel's history.
func (m *Memory) Forget(channelID string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.threads, channelID)
}

func (m *Memory) expire() {
	cutoff := time.Now().Add(-m.ttl)
	for id, t := range m.threads {
		if t.seen.Before(cutoff) {
			delete(m.threads, id)
		}
	}
}
