package events

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"log/slog"
	"sync"
	"time"

	"mercury/internal/store"
)

// DBOptions tune the shared transport.
type DBOptions struct {
	// Poll is how often a process looks for new rows (default 250 ms). On
	// PostgreSQL the tail loop is woken by LISTEN/NOTIFY instead, and Poll is
	// only the safety net for a missed notification (default 5 s).
	Poll time.Duration
	// Keep is how long rows stay in the table (default 10 minutes).
	Keep time.Duration
	Log  *slog.Logger
}

const (
	tailBatch    = 500
	maxOutbox    = 20000
	trimInterval = 30 * time.Second
)

type pending struct {
	topic, typ string
	data       []byte
	at         time.Time
}

// shared is the cross-process transport: the bus_events table.
//
// Publish delivers to local subscribers at once (no wait for the database)
// and queues the event; a writer goroutine inserts the queue in batches. A
// tail goroutine reads rows with an ID above the last seen one and gives
// those of other processes to local subscribers, once each (the cursor only
// moves forward). Own rows are skipped by their origin.
type shared struct {
	bus    *Bus
	db     *store.DB
	origin string
	opt    DBOptions

	mu      sync.Mutex
	out     []pending
	dropped int64
	wake    chan struct{}

	hmu     sync.Mutex
	lastErr error
	lastOK  time.Time

	cancel    context.CancelFunc
	wg        sync.WaitGroup // tail loop
	writerWG  sync.WaitGroup // writer loop
	stop      chan struct{}  // closed by close: the writer drains and exits
	closeOnce sync.Once
}

// UseDB switches the bus to the shared transport. Call it once, right after
// NewBus and before anything publishes; ctx ends the background loops (Close
// also does, and first writes out what is queued).
func (b *Bus) UseDB(ctx context.Context, db *store.DB, o DBOptions) error {
	if b.shared != nil {
		return errors.New("events: the shared transport is already on")
	}
	var wake <-chan struct{}
	if db.PG() {
		ch, err := db.Listen(ctx, "mercury_events")
		if err != nil {
			return err
		}
		wake = ch
		if o.Poll <= 0 {
			o.Poll = 5 * time.Second
		}
	}
	if o.Poll <= 0 {
		o.Poll = 250 * time.Millisecond
	}
	if o.Keep <= 0 {
		o.Keep = 10 * time.Minute
	}
	if o.Log == nil {
		o.Log = slog.Default()
	}
	var idb [8]byte
	if _, err := rand.Read(idb[:]); err != nil {
		return err
	}
	s := &shared{bus: b, db: db, origin: hex.EncodeToString(idb[:]), opt: o, wake: make(chan struct{}, 1), stop: make(chan struct{}), lastOK: time.Now()}
	// Start after what is already there: older events are not ours to deliver.
	var last int64
	if err := db.R.QueryRowContext(ctx, `SELECT COALESCE(MAX(id), 0) FROM bus_events`).Scan(&last); err != nil {
		return err
	}
	ctx, s.cancel = context.WithCancel(ctx)
	b.shared = s
	s.wg.Add(1)
	s.writerWG.Add(1)
	go func() { defer s.writerWG.Done(); s.write(ctx) }()
	go func() { defer s.wg.Done(); s.tail(ctx, last, wake) }()
	return nil
}

// Transport is "memory" or "db".
func (b *Bus) Transport() string {
	if b.shared != nil {
		return "db"
	}
	return "memory"
}

// Health reports whether the transport works: nil for memory, and for db nil
// unless reading or writing the table keeps failing.
func (b *Bus) Health() error {
	if b.shared == nil {
		return nil
	}
	return b.shared.health()
}

// Close stops the shared transport after writing out queued events. It is
// safe without one.
func (b *Bus) Close() {
	if b.shared != nil {
		b.shared.close()
	}
}

func (s *shared) health() error {
	s.hmu.Lock()
	defer s.hmu.Unlock()
	if s.lastErr != nil && time.Since(s.lastOK) > 5*time.Second {
		return errors.New("events table unavailable: " + s.lastErr.Error())
	}
	return nil
}

func (s *shared) ok() {
	s.hmu.Lock()
	s.lastErr, s.lastOK = nil, time.Now()
	s.hmu.Unlock()
}

func (s *shared) fail(err error) {
	s.hmu.Lock()
	if s.lastErr == nil {
		s.opt.Log.Warn("events: shared transport", "err", err)
	}
	s.lastErr = err
	s.hmu.Unlock()
}

func (s *shared) enqueue(topic, typ string, data []byte, at time.Time) {
	s.mu.Lock()
	if len(s.out) >= maxOutbox {
		// The database has been unreachable for a long time: keep the newest.
		s.out = s.out[1:]
		s.dropped++
	}
	s.out = append(s.out, pending{topic, typ, data, at})
	s.mu.Unlock()
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

func (s *shared) take() []pending {
	s.mu.Lock()
	defer s.mu.Unlock()
	batch := s.out
	s.out = nil
	return batch
}

func (s *shared) requeue(batch []pending) {
	s.mu.Lock()
	s.out = append(batch, s.out...)
	if over := len(s.out) - maxOutbox; over > 0 {
		s.out = s.out[over:]
		s.dropped += int64(over)
	}
	s.mu.Unlock()
}

func (s *shared) flush(ctx context.Context) error {
	batch := s.take()
	if len(batch) == 0 {
		return nil
	}
	err := s.db.Tx(ctx, func(tx *sql.Tx) error {
		if s.db.PG() {
			// Tailing reads "id > last", so rows must become visible in id order. Two
			// concurrent writers would not: a later id could commit first and the
			// earlier one then be skipped. One writer at a time (lock held to
			// commit) makes commit order the id order.
			if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(7264329102)`); err != nil {
				return err
			}
		}
		st, err := tx.PrepareContext(ctx, `INSERT INTO bus_events(topic, type, data, origin, created_at) VALUES (?, ?, ?, ?, ?)`)
		if err != nil {
			return err
		}
		defer func() { _ = st.Close() }()
		for _, p := range batch {
			if _, err := st.ExecContext(ctx, p.topic, p.typ, string(p.data), s.origin, p.at.UnixMilli()); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		s.requeue(batch)
		return err
	}
	return nil
}

func (s *shared) write(ctx context.Context) {
	retry := time.NewTimer(time.Hour)
	retry.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-s.stop:
			s.drain()
			return
		case <-s.wake:
		case <-retry.C:
		}
		if err := s.flush(ctx); err != nil {
			if ctx.Err() != nil {
				return
			}
			s.fail(err)
			retry.Reset(time.Second)
		} else {
			s.ok()
		}
	}
}

func (s *shared) tail(ctx context.Context, last int64, notified <-chan struct{}) {
	tick := time.NewTicker(s.opt.Poll)
	defer tick.Stop()
	var lastTrim time.Time
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		case <-notified:
		}
		for {
			n, next, err := s.readOnce(ctx, last)
			if err != nil {
				if ctx.Err() == nil {
					s.fail(err)
				}
				break
			}
			last = next
			s.ok()
			if n < tailBatch {
				break
			}
		}
		if time.Since(lastTrim) > trimInterval {
			lastTrim = time.Now()
			cutoff := time.Now().Add(-s.opt.Keep).UnixMilli()
			if _, err := s.db.W.ExecContext(ctx, `DELETE FROM bus_events WHERE created_at < ?`, cutoff); err != nil && ctx.Err() == nil {
				s.fail(err)
			}
		}
	}
}

// readOnce delivers the rows of other processes among the next tailBatch after
// last and returns how many rows it read and the new cursor.
func (s *shared) readOnce(ctx context.Context, last int64) (int, int64, error) {
	rows, err := s.db.R.QueryContext(ctx,
		`SELECT id, topic, type, data, origin, created_at FROM bus_events WHERE id > ? ORDER BY id LIMIT ?`, last, tailBatch)
	if err != nil {
		return 0, last, err
	}
	type row struct {
		topic, typ, data string
		at               int64
	}
	var got []row
	read := 0
	for rows.Next() {
		var (
			id     int64
			r      row
			origin string
		)
		if err := rows.Scan(&id, &r.topic, &r.typ, &r.data, &origin, &r.at); err != nil {
			_ = rows.Close() //nolint:sqlclosecheck // closed eagerly: the connection is needed again below
			return 0, last, err
		}
		last = id
		read++
		if origin != s.origin {
			got = append(got, r)
		}
	}
	err = rows.Err()
	_ = rows.Close()
	if err != nil {
		return 0, last, err
	}
	for _, r := range got {
		s.bus.deliver(r.topic, r.typ, []byte(r.data), time.UnixMilli(r.at))
	}
	return read, last, nil
}

// drain writes out everything queued, for at most closeWait. It runs on the
// writer goroutine, so no batch can be in flight elsewhere while it checks.
func (s *shared) drain() {
	deadline := time.Now().Add(closeWait)
	for {
		ctx, cancel := context.WithDeadline(context.Background(), deadline)
		err := s.flush(ctx)
		cancel()
		s.mu.Lock()
		empty := len(s.out) == 0
		s.mu.Unlock()
		if err == nil && empty {
			return
		}
		if !time.Now().Before(deadline) {
			s.opt.Log.Warn("events: events left unwritten at close", "err", err)
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
}

const closeWait = 2 * time.Second

// close has the writer (the only goroutine that takes batches) drain the
// queue first, and only then stops the tail loop. Cancelling earlier would
// abort a batch the writer had already taken and lose it.
func (s *shared) close() {
	s.closeOnce.Do(func() { close(s.stop) })
	s.writerWG.Wait()
	s.cancel()
	s.wg.Wait()
}
