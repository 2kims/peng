// Package eventbus is a minimal in-process publish/subscribe channel for
// server-side change events (migration_added, schema_changed, etc.).
//
// Bus is concurrency-safe. Each subscription owns a buffered channel;
// slow consumers that fill the buffer have new events dropped (with a
// metrics counter, not a panic) rather than backpressuring publishers.
// Producers must remain non-blocking — the bus sits in the hot path of
// migration apply.
package eventbus

import (
	"sync"
	"sync/atomic"
	"time"
)

// Event is a single notification posted to the bus. ID is monotonic
// per-bus and lets [Subscription] consumers resume after a disconnect
// (via the /events?since= parameter in the HTTP/IPC adapters).
type Event struct {
	ID      uint64    `json:"event_id"`
	Kind    string    `json:"kind"`
	At      time.Time `json:"at"`
	Payload any       `json:"payload,omitempty"`
}

// Bus is a fan-out pub/sub channel. Zero value is not usable; call [New].
type Bus struct {
	mu      sync.Mutex
	nextID  atomic.Uint64
	subs    map[*Subscription]struct{}
	dropped atomic.Uint64
}

// Subscription is one consumer's view of the bus. Read events from Ch
// and call Close when done. The buffer size is fixed at construction;
// when full, the bus drops further events for this subscription rather
// than blocking publishers.
type Subscription struct {
	Ch    chan Event
	bus   *Bus
	once  sync.Once
	gone  chan struct{}
}

// New returns an empty bus.
func New() *Bus {
	return &Bus{subs: make(map[*Subscription]struct{})}
}

// Publish broadcasts ev to every current subscriber. Caller should set
// ev.Kind and ev.Payload; ID and At are assigned by the bus.
func (b *Bus) Publish(ev Event) {
	ev.ID = b.nextID.Add(1)
	if ev.At.IsZero() {
		ev.At = time.Now().UTC()
	}
	b.mu.Lock()
	subs := make([]*Subscription, 0, len(b.subs))
	for s := range b.subs {
		subs = append(subs, s)
	}
	b.mu.Unlock()

	// Non-blocking send: drop on full buffer rather than block the
	// hot path (migration apply, fsnotify event handler).
	for _, s := range subs {
		select {
		case s.Ch <- ev:
		default:
			b.dropped.Add(1)
		}
	}
}

// Subscribe returns a new subscription with the given channel buffer.
// A buffer of 64–256 is typical; pick higher for clients expected to
// be slow.
func (b *Bus) Subscribe(buffer int) *Subscription {
	if buffer <= 0 {
		buffer = 64
	}
	s := &Subscription{
		Ch:   make(chan Event, buffer),
		bus:  b,
		gone: make(chan struct{}),
	}
	b.mu.Lock()
	b.subs[s] = struct{}{}
	b.mu.Unlock()
	return s
}

// Close removes the subscription from the bus and closes Ch. Safe to
// call multiple times.
func (s *Subscription) Close() {
	s.once.Do(func() {
		s.bus.mu.Lock()
		delete(s.bus.subs, s)
		s.bus.mu.Unlock()
		close(s.gone)
		close(s.Ch)
	})
}

// Dropped returns the cumulative count of events the bus dropped due to
// full subscriber buffers since startup. Exposed for /readyz diagnostics.
func (b *Bus) Dropped() uint64 { return b.dropped.Load() }
