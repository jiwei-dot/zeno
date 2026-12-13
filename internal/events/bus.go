package events

import (
	"sync"
	"time"
)

// Event represents a real-time update pushed to a user's connected browser clients.
type Event struct {
	Type      string    `json:"type"`
	UserID    string    `json:"user_id"`
	ThreadID  string    `json:"thread_id,omitempty"`
	TurnID    string    `json:"turn_id,omitempty"`
	Timestamp time.Time `json:"timestamp"`
	Payload   any       `json:"payload,omitempty"`
}

type subscriber struct {
	id uint64
	ch chan Event
}

// Bus provides per-user non-blocking event broadcasting over WebSockets.
type Bus struct {
	mu     sync.RWMutex
	nextID uint64
	subs   map[string]map[uint64]subscriber
}

func NewBus() *Bus {
	return &Bus{
		subs: make(map[string]map[uint64]subscriber),
	}
}

// Subscribe registers a listener for events scoped to userID.
func (b *Bus) Subscribe(userID string) (<-chan Event, func()) {
	b.mu.Lock()
	b.nextID++
	id := b.nextID
	ch := make(chan Event, 256)
	if b.subs[userID] == nil {
		b.subs[userID] = make(map[uint64]subscriber)
	}
	b.subs[userID][id] = subscriber{id: id, ch: ch}
	b.mu.Unlock()

	cancel := func() {
		b.mu.Lock()
		defer b.mu.Unlock()
		if group := b.subs[userID]; group != nil {
			if sub, ok := group[id]; ok {
				close(sub.ch)
				delete(group, id)
			}
			if len(group) == 0 {
				delete(b.subs, userID)
			}
		}
	}
	return ch, cancel
}

// Publish sends an event to all active subscribers for ev.UserID.
func (b *Bus) Publish(ev Event) {
	if ev.Timestamp.IsZero() {
		ev.Timestamp = time.Now()
	}
	b.mu.RLock()
	group := b.subs[ev.UserID]
	for _, sub := range group {
		select {
		case sub.ch <- ev:
		default:
		}
	}
	b.mu.RUnlock()
}
