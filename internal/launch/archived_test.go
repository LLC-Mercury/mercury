package launch

import (
	"context"
	"fmt"
	"reflect"
	"sort"
	"testing"
	"time"

	"mercury/internal/blob"
	"mercury/internal/logarchive"
	"mercury/internal/store"
)

// seedTraffic makes a few days of traffic for two assistants and a flow: the
// archived ones 110 to 116 days ago, the live ones in the last week. Hours are
// around noon UTC so a viewer's time zone does not move a record to another day.
func seedTraffic(t *testing.T, db *store.DB) {
	t.Helper()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.W.Exec(q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	exec(`INSERT INTO assistants(id, orbit_id, name, config_json, created_by, created_at, updated_at) VALUES ('a2', 'o1', 'Sales', '{}', 'ed', 0, 0)`)
	exec(`INSERT INTO flows(id, orbit_id, kind, name, graph_json, created_by, created_at, updated_by, updated_at) VALUES ('f1', 'o1', 'flow', 'Report', '{}', 'ed', 0, 'ed', 0)`)
	today := time.Now().UTC().Truncate(24 * time.Hour)
	var days []int
	for n := 116; n >= 110; n-- {
		days = append(days, n)
	}
	days = append(days, 6, 5, 4, 3, 2, 1, 0)
	for i, n := range days {
		at := func(h int) int64 { return today.AddDate(0, 0, -n).Add(time.Duration(h) * time.Hour).UnixMilli() }
		c1, c2 := fmt.Sprintf("c1-%d", n), fmt.Sprintf("c2-%d", n)
		exec(`INSERT INTO conversations(id, assistant_id, end_user, source, created_at, updated_at) VALUES (?, 'a1', ?, 'web', ?, ?)`, c1, "v:"+c1, at(9), at(9))
		exec(`INSERT INTO conversations(id, assistant_id, account_id, source, created_at, updated_at) VALUES (?, 'a2', 'ed', 'console', ?, ?)`, c2, at(10), at(10))
		status := "done"
		if i%3 == 0 {
			status = "error"
		}
		exec(`INSERT INTO messages(id, conversation_id, query, answer, status, tokens_in, tokens_out, cost_micros, latency_ms, created_at, annotation_id)
			VALUES (?, ?, 'q', 'a', ?, ?, ?, ?, ?, ?, ?)`, "m1-"+c1, c1, status, 10+i, 20+i, 100+i, 1000+i, at(9), nil)
		exec(`INSERT INTO messages(id, conversation_id, query, answer, status, tokens_in, tokens_out, cost_micros, latency_ms, created_at, annotation_id)
			VALUES (?, ?, 'q2', 'a', 'done', 1, 2, 3, 400, ?, 'ann')`, "m2-"+c1, c1, at(10))
		exec(`INSERT INTO messages(id, conversation_id, query, answer, status, tokens_in, tokens_out, cost_micros, latency_ms, created_at)
			VALUES (?, ?, 'q', 'a', 'done', 5, 6, 7, 800, ?)`, "m-"+c2, c2, at(11))
		exec(`INSERT INTO flow_runs(id, flow_id, orbit_id, source, status, end_user, tokens_in, tokens_out, cost_micros, elapsed_ms, created_at)
			VALUES (?, 'f1', 'o1', 'api', ?, ?, 3, 4, 5, 2000, ?)`, fmt.Sprintf("r-%d", n), map[bool]string{true: "failed", false: "succeeded"}[i%4 == 0], fmt.Sprintf("k:%d", n), at(12))
		exec(`INSERT INTO flow_runs(id, flow_id, orbit_id, source, status, end_user, tokens_in, tokens_out, cost_micros, elapsed_ms, created_at)
			VALUES (?, 'f1', 'o1', 'console', 'succeeded', 'k:test', 3, 4, 5, 100, ?)`, fmt.Sprintf("rc-%d", n), at(13))
		if i%2 == 0 {
			exec(`INSERT INTO feedback(target_id, app_id, orbit_id, rating, author, created_at) VALUES (?, 'a1', 'o1', ?, 'x', ?)`, "m1-"+c1, 1-2*(i%4/2), at(12))
		}
	}
}

func comparable(st *Stats) Stats {
	out := *st
	out.Days = append([]Day(nil), st.Days...)
	for i := range out.Days {
		out.Days[i].Archived = false
	}
	out.Totals.Archived = false
	out.Apps = append([]AppStat(nil), st.Apps...)
	sort.Slice(out.Apps, func(i, j int) bool { return out.Apps[i].ID < out.Apps[j].ID })
	return out
}

// Insights adds the archive's daily summary to the live rows: the same
// charts and totals before and after the old days move into files.
func TestInsightsAreContinuousAcrossTheArchive(t *testing.T) {
	s, db := setup(t)
	ctx := context.Background()
	seedTraffic(t, db)
	type view struct {
		app      string
		days, tz int
	}
	views := []view{{"", 365, 0}, {"", 365, 180}, {"", 365, -300}, {"a1", 365, 0}, {"f1", 365, 0}, {"a2", 365, 120}, {"", 118, 0}}
	before := make([]Stats, len(views))
	for i, v := range views {
		st, err := s.Stats(ctx, "o1", "ed", v.app, v.days, v.tz)
		if err != nil {
			t.Fatal(err)
		}
		before[i] = comparable(st)
	}
	if before[0].Totals.Messages != 14*3 || before[0].Totals.Runs != 14 {
		t.Fatalf("seed: %+v", before[0].Totals)
	}

	arch := logarchive.New(db, nil, blob.NewFS(t.TempDir()), nil)
	arch.TmpDir = t.TempDir()
	if _, err := db.W.Exec(`INSERT INTO orbit_log_archive(orbit_id, live_days, archive_days, updated_at) VALUES ('o1', 90, 0, 0)`); err != nil {
		t.Fatal(err)
	}
	res, err := arch.RunOrbit(ctx, "o1")
	if err != nil || res.Archives != 7 {
		t.Fatalf("archive: %+v %v", res, err)
	}
	var live int
	db.R.QueryRow(`SELECT COUNT(*) FROM messages`).Scan(&live)
	if live != 7*3 {
		t.Fatalf("the old messages should have left the live table: %d", live)
	}

	for i, v := range views {
		st, err := s.Stats(ctx, "o1", "ed", v.app, v.days, v.tz)
		if err != nil {
			t.Fatal(err)
		}
		got := comparable(st)
		// People are counted per day, app and source in the summary: a person who
		// came on several days (the console account of a2 here) is counted once per
		// archived day, so the period's distinct people can only be overcounted.
		// Everything else is exact.
		if got.Totals.Users < before[i].Totals.Users {
			t.Errorf("%+v: people fell from %d to %d", v, before[i].Totals.Users, got.Totals.Users)
		}
		got.Totals.Users, before[i].Totals.Users = 0, 0
		for a := range got.Apps {
			if got.Apps[a].Users < before[i].Apps[a].Users {
				t.Errorf("%+v: people of %s fell", v, got.Apps[a].ID)
			}
			got.Apps[a].Users, before[i].Apps[a].Users = 0, 0
		}
		if !reflect.DeepEqual(got.Totals, before[i].Totals) {
			t.Errorf("%+v: totals\n got %+v\nwant %+v", v, got.Totals, before[i].Totals)
		}
		if !reflect.DeepEqual(got.Days, before[i].Days) {
			for d := range got.Days {
				if !reflect.DeepEqual(got.Days[d], before[i].Days[d]) {
					t.Errorf("%+v: day %s\n got %+v\nwant %+v", v, got.Days[d].Day, got.Days[d], before[i].Days[d])
					break
				}
			}
		}
		if !reflect.DeepEqual(got.Apps, before[i].Apps) {
			t.Errorf("%+v: apps\n got %+v\nwant %+v", v, got.Apps, before[i].Apps)
		}
	}

	// The charts say which days come from the archive.
	st, _ := s.Stats(ctx, "o1", "ed", "", 365, 0)
	archived := 0
	for _, d := range st.Days {
		if d.Archived {
			archived++
			if d.Messages == 0 {
				t.Errorf("archived day %s is empty", d.Day)
			}
		}
	}
	if archived != 7 {
		t.Errorf("archived days: %d", archived)
	}
	// Logs hold the live turns only, and say what the archive covers.
	turns, err := s.Logs(ctx, "o1", "ed", LogFilter{Limit: 200})
	if err != nil || len(turns) != 7*3+7*2 {
		t.Fatalf("logs: %d %v", len(turns), err)
	}
	r, err := s.Archived(ctx, "o1", "ed", "")
	want := time.Now().UTC().Truncate(24*time.Hour).AddDate(0, 0, -116).Format("2006-01-02")
	if err != nil || r == nil || r.From != want {
		t.Fatalf("archived range: %+v %v", r, err)
	}
	if r, err := s.Archived(ctx, "o1", "ed", "nobody"); err != nil || r != nil {
		t.Fatalf("an app with no archive: %+v %v", r, err)
	}
}

// Nothing archived: no archived range, nothing added.
func TestNoArchiveMeansNoArchivedRange(t *testing.T) {
	s, _ := setup(t)
	if r, err := s.Archived(context.Background(), "o1", "ed", ""); err != nil || r != nil {
		t.Fatalf("%+v %v", r, err)
	}
}
