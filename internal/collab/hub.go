// Package collab relays live edits of a flow canvas between the people who have it open.
//
// The browsers hold the real document (a Yjs CRDT); the server never reads it. A
// room per flow keeps what a newcomer needs to rebuild that document: one "seed"
// update (made by the first editor from the saved draft) and the updates sent
// since, which clients compact into one from time to time. Presence (who is here,
// where their cursor and selection are) is relayed, never stored beyond the last
// value per person.
//
// Rooms live in this process only. With several server processes (Scale mode),
// people on different processes would not see each other; route a flow's collab
// traffic to one process, or leave the console on a single one.
package collab

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"mercury/internal/events"
)

var (
	ErrRoomFull      = errors.New("collab: the room is full")
	ErrNoSession     = errors.New("collab: unknown session")
	ErrReadOnly      = errors.New("collab: viewers cannot change the flow")
	ErrTooLarge      = errors.New("collab: message too large")
	ErrEmpty         = errors.New("collab: empty update")
	ErrNotSeeded     = errors.New("collab: the room has no base yet")
	ErrAlreadySeeded = errors.New("collab: the room already has a base")
	ErrHistoryFull   = errors.New("collab: too many updates since the last compaction")
	ErrBadCompaction = errors.New("collab: compaction covers updates that do not exist")
)

// Options bound a room. Zero values take the defaults.
type Options struct {
	MaxPeers   int           // people in one room
	MaxUpdate  int           // bytes in one update
	MaxState   int           // bytes in a seed or a compacted state
	MaxHistory int           // bytes of updates kept between compactions
	MaxAware   int           // bytes in one presence message
	TTL        time.Duration // how long an empty room keeps its state
	SeedWait   time.Duration // how long the chosen seeder has to send the base
}

func (o *Options) fill() {
	if o.MaxPeers <= 0 {
		o.MaxPeers = 20
	}
	if o.MaxUpdate <= 0 {
		o.MaxUpdate = 256 << 10
	}
	if o.MaxState <= 0 {
		o.MaxState = 2 << 20
	}
	if o.MaxHistory <= 0 {
		o.MaxHistory = 4 << 20
	}
	if o.MaxAware <= 0 {
		o.MaxAware = 2 << 10
	}
	if o.TTL <= 0 {
		o.TTL = 5 * time.Minute
	}
	if o.SeedWait <= 0 {
		o.SeedWait = 10 * time.Second
	}
}

// Palette is the set of presence colors; a newcomer gets the first one nobody uses.
var Palette = []string{"#e5484d", "#3e63dd", "#12a594", "#f76b15", "#8e4ec6", "#30a46c", "#d6409f", "#978365", "#00a2c7", "#ab6400", "#6e56cf", "#5b6b00"}

// Peer is one open editor tab.
type Peer struct {
	Session string `json:"session"`
	Account string `json:"account"`
	Name    string `json:"name"`
	Color   string `json:"color"`
	CanEdit bool   `json:"can_edit"`
}

// Update is one stored message; Seq grows by one per update in a room.
type Update struct {
	Seq  uint64 `json:"seq"`
	Data string `json:"data"` // base64 of a Yjs update
}

// Hello is what a new connection receives first.
type Hello struct {
	Session string                     `json:"session"`
	Color   string                     `json:"color"`
	Peers   []Peer                     `json:"peers"`
	Aware   map[string]json.RawMessage `json:"aware"`
	Seq     uint64                     `json:"seq"`
	Updates []Update                   `json:"updates"`
	Seeded  bool                       `json:"seeded"`
	// Seed says this connection must send the base: build the document from the
	// saved draft and post it with seed=true.
	Seed bool `json:"seed"`
	// Revision is the draft revision the room last knew to be saved.
	Revision int `json:"revision"`
}

// Post is a client's message.
type Post struct {
	Kind   string // "update" or "compact"
	Data   []byte
	Seed   bool
	Covers uint64 // compact: the highest Seq the data includes
}

type room struct {
	flow     string
	peers    map[string]*Peer
	aware    map[string]json.RawMessage
	updates  []Update
	bytes    int
	seq      uint64
	seeded   bool
	seeder   string
	seederAt time.Time
	rev      int
	timer    *time.Timer
}

// Hub holds the rooms.
type Hub struct {
	bus  *events.Bus
	opt  Options
	now  func() time.Time
	mu   sync.Mutex
	next uint64
	room map[string]*room
}

// NewHub makes a hub that publishes on bus.
func NewHub(bus *events.Bus, opt Options) *Hub {
	opt.fill()
	return &Hub{bus: bus, opt: opt, now: time.Now, room: map[string]*room{}}
}

// Topic is the bus topic of a flow's room.
func Topic(flowID string) string { return "flow:" + flowID }

// Joined is the result of Join.
type Joined struct {
	Hello Hello
	Sub   *events.Subscription
}

// Join adds a person to a flow's room. rev is the draft revision the caller just
// read; a room that is empty and was based on another revision is dropped, since
// the draft changed behind its back.
func (h *Hub) Join(flowID, account, name string, canEdit bool, rev int) (*Joined, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	r := h.room[flowID]
	if r == nil {
		r = &room{flow: flowID, peers: map[string]*Peer{}, aware: map[string]json.RawMessage{}, rev: rev}
		h.room[flowID] = r
	}
	if len(r.peers) >= h.opt.MaxPeers {
		return nil, ErrRoomFull
	}
	if len(r.peers) == 0 {
		if r.timer != nil {
			r.timer.Stop()
			r.timer = nil
		}
		if r.rev != rev {
			*r = room{flow: flowID, peers: r.peers, aware: r.aware, rev: rev}
		}
	}
	h.next++
	p := &Peer{Session: fmt.Sprintf("%08d", h.next), Account: account, Name: name, CanEdit: canEdit, Color: r.freeColor()}
	r.peers[p.Session] = p

	hello := Hello{Session: p.Session, Color: p.Color, Aware: map[string]json.RawMessage{}, Seq: r.seq, Seeded: r.seeded, Revision: r.rev}
	for s, a := range r.aware {
		hello.Aware[s] = a
	}
	for _, q := range r.peers {
		hello.Peers = append(hello.Peers, *q)
	}
	hello.Updates = append([]Update{}, r.updates...)
	if canEdit && !r.seeded && (r.seeder == "" || h.now().Sub(r.seederAt) > h.opt.SeedWait) {
		r.seeder, r.seederAt = p.Session, h.now()
		hello.Seed = true
	}
	sub := h.bus.Subscribe(Topic(flowID), 0)
	h.bus.PublishLive(Topic(flowID), "join", p)
	return &Joined{Hello: hello, Sub: sub}, nil
}

func (r *room) freeColor() string {
	used := map[string]bool{}
	for _, p := range r.peers {
		used[p.Color] = true
	}
	for _, c := range Palette {
		if !used[c] {
			return c
		}
	}
	return Palette[len(r.peers)%len(Palette)]
}

// Leave removes a session; an empty room keeps its state for the TTL.
func (h *Hub) Leave(flowID, session string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	r := h.room[flowID]
	if r == nil || r.peers[session] == nil {
		return
	}
	delete(r.peers, session)
	delete(r.aware, session)
	if r.seeder == session && !r.seeded {
		r.seeder = ""
	}
	h.bus.PublishLive(Topic(flowID), "leave", map[string]string{"session": session})
	if len(r.peers) == 0 && r.timer == nil {
		r.timer = time.AfterFunc(h.opt.TTL, func() { h.expire(flowID, r) })
	}
}

func (h *Hub) expire(flowID string, r *room) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.room[flowID] == r && len(r.peers) == 0 {
		delete(h.room, flowID)
	}
}

// Rooms and People count what is open now (for tests and metrics).
func (h *Hub) Rooms() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.room)
}

func (h *Hub) peer(flowID, session, account string) (*room, *Peer, error) {
	r := h.room[flowID]
	if r == nil {
		return nil, nil, ErrNoSession
	}
	p := r.peers[session]
	if p == nil || p.Account != account {
		return nil, nil, ErrNoSession
	}
	return r, p, nil
}

// Apply stores and relays an update, or compacts the stored ones. canEdit is the
// caller's current role, checked again on every call.
func (h *Hub) Apply(flowID, session, account string, canEdit bool, in Post) (uint64, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	r, p, err := h.peer(flowID, session, account)
	if err != nil {
		return 0, err
	}
	p.CanEdit = canEdit
	if !canEdit {
		return 0, ErrReadOnly
	}
	if len(in.Data) == 0 {
		return 0, ErrEmpty
	}
	switch in.Kind {
	case "update":
		limit := h.opt.MaxUpdate
		if in.Seed {
			limit = h.opt.MaxState
		}
		if len(in.Data) > limit {
			return 0, ErrTooLarge
		}
		if in.Seed {
			if r.seeded {
				return 0, ErrAlreadySeeded
			}
			if r.seeder != session && r.seeder != "" && h.now().Sub(r.seederAt) <= h.opt.SeedWait {
				return 0, ErrAlreadySeeded
			}
			r.seeded, r.seeder = true, ""
		} else if !r.seeded {
			return 0, ErrNotSeeded
		}
		if r.bytes+len(in.Data) > h.opt.MaxHistory {
			return 0, ErrHistoryFull
		}
		r.seq++
		u := Update{Seq: r.seq, Data: base64.StdEncoding.EncodeToString(in.Data)}
		r.updates = append(r.updates, u)
		r.bytes += len(in.Data)
		h.bus.PublishLive(Topic(flowID), "update", map[string]any{"seq": u.Seq, "session": session, "data": u.Data})
		return u.Seq, nil
	case "compact":
		if len(in.Data) > h.opt.MaxState {
			return 0, ErrTooLarge
		}
		if !r.seeded || in.Covers == 0 || in.Covers > r.seq || len(r.updates) == 0 || r.updates[0].Seq > in.Covers {
			return 0, ErrBadCompaction
		}
		keep := r.updates[:0:0]
		keep = append(keep, Update{Seq: in.Covers, Data: base64.StdEncoding.EncodeToString(in.Data)})
		bytes := len(in.Data)
		for _, u := range r.updates {
			if u.Seq > in.Covers {
				keep = append(keep, u)
				bytes += base64.StdEncoding.DecodedLen(len(u.Data))
			}
		}
		r.updates, r.bytes = keep, bytes
		return in.Covers, nil
	}
	return 0, fmt.Errorf("collab: unknown kind %q", in.Kind)
}

// Aware relays a presence message (cursor, selection). Viewers may send it.
func (h *Hub) Aware(flowID, session, account string, data json.RawMessage) error {
	if len(data) > h.opt.MaxAware {
		return ErrTooLarge
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	r, _, err := h.peer(flowID, session, account)
	if err != nil {
		return err
	}
	r.aware[session] = append(json.RawMessage(nil), data...)
	h.bus.PublishLive(Topic(flowID), "aware", map[string]any{"session": session, "data": data})
	return nil
}

// Saved tells the room that the draft was written. A write by someone in the
// room moves the room's revision forward; any other write (the API, a restore
// from another place) is announced as external, so the saving client merges it.
func (h *Hub) Saved(flowID, session, account string, rev int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	r := h.room[flowID]
	if r == nil {
		return
	}
	if session != "" && strings.TrimSpace(session) != "" {
		if _, _, err := h.peer(flowID, session, account); err == nil {
			r.rev = rev
			h.bus.PublishLive(Topic(flowID), "saved", map[string]any{"revision": rev, "session": session})
			return
		}
	}
	h.bus.PublishLive(Topic(flowID), "external", map[string]any{"revision": rev})
}

// Peers returns the people in a room.
func (h *Hub) Peers(flowID string) []Peer {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []Peer
	if r := h.room[flowID]; r != nil {
		for _, p := range r.peers {
			out = append(out, *p)
		}
	}
	return out
}
