// Package events is the event bus behind SSE (replaces Redis Pub/Sub).
//
// By default it lives in one process. With UseDB (MERCURY_EVENTS=db) events
// are also written to a table that every process tails, so a document indexed
// by a worker reaches the browser connected to an api process; see shared.go.
//
// Every event gets a global, increasing ID. The bus keeps the last N events in a ring,
// so a client that reconnects with Last-Event-ID gets what it missed. Memory is
// bounded by the ring size and the per-subscriber buffer; a subscriber that falls
// behind is dropped and resumes from the ring on reconnect.
package events

import (
	"encoding/json"
	"sync"
	"time"
)

// Event is one message on a topic such as "orbit:<id>" or "run:<id>".
type Event struct {
	ID    uint64          `json:"id"`
	Topic string          `json:"topic"`
	Type  string          `json:"type"`
	Data  json.RawMessage `json:"data"`
	At    time.Time       `json:"at"`
}

type subscriber struct {
	topic string
	ch    chan Event
}

// Bus is safe for concurrent use.
type Bus struct {
	mu    sync.Mutex
	seq   uint64
	ring  []Event
	next  int // write position in ring
	full  bool
	subs  map[*subscriber]struct{}
	bufSz int

	shared *shared // nil while events stay in memory
}

// NewBus keeps the last ringSize events for resume.
func NewBus(ringSize int) *Bus {
	return &Bus{ring: make([]Event, ringSize), subs: map[*subscriber]struct{}{}, bufSz: 64}
}

// Publish sends an event to all subscribers of topic. With a shared
// transport it also reaches the subscribers of the other processes.
func (b *Bus) Publish(topic, typ string, data any) Event {
	raw, err := json.Marshal(data)
	if err != nil {
		raw = []byte("null")
	}
	ev := b.deliver(topic, typ, raw, time.Now())
	if b.shared != nil {
		b.shared.enqueue(topic, typ, raw, ev.At)
	}
	return ev
}

// deliver gives an event the next local ID, keeps it in the ring for resume
// and hands it to this process's subscribers.
func (b *Bus) deliver(topic, typ string, raw []byte, at time.Time) Event {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.seq++
	ev := Event{ID: b.seq, Topic: topic, Type: typ, Data: raw, At: at}
	b.ring[b.next] = ev
	b.next = (b.next + 1) % len(b.ring)
	if b.next == 0 {
		b.full = true
	}
	for s := range b.subs {
		if s.topic != topic {
			continue
		}
		select {
		case s.ch <- ev:
		default:
			// Too slow: drop it; the client reconnects with Last-Event-ID.
			close(s.ch)
			delete(b.subs, s)
		}
	}
	return ev
}

// Subscription is a live feed for one topic.
type Subscription struct {
	// Replay holds missed events (ID > lastID) in order.
	Replay []Event
	// Gap is true when some missed events already left the ring; the client should refetch state.
	Gap bool
	// C delivers new events; it is closed if the subscriber falls behind or Close is called.
	C <-chan Event

	bus *Bus
	sub *subscriber
}

// Subscribe starts a subscription. lastID = 0 means "only new events".
func (b *Bus) Subscribe(topic string, lastID uint64) *Subscription {
	b.mu.Lock()
	defer b.mu.Unlock()
	s := &subscriber{topic: topic, ch: make(chan Event, b.bufSz)}
	b.subs[s] = struct{}{}
	sub := &Subscription{C: s.ch, bus: b, sub: s}
	if lastID == 0 || lastID == b.seq {
		return sub
	}
	if lastID > b.seq {
		// The ID came from another process or from before a restart: IDs are
		// numbered per process, so what was missed is unknown. Ask for a refetch.
		sub.Gap = true
		return sub
	}
	oldest := b.oldestIDLocked()
	sub.Gap = lastID+1 < oldest
	for _, ev := range b.orderedLocked() {
		if ev.ID > lastID && ev.Topic == topic {
			sub.Replay = append(sub.Replay, ev)
		}
	}
	return sub
}

// Close ends the subscription.
func (s *Subscription) Close() {
	s.bus.mu.Lock()
	defer s.bus.mu.Unlock()
	if _, ok := s.bus.subs[s.sub]; ok {
		delete(s.bus.subs, s.sub)
		close(s.sub.ch)
	}
}

// Subscribers returns the number of live subscriptions (for /metrics).
func (b *Bus) Subscribers() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.subs)
}

func (b *Bus) oldestIDLocked() uint64 {
	if b.seq == 0 {
		return 1
	}
	if !b.full {
		return b.ring[0].ID
	}
	return b.ring[b.next].ID
}

func (b *Bus) orderedLocked() []Event {
	if !b.full {
		return b.ring[:b.next]
	}
	out := make([]Event, 0, len(b.ring))
	out = append(out, b.ring[b.next:]...)
	return append(out, b.ring[:b.next]...)
}

// PublishLive sends an event to the topic's current subscribers of THIS
// process only, also with a shared transport (live co-editing needs all
// editors of a flow on one process). It gets
// no ID and is not kept in the ring, so a busy topic (live cursors) cannot push
// other topics' events out of the resume window. A subscriber that falls behind
// is dropped, as with Publish; its owner resyncs on reconnect.
func (b *Bus) PublishLive(topic, typ string, data any) {
	raw, err := json.Marshal(data)
	if err != nil {
		raw = []byte("null")
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	ev := Event{Topic: topic, Type: typ, Data: raw, At: time.Now()}
	for s := range b.subs {
		if s.topic != topic {
			continue
		}
		select {
		case s.ch <- ev:
		default:
			close(s.ch)
			delete(b.subs, s)
		}
	}
}
