package trigger

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"

	"mercury/internal/flow"
	"mercury/internal/identity"
	"mercury/internal/jobs"
	"mercury/internal/secrets"
	"mercury/internal/store"
)

// ---- fakes ----

type roles map[string]string

func (r roles) Role(_ context.Context, _, account string) (string, error) {
	if role, ok := r[account]; ok {
		return role, nil
	}
	return "", identity.ErrNotFound
}

type run struct {
	flowID, source, endUser string
	inputs                  map[string]any
}

type fakeFlows struct {
	mu    sync.Mutex
	forms map[string]*flow.AppForm
	runs  []run
	err   error  // returned by RunAsApp before a run starts
	state string // status of finished runs
}

func (f *fakeFlows) LiveForm(_ context.Context, _, flowID string) (*flow.AppForm, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	form, ok := f.forms[flowID]
	if !ok {
		return nil, flow.ErrNotPublished
	}
	return form, nil
}

func (f *fakeFlows) RunAsApp(_ context.Context, _, flowID, source, endUser string, in flow.RunInput,
	onStart func(string, string) error, _ func(flow.Event)) (*flow.RunResult, error) {
	f.mu.Lock()
	if f.err != nil {
		err := f.err
		f.mu.Unlock()
		return nil, err
	}
	f.runs = append(f.runs, run{flowID, source, endUser, in.Inputs})
	id := "run-" + string(rune('a'+len(f.runs)-1))
	status := f.state
	f.mu.Unlock()
	if status == "" {
		status = "succeeded"
	}
	if onStart != nil {
		if err := onStart(id, ""); err != nil {
			return nil, err
		}
	}
	res := &flow.RunResult{RunID: id, Status: status}
	if status == "failed" {
		res.Error = "boom"
	}
	return res, nil
}

func (f *fakeFlows) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.runs)
}

type fakeQueue struct {
	mu   sync.Mutex
	jobs []jobs.Job
}

func (q *fakeQueue) Enqueue(_ context.Context, kind string, payload any, opt jobs.EnqueueOptions) (string, error) {
	b, _ := json.Marshal(payload)
	q.mu.Lock()
	defer q.mu.Unlock()
	q.jobs = append(q.jobs, jobs.Job{ID: opt.DedupeKey, Kind: kind, Payload: b, Attempt: 1, MaxAttempts: opt.MaxAttempts})
	return opt.DedupeKey, nil
}

func (q *fakeQueue) take() []jobs.Job {
	q.mu.Lock()
	defer q.mu.Unlock()
	out := q.jobs
	q.jobs = nil
	return out
}

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *clock) set(t time.Time) {
	c.mu.Lock()
	c.t = t
	c.mu.Unlock()
}

type fixture struct {
	db    *store.DB
	keys  *secrets.Keyring
	flows *fakeFlows
	queue *fakeQueue
	clock *clock
	svc   *Service
}

func (fx *fixture) service() *Service {
	return New(fx.db, fx.keys, roles{"ed": identity.RoleEditor, "vw": identity.RoleViewer}, fx.flows, fx.queue,
		Options{Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Now: fx.clock.now})
}

var form = &flow.AppForm{Kind: "flow", Inputs: []flow.InputField{
	{Name: "topic", Type: "text", Required: true},
	{Name: "count", Type: "number"},
	{Name: "tone", Type: "select", Options: []string{"calm", "loud"}},
}}

func setup(t *testing.T) *fixture {
	t.Helper()
	ctx := context.Background()
	db, err := store.Open(ctx, filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err := db.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	key := make([]byte, 32)
	rand.Read(key)
	keys, _ := secrets.NewKeyring(key)
	dek, _ := keys.NewWrappedDEK()
	must := func(_ any, err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(db.W.Exec(`INSERT INTO orbits(id, name, created_at) VALUES ('o1', 'Orbit', 0)`))
	must(db.W.Exec(`INSERT INTO secrets_keys(orbit_id, wrapped_dek, created_at) VALUES ('o1', ?, 0)`, dek))
	// f1: published flow; f2: draft only; f3: published chat flow.
	for _, f := range []struct{ id, kind, live string }{{"f1", "flow", "v1"}, {"f2", "flow", ""}, {"f3", "chat", "v3"}} {
		var live any
		if f.live != "" {
			live = f.live
		}
		must(db.W.Exec(`INSERT INTO flows(id, orbit_id, kind, name, graph_json, live_version_id, created_by, created_at, updated_by, updated_at)
			VALUES (?, 'o1', ?, 'F', '{"nodes":[],"edges":[]}', ?, 'ed', 0, 'ed', 0)`, f.id, f.kind, live))
	}
	fx := &fixture{db: db, keys: keys, queue: &fakeQueue{},
		flows: &fakeFlows{forms: map[string]*flow.AppForm{"f1": form, "f3": {Kind: "chat"}}},
		clock: &clock{t: time.Date(2026, 3, 28, 12, 0, 0, 0, time.UTC)}}
	fx.svc = fx.service()
	return fx
}

func ptr[T any](v T) *T { return &v }

func schedule(spec, tz string, inputs map[string]any) Input {
	return Input{Kind: KindSchedule, Cron: ptr(spec), Timezone: ptr(tz), Inputs: &inputs}
}

func reason(err error) string {
	var ve *identity.ValidationError
	if errors.As(err, &ve) {
		return ve.Field + ":" + ve.Reason
	}
	if err == nil {
		return ""
	}
	return err.Error()
}

// ---- tests ----

func TestNextRunInTimeZone(t *testing.T) {
	cases := []struct {
		spec, tz string
		from     time.Time
		want     string
	}{
		// 09:00 in Moscow (UTC+3) is 06:00 UTC.
		{"0 9 * * *", "Europe/Moscow", time.Date(2026, 3, 28, 12, 0, 0, 0, time.UTC), "2026-03-29T06:00:00Z"},
		// Berlin moves to summer time on 29 March 2026: 09:00 is then 07:00 UTC.
		{"0 9 * * *", "Europe/Berlin", time.Date(2026, 3, 28, 12, 0, 0, 0, time.UTC), "2026-03-29T07:00:00Z"},
		{"0 9 * * *", "Europe/Berlin", time.Date(2026, 3, 27, 12, 0, 0, 0, time.UTC), "2026-03-28T08:00:00Z"},
		// Mondays at 08:30 in New York.
		{"30 8 * * 1", "America/New_York", time.Date(2026, 3, 28, 12, 0, 0, 0, time.UTC), "2026-03-30T12:30:00Z"},
		{"@hourly", "UTC", time.Date(2026, 3, 28, 12, 10, 0, 0, time.UTC), "2026-03-28T13:00:00Z"},
		{"@every 90m", "UTC", time.Date(2026, 3, 28, 12, 0, 0, 0, time.UTC), "2026-03-28T13:30:00Z"},
	}
	for _, c := range cases {
		sched, loc, err := parseSchedule(c.spec, c.tz)
		if err != nil {
			t.Fatalf("%s %s: %v", c.spec, c.tz, err)
		}
		if got := nextRun(sched, loc, c.from).UTC().Format(time.RFC3339); got != c.want {
			t.Errorf("%s in %s after %s: got %s, want %s", c.spec, c.tz, c.from, got, c.want)
		}
	}
}

func TestValidation(t *testing.T) {
	fx := setup(t)
	ctx := context.Background()
	in := map[string]any{"topic": "news"}
	cases := []struct {
		flowID string
		in     Input
		want   string
	}{
		{"f1", schedule("*/1 * * *", "UTC", in), "cron:invalid"},
		{"f1", schedule("", "UTC", in), "cron:required"},
		{"f1", schedule("@every 30s", "UTC", in), "cron:too_often"},
		{"f1", schedule("CRON_TZ=Asia/Tokyo 0 9 * * *", "UTC", in), "cron:invalid"},
		{"f1", schedule("0 9 * * *", "Mars/Olympus", in), "timezone:invalid"},
		{"f1", schedule("0 9 30 2 *", "UTC", in), "cron:never"},
		{"f1", schedule("0 9 * * *", "UTC", map[string]any{}), "inputs.topic:required"},
		{"f1", schedule("0 9 * * *", "UTC", map[string]any{"topic": "x", "nope": 1}), "inputs.nope:unknown"},
		{"f1", schedule("0 9 * * *", "UTC", map[string]any{"topic": "x", "tone": "shy"}), "inputs.tone:not_an_option"},
		{"f1", Input{Kind: "email"}, "kind:invalid"},
		{"f2", schedule("0 9 * * *", "UTC", in), flow.ErrNotPublished.Error()},
		{"f3", schedule("0 9 * * *", "UTC", nil), ErrChatFlow.Error()},
		{"nope", schedule("0 9 * * *", "UTC", in), identity.ErrNotFound.Error()},
	}
	for i, c := range cases {
		_, _, err := fx.svc.Create(ctx, "o1", "ed", c.flowID, c.in)
		if got := reason(err); got != c.want {
			t.Errorf("case %d: got %q, want %q", i, got, c.want)
		}
	}
	// A webhook's fixed inputs are defaults: required fields may come later.
	if _, _, err := fx.svc.Create(ctx, "o1", "ed", "f1", Input{Kind: KindWebhook, Inputs: &map[string]any{"count": 3}}); err != nil {
		t.Fatalf("webhook defaults: %v", err)
	}
	// Viewers read, editors write.
	if _, _, err := fx.svc.Create(ctx, "o1", "vw", "f1", schedule("0 9 * * *", "UTC", in)); !errors.Is(err, identity.ErrForbidden) {
		t.Fatalf("viewer create: %v", err)
	}
	if _, err := fx.svc.List(ctx, "o1", "vw", "f1"); err != nil {
		t.Fatalf("viewer list: %v", err)
	}
	// At most MaxPerFlow per flow.
	for i := 1; i < MaxPerFlow; i++ {
		if _, _, err := fx.svc.Create(ctx, "o1", "ed", "f1", schedule("@hourly", "UTC", in)); err != nil {
			t.Fatalf("trigger %d: %v", i, err)
		}
	}
	if _, _, err := fx.svc.Create(ctx, "o1", "ed", "f1", schedule("@hourly", "UTC", in)); !errors.Is(err, ErrTooMany) {
		t.Fatalf("over the limit: %v", err)
	}
}

func TestScheduleFiresOnceAcrossReplicas(t *testing.T) {
	fx := setup(t)
	ctx := context.Background()
	tr, _, err := fx.svc.Create(ctx, "o1", "ed", "f1", schedule("0 9 * * *", "Europe/Moscow", map[string]any{"topic": "news"}))
	if err != nil {
		t.Fatal(err)
	}
	if got := tr.NextRunAt.UTC().Format(time.RFC3339); got != "2026-03-29T06:00:00Z" {
		t.Fatalf("next run %s", got)
	}
	if tr.Timezone != "Europe/Moscow" || tr.Name != "0 9 * * *" {
		t.Fatalf("trigger %+v", tr)
	}
	fx.svc.RunDue(ctx)
	if n := len(fx.queue.take()); n != 0 {
		t.Fatalf("fired early: %d", n)
	}

	// Two replicas race over the same due firing.
	fx.clock.set(time.Date(2026, 3, 29, 6, 0, 30, 0, time.UTC))
	other := fx.service()
	var wg sync.WaitGroup
	for _, s := range []*Service{fx.svc, other, fx.svc, other} {
		wg.Add(1)
		go func(s *Service) { defer wg.Done(); s.RunDue(ctx) }(s)
	}
	wg.Wait()
	queued := fx.queue.take()
	if len(queued) != 1 {
		t.Fatalf("want one job, got %d", len(queued))
	}
	if queued[0].Kind != JobKind {
		t.Fatalf("job kind %s", queued[0].Kind)
	}
	tr, _ = fx.svc.Get(ctx, "o1", "vw", "f1", tr.ID)
	if got := tr.NextRunAt.UTC().Format(time.RFC3339); got != "2026-03-30T06:00:00Z" {
		t.Fatalf("next run after firing %s", got)
	}

	// The job runs the live flow as the trigger and records the outcome.
	if err := fx.svc.HandleJob(ctx, queued[0]); err != nil {
		t.Fatal(err)
	}
	if len(fx.flows.runs) != 1 {
		t.Fatalf("runs %v", fx.flows.runs)
	}
	r := fx.flows.runs[0]
	if r.flowID != "f1" || r.source != "trigger" || r.endUser != "trigger:"+tr.ID || r.inputs["topic"] != "news" {
		t.Fatalf("run %+v", r)
	}
	tr, _ = fx.svc.Get(ctx, "o1", "vw", "f1", tr.ID)
	if tr.LastStatus != "succeeded" || tr.LastRunID != "run-a" || tr.LastRunAt == nil {
		t.Fatalf("recorded %+v", tr)
	}

	// A failed run is recorded with its error.
	fx.flows.state = "failed"
	fx.clock.set(time.Date(2026, 3, 30, 6, 0, 1, 0, time.UTC))
	fx.svc.RunDue(ctx)
	for _, j := range fx.queue.take() {
		if err := fx.svc.HandleJob(ctx, j); err != nil {
			t.Fatal(err)
		}
	}
	tr, _ = fx.svc.Get(ctx, "o1", "vw", "f1", tr.ID)
	if tr.LastStatus != "failed" || tr.LastError != "boom" || tr.LastRunID != "run-b" {
		t.Fatalf("recorded failure %+v", tr)
	}

	// A busy server is retried by the queue, then recorded.
	fx.flows.err = flow.ErrBusy
	j := jobs.Job{Kind: JobKind, Payload: queued[0].Payload, Attempt: 1, MaxAttempts: 3}
	if err := fx.svc.HandleJob(ctx, j); !errors.Is(err, flow.ErrBusy) {
		t.Fatalf("busy should retry: %v", err)
	}
	j.Attempt = 3
	if err := fx.svc.HandleJob(ctx, j); err != nil {
		t.Fatalf("last attempt: %v", err)
	}
	tr, _ = fx.svc.Get(ctx, "o1", "vw", "f1", tr.ID)
	if tr.LastStatus != "failed" || tr.LastError == "" {
		t.Fatalf("recorded busy %+v", tr)
	}
}

func TestMissedFiringsCollapse(t *testing.T) {
	fx := setup(t)
	ctx := context.Background()
	if _, _, err := fx.svc.Create(ctx, "o1", "ed", "f1", schedule("@hourly", "UTC", map[string]any{"topic": "x"})); err != nil {
		t.Fatal(err)
	}
	// The server was off for a day.
	fx.clock.set(fx.clock.now().Add(24*time.Hour + 5*time.Minute))
	fx.svc.RunDue(ctx)
	fx.svc.RunDue(ctx)
	if n := len(fx.queue.take()); n != 1 {
		t.Fatalf("want one firing for the missed day, got %d", n)
	}
}

func TestWhatDoesNotFire(t *testing.T) {
	fx := setup(t)
	ctx := context.Background()
	in := map[string]any{"topic": "x"}
	off, _, err := fx.svc.Create(ctx, "o1", "ed", "f1", Input{Kind: KindSchedule, Cron: ptr("@hourly"), Inputs: &in, Enabled: ptr(false)})
	if err != nil {
		t.Fatal(err)
	}
	// Triggers are made on runnable flows only, so the unpublished and chat
	// cases move a trigger onto such a flow behind the service's back.
	unpub, _, err := fx.svc.Create(ctx, "o1", "ed", "f1", schedule("@hourly", "UTC", in))
	if err != nil {
		t.Fatal(err)
	}
	fx.db.W.Exec(`INSERT INTO flows(id, orbit_id, kind, name, graph_json, created_by, created_at, updated_by, updated_at)
		VALUES ('f4', 'o1', 'flow', 'F', '{}', 'ed', 0, 'ed', 0)`)
	fx.db.W.Exec(`UPDATE flow_triggers SET flow_id = 'f4' WHERE id = ?`, unpub.ID)
	chat, _, err := fx.svc.Create(ctx, "o1", "ed", "f1", schedule("@hourly", "UTC", in))
	if err != nil {
		t.Fatal(err)
	}
	fx.db.W.Exec(`UPDATE flow_triggers SET flow_id = 'f3' WHERE id = ?`, chat.ID)

	fx.clock.set(fx.clock.now().Add(2 * time.Hour))
	fx.svc.RunDue(ctx)
	if n := len(fx.queue.take()); n != 0 {
		t.Fatalf("queued %d jobs", n)
	}
	if got, _ := fx.svc.Get(ctx, "o1", "vw", "f1", off.ID); got.LastStatus != "" {
		t.Fatalf("disabled trigger fired: %+v", got)
	}
	if got, _ := fx.svc.Get(ctx, "o1", "vw", "f4", unpub.ID); got.LastStatus != "skipped" {
		t.Fatalf("unpublished: %+v", got)
	}
	if got, _ := fx.svc.Get(ctx, "o1", "vw", "f3", chat.ID); got.LastStatus != "skipped" {
		t.Fatalf("chat: %+v", got)
	}
	if fx.flows.count() != 0 {
		t.Fatal("a flow ran")
	}

	// Turning a schedule on counts the next run from now, so it does not
	// fire at once for the time it was off.
	got, err := fx.svc.Update(ctx, "o1", "ed", "f1", off.ID, Input{Enabled: ptr(true)})
	if err != nil {
		t.Fatal(err)
	}
	if !got.NextRunAt.After(fx.clock.now()) {
		t.Fatalf("next run %v is not after now", got.NextRunAt)
	}
}

func TestWebhook(t *testing.T) {
	fx := setup(t)
	ctx := context.Background()
	tr, creds, err := fx.svc.Create(ctx, "o1", "ed", "f1", Input{Kind: KindWebhook, Name: ptr("CRM"), Inputs: &map[string]any{"count": 2}})
	if err != nil {
		t.Fatal(err)
	}
	if creds == nil || creds.Secret == "" || !tr.Signed || tr.TokenPrefix == "" || tr.NextRunAt != nil {
		t.Fatalf("created %+v %+v", tr, creds)
	}
	var sealed []byte
	fx.db.R.QueryRow(`SELECT secret_sealed FROM flow_triggers WHERE id = ?`, tr.ID).Scan(&sealed)
	if len(sealed) == 0 || string(sealed) == creds.Secret {
		t.Fatal("secret is not sealed")
	}
	body := []byte(`{"topic":"launch","extra":"ignored"}`)
	ts := strconv.FormatInt(fx.clock.now().Unix(), 10)
	sig := "sha256=" + hex.EncodeToString(Sign(creds.Secret, ts, body))

	if _, err := fx.svc.Fire(ctx, creds.Token, "sha256=00", ts, body); !errors.Is(err, ErrBadSignature) {
		t.Fatalf("bad signature: %v", err)
	}
	if _, err := fx.svc.Fire(ctx, creds.Token, "", ts, body); !errors.Is(err, ErrBadSignature) {
		t.Fatalf("no signature: %v", err)
	}
	// The timestamp is part of what is signed: changing it breaks the signature.
	if _, err := fx.svc.Fire(ctx, creds.Token, sig, ts+"1", body); !errors.Is(err, ErrBadSignature) {
		t.Fatalf("other timestamp: %v", err)
	}
	// A correctly signed but old call is refused.
	old := strconv.FormatInt(fx.clock.now().Add(-6*time.Minute).Unix(), 10)
	if _, err := fx.svc.Fire(ctx, creds.Token, "sha256="+hex.EncodeToString(Sign(creds.Secret, old, body)), old, body); !errors.Is(err, ErrStale) {
		t.Fatalf("old call: %v", err)
	}
	if _, err := fx.svc.Fire(ctx, TokenPrefix+"nope", sig, ts, body); !errors.Is(err, ErrUnknownHook) {
		t.Fatalf("unknown: %v", err)
	}
	runID, err := fx.svc.Fire(ctx, creds.Token, sig, ts, body)
	if err != nil || runID == "" {
		t.Fatalf("fire: %q %v", runID, err)
	}
	// The same signed call sent again is a replay.
	if _, err := fx.svc.Fire(ctx, creds.Token, sig, ts, body); !errors.Is(err, ErrReplay) {
		t.Fatalf("replay: %v", err)
	}
	r := fx.flows.runs[0]
	if r.inputs["topic"] != "launch" || r.inputs["count"] != 2.0 || r.inputs["extra"] != nil || r.source != Source {
		t.Fatalf("inputs %+v", r)
	}
	bad := []byte(`[1,2]`)
	if _, err := fx.svc.Fire(ctx, creds.Token, "sha256="+hex.EncodeToString(Sign(creds.Secret, ts, bad)), ts, bad); !errors.Is(err, ErrBadBody) {
		t.Fatalf("array body: %v", err)
	}

	// Rotating replaces the address and the secret; dropping the signature works too.
	_, fresh, err := fx.svc.Rotate(ctx, "o1", "ed", "f1", tr.ID, ptr(false))
	if err != nil {
		t.Fatal(err)
	}
	if fresh.Secret != "" || fresh.Token == creds.Token {
		t.Fatalf("rotated %+v", fresh)
	}
	if _, err := fx.svc.Fire(ctx, creds.Token, sig, ts, body); !errors.Is(err, ErrUnknownHook) {
		t.Fatalf("old token: %v", err)
	}
	if _, err := fx.svc.Fire(ctx, fresh.Token, "", "", body); err != nil {
		t.Fatalf("unsigned: %v", err)
	}
	// Disabled hooks are unknown to callers.
	if _, err := fx.svc.Update(ctx, "o1", "ed", "f1", tr.ID, Input{Enabled: ptr(false)}); err != nil {
		t.Fatal(err)
	}
	if _, err := fx.svc.Fire(ctx, fresh.Token, "", "", body); !errors.Is(err, ErrUnknownHook) {
		t.Fatalf("disabled: %v", err)
	}
	if _, _, err := fx.svc.Rotate(ctx, "o1", "vw", "f1", tr.ID, nil); !errors.Is(err, identity.ErrForbidden) {
		t.Fatalf("viewer rotate: %v", err)
	}
}

// A run that waits for a person leaves the trigger "waiting"; when it ends
// later (flow.Service.OnFinish) the trigger shows the final status. Other
// runs, and older runs of the trigger, do not touch it.
func TestWaitingRunEndsLater(t *testing.T) {
	fx := setup(t)
	ctx := context.Background()
	tr, _, err := fx.svc.Create(ctx, "o1", "ed", "f1", schedule("0 9 * * *", "UTC", map[string]any{"topic": "news"}))
	if err != nil {
		t.Fatal(err)
	}
	fx.flows.state = "waiting"
	fx.clock.set(time.Date(2026, 3, 29, 9, 0, 1, 0, time.UTC))
	fx.svc.RunDue(ctx)
	for _, j := range fx.queue.take() {
		if err := fx.svc.HandleJob(ctx, j); err != nil {
			t.Fatal(err)
		}
	}
	tr, _ = fx.svc.Get(ctx, "o1", "vw", "f1", tr.ID)
	if tr.LastStatus != "waiting" || tr.LastRunID != "run-a" {
		t.Fatalf("paused run %+v", tr)
	}
	fx.svc.RunEnded(flow.RunEnd{OrbitID: "o1", FlowID: "f1", Source: "api", EndUser: "trigger:" + tr.ID,
		Result: &flow.RunResult{RunID: "run-a", Status: "failed"}})
	fx.svc.RunEnded(flow.RunEnd{OrbitID: "o1", FlowID: "f1", Source: Source, EndUser: "trigger:" + tr.ID,
		Result: &flow.RunResult{RunID: "run-old", Status: "failed"}})
	tr, _ = fx.svc.Get(ctx, "o1", "vw", "f1", tr.ID)
	if tr.LastStatus != "waiting" {
		t.Fatalf("touched by another run %+v", tr)
	}
	fx.svc.RunEnded(flow.RunEnd{OrbitID: "o1", FlowID: "f1", Source: Source, EndUser: "trigger:" + tr.ID,
		Result: &flow.RunResult{RunID: "run-a", Status: "failed", Error: "nobody answered in time"}})
	tr, _ = fx.svc.Get(ctx, "o1", "vw", "f1", tr.ID)
	if tr.LastStatus != "failed" || tr.LastError != "nobody answered in time" {
		t.Fatalf("finished run %+v", tr)
	}
}

// A signed call whose run did not start (the server was busy) can be retried
// as-is; once a run started, the same call is a replay again.
func TestWebhookRetryAfterFailedStart(t *testing.T) {
	fx := setup(t)
	ctx := context.Background()
	_, creds, err := fx.svc.Create(ctx, "o1", "ed", "f1", Input{Kind: KindWebhook})
	if err != nil {
		t.Fatal(err)
	}
	body := []byte(`{"topic":"launch"}`)
	ts := strconv.FormatInt(fx.clock.now().Unix(), 10)
	sig := "sha256=" + hex.EncodeToString(Sign(creds.Secret, ts, body))

	fx.flows.mu.Lock()
	fx.flows.err = flow.ErrBusy
	fx.flows.mu.Unlock()
	if _, err := fx.svc.Fire(ctx, creds.Token, sig, ts, body); !errors.Is(err, flow.ErrBusy) {
		t.Fatalf("busy: %v", err)
	}
	fx.flows.mu.Lock()
	fx.flows.err = nil
	fx.flows.mu.Unlock()
	if runID, err := fx.svc.Fire(ctx, creds.Token, sig, ts, body); err != nil || runID == "" {
		t.Fatalf("retry after busy: %q %v", runID, err)
	}
	if _, err := fx.svc.Fire(ctx, creds.Token, sig, ts, body); !errors.Is(err, ErrReplay) {
		t.Fatalf("replay after the run started: %v", err)
	}
	if n := fx.flows.count(); n != 1 {
		t.Fatalf("runs started: %d", n)
	}
}
