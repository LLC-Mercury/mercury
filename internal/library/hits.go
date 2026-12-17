package library

import (
	"context"
	"database/sql"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	hitFlushEvery = time.Second
	hitBatch      = 200 // passages per UPDATE
)

// hitCounter collects how often passages were used until the next flush.
// Searches add to it in memory, so they never wait for a passage row; one
// UPDATE per second per process writes the sums.
type hitCounter struct {
	mu     sync.Mutex
	delta  map[int64]int64
	timer  *time.Timer // set while a flush is scheduled
	closed bool
}

// countHits records which passages answers used; it never blocks a search.
func (s *Service) countHits(hits []Hit) {
	if len(hits) == 0 {
		return
	}
	c := &s.hits
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return
	}
	if c.delta == nil {
		c.delta = map[int64]int64{}
	}
	seen := make(map[int64]bool, len(hits))
	for _, h := range hits {
		if !seen[h.PassageID] { // a passage counts once per search
			seen[h.PassageID] = true
			c.delta[h.PassageID]++
		}
	}
	// No standing goroutine: a timer is set when the first hit arrives, so an
	// idle service holds nothing and a Service nobody closes leaks nothing.
	if c.timer == nil {
		c.timer = time.AfterFunc(hitFlushEvery, func() { s.flushHits() })
	}
}

// flushHits writes the collected counts. Passages go in ascending id order, in
// batches, each batch in one transaction that on PostgreSQL first locks its
// rows in that order, so flushes of two processes cannot deadlock. A batch
// that fails is dropped: hit counts are statistics.
func (s *Service) flushHits() {
	c := &s.hits
	c.mu.Lock()
	delta := c.delta
	c.delta, c.timer = nil, nil
	c.mu.Unlock()
	if len(delta) == 0 {
		return
	}
	ids := make([]int64, 0, len(delta))
	for id := range delta {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	for len(ids) > 0 {
		n := min(len(ids), hitBatch)
		s.writeHits(ctx, ids[:n], delta)
		ids = ids[n:]
	}
}

func (s *Service) writeHits(ctx context.Context, ids []int64, delta map[int64]int64) {
	list := strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")
	lockArgs := make([]any, len(ids))
	values := make([]string, len(ids))
	setArgs := make([]any, 0, 2*len(ids))
	for i, id := range ids {
		lockArgs[i] = id
		values[i] = "(CAST(? AS BIGINT), CAST(? AS BIGINT))"
		setArgs = append(setArgs, id, delta[id])
	}
	err := s.db.TxCommitted(ctx, func(tx *sql.Tx) error {
		if s.db.PG() {
			// An UPDATE does not lock in the order of its list, so lock first.
			rows, err := tx.QueryContext(ctx, `SELECT id FROM passages WHERE id IN (`+list+`) ORDER BY id FOR UPDATE`, lockArgs...) //nolint:gosec // only placeholders and fixed identifiers are concatenated; values are bound arguments
			if err != nil {
				return err
			}
			_ = rows.Close() //nolint:sqlclosecheck // closed eagerly: the connection is needed again below
		}
		_, err := tx.ExecContext(ctx, `WITH v(id, d) AS (VALUES `+strings.Join(values, ",")+`)
			UPDATE passages SET hits = hits + v.d FROM v WHERE passages.id = v.id`, setArgs...)
		return err
	})
	if err != nil {
		s.opt.Log.Warn("count passage hits", "passages", len(ids), "err", err)
	}
}

// Close writes the pending hit counts and stops counting. Call it before the
// database is closed.
func (s *Service) Close() {
	c := &s.hits
	c.mu.Lock()
	c.closed = true
	if c.timer != nil {
		c.timer.Stop()
	}
	c.mu.Unlock()
	s.flushHits()
	s.refreshes.Wait()
}
