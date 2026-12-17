// Package jobs is Mercury's built-in background queue and cron (replaces Celery + Redis + beat).
//
// Jobs live in the `jobs` table. A worker claims one with an atomic UPDATE ... RETURNING
// and holds a lease; a heartbeat extends the lease while the handler runs. If a process
// dies, the lease expires and another worker picks the job up again.
package jobs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"runtime/debug"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"

	"mercury/internal/store"
)

// Job is a claimed unit of work.
type Job struct {
	ID          string
	Kind        string
	Payload     json.RawMessage
	Attempt     int
	MaxAttempts int
}

// Handler processes one job. Returning an error schedules a retry with backoff;
// wrap it with Permanent to fail the job immediately.
type Handler func(ctx context.Context, job Job) error

type permanentError struct{ err error }

func (e permanentError) Error() string { return e.err.Error() }
func (e permanentError) Unwrap() error { return e.err }

// Permanent marks an error as not worth retrying.
func Permanent(err error) error { return permanentError{err} }

// Stats are cumulative counters for /metrics.
type Stats struct {
	Done, Failed, Retried atomic.Int64
}

// Queue enqueues and runs jobs.
type Queue struct {
	db       *store.DB
	log      *slog.Logger
	handlers map[string]Handler
	wake     chan struct{}
	lease    time.Duration
	poll     time.Duration
	now      func() time.Time
	Stats    Stats
}

// NewQueue creates a queue. Register handlers before calling Run.
func NewQueue(db *store.DB, log *slog.Logger) *Queue {
	return &Queue{
		db:       db,
		log:      log,
		handlers: map[string]Handler{},
		wake:     make(chan struct{}, 1),
		lease:    2 * time.Minute,
		poll:     2 * time.Second,
		now:      time.Now,
	}
}

// Register binds a handler to a job kind.
func (q *Queue) Register(kind string, h Handler) { q.handlers[kind] = h }

// EnqueueOptions tune a single job.
type EnqueueOptions struct {
	RunAt       time.Time
	Priority    int
	MaxAttempts int
	// DedupeKey makes Enqueue a no-op if a job with the same key already exists.
	DedupeKey string
}

// Enqueue stores a job and wakes an idle worker in this process.
// It returns the job ID, or "" if DedupeKey matched an existing job.
func (q *Queue) Enqueue(ctx context.Context, kind string, payload any, opt EnqueueOptions) (string, error) {
	body, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	if payload == nil {
		body = []byte("{}")
	}
	now := q.now()
	if opt.RunAt.IsZero() {
		opt.RunAt = now
	}
	if opt.MaxAttempts <= 0 {
		opt.MaxAttempts = 5
	}
	id := uuid.Must(uuid.NewV7()).String()
	res, err := q.db.W.ExecContext(ctx, `INSERT INTO jobs(id, kind, payload_json, priority, run_at, max_attempts, dedupe_key, created_at)
		VALUES (?, ?, ?, ?, ?, ?, NULLIF(?, ''), ?) ON CONFLICT(dedupe_key) DO NOTHING`,
		id, kind, string(body), opt.Priority, opt.RunAt.UnixMilli(), opt.MaxAttempts, opt.DedupeKey, now.UnixMilli())
	if err != nil {
		return "", fmt.Errorf("enqueue %s: %w", kind, err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return "", nil
	}
	q.signal()
	return id, nil
}

func (q *Queue) signal() {
	select {
	case q.wake <- struct{}{}:
	default:
	}
}

// Run starts n workers and blocks until ctx is cancelled and running jobs finish.
func (q *Queue) Run(ctx context.Context, n int) {
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			q.worker(ctx)
		}()
	}
	wg.Wait()
}

func (q *Queue) worker(ctx context.Context) {
	timer := time.NewTimer(0)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-q.wake:
		case <-timer.C:
		}
		// Drain everything that is ready before sleeping again.
		for ctx.Err() == nil {
			job, err := q.claim(ctx)
			if err != nil {
				if ctx.Err() == nil {
					q.log.Error("claim job", "err", err)
				}
				break
			}
			if job == nil {
				break
			}
			q.signal() // let another idle worker check for more work
			q.execute(ctx, job)
		}
		timer.Reset(q.poll + time.Duration(rand.Int64N(int64(q.poll/2)))) //nolint:gosec // retry jitter, not security-sensitive
	}
}

// claim atomically takes the next ready job (or one whose lease expired).
func (q *Queue) claim(ctx context.Context) (*Job, error) {
	now := q.now().UnixMilli()
	var j Job
	var payload string
	err := q.db.W.QueryRowContext(ctx, `UPDATE jobs SET status = 'running', lease_until = ?, attempts = attempts + 1
		WHERE id = (
			SELECT id FROM jobs
			WHERE (status = 'queued' AND run_at <= ?) OR (status = 'running' AND lease_until < ?)
			ORDER BY priority DESC, run_at LIMIT 1`+q.db.SkipLocked()+`)
		RETURNING id, kind, payload_json, attempts, max_attempts`,
		now+q.lease.Milliseconds(), now, now).Scan(&j.ID, &j.Kind, &payload, &j.Attempt, &j.MaxAttempts)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	j.Payload = json.RawMessage(payload)
	return &j, nil
}

func (q *Queue) execute(ctx context.Context, job *Job) {
	log := q.log.With("job_id", job.ID, "kind", job.Kind, "attempt", job.Attempt)
	if job.Attempt > job.MaxAttempts {
		q.finish(job, Permanent(errors.New("lease expired too many times")), log)
		return
	}
	h, ok := q.handlers[job.Kind]
	if !ok {
		q.finish(job, Permanent(fmt.Errorf("no handler for kind %q", job.Kind)), log)
		return
	}

	jctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go q.heartbeat(jctx, job.ID)

	start := time.Now()
	err := safeCall(jctx, h, *job)
	log.Debug("job finished", "elapsed_ms", time.Since(start).Milliseconds(), "err", err)
	q.finish(job, err, log)
}

func safeCall(ctx context.Context, h Handler, job Job) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("panic: %v\n%s", r, debug.Stack())
		}
	}()
	return h(ctx, job)
}

func (q *Queue) heartbeat(ctx context.Context, id string) {
	t := time.NewTicker(q.lease / 3)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			_, err := q.db.W.ExecContext(ctx, `UPDATE jobs SET lease_until = ? WHERE id = ? AND status = 'running'`,
				q.now().Add(q.lease).UnixMilli(), id)
			if err != nil && ctx.Err() == nil {
				q.log.Warn("extend job lease", "job_id", id, "err", err)
			}
		}
	}
}

func (q *Queue) finish(job *Job, jobErr error, log *slog.Logger) {
	// Use a fresh context: the job's outcome must be recorded even during shutdown.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	now := q.now()
	var err error
	switch {
	case jobErr == nil:
		q.Stats.Done.Add(1)
		_, err = q.db.W.ExecContext(ctx, `UPDATE jobs SET status = 'done', lease_until = NULL, last_error = NULL, finished_at = ? WHERE id = ?`,
			now.UnixMilli(), job.ID)
	case errors.As(jobErr, new(permanentError)) || job.Attempt >= job.MaxAttempts:
		q.Stats.Failed.Add(1)
		log.Error("job failed", "err", jobErr)
		_, err = q.db.W.ExecContext(ctx, `UPDATE jobs SET status = 'failed', lease_until = NULL, last_error = ?, finished_at = ? WHERE id = ?`,
			truncate(jobErr.Error(), 4000), now.UnixMilli(), job.ID)
	default:
		q.Stats.Retried.Add(1)
		next := now.Add(Backoff(job.Attempt))
		log.Warn("job will retry", "err", jobErr, "retry_at", next)
		_, err = q.db.W.ExecContext(ctx, `UPDATE jobs SET status = 'queued', lease_until = NULL, last_error = ?, run_at = ? WHERE id = ?`,
			truncate(jobErr.Error(), 4000), next.UnixMilli(), job.ID)
	}
	if err != nil {
		log.Error("record job result", "err", err)
	}
}

// Backoff returns the delay before retry number attempt: 2^attempt seconds with
// ±20% jitter, capped at one hour.
func Backoff(attempt int) time.Duration {
	if attempt > 12 {
		attempt = 12
	}
	d := time.Duration(1<<attempt) * time.Second
	if d > time.Hour {
		d = time.Hour
	}
	jitter := time.Duration(rand.Int64N(int64(d)/5*2+1)) - d/5 //nolint:gosec // retry jitter, not security-sensitive
	return d + jitter
}

// Cleanup deletes finished jobs older than keep. Failed jobs are kept twice as long.
func (q *Queue) Cleanup(ctx context.Context, keep time.Duration) (int64, error) {
	now := q.now()
	res, err := q.db.W.ExecContext(ctx, `DELETE FROM jobs WHERE (status = 'done' AND finished_at < ?) OR (status = 'failed' AND finished_at < ?)`,
		now.Add(-keep).UnixMilli(), now.Add(-2*keep).UnixMilli())
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}
