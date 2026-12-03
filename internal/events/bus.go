package events

import (
	"sync"
	"time"

	"github.com/jiwei/agent-sandbox/internal/model"
)

const historyLimit = 80

// Bus distributes sandbox and cluster events to WebSocket subscribers.
type Bus struct {
	mu      sync.RWMutex
	subs    map[string]map[chan model.Event]struct{}
	history map[string][]model.Event
}

// NewBus creates a new in-memory event bus.
func NewBus() *Bus {
	return &Bus{
		subs:    make(map[string]map[chan model.Event]struct{}),
		history: make(map[string][]model.Event),
	}
}

// Publish emits an event to subscribers of ev.UserID and global ("*") listeners.
func (b *Bus) Publish(ev model.Event) {
	if ev.Timestamp.IsZero() {
		ev.Timestamp = time.Now()
	}

	b.mu.Lock()
	// Keep ephemeral streaming deltas and cursor telemetry out of history so they
	// don't evict durable chat messages, tool calls, and state milestones.
	if ev.Type != "brain_delta" && ev.Type != "brain_thinking_delta" && ev.Type != "cursor_action" {
		h := append(b.history[ev.UserID], ev)
		if len(h) > historyLimit {
			h = h[len(h)-historyLimit:]
		}
		b.history[ev.UserID] = h
	}

	targets := make([]chan model.Event, 0, len(b.subs[ev.UserID])+len(b.subs["*"]))
	for ch := range b.subs[ev.UserID] {
		targets = append(targets, ch)
	}
	if ev.UserID != "*" {
		for ch := range b.subs["*"] {
			targets = append(targets, ch)
		}
	}
	b.mu.Unlock()

	for _, ch := range targets {
		select {
		case ch <- ev:
		default:
			// Drop if subscriber is too slow to avoid blocking scheduler or MCP calls.
		}
	}
}

// Subscribe returns recent history for key ("*" or a userID), an event channel, and an unsubscribe func.
func (b *Bus) Subscribe(key string) ([]model.Event, <-chan model.Event, func()) {
	ch := make(chan model.Event, 64)

	b.mu.Lock()
	if b.subs[key] == nil {
		b.subs[key] = make(map[chan model.Event]struct{})
	}
	b.subs[key][ch] = struct{}{}

	hist := make([]model.Event, len(b.history[key]))
	copy(hist, b.history[key])
	b.mu.Unlock()

	unsub := func() {
		b.mu.Lock()
		if set, ok := b.subs[key]; ok {
			delete(set, ch)
			if len(set) == 0 {
				delete(b.subs, key)
			}
		}
		b.mu.Unlock()
	}

	return hist, ch, unsub
}
