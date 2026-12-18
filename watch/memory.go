package main

import (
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
	ttl      time.Duration
}

type thread struct {
	msgs []Msg
	seen time.Time
}

func NewMemory(maxTurns int, ttl time.Duration) *Memory {
	return &Memory{threads: map[string]*thread{}, maxTurns: maxTurns, ttl: ttl}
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
	if len(t.msgs) > m.maxTurns {
		cut := len(t.msgs) - m.maxTurns
		for cut < len(t.msgs) && t.msgs[cut].Role == "tool" {
			cut++
		}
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
