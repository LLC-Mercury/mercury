package jobs

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"mercury/internal/store"
)

func newTestQueue(t *testing.T) *Queue {
	t.Helper()
	ctx := context.Background()
	db, err := store.Open(ctx, filepath.Join(t.TempDir(), "jobs.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err := db.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	q := NewQueue(db, slog.New(slog.NewTextHandler(io.Discard, nil)))
	q.poll = 20 * time.Millisecond
	return q
}

func status(t *testing.T, q *Queue, id string) (st string, attempts int) {
	t.Helper()
	if err := q.db.R.QueryRow(`SELECT status, attempts FROM jobs WHERE id = ?`, id).Scan(&st, &attempts); err != nil {
		t.Fatal(err)
	}
	return
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("timed out")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestJobRunsOnce(t *testing.T) {
	q := newTestQueue(t)
	var runs atomic.Int32
	q.Register("hello", func(ctx context.Context, j Job) error {
		runs.Add(1)
		return nil
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go q.Run(ctx, 4)

	id, err := q.Enqueue(ctx, "hello", map[string]string{"a": "b"}, EnqueueOptions{})
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { st, _ := status(t, q, id); return st == "done" })
	time.Sleep(100 * time.Millisecond)
	if runs.Load() != 1 {
		t.Fatalf("ran %d times", runs.Load())
	}
}

func TestRetryThenPermanentFailure(t *testing.T) {
	q := newTestQueue(t)
	var runs atomic.Int32
	q.Register("flaky", func(ctx context.Context, j Job) error {
		if runs.Add(1) == 1 {
			return errors.New("temporary")
		}
		return Permanent(errors.New("give up"))
	})
	ctx := context.Background()
	id, _ := q.Enqueue(ctx, "flaky", nil, EnqueueOptions{})

	job, _ := q.claim(ctx)
	q.execute(ctx, job)
	if st, _ := status(t, q, id); st != "queued" {
		t.Fatalf("after first error want queued, got %s", st)
	}
	// Make the retry due now.
	q.db.W.Exec(`UPDATE jobs SET run_at = 0 WHERE id = ?`, id)
	job, _ = q.claim(ctx)
	q.execute(ctx, job)
	if st, attempts := status(t, q, id); st != "failed" || attempts != 2 {
		t.Fatalf("want failed after 2 attempts, got %s/%d", st, attempts)
	}
}

func TestPanicIsRecovered(t *testing.T) {
	q := newTestQueue(t)
	q.Register("boom", func(ctx context.Context, j Job) error { panic("bad") })
	ctx := context.Background()
	id, _ := q.Enqueue(ctx, "boom", nil, EnqueueOptions{MaxAttempts: 1})
	job, _ := q.claim(ctx)
	q.execute(ctx, job)
	if st, _ := status(t, q, id); st != "failed" {
		t.Fatalf("want failed, got %s", st)
	}
}

func TestExpiredLeaseIsReclaimed(t *testing.T) {
	q := newTestQueue(t)
	ctx := context.Background()
	id, _ := q.Enqueue(ctx, "x", nil, EnqueueOptions{})
	if j, _ := q.claim(ctx); j == nil || j.ID != id {
		t.Fatal("first claim")
	}
	if j, _ := q.claim(ctx); j != nil {
		t.Fatal("job under lease must not be claimed twice")
	}
	q.db.W.Exec(`UPDATE jobs SET lease_until = 0 WHERE id = ?`, id)
	j, _ := q.claim(ctx)
	if j == nil || j.Attempt != 2 {
		t.Fatalf("expired lease must be reclaimed, got %+v", j)
	}
}

func TestDedupeKey(t *testing.T) {
	q := newTestQueue(t)
	ctx := context.Background()
	a, _ := q.Enqueue(ctx, "x", nil, EnqueueOptions{DedupeKey: "k"})
	b, _ := q.Enqueue(ctx, "x", nil, EnqueueOptions{DedupeKey: "k"})
	if a == "" || b != "" {
		t.Fatalf("dedupe failed: %q %q", a, b)
	}
}

func TestCronFiresOncePerTickAcrossReplicas(t *testing.T) {
	q := newTestQueue(t)
	now := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	q.now = func() time.Time { return now }
	s1, s2 := NewScheduler(q, q.log), NewScheduler(q, q.log)
	for _, s := range []*Scheduler{s1, s2} {
		if err := s.Add("tick", "@every 1m", "tick", nil); err != nil {
			t.Fatal(err)
		}
	}
	ctx := context.Background()
	s1.RunDue(ctx) // first sighting only schedules
	now = now.Add(61 * time.Second)
	s1.RunDue(ctx)
	s2.RunDue(ctx)
	var n int
	q.db.R.QueryRow(`SELECT COUNT(*) FROM jobs WHERE kind = 'tick'`).Scan(&n)
	if n != 1 {
		t.Fatalf("want exactly 1 job, got %d", n)
	}
}

func TestBackoffBounds(t *testing.T) {
	for a := 1; a < 20; a++ {
		d := Backoff(a)
		if d <= 0 || d > time.Hour+time.Hour/5 {
			t.Fatalf("attempt %d: %v", a, d)
		}
	}
}
