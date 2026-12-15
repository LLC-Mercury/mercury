package jobs

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/robfig/cron/v3"
)

type cronEntry struct {
	name     string
	schedule cron.Schedule
	kind     string
	payload  any
}

// Scheduler turns cron specs into jobs. Several replicas may run it: each tick is
// claimed with a compare-and-set on cron_state.next_run, so it fires exactly once.
type Scheduler struct {
	q       *Queue
	log     *slog.Logger
	entries []cronEntry
	tick    time.Duration
}

// NewScheduler creates a scheduler that enqueues into q.
func NewScheduler(q *Queue, log *slog.Logger) *Scheduler {
	return &Scheduler{q: q, log: log, tick: 15 * time.Second}
}

// Add registers a schedule. spec is standard 5-field cron or a descriptor like "@every 1h", "@daily".
func (s *Scheduler) Add(name, spec, kind string, payload any) error {
	sched, err := cron.ParseStandard(spec)
	if err != nil {
		return fmt.Errorf("cron %s: %w", name, err)
	}
	s.entries = append(s.entries, cronEntry{name: name, schedule: sched, kind: kind, payload: payload})
	return nil
}

// Run checks due schedules until ctx is cancelled.
func (s *Scheduler) Run(ctx context.Context) {
	t := time.NewTicker(s.tick)
	defer t.Stop()
	for {
		s.RunDue(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// RunDue fires every schedule whose next run time has passed.
func (s *Scheduler) RunDue(ctx context.Context) {
	for _, e := range s.entries {
		if err := s.fire(ctx, e); err != nil && ctx.Err() == nil {
			s.log.Error("cron", "name", e.name, "err", err)
		}
	}
}

func (s *Scheduler) fire(ctx context.Context, e cronEntry) error {
	now := s.q.now()
	db := s.q.db.W
	// First sighting: schedule the next run, do not fire immediately.
	if _, err := db.ExecContext(ctx, `INSERT INTO cron_state(name, next_run) VALUES (?, ?) ON CONFLICT(name) DO NOTHING`,
		e.name, e.schedule.Next(now).UnixMilli()); err != nil {
		return err
	}
	var next int64
	if err := db.QueryRowContext(ctx, `SELECT next_run FROM cron_state WHERE name = ?`, e.name).Scan(&next); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		return err
	}
	if next > now.UnixMilli() {
		return nil
	}
	res, err := db.ExecContext(ctx, `UPDATE cron_state SET next_run = ?, last_run = ? WHERE name = ? AND next_run = ?`,
		e.schedule.Next(now).UnixMilli(), now.UnixMilli(), e.name, next)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil // another replica took this tick
	}
	_, err = s.q.Enqueue(ctx, e.kind, e.payload, EnqueueOptions{DedupeKey: fmt.Sprintf("cron:%s:%d", e.name, next)})
	return err
}
