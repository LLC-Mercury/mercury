package logarchive

import (
	"context"
	"database/sql"
	"errors"
	"testing"
)

type sums struct {
	rows, answers, runs, users, errs, tin, tout, cost, timed, dur, likes, dislikes, moderated, annotated, settled int64
}

func (f *fx) sums(where string) sums {
	f.t.Helper()
	var s sums
	err := f.db.R.QueryRow(`SELECT COUNT(*), COALESCE(SUM(answers),0), COALESCE(SUM(runs),0), COALESCE(SUM(users),0), COALESCE(SUM(errors),0),
		COALESCE(SUM(tokens_in),0), COALESCE(SUM(tokens_out),0), COALESCE(SUM(cost_micros),0), COALESCE(SUM(timed),0), COALESCE(SUM(duration_ms),0),
		COALESCE(SUM(likes),0), COALESCE(SUM(dislikes),0), COALESCE(SUM(moderated),0), COALESCE(SUM(annotated),0), COALESCE(SUM(settled),0)
		FROM insight_summary WHERE `+where).Scan(&s.rows, &s.answers, &s.runs, &s.users, &s.errs, &s.tin, &s.tout, &s.cost, &s.timed, &s.dur,
		&s.likes, &s.dislikes, &s.moderated, &s.annotated, &s.settled)
	if err != nil {
		f.t.Fatal(err)
	}
	return s
}

// richSeed adds, to the usual three old days, what the summary also counts:
// who wrote, from where, errors, time, moderation, ready answers and ratings.
func (f *fx) richSeed() {
	f.seed()
	f.exec(`UPDATE conversations SET end_user = 'v:' || id, source = 'web'`)
	f.exec(`UPDATE messages SET latency_ms = 40 WHERE created_at < ?`, daysAgo(50, 0).UnixMilli())
	// The second message of each old day failed, was flagged and answered from a ready answer.
	f.exec(`UPDATE messages SET status = 'error', moderated = 'input', annotation_id = 'ann' WHERE tokens_in = 1 AND tokens_out = 2`)
	f.exec(`UPDATE flow_runs SET elapsed_ms = 300, end_user = 'v:run', moderated = 'output' WHERE created_at < ?`, daysAgo(50, 0).UnixMilli())
	f.exec(`UPDATE flow_runs SET status = 'failed' WHERE id = (SELECT MIN(id) FROM flow_runs WHERE status = 'succeeded')`)
	f.exec(`INSERT INTO feedback(target_id, app_id, orbit_id, rating, author, created_at) SELECT id, ?, ?, 1, 'x', 1 FROM messages WHERE tokens_in = 10`, f.asst, f.orbit)
	f.exec(`INSERT INTO feedback(target_id, app_id, orbit_id, rating, author, created_at) SELECT id, ?, ?, -1, 'x', 1 FROM messages WHERE tokens_in = 1 AND tokens_out = 2`, f.asst, f.orbit)
}

func TestSummaryHoldsWhatLeaves(t *testing.T) {
	f := newFx(t)
	ctx := context.Background()
	f.richSeed()
	f.set(90, 0)
	if _, err := f.svc.RunOrbit(ctx, f.orbit); err != nil {
		t.Fatal(err)
	}
	all := f.sums(`settled = 1`)
	// Three days; each has one assistant row (web) and one flow row (api).
	want := sums{rows: 6, answers: 6, runs: 3, users: 3 + 3 /*one conversation a day, one visitor a day; one run user a day*/, errs: 3 + 1,
		tin: 3*11 + 3*10, tout: 3*22 + 3*5, cost: 3*150 + 3*7, timed: 9, dur: 6*40 + 3*300, likes: 3, dislikes: 3, moderated: 3 + 3, annotated: 3, settled: 6}
	want.users = 6
	if all != want {
		t.Fatalf("summary\n got %+v\nwant %+v", all, want)
	}
	var kind, source string
	if err := f.db.R.QueryRow(`SELECT kind, source FROM insight_summary WHERE app_id = ? LIMIT 1`, f.flow).Scan(&kind, &source); err != nil || kind != "flow" || source != "api" {
		t.Fatalf("flow row: %q %q %v", kind, source, err)
	}
}

func TestSummaryIsIdempotent(t *testing.T) {
	f := newFx(t)
	ctx := context.Background()
	f.richSeed()
	f.set(90, 0)
	if _, err := f.svc.RunOrbit(ctx, f.orbit); err != nil {
		t.Fatal(err)
	}
	first := f.sums(`1 = 1`)
	// A retried job finds nothing to archive and changes nothing.
	if _, err := f.svc.RunOrbit(ctx, f.orbit); err != nil {
		t.Fatal(err)
	}
	if got := f.sums(`1 = 1`); got != first {
		t.Fatalf("second run changed the summary: %+v vs %+v", got, first)
	}
	// Writing an archive's rows again replaces them.
	var id, day string
	if err := f.db.R.QueryRow(`SELECT id, day FROM log_archives ORDER BY day LIMIT 1`).Scan(&id, &day); err != nil {
		t.Fatal(err)
	}
	rows := []SummaryRow{{App: f.asst, Kind: "assistant", Source: "web", Answers: 99}}
	for i := 0; i < 2; i++ {
		if err := f.db.Tx(ctx, func(tx *sql.Tx) error { return writeSummary(ctx, tx, id, f.orbit, day, rows, true) }); err != nil {
			t.Fatal(err)
		}
	}
	var n, answers int64
	f.db.R.QueryRow(`SELECT COUNT(*), SUM(answers) FROM insight_summary WHERE archive_id = ? AND app_id = ? AND source = 'web'`, id, f.asst).Scan(&n, &answers)
	if n != 1 || answers != 99 {
		t.Fatalf("rewritten rows: %d rows, %d answers", n, answers)
	}
}

func TestSummaryWaitsForTheDeletion(t *testing.T) {
	f := newFx(t)
	ctx := context.Background()
	f.richSeed()
	f.set(90, 0)
	f.svc.afterWrite = func() { panic(errors.New("crash")) }
	func() {
		defer func() { _ = recover() }()
		_, _ = f.svc.RunOrbit(ctx, f.orbit)
	}()
	f.svc.afterWrite = nil
	// The file is written and its numbers saved, but no row is deleted yet:
	// the numbers must not be read (the rows are still live).
	if s := f.sums(`settled = 0`); s.rows == 0 || f.sums(`settled = 1`).rows != 0 {
		t.Fatalf("after the crash: %+v", s)
	}
	pending := f.sums(`settled = 0`)
	if _, err := f.svc.RunOrbit(ctx, f.orbit); err != nil {
		t.Fatal(err)
	}
	if left := f.sums(`settled = 0`); left.rows != 0 {
		t.Fatalf("unsettled rows after recovery: %+v", left)
	}
	// The pending day's numbers did not change when it was finished.
	if got := f.sums(`settled = 1`); got.answers != 6 || got.runs != 3 || got.rows != 6 || pending.answers != 2 {
		t.Fatalf("after recovery %+v (pending was %+v)", got, pending)
	}
}

// Archives made before the summary existed get theirs from their files.
func TestSummaryIsBuiltForOlderArchives(t *testing.T) {
	f := newFx(t)
	ctx := context.Background()
	f.richSeed()
	f.set(90, 0)
	if _, err := f.svc.RunOrbit(ctx, f.orbit); err != nil {
		t.Fatal(err)
	}
	want := f.sums(`1 = 1`)
	f.exec(`DELETE FROM insight_summary`)
	if _, err := f.svc.RunOrbit(ctx, f.orbit); err != nil {
		t.Fatal(err)
	}
	if got := f.sums(`1 = 1`); got != want {
		t.Fatalf("rebuilt\n got %+v\nwant %+v", got, want)
	}
}

// An archive file may expire; its numbers name no one and stay.
func TestSummarySurvivesTheArchiveFile(t *testing.T) {
	f := newFx(t)
	ctx := context.Background()
	f.richSeed()
	f.set(90, 30)
	if _, err := f.svc.RunOrbit(ctx, f.orbit); err != nil {
		t.Fatal(err)
	}
	if f.count("log_archives") != 0 {
		t.Fatalf("the archives should have expired: %d", f.count("log_archives"))
	}
	if got := f.sums(`settled = 1`); got.answers != 6 {
		t.Fatalf("summary after expiry: %+v", got)
	}
	// A later run does not try to rebuild them: there is no file to read.
	if _, err := f.svc.RunOrbit(ctx, f.orbit); err != nil {
		t.Fatal(err)
	}
	if got := f.sums(`1 = 1`); got.rows != 6 {
		t.Fatalf("rows: %+v", got)
	}
}
