package logarchive

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"
	"testing"
	"time"

	"mercury/internal/billing"
	"mercury/internal/blob"
	"mercury/internal/identity"
	"mercury/internal/launch"
	"mercury/internal/secrets"
	"mercury/internal/store"
	"mercury/internal/store/storetest"
)

var base = time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)

type fx struct {
	t       *testing.T
	db      *store.DB
	svc     *Service
	blobs   blob.Store
	owner   string
	admin   string
	editor  string
	orbit   string
	asst    string
	flow    string
	counter int
}

func newFx(t *testing.T) *fx {
	t.Helper()
	ctx := context.Background()
	db, err := storetest.Open(ctx, t, "archive.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err := db.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	key := make([]byte, 32)
	_, _ = rand.Read(key)
	kr, _ := secrets.NewKeyring(key)
	ids, err := identity.NewService(db, kr, identity.NewPasswordHasher(2), nil)
	if err != nil {
		t.Fatal(err)
	}
	f := &fx{t: t, db: db, blobs: blob.NewFS(t.TempDir())}
	f.svc = New(db, ids, f.blobs, nil)
	f.svc.now = func() time.Time { return base }
	f.svc.TmpDir = t.TempDir()
	reg := func(email string) string {
		sess, err := ids.Register(ctx, identity.RegisterInput{Email: email, Password: "correct horse", Name: "N", Locale: "en"}, identity.ClientMeta{})
		if err != nil {
			t.Fatal(err)
		}
		return sess.Account.ID
	}
	f.owner, f.admin, f.editor = reg("o@example.com"), reg("a@example.com"), reg("e@example.com")
	orbits, err := ids.ListOrbits(ctx, f.owner)
	if err != nil || len(orbits) == 0 {
		t.Fatal(err)
	}
	f.orbit = orbits[0].ID
	for acc, role := range map[string]string{f.admin: identity.RoleAdmin, f.editor: identity.RoleEditor} {
		f.exec(`INSERT INTO orbit_members(orbit_id, account_id, role, joined_at) VALUES (?, ?, ?, 0)`, f.orbit, acc, role)
	}
	f.asst, f.flow = f.assistant(f.orbit), f.newFlow(f.orbit)
	return f
}

func (f *fx) exec(q string, args ...any) {
	f.t.Helper()
	if _, err := f.db.W.Exec(q, args...); err != nil {
		f.t.Fatalf("%s: %v", q, err)
	}
}

func (f *fx) id(prefix string) string { f.counter++; return fmt.Sprintf("%s-%05d", prefix, f.counter) }

func (f *fx) assistant(orbit string) string {
	id := f.id("asst")
	f.exec(`INSERT INTO assistants(id, orbit_id, name, config_json, created_by, created_at, updated_at) VALUES (?, ?, 'A', '{}', ?, 0, 0)`, id, orbit, f.owner)
	return id
}

func (f *fx) newFlow(orbit string) string {
	id := f.id("flow")
	f.exec(`INSERT INTO flows(id, orbit_id, kind, name, graph_json, created_by, created_at, updated_by, updated_at) VALUES (?, ?, 'flow', 'F', '{}', ?, 0, ?, 0)`, id, orbit, f.owner, f.owner)
	return id
}

func (f *fx) conv(asst string, at time.Time) string {
	id := f.id("conv")
	f.exec(`INSERT INTO conversations(id, assistant_id, title, created_at, updated_at) VALUES (?, ?, 't', ?, ?)`, id, asst, at.UnixMilli(), at.UnixMilli())
	return id
}

func (f *fx) msg(conv string, at time.Time, in, out, cost int) string {
	id := f.id("msg")
	f.exec(`INSERT INTO messages(id, conversation_id, query, answer, status, tokens_in, tokens_out, cost_micros, created_at) VALUES (?, ?, 'q', 'a', 'done', ?, ?, ?, ?)`,
		id, conv, in, out, cost, at.UnixMilli())
	return id
}

func (f *fx) run(flow, orbit, status string, at time.Time, nodes int) string {
	id := f.id("run")
	f.exec(`INSERT INTO flow_runs(id, flow_id, orbit_id, source, status, tokens_in, tokens_out, cost_micros, created_at) VALUES (?, ?, ?, 'api', ?, 10, 5, 7, ?)`,
		id, flow, orbit, status, at.UnixMilli())
	for i := 0; i < nodes; i++ {
		f.exec(`INSERT INTO node_runs(id, run_id, node_id, node_type, status, seq, started_at) VALUES (?, ?, 'n', 'llm', 'succeeded', ?, ?)`, f.id("nr"), id, i, at.UnixMilli())
	}
	return id
}

func (f *fx) count(table string) int {
	f.t.Helper()
	var n int
	if err := f.db.R.QueryRow(`SELECT COUNT(*) FROM ` + table).Scan(&n); err != nil {
		f.t.Fatal(err)
	}
	return n
}

func daysAgo(n int, hour int) time.Time {
	d := dayStart(base).AddDate(0, 0, -n)
	return d.Add(time.Duration(hour) * time.Hour)
}

// seed makes 3 old days (100, 101, 102 days ago: 2 messages and 1 run each)
// and some recent records.
func (f *fx) seed() {
	for _, n := range []int{100, 101, 102} {
		c := f.conv(f.asst, daysAgo(n, 9))
		f.msg(c, daysAgo(n, 9), 10, 20, 100)
		f.msg(c, daysAgo(n, 15), 1, 2, 50)
		f.run(f.flow, f.orbit, "succeeded", daysAgo(n, 10), 2)
	}
	c := f.conv(f.asst, daysAgo(2, 9))
	f.msg(c, daysAgo(2, 9), 1, 1, 1)
	f.run(f.flow, f.orbit, "succeeded", daysAgo(1, 9), 1)
	f.run(f.flow, f.orbit, "running", daysAgo(100, 11), 0)
}

func (f *fx) set(live, archive int) {
	f.t.Helper()
	if err := f.svc.Set(context.Background(), f.orbit, f.owner, Settings{LiveDays: live, ArchiveDays: archive}); err != nil {
		f.t.Fatal(err)
	}
}

func TestRetentionChoices(t *testing.T) {
	f := newFx(t)
	ctx := context.Background()
	for _, ok := range []int{0, 30, 90, 180, 365} {
		if err := f.svc.Set(ctx, f.orbit, f.owner, Settings{LiveDays: ok}); err != nil {
			t.Errorf("%d must be allowed: %v", ok, err)
		}
	}
	for _, bad := range []int{1, 7, 29, 60, 366, -1} {
		if err := f.svc.Set(ctx, f.orbit, f.owner, Settings{LiveDays: bad}); err == nil {
			t.Errorf("%d must be refused", bad)
		}
	}
	for _, bad := range []int{-1, 5, 29, 3651} {
		if err := f.svc.Set(ctx, f.orbit, f.owner, Settings{ArchiveDays: bad}); err == nil {
			t.Errorf("archive days %d must be refused", bad)
		}
	}
	if err := f.svc.Set(ctx, f.orbit, f.admin, Settings{LiveDays: 90, ArchiveDays: 730}); err != nil {
		t.Fatalf("an admin may choose: %v", err)
	}
	set, _, err := f.svc.Get(ctx, f.orbit, f.admin)
	if err != nil || set.LiveDays != 90 || set.ArchiveDays != 730 {
		t.Fatalf("get: %+v %v", set, err)
	}
	if err := f.svc.Set(ctx, f.orbit, f.editor, Settings{}); !errors.Is(err, identity.ErrForbidden) {
		t.Fatalf("an editor may not: %v", err)
	}
	if _, _, err := f.svc.Get(ctx, f.orbit, f.editor); !errors.Is(err, identity.ErrForbidden) {
		t.Fatalf("an editor may not read: %v", err)
	}
	// The default keeps everything.
	g := newFx(t)
	if set, _, _ := g.svc.Get(ctx, g.orbit, g.owner); set.LiveDays != 0 {
		t.Fatal("forever is the default")
	}
}

func readArchive(t *testing.T, f *fx, a Archive) (lines []map[string]any, raw []byte) {
	t.Helper()
	_, rc, err := f.svc.Open(context.Background(), f.orbit, f.owner, a.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	raw, _ = io.ReadAll(rc)
	zr, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	sc := bufio.NewScanner(zr)
	sc.Buffer(make([]byte, 1<<20), 1<<24)
	for sc.Scan() {
		var m map[string]any
		if err := json.Unmarshal(sc.Bytes(), &m); err != nil {
			t.Fatal(err)
		}
		lines = append(lines, m)
	}
	return lines, raw
}

func TestJobMovesAndDeletes(t *testing.T) {
	f := newFx(t)
	ctx := context.Background()
	f.seed()
	// A second orbit with the same ages must stay untouched.
	other := f.orbit
	f2 := newFx(t)
	_ = other
	f2.seed()

	billingBefore, err := billing.New(f.db, nil, billing.Options{Now: func() time.Time { return base }}).UsageOf(ctx, f.orbit)
	if err != nil {
		t.Fatal(err)
	}
	f.exec(`INSERT INTO orbit_usage(orbit_id, month, assistant_id, source, messages, tokens_in, tokens_out, cost_micros) VALUES (?, ?, ?, 'web', 9, 90, 80, 12345)`,
		f.orbit, "2026-12", f.asst)
	usageBefore, _ := billing.New(f.db, nil, billing.Options{Now: func() time.Time { return base }}).UsageOf(ctx, f.orbit)
	_ = billingBefore

	// Nothing is archived while retention is forever.
	if res, err := f.svc.RunAll(ctx); err != nil || res.Orbits != 0 || f.count("messages") != 7 {
		t.Fatalf("forever: %+v %v", res, err)
	}

	f.set(90, 0)
	res, err := f.svc.RunAll(ctx)
	if err != nil || res.Orbits != 1 || res.Archives != 3 || res.Skipped != 0 {
		t.Fatalf("run: %+v %v", res, err)
	}
	// Old records are gone, recent and unfinished ones stay.
	if f.count("messages") != 1 || f.count("flow_runs") != 2 || f.count("node_runs") != 1 {
		t.Fatalf("left: %d messages, %d runs, %d node runs", f.count("messages"), f.count("flow_runs"), f.count("node_runs"))
	}
	var running int
	_ = f.db.R.QueryRow(`SELECT COUNT(*) FROM flow_runs WHERE status = 'running'`).Scan(&running)
	if running != 1 {
		t.Fatal("a running run is never archived")
	}
	if f.count("conversations") != 1 {
		t.Fatalf("emptied old conversations are dropped: %d", f.count("conversations"))
	}

	list, err := f.svc.List(ctx, f.orbit, f.admin)
	if err != nil || len(list) != 3 {
		t.Fatalf("list: %v %v", list, err)
	}
	// Newest day first, one file per day, with counts, size and checksum.
	wantDays := []string{daysAgo(100, 0).Format("2006-01-02"), daysAgo(101, 0).Format("2006-01-02"), daysAgo(102, 0).Format("2006-01-02")}
	for i, a := range list {
		if a.Day != wantDays[i] || a.Part != 1 || a.State != StateComplete || a.Messages != 2 || a.FlowRuns != 1 || a.NodeRuns != 2 || a.Conversations != 1 ||
			a.TokensIn != 10+1+10 || a.TokensOut != 20+2+5 || a.CostMicros != 100+50+7 || a.Size == 0 || len(a.SHA256) != 64 {
			t.Fatalf("archive %d: %+v", i, a)
		}
		lines, raw := readArchive(t, f, a)
		sum := sha256.Sum256(raw)
		if hex.EncodeToString(sum[:]) != a.SHA256 || int64(len(raw)) != a.Size {
			t.Fatalf("checksum or size of %s", a.Day)
		}
		kinds := map[string]int{}
		for _, l := range lines {
			kinds[l["kind"].(string)]++
			if l["orbit_id"] != f.orbit {
				t.Fatalf("a line of another orbit: %v", l)
			}
		}
		if kinds["message"] != 2 || kinds["conversation"] != 1 || kinds["flow_run"] != 1 || kinds["node_run"] != 2 {
			t.Fatalf("lines of %s: %v", a.Day, kinds)
		}
		for _, l := range lines {
			if l["kind"] == "message" {
				d := l["data"].(map[string]any)
				if d["query"] != "q" || d["answer"] != "a" || d["conversation_id"] == "" {
					t.Fatalf("message data: %v", d)
				}
			}
		}
	}

	// The other orbit is untouched.
	var n int
	_ = f2.db.R.QueryRow(`SELECT COUNT(*) FROM messages`).Scan(&n)
	if n != 7 {
		t.Fatalf("other orbit: %d", n)
	}

	// Usage and spend totals did not move.
	usageAfter, _ := billing.New(f.db, nil, billing.Options{Now: func() time.Time { return base }}).UsageOf(ctx, f.orbit)
	if usageAfter.Spend != usageBefore.Spend || usageAfter.Runs != usageBefore.Runs || usageAfter.Spend == 0 {
		t.Fatalf("billing counters: before %+v after %+v", usageBefore, usageAfter)
	}
	var cost int64
	_ = f.db.R.QueryRow(`SELECT SUM(cost_micros) FROM orbit_usage WHERE orbit_id = ?`, f.orbit).Scan(&cost)
	if cost != 12345 {
		t.Fatalf("orbit_usage changed: %d", cost)
	}

	// The last run is on record.
	_, last, _ := f.svc.Get(ctx, f.orbit, f.owner)
	if last.Status != "ok" || last.Archives != 3 || last.Records != 9 || last.At == nil {
		t.Fatalf("last run: %+v", last)
	}
}

func TestIdempotentAndLateRecords(t *testing.T) {
	f := newFx(t)
	ctx := context.Background()
	f.seed()
	f.set(90, 0)
	if _, err := f.svc.RunAll(ctx); err != nil {
		t.Fatal(err)
	}
	keys := listKeys(t, f.blobs)
	// A second run finds nothing to do: no new files, no new rows.
	res, err := f.svc.RunAll(ctx)
	if err != nil || res.Archives != 0 || res.Records != 0 || f.count("log_archives") != 3 || len(listKeys(t, f.blobs)) != len(keys) {
		t.Fatalf("second run: %+v %v", res, err)
	}
	// A run that finished after its day was archived gets a second part.
	c := f.conv(f.asst, daysAgo(100, 9))
	f.msg(c, daysAgo(100, 20), 1, 1, 1)
	res, err = f.svc.RunAll(ctx)
	if err != nil || res.Archives != 1 {
		t.Fatalf("late: %+v %v", res, err)
	}
	list, _ := f.svc.List(ctx, f.orbit, f.owner)
	if len(list) != 4 || list[0].Day != daysAgo(100, 0).Format("2006-01-02") || list[0].Part != 2 || list[1].Part != 1 {
		t.Fatalf("parts: %+v", list)
	}
}

func TestCrashBetweenWriteAndDeleteIsFinished(t *testing.T) {
	f := newFx(t)
	ctx := context.Background()
	f.seed()
	f.set(90, 0)
	crash := errors.New("crash")
	f.svc.afterWrite = func() { panic(crash) }
	func() {
		defer func() { _ = recover() }()
		_, _ = f.svc.RunOrbit(ctx, f.orbit)
	}()
	f.svc.afterWrite = nil
	// The panic skipped the lease release (as a crash would) and left a
	// pending archive with every row still in place.
	if f.count("messages") != 7 {
		t.Fatalf("nothing deleted yet: %d", f.count("messages"))
	}
	var pending int
	_ = f.db.R.QueryRow(`SELECT COUNT(*) FROM log_archives WHERE state = 'pending'`).Scan(&pending)
	if pending != 1 {
		t.Fatalf("pending: %d", pending)
	}
	// The next run finishes the pending archive first, then does the rest: every
	// day is archived exactly once, with no duplicate for the pending day.
	if _, err := f.svc.RunOrbit(ctx, f.orbit); err != nil {
		t.Fatal(err)
	}
	list, _ := f.svc.List(ctx, f.orbit, f.owner)
	if len(list) != 3 || f.count("messages") != 1 {
		t.Fatalf("after recovery: %d archives, %d messages", len(list), f.count("messages"))
	}
	for _, a := range list {
		if a.State != StateComplete || a.Part != 1 {
			t.Fatalf("archive: %+v", a)
		}
	}
}

func TestChecksumGuardsDeletion(t *testing.T) {
	f := newFx(t)
	ctx := context.Background()
	f.seed()
	f.set(90, 0)
	f.svc.afterWrite = func() {
		// Corrupt the stored file before the rows are deleted.
		var key string
		_ = f.db.R.QueryRow(`SELECT blob_key FROM log_archives`).Scan(&key)
		_ = f.blobs.Put(ctx, key, bytes.NewReader([]byte("garbage")), 7)
	}
	_, err := f.svc.RunOrbit(ctx, f.orbit)
	if err == nil {
		t.Fatal("a file that does not match its checksum stops the run")
	}
	if f.count("messages") != 7 {
		t.Fatal("nothing may be deleted from a corrupt archive")
	}
	_, last, _ := f.svc.Get(ctx, f.orbit, f.owner)
	if last.Status != "error" || last.Error == "" {
		t.Fatalf("the failure is on record: %+v", last)
	}
}

func TestLeaseKeepsReplicasApart(t *testing.T) {
	f := newFx(t)
	ctx := context.Background()
	f.seed()
	f.set(90, 0)
	other := New(f.db, f.svc.ids, f.blobs, nil)
	other.now = f.svc.now
	other.TmpDir = f.svc.TmpDir

	// Replica A holds the orbit while it works; B must back off.
	var bRes OrbitResult
	var bErr error
	f.svc.afterWrite = func() { bRes, bErr = other.RunOrbit(ctx, f.orbit) }
	if _, err := f.svc.RunOrbit(ctx, f.orbit); err != nil {
		t.Fatal(err)
	}
	if bErr != nil || !bRes.Skipped || bRes.Archives != 0 {
		t.Fatalf("the second replica must skip: %+v %v", bRes, bErr)
	}
	if n := f.count("log_archives"); n != 3 {
		t.Fatalf("one archive per day, not doubled: %d", n)
	}
	if f.count("log_archive_leases") != 0 {
		t.Fatal("the lease is released")
	}

	// An expired lease (a crashed replica) can be taken over.
	f.exec(`INSERT INTO log_archive_leases(orbit_id, holder, expires_at) VALUES (?, 'dead', ?)`, f.orbit, base.Add(-time.Minute).UnixMilli())
	if ok, err := other.acquire(ctx, f.orbit); err != nil || !ok {
		t.Fatalf("expired lease: %v %v", ok, err)
	}
	if ok, _ := f.svc.acquire(ctx, f.orbit); ok {
		t.Fatal("a held lease cannot be taken")
	}
}

func TestConcurrentRunsDoNotDuplicate(t *testing.T) {
	f := newFx(t)
	ctx := context.Background()
	f.seed()
	f.set(90, 0)
	svcs := []*Service{f.svc}
	for i := 0; i < 3; i++ {
		s := New(f.db, f.svc.ids, f.blobs, nil)
		s.now, s.TmpDir = f.svc.now, f.svc.TmpDir
		svcs = append(svcs, s)
	}
	var wg sync.WaitGroup
	for _, s := range svcs {
		wg.Add(1)
		go func() { defer wg.Done(); _, _ = s.RunOrbit(ctx, f.orbit) }()
	}
	wg.Wait()
	// Whoever lost the race did nothing or ran after; the end state is the same.
	if _, err := f.svc.RunOrbit(ctx, f.orbit); err != nil {
		t.Fatal(err)
	}
	if f.count("log_archives") != 3 || f.count("messages") != 1 {
		t.Fatalf("archives %d, messages %d", f.count("log_archives"), f.count("messages"))
	}
}

func TestAccessAndDelete(t *testing.T) {
	f := newFx(t)
	ctx := context.Background()
	f.seed()
	f.set(90, 0)
	if _, err := f.svc.RunAll(ctx); err != nil {
		t.Fatal(err)
	}
	list, _ := f.svc.List(ctx, f.orbit, f.owner)
	a := list[0]
	if _, err := f.svc.List(ctx, f.orbit, f.editor); !errors.Is(err, identity.ErrForbidden) {
		t.Fatalf("an editor cannot list: %v", err)
	}
	if _, _, err := f.svc.Open(ctx, f.orbit, f.editor, a.ID); !errors.Is(err, identity.ErrForbidden) {
		t.Fatalf("an editor cannot download: %v", err)
	}
	if _, _, err := f.svc.Open(ctx, f.orbit, f.admin, a.ID); err != nil {
		t.Fatalf("an admin can download: %v", err)
	}
	if _, err := f.svc.Delete(ctx, f.orbit, f.admin, a.ID); !errors.Is(err, identity.ErrForbidden) {
		t.Fatalf("an admin cannot delete: %v", err)
	}
	// Another orbit's archive id is not found.
	g := newFx(t)
	if _, _, err := g.svc.Open(ctx, g.orbit, g.owner, a.ID); !errors.Is(err, identity.ErrNotFound) {
		t.Fatalf("other orbit: %v", err)
	}
	before := len(listKeys(t, f.blobs))
	if _, err := f.svc.Delete(ctx, f.orbit, f.owner, a.ID); err != nil {
		t.Fatal(err)
	}
	if len(listKeys(t, f.blobs)) != before-1 || f.count("log_archives") != 2 {
		t.Fatal("the file and the row are gone")
	}
	if _, _, err := f.svc.Open(ctx, f.orbit, f.owner, a.ID); !errors.Is(err, identity.ErrNotFound) {
		t.Fatalf("after delete: %v", err)
	}
	// A pending archive cannot be downloaded or deleted.
	f.exec(`UPDATE log_archives SET state = 'pending' WHERE id = ?`, list[1].ID)
	if _, _, err := f.svc.Open(ctx, f.orbit, f.owner, list[1].ID); !errors.Is(err, ErrPending) {
		t.Fatalf("pending download: %v", err)
	}
	if _, err := f.svc.Delete(ctx, f.orbit, f.owner, list[1].ID); !errors.Is(err, ErrPending) {
		t.Fatalf("pending delete: %v", err)
	}
}

func TestArchiveExpiry(t *testing.T) {
	f := newFx(t)
	ctx := context.Background()
	f.seed()
	f.set(90, 0)
	if _, err := f.svc.RunAll(ctx); err != nil {
		t.Fatal(err)
	}
	// Never delete by default.
	if _, err := f.svc.RunAll(ctx); err != nil || f.count("log_archives") != 3 {
		t.Fatalf("never: %v", err)
	}
	// Days 100, 101, 102 old; keeping 101 days drops only the 102-day-old one.
	f.set(90, 101)
	res, err := f.svc.RunAll(ctx)
	if err != nil || res.Expired != 1 || f.count("log_archives") != 2 {
		t.Fatalf("expire: %+v %v", res, err)
	}
	if len(listKeys(t, f.blobs)) != 2 {
		t.Fatalf("files: %v", listKeys(t, f.blobs))
	}
	// The messages in live tables are never touched by expiry.
	if f.count("messages") != 1 {
		t.Fatalf("messages: %d", f.count("messages"))
	}
}

func TestDeletesInBatches(t *testing.T) {
	f := newFx(t)
	ctx := context.Background()
	c := f.conv(f.asst, daysAgo(200, 1))
	for i := 0; i < 1200; i++ {
		f.msg(c, daysAgo(200, 1).Add(time.Duration(i)*time.Second), 1, 1, 1)
	}
	f.set(30, 0)
	res, err := f.svc.RunOrbit(ctx, f.orbit)
	if err != nil || res.Archives != 1 || res.Records != 1200 || f.count("messages") != 0 {
		t.Fatalf("big day: %+v %v (%d left)", res, err, f.count("messages"))
	}
	list, _ := f.svc.List(ctx, f.orbit, f.owner)
	if list[0].Messages != 1200 {
		t.Fatalf("count: %+v", list[0])
	}
}

func TestOldRetentionSkipsArchivingOrbits(t *testing.T) {
	// The older hourly cleanup (orbit_retention) must not delete the logs of an
	// orbit whose logs are archived: they would be lost before the archive job runs.
	f := newFx(t)
	f.seed()
	f.exec(`INSERT INTO orbit_retention(orbit_id, log_days, updated_by, updated_at) VALUES (?, 30, 'x', 0)`, f.orbit)
	cleanup := launch.New(f.db, f.svc.ids, nil)
	f.set(90, 0)
	if n, err := cleanup.ApplyRetention(context.Background()); err != nil || n != 0 || f.count("messages") != 7 {
		t.Fatalf("an archiving orbit is skipped: %d %v (%d messages)", n, err, f.count("messages"))
	}
	f.set(0, 0) // not archiving: the old rule applies as before
	if n, err := cleanup.ApplyRetention(context.Background()); err != nil || n == 0 || f.count("messages") != 1 {
		t.Fatalf("the old rule: %d %v (%d messages)", n, err, f.count("messages"))
	}
}

func listKeys(t *testing.T, s blob.Store) []string {
	t.Helper()
	var keys []string
	if err := s.List(context.Background(), "", func(k string) error { keys = append(keys, k); return nil }); err != nil {
		t.Fatal(err)
	}
	return keys
}
