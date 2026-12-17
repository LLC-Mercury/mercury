// Package logarchive keeps the live log tables small. An orbit chooses how
// many days conversations, messages, flow runs and their node runs (traces)
// stay in the database. A daily job moves older records into one gzip JSONL
// file per orbit per day in blob storage, lists the file in log_archives and
// deletes the archived rows in small batches. Archives can be listed,
// downloaded and (by the owner) deleted, and may expire after N days.
//
// What the archive never touches: the usage and spend totals (orbit_usage,
// budgets, plan counters) are separate running totals, so they do not change
// when messages leave. Feedback ratings and ready answers stay too.
//
// What Insights sees: its charts and totals add the live tables and the daily
// summary (insight_summary), which the job writes per archive file, app and
// source before it deletes anything, so an archived period keeps its answers,
// runs, errors, tokens and cost. Its log list has no archived turns: it says
// so and points to the archive. Each archive row also keeps the counts,
// tokens and cost of its file, shown in the archive list.
package logarchive

import (
	"bufio"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"mercury/internal/blob"
	"mercury/internal/identity"
	"mercury/internal/store"
)

// LiveChoices are the allowed numbers of days to keep logs in the database;
// 0 means forever (nothing is archived).
var LiveChoices = []int{0, 30, 90, 180, 365}

// Archive states.
const (
	StatePending  = "pending"
	StateComplete = "complete"
)

// Errors.
var (
	// ErrPending means the archive is still being written or cleaned up.
	ErrPending = errors.New("the archive is not finished yet")
	// ErrNoStorage means there is no file storage.
	ErrNoStorage = errors.New("file storage is not available")
)

const (
	leaseFor    = 30 * time.Minute
	maxDaysRun  = 62  // days one run archives for an orbit; the rest waits for tomorrow
	batchMsgs   = 500 // messages written per query
	batchRuns   = 100 // flow runs written per query
	deleteBatch = 200 // rows removed per DELETE
)

// Settings are an orbit's choices.
type Settings struct {
	// LiveDays keeps this many days of logs in the database; 0 is forever.
	LiveDays int `json:"live_days"`
	// ArchiveDays deletes archive files older than this; 0 keeps them for ever.
	ArchiveDays int `json:"archive_days"`
}

// LastRun is how the latest archival of the orbit ended.
type LastRun struct {
	At       *time.Time `json:"at"`
	Status   string     `json:"status"` // "", "ok" or "error"
	Error    string     `json:"error,omitempty"`
	Archives int        `json:"archives"`
	Records  int64      `json:"records"`
}

// Archive is one file.
type Archive struct {
	ID            string    `json:"id"`
	Day           string    `json:"day"`
	Part          int       `json:"part"`
	Size          int64     `json:"size"`
	SHA256        string    `json:"sha256"`
	Conversations int64     `json:"conversations"`
	Messages      int64     `json:"messages"`
	FlowRuns      int64     `json:"flow_runs"`
	NodeRuns      int64     `json:"node_runs"`
	TokensIn      int64     `json:"tokens_in"`
	TokensOut     int64     `json:"tokens_out"`
	CostMicros    int64     `json:"cost_micros"`
	State         string    `json:"state"`
	CreatedAt     time.Time `json:"created_at"`

	orbitID string
	key     string
}

// archivePrefix is where every archive file lives: log-archives/<orbit>/.
const archivePrefix = "log-archives/"

// Service archives logs.
type Service struct {
	db    *store.DB
	ids   *identity.Service
	blobs blob.Store
	log   *slog.Logger
	now   func() time.Time
	// TmpDir is where archive files are built before they are stored; empty
	// means the system temp directory.
	TmpDir string

	holder string
	// afterWrite is a test hook: it runs after the archive file is stored and
	// listed, before the live rows are deleted.
	afterWrite func()
}

// New builds the service. blobs may be nil: nothing is archived then.
func New(db *store.DB, ids *identity.Service, blobs blob.Store, log *slog.Logger) *Service {
	if log == nil {
		log = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	return &Service{db: db, ids: ids, blobs: blobs, log: log, now: time.Now, holder: uuid.NewString()}
}

// PurgeOrbit removes the archive files of an orbit that is being deleted (the
// log_archives rows go with the orbit). It lists the orbit's own key prefix, so
// files whose rows are already gone are found too. Call it after the orbit's
// deletion has committed; it returns how many files it removed.
func (s *Service) PurgeOrbit(ctx context.Context, orbitID string) (int, error) {
	if s.blobs == nil || orbitID == "" {
		return 0, nil
	}
	return blob.DeletePrefix(ctx, s.blobs, archivePrefix+orbitID+"/")
}

func validation(field, reason, msg string) error {
	return &identity.ValidationError{Field: field, Reason: reason, Message: msg}
}

func (s *Service) role(ctx context.Context, orbitID, actor string, owner bool) error {
	role, err := s.ids.Role(ctx, orbitID, actor)
	if err != nil {
		return err
	}
	if role == identity.RoleOwner || (!owner && role == identity.RoleAdmin) {
		return nil
	}
	return identity.ErrForbidden
}

// ---- settings ----

// Get returns the orbit's settings and the last run (owners and admins).
func (s *Service) Get(ctx context.Context, orbitID, actor string) (Settings, LastRun, error) {
	if err := s.role(ctx, orbitID, actor, false); err != nil {
		return Settings{}, LastRun{}, err
	}
	return s.settings(ctx, orbitID)
}

func (s *Service) settings(ctx context.Context, orbitID string) (Settings, LastRun, error) {
	var set Settings
	var lr LastRun
	var at int64
	err := s.db.R.QueryRowContext(ctx, `SELECT live_days, archive_days, last_run_at, last_status, last_error, last_archives, last_records
		FROM orbit_log_archive WHERE orbit_id = ?`, orbitID).Scan(&set.LiveDays, &set.ArchiveDays, &at, &lr.Status, &lr.Error, &lr.Archives, &lr.Records)
	if errors.Is(err, sql.ErrNoRows) {
		return Settings{}, LastRun{}, nil
	}
	if at > 0 {
		t := time.UnixMilli(at)
		lr.At = &t
	}
	return set, lr, err
}

// Check validates settings.
func (set Settings) Check() error {
	ok := false
	for _, d := range LiveChoices {
		ok = ok || d == set.LiveDays
	}
	if !ok {
		return validation("live_days", "invalid", "0 (forever), 30, 90, 180 or 365")
	}
	if set.ArchiveDays != 0 && (set.ArchiveDays < 30 || set.ArchiveDays > 3650) {
		return validation("archive_days", "invalid", "0 (never) or from 30 to 3650 days")
	}
	return nil
}

// Set saves the settings (owners and admins). Older logs go at the next daily run.
func (s *Service) Set(ctx context.Context, orbitID, actor string, set Settings) error {
	if err := s.role(ctx, orbitID, actor, false); err != nil {
		return err
	}
	if err := set.Check(); err != nil {
		return err
	}
	_, err := s.db.W.ExecContext(ctx, `INSERT INTO orbit_log_archive(orbit_id, live_days, archive_days, updated_by, updated_at) VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(orbit_id) DO UPDATE SET live_days = excluded.live_days, archive_days = excluded.archive_days,
		updated_by = excluded.updated_by, updated_at = excluded.updated_at`, orbitID, set.LiveDays, set.ArchiveDays, actor, s.now().UnixMilli())
	return err
}

// ---- listing, download, delete ----

const archiveCols = `id, orbit_id, day, part, blob_key, size, sha256, conversations, messages, flow_runs, node_runs, tokens_in, tokens_out, cost_micros, state, created_at`

func scanArchive(r interface{ Scan(...any) error }) (Archive, error) {
	var a Archive
	var created int64
	err := r.Scan(&a.ID, &a.orbitID, &a.Day, &a.Part, &a.key, &a.Size, &a.SHA256, &a.Conversations, &a.Messages, &a.FlowRuns, &a.NodeRuns,
		&a.TokensIn, &a.TokensOut, &a.CostMicros, &a.State, &created)
	a.CreatedAt = time.UnixMilli(created)
	return a, err
}

// List returns the orbit's archives, newest day first (owners and admins).
func (s *Service) List(ctx context.Context, orbitID, actor string) ([]Archive, error) {
	if err := s.role(ctx, orbitID, actor, false); err != nil {
		return nil, err
	}
	rows, err := s.db.R.QueryContext(ctx, `SELECT `+archiveCols+` FROM log_archives WHERE orbit_id = ? ORDER BY day DESC, part DESC`, orbitID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []Archive{}
	for rows.Next() {
		a, err := scanArchive(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

func (s *Service) one(ctx context.Context, orbitID, archiveID string) (Archive, error) {
	a, err := scanArchive(s.db.R.QueryRowContext(ctx, `SELECT `+archiveCols+` FROM log_archives WHERE id = ? AND orbit_id = ?`, archiveID, orbitID))
	if errors.Is(err, sql.ErrNoRows) {
		return a, identity.ErrNotFound
	}
	return a, err
}

// Open returns an archive and its bytes (the gzip file as stored), for owners
// and admins. The caller closes the reader.
func (s *Service) Open(ctx context.Context, orbitID, actor, archiveID string) (Archive, io.ReadCloser, error) {
	if err := s.role(ctx, orbitID, actor, false); err != nil {
		return Archive{}, nil, err
	}
	a, err := s.one(ctx, orbitID, archiveID)
	if err != nil {
		return a, nil, err
	}
	if a.State != StateComplete {
		return a, nil, ErrPending
	}
	if s.blobs == nil {
		return a, nil, ErrNoStorage
	}
	rc, err := s.blobs.Get(ctx, a.key)
	if errors.Is(err, blob.ErrNotFound) {
		return a, nil, identity.ErrNotFound
	}
	return a, rc, err
}

// Delete removes an archive file and its row (owners only).
func (s *Service) Delete(ctx context.Context, orbitID, actor, archiveID string) (Archive, error) {
	if err := s.role(ctx, orbitID, actor, true); err != nil {
		return Archive{}, err
	}
	a, err := s.one(ctx, orbitID, archiveID)
	if err != nil {
		return a, err
	}
	if a.State != StateComplete {
		return a, ErrPending
	}
	return a, s.remove(ctx, a)
}

func (s *Service) remove(ctx context.Context, a Archive) error {
	if s.blobs != nil {
		if err := s.blobs.Delete(ctx, a.key); err != nil {
			return err
		}
	}
	_, err := s.db.W.ExecContext(ctx, `DELETE FROM log_archives WHERE id = ?`, a.ID)
	return err
}

// ---- the job ----

// Result sums up a run over every orbit.
type Result struct {
	Orbits   int
	Skipped  int // orbits another process was already working on
	Archives int
	Records  int64
	Expired  int
}

// RunAll archives every orbit that has retention or archive expiry set. It is
// the daily job; orbits are independent, so one failing does not stop the rest.
func (s *Service) RunAll(ctx context.Context) (Result, error) {
	rows, err := s.db.R.QueryContext(ctx, `SELECT orbit_id FROM orbit_log_archive WHERE live_days > 0 OR archive_days > 0`)
	if err != nil {
		return Result{}, err
	}
	var orbits []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close() //nolint:sqlclosecheck // closed eagerly: the connection is needed again below
			return Result{}, err
		}
		orbits = append(orbits, id)
	}
	_ = rows.Close()
	var res Result
	var errs []error
	for _, id := range orbits {
		if ctx.Err() != nil {
			return res, ctx.Err()
		}
		r, err := s.RunOrbit(ctx, id)
		res.Orbits++
		res.Archives += r.Archives
		res.Records += r.Records
		res.Expired += r.Expired
		if r.Skipped {
			res.Skipped++
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("orbit %s: %w", id, err))
		}
	}
	return res, errors.Join(errs...)
}

// OrbitResult is one orbit's run.
type OrbitResult struct {
	Skipped  bool
	Archives int
	Records  int64
	Expired  int
}

// RunOrbit archives one orbit. When another process holds the orbit's lease
// it does nothing and says Skipped.
func (s *Service) RunOrbit(ctx context.Context, orbitID string) (OrbitResult, error) {
	var res OrbitResult
	if s.blobs == nil {
		return res, ErrNoStorage
	}
	ok, err := s.acquire(ctx, orbitID)
	if err != nil {
		return res, err
	}
	if !ok {
		res.Skipped = true
		return res, nil
	}
	defer s.release(orbitID)
	set, _, err := s.settings(ctx, orbitID)
	if err != nil {
		return res, err
	}
	err = s.work(ctx, orbitID, set, &res)
	s.record(ctx, orbitID, res, err)
	return res, err
}

func (s *Service) work(ctx context.Context, orbitID string, set Settings, res *OrbitResult) error {
	s.backfill(ctx, orbitID) // archives older than the summary
	if set.LiveDays > 0 {
		// Finish what a crashed run left half done.
		pending, err := s.pending(ctx, orbitID)
		if err != nil {
			return err
		}
		for _, a := range pending {
			n, err := s.purge(ctx, a)
			if err != nil {
				return err
			}
			res.Records += n
		}
		cutoff := dayStart(s.now().Add(-time.Duration(set.LiveDays) * 24 * time.Hour))
		last := time.Time{}
		for i := 0; i < maxDaysRun; i++ {
			if err := s.renew(ctx, orbitID); err != nil {
				return err
			}
			day, found, err := s.oldestDay(ctx, orbitID, cutoff)
			if err != nil {
				return err
			}
			if !found || day.Equal(last) {
				break
			}
			last = day
			a, n, err := s.archiveDay(ctx, orbitID, day)
			if err != nil {
				return err
			}
			if a != nil {
				res.Archives++
				res.Records += n
			}
		}
		if err := s.dropEmptyConversations(ctx, orbitID, cutoff); err != nil {
			return err
		}
	}
	if set.ArchiveDays > 0 {
		n, err := s.expire(ctx, orbitID, set.ArchiveDays)
		res.Expired = n
		if err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) record(ctx context.Context, orbitID string, res OrbitResult, runErr error) {
	status, msg := "ok", ""
	if runErr != nil {
		status, msg = "error", runErr.Error()
		if len(msg) > 500 {
			msg = msg[:500]
		}
		for !utf8.ValidString(msg) {
			msg = msg[:len(msg)-1]
		}
	}
	// A fresh context: the run may have ended because ctx was cancelled.
	c, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	if _, err := s.db.W.ExecContext(c, `UPDATE orbit_log_archive SET last_run_at = ?, last_status = ?, last_error = ?, last_archives = ?, last_records = ?
		WHERE orbit_id = ?`, s.now().UnixMilli(), status, msg, res.Archives, res.Records, orbitID); err != nil {
		s.log.Error("log archive: saving the run failed", "orbit", orbitID, "err", err)
	}
}

func dayStart(t time.Time) time.Time {
	t = t.UTC()
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
}

// ---- leases ----

func (s *Service) acquire(ctx context.Context, orbitID string) (bool, error) {
	now := s.now().UnixMilli()
	res, err := s.db.W.ExecContext(ctx, `INSERT INTO log_archive_leases(orbit_id, holder, expires_at) VALUES (?, ?, ?)
		ON CONFLICT(orbit_id) DO UPDATE SET holder = excluded.holder, expires_at = excluded.expires_at
		WHERE log_archive_leases.expires_at < ?`,
		orbitID, s.holder, now+leaseFor.Milliseconds(), now)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n == 1, nil
}

func (s *Service) renew(ctx context.Context, orbitID string) error {
	res, err := s.db.W.ExecContext(ctx, `UPDATE log_archive_leases SET expires_at = ? WHERE orbit_id = ? AND holder = ?`,
		s.now().Add(leaseFor).UnixMilli(), orbitID, s.holder)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return errors.New("the archive lease was lost")
	}
	return nil
}

func (s *Service) release(orbitID string) {
	c, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_, _ = s.db.W.ExecContext(c, `DELETE FROM log_archive_leases WHERE orbit_id = ? AND holder = ?`, orbitID, s.holder)
}

// ---- finding and writing a day ----

const terminal = `status NOT IN ('running', 'paused', 'waiting')`

// oldestDay is the UTC day of the oldest record created before cutoff.
func (s *Service) oldestDay(ctx context.Context, orbitID string, cutoff time.Time) (time.Time, bool, error) {
	var m1, m2 sql.NullInt64
	cut := cutoff.UnixMilli()
	if err := s.db.R.QueryRowContext(ctx, `SELECT MIN(m.created_at) FROM messages m JOIN conversations c ON c.id = m.conversation_id
		JOIN assistants a ON a.id = c.assistant_id WHERE a.orbit_id = ? AND m.created_at < ?`, orbitID, cut).Scan(&m1); err != nil {
		return time.Time{}, false, err
	}
	if err := s.db.R.QueryRowContext(ctx, `SELECT MIN(created_at) FROM flow_runs WHERE orbit_id = ? AND created_at < ? AND `+terminal, orbitID, cut).Scan(&m2); err != nil {
		return time.Time{}, false, err
	}
	switch {
	case m1.Valid && m2.Valid:
		return dayStart(time.UnixMilli(min(m1.Int64, m2.Int64))), true, nil
	case m1.Valid:
		return dayStart(time.UnixMilli(m1.Int64)), true, nil
	case m2.Valid:
		return dayStart(time.UnixMilli(m2.Int64)), true, nil
	}
	return time.Time{}, false, nil
}

type counter struct{ n int64 }

func (c *counter) Write(p []byte) (int, error) { c.n += int64(len(p)); return len(p), nil }

type dumper struct {
	enc    *json.Encoder
	orbit  string
	convs  map[string]bool
	totals Archive
	agg    *aggregator // the day's summary, built from the same records
}

func (d *dumper) line(kind string, data map[string]any) error {
	if d.agg != nil {
		d.agg.add(kind, data)
	}
	return d.enc.Encode(map[string]any{"kind": kind, "orbit_id": d.orbit, "data": data})
}

// archiveDay writes the day's records to a file, stores and lists it, then
// deletes the records. It returns nil when there was nothing to write.
func (s *Service) archiveDay(ctx context.Context, orbitID string, day time.Time) (*Archive, int64, error) {
	lo, hi := day.UnixMilli(), day.Add(24*time.Hour).UnixMilli()
	tmp, err := os.CreateTemp(s.TmpDir, "mercury-logarchive-*.jsonl.gz")
	if err != nil {
		return nil, 0, err
	}
	path := tmp.Name()
	defer func() { _ = os.Remove(path) }() // a no-op once the blob store took the file

	sum, size := sha256.New(), &counter{}
	zw, _ := gzip.NewWriterLevel(io.MultiWriter(tmp, sum, size), gzip.BestCompression)
	zw.Name = day.Format("2006-01-02") + ".jsonl"
	d := &dumper{enc: json.NewEncoder(zw), orbit: orbitID, convs: map[string]bool{}, agg: newAggregator(s.ratings(ctx))}
	if err := s.dump(ctx, d, orbitID, lo, hi); err != nil {
		_ = tmp.Close()
		return nil, 0, err
	}
	if err := zw.Close(); err != nil {
		_ = tmp.Close()
		return nil, 0, err
	}
	if err := tmp.Close(); err != nil {
		return nil, 0, err
	}
	t := d.totals
	records := t.Messages + t.FlowRuns
	if records == 0 {
		return nil, 0, nil
	}

	summary, err := d.agg.rows()
	if err != nil {
		return nil, 0, err
	}
	dayKey := day.Format("2006-01-02")
	var part int
	if err := s.db.R.QueryRowContext(ctx, `SELECT COALESCE(MAX(part), 0) + 1 FROM log_archives WHERE orbit_id = ? AND day = ?`, orbitID, dayKey).Scan(&part); err != nil {
		return nil, 0, err
	}
	id := uuid.NewString()
	key := fmt.Sprintf("%s%s/%s-%d-%s.jsonl.gz", archivePrefix, orbitID, dayKey, part, id[:8])
	if err := blob.PutFile(ctx, s.blobs, key, path); err != nil {
		return nil, 0, err
	}
	a := Archive{ID: id, orbitID: orbitID, Day: dayKey, Part: part, key: key, Size: size.n, SHA256: hex.EncodeToString(sum.Sum(nil)),
		Conversations: t.Conversations, Messages: t.Messages, FlowRuns: t.FlowRuns, NodeRuns: t.NodeRuns,
		TokensIn: t.TokensIn, TokensOut: t.TokensOut, CostMicros: t.CostMicros, State: StatePending, CreatedAt: s.now()}
	// The archive is listed and its numbers saved in one transaction, before any
	// row is deleted: a retry either finds both or neither.
	err = s.db.Tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `INSERT INTO log_archives(id, orbit_id, day, part, blob_key, size, sha256, conversations, messages, flow_runs,
			node_runs, tokens_in, tokens_out, cost_micros, state, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			a.ID, orbitID, a.Day, a.Part, a.key, a.Size, a.SHA256, a.Conversations, a.Messages, a.FlowRuns, a.NodeRuns, a.TokensIn, a.TokensOut,
			a.CostMicros, a.State, a.CreatedAt.UnixMilli()); err != nil {
			return err
		}
		return writeSummary(ctx, tx, a.ID, orbitID, a.Day, summary, false)
	})
	if err != nil {
		_ = s.blobs.Delete(ctx, key)
		return nil, 0, err
	}
	if s.afterWrite != nil {
		s.afterWrite()
	}
	if _, err := s.purge(ctx, a); err != nil {
		return &a, records, err
	}
	a.State = StateComplete
	return &a, records, nil
}

// dump streams the day's records into d: messages (with their conversations),
// then flow runs (with their node runs and chat conversations).
func (s *Service) dump(ctx context.Context, d *dumper, orbitID string, lo, hi int64) error {
	after := ""
	for {
		rows, err := s.rows(ctx, `SELECT m.* FROM messages m JOIN conversations c ON c.id = m.conversation_id JOIN assistants a ON a.id = c.assistant_id
			WHERE a.orbit_id = ? AND m.created_at >= ? AND m.created_at < ? AND m.id > ? ORDER BY m.id LIMIT ?`, orbitID, lo, hi, after, batchMsgs)
		if err != nil {
			return err
		}
		if len(rows) == 0 {
			break
		}
		convIDs := []string{}
		for _, m := range rows {
			if err := d.line("message", m); err != nil {
				return err
			}
			d.totals.Messages++
			d.totals.TokensIn += asInt(m["tokens_in"])
			d.totals.TokensOut += asInt(m["tokens_out"])
			d.totals.CostMicros += asInt(m["cost_micros"])
			after, _ = m["id"].(string)
			if cid, _ := m["conversation_id"].(string); cid != "" && !d.convs["c:"+cid] {
				d.convs["c:"+cid] = true
				convIDs = append(convIDs, cid)
			}
		}
		if err := s.dumpByIDs(ctx, d, "conversation", "conversations", "id", convIDs); err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	after = ""
	for {
		rows, err := s.rows(ctx, `SELECT * FROM flow_runs WHERE orbit_id = ? AND created_at >= ? AND created_at < ? AND `+terminal+` AND id > ? ORDER BY id LIMIT ?`,
			orbitID, lo, hi, after, batchRuns)
		if err != nil {
			return err
		}
		if len(rows) == 0 {
			break
		}
		runIDs, convIDs := []string{}, []string{}
		for _, r := range rows {
			if err := d.line("flow_run", r); err != nil {
				return err
			}
			d.totals.FlowRuns++
			d.totals.TokensIn += asInt(r["tokens_in"])
			d.totals.TokensOut += asInt(r["tokens_out"])
			d.totals.CostMicros += asInt(r["cost_micros"])
			id, _ := r["id"].(string)
			after = id
			runIDs = append(runIDs, id)
			if cid, _ := r["conversation_id"].(string); cid != "" && !d.convs["f:"+cid] {
				d.convs["f:"+cid] = true
				convIDs = append(convIDs, cid)
			}
		}
		nodes, err := s.rows(ctx, `SELECT * FROM node_runs WHERE run_id IN (`+marks(len(runIDs))+`) ORDER BY run_id, seq`, anys(runIDs)...)
		if err != nil {
			return err
		}
		for _, n := range nodes {
			if err := d.line("node_run", n); err != nil {
				return err
			}
			d.totals.NodeRuns++
		}
		if err := s.dumpByIDs(ctx, d, "flow_conversation", "flow_conversations", "id", convIDs); err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	d.totals.Conversations = int64(len(d.convs))
	return nil
}

func (s *Service) dumpByIDs(ctx context.Context, d *dumper, kind, table, col string, ids []string) error {
	for len(ids) > 0 {
		n := min(len(ids), 200)
		rows, err := s.rows(ctx, `SELECT * FROM `+table+` WHERE `+col+` IN (`+marks(n)+`)`, anys(ids[:n])...)
		if err != nil {
			return err
		}
		for _, r := range rows {
			if err := d.line(kind, r); err != nil {
				return err
			}
		}
		ids = ids[n:]
	}
	return nil
}

// rows runs a query and returns each row as a map of column to value.
func (s *Service) rows(ctx context.Context, q string, args ...any) ([]map[string]any, error) {
	rs, err := s.db.R.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rs.Close() }()
	cols, err := rs.Columns()
	if err != nil {
		return nil, err
	}
	var out []map[string]any
	for rs.Next() {
		vals := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rs.Scan(ptrs...); err != nil {
			return nil, err
		}
		m := make(map[string]any, len(cols))
		for i, c := range cols {
			if b, ok := vals[i].([]byte); ok {
				if utf8.Valid(b) {
					vals[i] = string(b)
				} else {
					vals[i] = b // encoded as base64 by encoding/json
				}
			}
			m[c] = vals[i]
		}
		out = append(out, m)
	}
	return out, rs.Err()
}

func asInt(v any) int64 {
	switch x := v.(type) {
	case int64:
		return x
	case int:
		return int64(x)
	case float64:
		return int64(x)
	}
	return 0
}

func marks(n int) string { return strings.TrimSuffix(strings.Repeat("?,", n), ",") }

func anys(v []string) []any {
	out := make([]any, len(v))
	for i := range v {
		out[i] = v[i]
	}
	return out
}

// ---- deleting what was archived ----

func (s *Service) pending(ctx context.Context, orbitID string) ([]Archive, error) {
	rows, err := s.db.R.QueryContext(ctx, `SELECT `+archiveCols+` FROM log_archives WHERE orbit_id = ? AND state = ? ORDER BY day, part`, orbitID, StatePending)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []Archive
	for rows.Next() {
		a, err := scanArchive(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

type fileLine struct {
	Kind string `json:"kind"`
	Data struct {
		ID string `json:"id"`
	} `json:"data"`
}

// purge deletes from the live tables exactly the records in the archive file
// (read back from storage, so a crashed run is finished the same way), then
// marks the archive complete. It deletes in small batches, one statement
// each, so the write lock is never held for long.
func (s *Service) purge(ctx context.Context, a Archive) (int64, error) {
	// Never delete anything from a file that is not the one we listed.
	vr, err := s.blobs.Get(ctx, a.key)
	if err != nil {
		return 0, fmt.Errorf("archive file %s: %w", a.key, err)
	}
	h := sha256.New()
	_, err = io.Copy(h, vr)
	_ = vr.Close()
	if err != nil {
		return 0, err
	}
	if hex.EncodeToString(h.Sum(nil)) != a.SHA256 {
		return 0, fmt.Errorf("archive file %s does not match its checksum; nothing was deleted", a.key)
	}
	rc, err := s.blobs.Get(ctx, a.key)
	if err != nil {
		return 0, err
	}
	defer func() { _ = rc.Close() }()
	zr, err := gzip.NewReader(rc)
	if err != nil {
		return 0, err
	}
	br := bufio.NewReaderSize(zr, 1<<20)
	var msgs, runs []string
	var deleted int64
	flush := func(table string, ids *[]string, force bool) error {
		for len(*ids) >= deleteBatch || (force && len(*ids) > 0) {
			n := min(len(*ids), deleteBatch)
			res, err := s.db.W.ExecContext(ctx, `DELETE FROM `+table+` WHERE id IN (`+marks(n)+`)`, anys((*ids)[:n])...) //nolint:gosec // only placeholders and fixed identifiers are concatenated; values are bound arguments
			if err != nil {
				return err
			}
			c, _ := res.RowsAffected()
			deleted += c
			*ids = (*ids)[n:]
			if err := ctx.Err(); err != nil {
				return err
			}
		}
		return nil
	}
	for {
		line, err := br.ReadBytes('\n')
		if len(line) > 0 {
			var l fileLine
			if jerr := json.Unmarshal(line, &l); jerr != nil {
				return deleted, fmt.Errorf("archive file %s is damaged: %w", a.key, jerr)
			}
			switch l.Kind {
			case "message":
				msgs = append(msgs, l.Data.ID)
				if err := flush("messages", &msgs, false); err != nil {
					return deleted, err
				}
			case "flow_run":
				runs = append(runs, l.Data.ID)
				if err := flush("flow_runs", &runs, false); err != nil {
					return deleted, err
				}
			}
		}
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return deleted, err
		}
	}
	if err := flush("messages", &msgs, true); err != nil {
		return deleted, err
	}
	if err := flush("flow_runs", &runs, true); err != nil {
		return deleted, err
	}
	// The rows are gone from the live tables: from now on Insights reads their
	// numbers from the summary.
	err = s.db.Tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `UPDATE insight_summary SET settled = 1 WHERE archive_id = ?`, a.ID); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `UPDATE log_archives SET state = ? WHERE id = ?`, StateComplete, a.ID)
		return err
	})
	return deleted, err
}

// dropEmptyConversations removes old chats that have no messages left.
func (s *Service) dropEmptyConversations(ctx context.Context, orbitID string, cutoff time.Time) error {
	cut := cutoff.UnixMilli()
	for _, q := range []string{
		`DELETE FROM conversations WHERE id IN (SELECT c.id FROM conversations c JOIN assistants a ON a.id = c.assistant_id
			WHERE a.orbit_id = ? AND c.updated_at < ? AND NOT EXISTS (SELECT 1 FROM messages m WHERE m.conversation_id = c.id) LIMIT 1000)`,
		`DELETE FROM flow_conversations WHERE id IN (SELECT fc.id FROM flow_conversations fc JOIN flows f ON f.id = fc.flow_id
			WHERE f.orbit_id = ? AND fc.updated_at < ? AND NOT EXISTS (SELECT 1 FROM flow_runs r WHERE r.conversation_id = fc.id) LIMIT 1000)`,
	} {
		for {
			if err := ctx.Err(); err != nil {
				return err
			}
			res, err := s.db.W.ExecContext(ctx, q, orbitID, cut)
			if err != nil {
				return err
			}
			if n, _ := res.RowsAffected(); n == 0 {
				break
			}
		}
	}
	return nil
}

// expire deletes the orbit's archives older than days.
func (s *Service) expire(ctx context.Context, orbitID string, days int) (int, error) {
	oldest := dayStart(s.now().Add(-time.Duration(days) * 24 * time.Hour)).Format("2006-01-02")
	rows, err := s.db.R.QueryContext(ctx, `SELECT `+archiveCols+` FROM log_archives WHERE orbit_id = ? AND state = ? AND day < ?`, orbitID, StateComplete, oldest)
	if err != nil {
		return 0, err
	}
	var old []Archive
	for rows.Next() {
		a, err := scanArchive(rows)
		if err != nil {
			_ = rows.Close() //nolint:sqlclosecheck // closed eagerly: the connection is needed again below
			return 0, err
		}
		old = append(old, a)
	}
	_ = rows.Close()
	n := 0
	for _, a := range old {
		if err := s.remove(ctx, a); err != nil {
			return n, err
		}
		s.log.Info("log archive expired", "orbit", orbitID, "day", a.Day, "part", a.Part)
		n++
	}
	return n, nil
}
