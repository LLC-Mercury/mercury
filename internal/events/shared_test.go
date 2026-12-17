package events

import (
	"context"
	"testing"
	"time"

	"mercury/internal/store"
	"mercury/internal/store/storetest"
)

func sharedDB(t *testing.T) (*store.DB, string) {
	t.Helper()
	db, err := storetest.Open(context.Background(), t, "m.db")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db, ""
}

func newShared(t *testing.T, db *store.DB, o DBOptions) *Bus {
	t.Helper()
	b := NewBus(64)
	if o.Poll == 0 {
		o.Poll = 20 * time.Millisecond
	}
	if err := b.UseDB(context.Background(), db, o); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(b.Close)
	return b
}

func recv(t *testing.T, s *Subscription, d time.Duration) (Event, bool) {
	t.Helper()
	select {
	case ev, ok := <-s.C:
		return ev, ok
	case <-time.After(d):
		return Event{}, false
	}
}

// Two buses on one database: one process's events reach the other, once, and
// are not handed back to the process that published them.
func TestTwoBusesSeeEachOthersEventsOnce(t *testing.T) {
	db, _ := sharedDB(t)
	// The second process has its own connections to the same file.
	db2 := storetest.Second(context.Background(), t, db)
	a := newShared(t, db, DBOptions{})
	b := newShared(t, db2, DBOptions{})
	if a.Transport() != "db" {
		t.Fatal("transport")
	}
	subA := a.Subscribe("orbit:1", 0)
	defer subA.Close()
	subB := b.Subscribe("orbit:1", 0)
	defer subB.Close()
	other := b.Subscribe("orbit:2", 0)
	defer other.Close()

	for i := 0; i < 5; i++ {
		a.Publish("orbit:1", "from-a", map[string]int{"i": i})
	}
	b.Publish("orbit:1", "from-b", nil)

	// A sees its five at once and B's one through the table, nothing twice.
	var gotA, gotB []string
	for len(gotA) < 6 {
		ev, ok := recv(t, subA, 2*time.Second)
		if !ok {
			t.Fatalf("A got only %v", gotA)
		}
		gotA = append(gotA, ev.Type)
	}
	for len(gotB) < 6 {
		ev, ok := recv(t, subB, 2*time.Second)
		if !ok {
			t.Fatalf("B got only %v", gotB)
		}
		gotB = append(gotB, ev.Type)
	}
	n := 0
	for _, ty := range gotA {
		if ty == "from-a" {
			n++
		}
	}
	if n != 5 || gotA[len(gotA)-1] != "from-b" {
		t.Fatalf("A: %v", gotA)
	}
	// Let several polls pass: no duplicates or echoes arrive.
	time.Sleep(200 * time.Millisecond)
	if ev, ok := recv(t, subA, 50*time.Millisecond); ok {
		t.Fatalf("A got an extra %+v", ev)
	}
	if ev, ok := recv(t, subB, 50*time.Millisecond); ok {
		t.Fatalf("B got an extra %+v", ev)
	}
	if ev, ok := recv(t, other, 50*time.Millisecond); ok {
		t.Fatalf("another topic got %+v", ev)
	}
	// The data survives the trip as it was.
	subA2 := a.Subscribe("orbit:3", 0)
	defer subA2.Close()
	b.Publish("orbit:3", "doc", map[string]string{"name": "ü"})
	ev, ok := recv(t, subA2, 2*time.Second)
	if !ok || ev.Type != "doc" || string(ev.Data) != `{"name":"ü"}` || ev.ID == 0 {
		t.Fatalf("%+v %v", ev, ok)
	}
	if a.Health() != nil || b.Health() != nil {
		t.Fatal("unhealthy")
	}
}

// PublishLive never leaves the process.
func TestPublishLiveStaysLocal(t *testing.T) {
	db, _ := sharedDB(t)
	a := newShared(t, db, DBOptions{})
	b := newShared(t, db, DBOptions{})
	sa := a.Subscribe("flow:1", 0)
	defer sa.Close()
	sb := b.Subscribe("flow:1", 0)
	defer sb.Close()
	a.PublishLive("flow:1", "cursor", 1)
	if _, ok := recv(t, sa, time.Second); !ok {
		t.Fatal("local subscriber missed it")
	}
	if ev, ok := recv(t, sb, 200*time.Millisecond); ok {
		t.Fatalf("live event crossed processes: %+v", ev)
	}
	var n int
	_ = db.R.QueryRow(`SELECT COUNT(*) FROM bus_events`).Scan(&n)
	if n != 0 {
		t.Fatalf("%d rows written", n)
	}
}

// A process that starts later does not replay the table's old rows.
func TestLateStarterSkipsOldRows(t *testing.T) {
	db, _ := sharedDB(t)
	a := newShared(t, db, DBOptions{})
	a.Publish("t", "old", nil)
	// The writer inserts in the background: wait for the row, not a fixed time.
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		var n int
		_ = db.R.QueryRow(`SELECT COUNT(*) FROM bus_events`).Scan(&n)
		if n > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the old row was never written")
		}
	}
	b := newShared(t, db, DBOptions{})
	s := b.Subscribe("t", 0)
	defer s.Close()
	a.Publish("t", "new", nil)
	ev, ok := recv(t, s, 2*time.Second)
	if !ok || ev.Type != "new" {
		t.Fatalf("%+v %v", ev, ok)
	}
}

func TestOldRowsAreTrimmed(t *testing.T) {
	db, _ := sharedDB(t)
	now := time.Now()
	for i, age := range []time.Duration{time.Hour, 30 * time.Minute, time.Minute} {
		if _, err := db.W.Exec(`INSERT INTO bus_events(topic, type, data, origin, created_at) VALUES ('t', ?, 'null', 'x', ?)`,
			string(rune('a'+i)), now.Add(-age).UnixMilli()); err != nil {
			t.Fatal(err)
		}
	}
	newShared(t, db, DBOptions{Keep: 10 * time.Minute})
	deadline := time.Now().Add(2 * time.Second)
	for {
		var n int
		_ = db.R.QueryRow(`SELECT COUNT(*) FROM bus_events`).Scan(&n)
		if n == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d rows left, want 1", n)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// Close writes out what is still queued.
func TestCloseFlushesQueue(t *testing.T) {
	db, _ := sharedDB(t)
	b := NewBus(8)
	if err := b.UseDB(context.Background(), db, DBOptions{Poll: time.Hour}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 50; i++ {
		b.Publish("t", "x", i)
	}
	b.Close()
	var n int
	_ = db.R.QueryRow(`SELECT COUNT(*) FROM bus_events`).Scan(&n)
	if n != 50 {
		t.Fatalf("%d rows", n)
	}
	if err := b.UseDB(context.Background(), db, DBOptions{}); err == nil {
		t.Fatal("a second UseDB was accepted")
	}
}

// A failing table is reported by Health, and events still flow locally.
func TestHealthReportsBrokenTable(t *testing.T) {
	db, _ := sharedDB(t)
	b := newShared(t, db, DBOptions{})
	s := b.Subscribe("t", 0)
	defer s.Close()
	if _, err := db.W.Exec(`DROP TABLE bus_events`); err != nil {
		t.Fatal(err)
	}
	b.shared.hmu.Lock()
	b.shared.lastOK = time.Now().Add(-time.Minute)
	b.shared.hmu.Unlock()
	b.Publish("t", "x", nil)
	if ev, ok := recv(t, s, time.Second); !ok || ev.Type != "x" {
		t.Fatal("local delivery must not depend on the table")
	}
	deadline := time.Now().Add(2 * time.Second)
	for b.Health() == nil {
		if time.Now().After(deadline) {
			t.Fatal("never reported")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// On PostgreSQL the tail loop is woken by NOTIFY: with polling set to an hour,
// the other process still gets the event at once.
func TestNotifyWakesTheTailLoop(t *testing.T) {
	db, _ := sharedDB(t)
	if !db.PG() {
		t.Skip("LISTEN/NOTIFY needs PostgreSQL")
	}
	db2 := storetest.Second(context.Background(), t, db)
	a := newShared(t, db, DBOptions{Poll: time.Hour})
	b := newShared(t, db2, DBOptions{Poll: time.Hour})
	sub := b.Subscribe("t", 0)
	defer sub.Close()
	time.Sleep(200 * time.Millisecond) // LISTEN is in place
	a.Publish("t", "ping", nil)
	if ev, ok := recv(t, sub, 3*time.Second); !ok || ev.Type != "ping" {
		t.Fatalf("event not delivered by notification: %v %v", ev, ok)
	}
}
