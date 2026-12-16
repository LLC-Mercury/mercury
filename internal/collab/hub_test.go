package collab

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"mercury/internal/events"
)

func newHub(opt Options) (*Hub, *events.Bus) {
	b := events.NewBus(64)
	return NewHub(b, opt), b
}

func next(t *testing.T, j *Joined, typ string) events.Event {
	t.Helper()
	for {
		select {
		case ev, ok := <-j.Sub.C:
			if !ok {
				t.Fatal("subscription closed")
			}
			if ev.Type == typ {
				return ev
			}
		case <-time.After(time.Second):
			t.Fatalf("no %q event", typ)
		}
	}
}

func seed(t *testing.T, h *Hub, f string, j *Joined, acct string) {
	t.Helper()
	if _, err := h.Apply(f, j.Hello.Session, acct, true, Post{Kind: "update", Data: []byte("seed"), Seed: true}); err != nil {
		t.Fatal(err)
	}
}

func TestFirstEditorSeedsOthersWait(t *testing.T) {
	h, _ := newHub(Options{})
	a, err := h.Join("f1", "ann", "Ann", true, 3)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Sub.Close()
	b, _ := h.Join("f1", "bob", "Bob", true, 3)
	defer b.Sub.Close()
	if !a.Hello.Seed || b.Hello.Seed || a.Hello.Seeded {
		t.Fatalf("seed flags: a=%+v b=%+v", a.Hello, b.Hello)
	}
	if a.Hello.Color == b.Hello.Color || a.Hello.Session >= b.Hello.Session {
		t.Fatalf("colors %s %s sessions %s %s", a.Hello.Color, b.Hello.Color, a.Hello.Session, b.Hello.Session)
	}
	seed(t, h, "f1", a, "ann")
	if _, err := h.Apply("f1", a.Hello.Session, "ann", true, Post{Kind: "update", Data: []byte("x"), Seed: true}); !errors.Is(err, ErrAlreadySeeded) {
		t.Fatalf("second seed: %v", err)
	}
	c, _ := h.Join("f1", "cat", "Cat", true, 3)
	defer c.Sub.Close()
	if c.Hello.Seed || !c.Hello.Seeded || len(c.Hello.Updates) != 1 {
		t.Fatalf("newcomer: %+v", c.Hello)
	}
}

func TestViewerIsNeverTheSeeder(t *testing.T) {
	h, _ := newHub(Options{})
	v, _ := h.Join("f", "vic", "Vic", false, 1)
	defer v.Sub.Close()
	if v.Hello.Seed {
		t.Fatal("viewer was asked to seed")
	}
	e, _ := h.Join("f", "ed", "Ed", true, 1)
	defer e.Sub.Close()
	if !e.Hello.Seed {
		t.Fatal("editor was not asked to seed")
	}
}

func TestSeederThatNeverSeedsIsReplaced(t *testing.T) {
	h, _ := newHub(Options{SeedWait: 50 * time.Millisecond})
	a, _ := h.Join("f", "a", "A", true, 1)
	defer a.Sub.Close()
	b, _ := h.Join("f", "b", "B", true, 1)
	defer b.Sub.Close()
	if b.Hello.Seed {
		t.Fatal("two seeders")
	}
	time.Sleep(80 * time.Millisecond)
	c, _ := h.Join("f", "c", "C", true, 1)
	defer c.Sub.Close()
	if !c.Hello.Seed {
		t.Fatal("stale seeder was not replaced")
	}
	// The slow one is turned away once the base exists.
	seed(t, h, "f", c, "c")
	if _, err := h.Apply("f", a.Hello.Session, "a", true, Post{Kind: "update", Data: []byte("late"), Seed: true}); !errors.Is(err, ErrAlreadySeeded) {
		t.Fatalf("late seed: %v", err)
	}
}

func TestRelayReachesEveryoneAndLateJoinersGetHistory(t *testing.T) {
	h, _ := newHub(Options{})
	a, _ := h.Join("f", "ann", "Ann", true, 1)
	defer a.Sub.Close()
	b, _ := h.Join("f", "bob", "Bob", true, 1)
	defer b.Sub.Close()
	seed(t, h, "f", a, "ann")
	if _, err := h.Apply("f", b.Hello.Session, "bob", true, Post{Kind: "update", Data: []byte("move")}); err != nil {
		t.Fatal(err)
	}
	var m struct {
		Seq     uint64 `json:"seq"`
		Session string `json:"session"`
		Data    string `json:"data"`
	}
	var ev events.Event
	for m.Session != b.Hello.Session {
		ev = next(t, a, "update")
		_ = json.Unmarshal(ev.Data, &m)
	}
	raw, _ := base64.StdEncoding.DecodeString(m.Data)
	if ev.ID != 0 || m.Session != b.Hello.Session || string(raw) != "move" {
		t.Fatalf("event %+v %+v", ev, m)
	}
	late, _ := h.Join("f", "cat", "Cat", true, 1)
	defer late.Sub.Close()
	if len(late.Hello.Updates) != 2 || late.Hello.Seq != 2 || len(late.Hello.Peers) != 3 {
		t.Fatalf("hello %+v", late.Hello)
	}
}

func TestUpdateBeforeSeedIsRefused(t *testing.T) {
	h, _ := newHub(Options{})
	a, _ := h.Join("f", "ann", "Ann", true, 1)
	defer a.Sub.Close()
	if _, err := h.Apply("f", a.Hello.Session, "ann", true, Post{Kind: "update", Data: []byte("x")}); !errors.Is(err, ErrNotSeeded) {
		t.Fatalf("got %v", err)
	}
}

func TestPermissions(t *testing.T) {
	h, _ := newHub(Options{})
	e, _ := h.Join("f", "ed", "Ed", true, 1)
	defer e.Sub.Close()
	v, _ := h.Join("f", "vic", "Vic", false, 1)
	defer v.Sub.Close()
	seed(t, h, "f", e, "ed")
	if _, err := h.Apply("f", v.Hello.Session, "vic", false, Post{Kind: "update", Data: []byte("x")}); !errors.Is(err, ErrReadOnly) {
		t.Fatalf("viewer update: %v", err)
	}
	if err := h.Aware("f", v.Hello.Session, "vic", json.RawMessage(`{"cursor":{"x":1,"y":2}}`)); err != nil {
		t.Fatalf("viewer awareness: %v", err)
	}
	next(t, e, "aware")
	// Someone else's session id, or an unknown one, is useless.
	if _, err := h.Apply("f", e.Hello.Session, "mallory", true, Post{Kind: "update", Data: []byte("x")}); !errors.Is(err, ErrNoSession) {
		t.Fatalf("stolen session: %v", err)
	}
	if err := h.Aware("f", "nope", "ed", json.RawMessage(`{}`)); !errors.Is(err, ErrNoSession) {
		t.Fatalf("unknown session: %v", err)
	}
	if err := h.Aware("other", e.Hello.Session, "ed", json.RawMessage(`{}`)); !errors.Is(err, ErrNoSession) {
		t.Fatalf("session from another flow: %v", err)
	}
	// A demotion shows on the next call, whatever the peer was when it joined.
	if _, err := h.Apply("f", e.Hello.Session, "ed", false, Post{Kind: "update", Data: []byte("x")}); !errors.Is(err, ErrReadOnly) {
		t.Fatalf("demoted: %v", err)
	}
}

func TestSizeCapsAndRoomCap(t *testing.T) {
	h, _ := newHub(Options{MaxUpdate: 8, MaxState: 16, MaxAware: 10, MaxPeers: 2})
	a, _ := h.Join("f", "a", "A", true, 1)
	defer a.Sub.Close()
	b, _ := h.Join("f", "b", "B", true, 1)
	defer b.Sub.Close()
	if _, err := h.Join("f", "c", "C", true, 1); !errors.Is(err, ErrRoomFull) {
		t.Fatalf("room cap: %v", err)
	}
	if _, err := h.Apply("f", a.Hello.Session, "a", true, Post{Kind: "update", Data: make([]byte, 17), Seed: true}); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("big seed: %v", err)
	}
	if _, err := h.Apply("f", a.Hello.Session, "a", true, Post{Kind: "update", Data: make([]byte, 12), Seed: true}); err != nil {
		t.Fatalf("a seed may be bigger than an update: %v", err)
	}
	if _, err := h.Apply("f", b.Hello.Session, "b", true, Post{Kind: "update", Data: make([]byte, 9)}); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("big update: %v", err)
	}
	if _, err := h.Apply("f", b.Hello.Session, "b", true, Post{Kind: "update", Data: nil}); !errors.Is(err, ErrEmpty) {
		t.Fatalf("empty: %v", err)
	}
	if err := h.Aware("f", b.Hello.Session, "b", json.RawMessage(`{"a":"0123456789"}`)); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("big awareness: %v", err)
	}
}

func TestCompaction(t *testing.T) {
	h, _ := newHub(Options{MaxHistory: 40})
	a, _ := h.Join("f", "a", "A", true, 1)
	defer a.Sub.Close()
	seed(t, h, "f", a, "a") // seq 1, 4 bytes
	for i := 0; i < 3; i++ {
		if _, err := h.Apply("f", a.Hello.Session, "a", true, Post{Kind: "update", Data: []byte("0123456789")}); err != nil {
			t.Fatal(err)
		}
	}
	// seq is now 4 and the room holds 34 bytes; another 10 would pass the cap of 40.
	if _, err := h.Apply("f", a.Hello.Session, "a", true, Post{Kind: "update", Data: []byte("0123456789")}); !errors.Is(err, ErrHistoryFull) {
		t.Fatalf("history cap: %v", err)
	}
	// The client had everything up to seq 3; an update after it must survive.
	if _, err := h.Apply("f", a.Hello.Session, "a", true, Post{Kind: "compact", Data: []byte("STATE"), Covers: 3}); err != nil {
		t.Fatal(err)
	}
	late, _ := h.Join("f", "b", "B", true, 1)
	defer late.Sub.Close()
	u := late.Hello.Updates
	if len(u) != 2 || u[0].Seq != 3 || u[1].Seq != 4 {
		t.Fatalf("after compaction: %+v", u)
	}
	if got, _ := base64.StdEncoding.DecodeString(u[0].Data); string(got) != "STATE" {
		t.Fatalf("compacted data %q", got)
	}
	if _, err := h.Apply("f", a.Hello.Session, "a", true, Post{Kind: "update", Data: []byte("0123456789")}); err != nil {
		t.Fatalf("room has space again: %v", err)
	}
	for _, covers := range []uint64{0, 99} {
		if _, err := h.Apply("f", a.Hello.Session, "a", true, Post{Kind: "compact", Data: []byte("x"), Covers: covers}); !errors.Is(err, ErrBadCompaction) {
			t.Fatalf("covers %d: %v", covers, err)
		}
	}
}

func TestEmptyRoomExpires(t *testing.T) {
	h, _ := newHub(Options{TTL: 40 * time.Millisecond})
	a, _ := h.Join("f", "a", "A", true, 1)
	seed(t, h, "f", a, "a")
	a.Sub.Close()
	h.Leave("f", a.Hello.Session)
	if h.Rooms() != 1 {
		t.Fatal("room dropped at once")
	}
	// Coming back in time finds the state.
	b, _ := h.Join("f", "a", "A", true, 1)
	if !b.Hello.Seeded || b.Hello.Seed {
		t.Fatalf("returning editor: %+v", b.Hello)
	}
	b.Sub.Close()
	h.Leave("f", b.Hello.Session)
	time.Sleep(120 * time.Millisecond)
	if h.Rooms() != 0 {
		t.Fatal("room outlived its TTL")
	}
}

func TestStaleEmptyRoomIsDropped(t *testing.T) {
	h, _ := newHub(Options{})
	a, _ := h.Join("f", "a", "A", true, 1)
	seed(t, h, "f", a, "a")
	a.Sub.Close()
	h.Leave("f", a.Hello.Session)
	// The draft moved on (an API write) while nobody was here.
	b, _ := h.Join("f", "b", "B", true, 2)
	defer b.Sub.Close()
	if b.Hello.Seeded || !b.Hello.Seed || len(b.Hello.Updates) != 0 {
		t.Fatalf("stale room kept: %+v", b.Hello)
	}
}

func TestSavedAndExternalAreAnnounced(t *testing.T) {
	h, _ := newHub(Options{})
	a, _ := h.Join("f", "a", "A", true, 1)
	defer a.Sub.Close()
	h.Saved("f", a.Hello.Session, "a", 2)
	ev := next(t, a, "saved")
	if string(ev.Data) != `{"revision":2,"session":"`+a.Hello.Session+`"}` {
		t.Fatalf("saved %s", ev.Data)
	}
	h.Saved("f", "", "a", 3)
	next(t, a, "external")
	h.Saved("f", a.Hello.Session, "someone-else", 4)
	next(t, a, "external")
	a.Sub.Close()
	h.Leave("f", a.Hello.Session)
	b, _ := h.Join("f", "a", "A", true, 2)
	defer b.Sub.Close()
	if b.Hello.Revision != 2 {
		t.Fatalf("room revision %d, want the last in-room save", b.Hello.Revision)
	}
}

func TestLeaveAnnouncesAndFreesColorAndSeeder(t *testing.T) {
	h, _ := newHub(Options{})
	a, _ := h.Join("f", "a", "A", true, 1)
	defer a.Sub.Close()
	b, _ := h.Join("f", "b", "B", true, 1)
	defer b.Sub.Close()
	h.Leave("f", a.Hello.Session) // the seeder goes before it seeds
	next(t, b, "leave")
	c, _ := h.Join("f", "c", "C", true, 1)
	defer c.Sub.Close()
	if !c.Hello.Seed || c.Hello.Color != a.Hello.Color {
		t.Fatalf("newcomer: seed=%v color=%s, freed %s", c.Hello.Seed, c.Hello.Color, a.Hello.Color)
	}
}
