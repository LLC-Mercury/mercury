package studio

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"time"

	"mercury/internal/identity"
	"mercury/internal/varspec"
)

// Batch runs of a text generator: a CSV whose columns are the form's
// variables, one run per row. The batch runs in the server (a bounded pool of
// goroutines, not tied to the request that started it), keeps its progress
// and results in completion_batches, and can be read, stopped and downloaded
// as CSV by the visitor who started it.

const (
	// MaxBatchRows is the most rows one batch may have.
	MaxBatchRows = 200
	// MaxBatchCSV is the most bytes of CSV a batch is made from.
	MaxBatchCSV = 512 << 10
	// batchWorkers is how many rows of one batch run at the same time.
	batchWorkers       = 3
	batchHeartbeat     = 2 * time.Second
	batchLeaseDuration = 30 * time.Second
	// maxRunningBatches is how many batches this process runs at once; more
	// wait for the caller to try again.
	maxRunningBatches = 16
	// maxBatchesKept is how many batches a visitor keeps for one app.
	maxBatchesKept = 20
	// excerptRunes is how much of an answer the progress view carries.
	excerptRunes = 240
)

// Batch statuses.
const (
	BatchRunning     = "running"
	BatchDone        = "done"
	BatchStopped     = "stopped"
	BatchInterrupted = "interrupted" // the server restarted while it ran
)

// Row statuses.
const (
	RowPending = "pending"
	RowRunning = "running"
	RowDone    = "done"
	RowFailed  = "failed"
	RowStopped = "stopped"
)

// ErrBatchBusy means the visitor already has a batch running, or the server is full of them.
var ErrBatchBusy = errors.New("a batch is already running")

// Batch is a batch run's progress.
type Batch struct {
	ID         string     `json:"id"`
	Status     string     `json:"status"`
	FileName   string     `json:"file_name"`
	Total      int        `json:"total"`
	Done       int        `json:"done"`
	Failed     int        `json:"failed"`
	Columns    []string   `json:"columns"`
	CreatedAt  time.Time  `json:"created_at"`
	FinishedAt *time.Time `json:"finished_at,omitempty"`
	runToken   string
	leaseUntil int64
}

// BatchRow is one row of a batch. Answer is cut to a short excerpt in the
// progress view; the CSV has all of it.
type BatchRow struct {
	Index   int               `json:"index"`
	Inputs  map[string]string `json:"inputs"`
	Status  string            `json:"status"`
	Answer  string            `json:"answer,omitempty"`
	Error   string            `json:"error,omitempty"`
	Message string            `json:"message_id,omitempty"`
}

// BatchProgress is a batch with its rows.
type BatchProgress struct {
	Batch
	Rows []BatchRow `json:"rows"`
}

// batchRegistry knows the batches running in this process.
type batchRegistry struct {
	mu      sync.Mutex
	running map[string]batchRun
}

type batchRun struct {
	token  string
	cancel context.CancelFunc
}

func (r *batchRegistry) add(id, token string, cancel context.CancelFunc) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, exists := r.running[id]; exists || len(r.running) >= maxRunningBatches {
		return false
	}
	if r.running == nil {
		r.running = map[string]batchRun{}
	}
	r.running[id] = batchRun{token, cancel}
	return true
}

func (r *batchRegistry) remove(id string) {
	r.mu.Lock()
	delete(r.running, id)
	r.mu.Unlock()
}

func (r *batchRegistry) cancel(id, token string) {
	r.mu.Lock()
	run := r.running[id]
	r.mu.Unlock()
	if run.token == token && run.cancel != nil {
		run.cancel()
	}
}

// ---- CSV ----

func csvError(reason, msg string) error { return validation("file", reason, msg) }

// ParseBatchCSV reads a batch's CSV. The first line names the columns: each
// must be a variable of the form (case does not matter; other columns are
// ignored), and every variable that is required and has no default must be
// there. It returns the columns it uses, in the form's order, and one value
// map per row. Rows that are entirely empty are skipped.
func ParseBatchCSV(specs []varspec.Spec, data []byte) (columns []string, rows []map[string]string, err error) {
	if len(data) > MaxBatchCSV {
		return nil, nil, csvError("too_large", fmt.Sprintf("the CSV is larger than %d KB", MaxBatchCSV>>10))
	}
	data = bytes.TrimPrefix(data, []byte("\xef\xbb\xbf"))
	if len(bytes.TrimSpace(data)) == 0 {
		return nil, nil, csvError("empty", "the CSV is empty")
	}
	if bytes.IndexByte(data, 0) >= 0 {
		return nil, nil, csvError("bad_csv", "the file is not a text CSV")
	}
	r := csv.NewReader(bytes.NewReader(data))
	r.Comma = sniffDelimiter(data)
	r.FieldsPerRecord = -1
	r.ReuseRecord = false
	head, err := r.Read()
	if err != nil {
		return nil, nil, csvError("bad_csv", "cannot read the first line: "+csvErrText(err))
	}
	exact := map[string]bool{}
	folded := map[string][]string{}
	for _, sp := range specs {
		exact[sp.Name] = true
		key := strings.ToLower(sp.Name)
		folded[key] = append(folded[key], sp.Name)
	}
	col := map[int]string{} // CSV column -> variable
	have := map[string]bool{}
	for i, h := range head {
		name := strings.TrimSpace(h)
		if !exact[name] {
			matches := folded[strings.ToLower(name)]
			switch len(matches) {
			case 0:
				continue
			case 1:
				name = matches[0]
			default:
				return nil, nil, csvError("ambiguous_column", "use the exact capitalization for the column "+name)
			}
		}
		if have[name] {
			return nil, nil, csvError("duplicate_column", "the column "+name+" appears twice")
		}
		col[i], have[name] = name, true
	}
	if len(have) == 0 {
		return nil, nil, csvError("no_columns", "no column of the CSV is a field of the form")
	}
	for _, sp := range specs {
		if sp.Required && sp.Default == "" && !have[sp.Name] {
			return nil, nil, csvError("missing_column", "the required column "+sp.Name+" is missing")
		}
		if have[sp.Name] {
			columns = append(columns, sp.Name)
		}
	}
	for {
		rec, err := r.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, nil, csvError("bad_csv", csvErrText(err))
		}
		row := map[string]string{}
		filled := false
		for i, name := range col {
			if i < len(rec) {
				row[name] = strings.TrimSpace(rec[i])
				filled = filled || row[name] != ""
			}
		}
		if !filled {
			continue
		}
		if len(rows) >= MaxBatchRows {
			return nil, nil, csvError("too_many_rows", fmt.Sprintf("a batch has at most %d rows", MaxBatchRows))
		}
		rows = append(rows, row)
	}
	if len(rows) == 0 {
		return nil, nil, csvError("no_rows", "the CSV has a header but no rows")
	}
	return columns, rows, nil
}

func csvErrText(err error) string {
	var pe *csv.ParseError
	if errors.As(err, &pe) {
		return fmt.Sprintf("line %d: %s", pe.StartLine, strings.TrimPrefix(pe.Err.Error(), "parse error: "))
	}
	return err.Error()
}

// sniffDelimiter picks the separator from the first line: spreadsheets in
// some locales write ";" or tabs.
func sniffDelimiter(data []byte) rune {
	line := data
	if i := bytes.IndexAny(data, "\r\n"); i >= 0 {
		line = data[:i]
	}
	best, n := ',', bytes.Count(line, []byte(","))
	for _, d := range []rune{';', '\t'} {
		if c := bytes.Count(line, []byte(string(d))); c > n {
			best, n = d, c
		}
	}
	return best
}

// BatchTemplateCSV is the CSV to fill in: a header of the form's variables
// and one example line (a default, or the first option).
func BatchTemplateCSV(specs []varspec.Spec) string {
	head := make([]string, len(specs))
	ex := make([]string, len(specs))
	for i, sp := range specs {
		head[i] = sp.Name
		switch {
		case sp.Default != "":
			ex[i] = sp.Default
		case sp.Kind() == varspec.TypeSelect && len(sp.Options) > 0:
			ex[i] = sp.Options[0]
		case sp.Kind() == varspec.TypeNumber:
			ex[i] = "1"
		}
	}
	var b bytes.Buffer
	b.WriteString("\xef\xbb\xbf")
	w := csv.NewWriter(&b)
	w.UseCRLF = true
	_ = w.Write(head)
	_ = w.Write(ex)
	w.Flush()
	return b.String()
}

// WriteBatchCSV writes a batch's results: the form's columns, the generated
// text, the status and the error. A cell that a spreadsheet would read as a
// formula gets a leading apostrophe.
func WriteBatchCSV(w io.Writer, b *Batch, rows []BatchRow) error {
	out := csv.NewWriter(w)
	out.UseCRLF = true
	if _, err := io.WriteString(w, "\xef\xbb\xbf"); err != nil {
		return err
	}
	head := append(append([]string{}, b.Columns...), "result", "status", "error")
	if err := out.Write(head); err != nil {
		return err
	}
	for _, r := range rows {
		rec := make([]string, 0, len(head))
		for _, c := range b.Columns {
			rec = append(rec, csvSafe(r.Inputs[c]))
		}
		rec = append(rec, csvSafe(r.Answer), r.Status, csvSafe(r.Error))
		if err := out.Write(rec); err != nil {
			return err
		}
	}
	out.Flush()
	return out.Error()
}

func csvSafe(v string) string {
	if v != "" && strings.ContainsRune("=+-@\t\r", rune(v[0])) {
		return "'" + v
	}
	return v
}

// ---- who a batch belongs to ----

// batchSubject says whose batches these are and how their rows run: a person on
// the public page, an end user of a Service API key, or a console member (who
// runs the draft). Every batch call goes through one.
type batchSubject struct {
	rt runtime
	// o is who the rows run as (their conversations belong to it).
	o owner
	// endUser is what the batch is stored under; it decides who may read it.
	endUser string
	// keyID is the API key behind a Service API call. The number of batches
	// running at once is limited per key; the rest are limited per endUser.
	keyID string
	// reload gives the settings the rows run with when the batch is resumed.
	reload func(ctx context.Context) (*runtime, error)
}

// visitorSubject resolves the public page or API key of v (the live version).
func (s *Service) visitorSubject(ctx context.Context, v Visitor) (*batchSubject, error) {
	load := func(ctx context.Context) (*runtime, error) { return s.endUser(ctx, v) }
	rt, err := load(ctx)
	if err != nil {
		return nil, err
	}
	sub := &batchSubject{rt: *rt, o: owner{endUser: v.user, source: v.source()}, endUser: v.user, reload: load}
	if v.code == "" {
		if err := s.db.R.QueryRowContext(ctx, `SELECT id FROM api_keys WHERE key_hash = ?`, v.keyHash).Scan(&sub.keyID); err != nil {
			return nil, ErrBadAPIKey
		}
	}
	return sub, nil
}

// consoleSubject resolves a console member's batches of a text generator: they
// run the DRAFT settings (what the try-it pane shows), so a change can be tried
// on a whole file before it is published. Editors and above only: a batch
// spends the orbit's model budget.
func (s *Service) consoleSubject(ctx context.Context, orbitID, actor, assistantID string) (*batchSubject, error) {
	if _, err := s.require(ctx, orbitID, actor, identity.RoleEditor); err != nil {
		return nil, err
	}
	load := func(ctx context.Context) (*runtime, error) {
		a, err := s.assistant(ctx, orbitID, assistantID)
		if err != nil {
			return nil, err
		}
		if a.Config.Kind != KindCompletion {
			return nil, errNotTextGenerator()
		}
		return &runtime{orbitID: orbitID, assistantID: a.ID, config: a.Config, specs: a.VariableSpecs}, nil
	}
	rt, err := load(ctx)
	if err != nil {
		return nil, err
	}
	return &batchSubject{rt: *rt, o: owner{accountID: actor, source: "console"}, endUser: "a:" + actor, reload: load}, nil
}

// ---- starting, running ----

func batchRunScope(sub *batchSubject) (string, []any) {
	if sub.keyID != "" {
		return `assistant_id = ? AND key_id = ? AND status = ?`, []any{sub.rt.assistantID, sub.keyID, BatchRunning}
	}
	return `assistant_id = ? AND end_user = ? AND status = ?`, []any{sub.rt.assistantID, sub.endUser, BatchRunning}
}

// Lock the assistant row so concurrent starts and resumes on any instance
// check the same batch limit before either can claim a slot.
func claimBatchSlot(ctx context.Context, tx *sql.Tx, sub *batchSubject) error {
	if _, err := tx.ExecContext(ctx, `UPDATE assistants SET updated_at = updated_at WHERE id = ?`, sub.rt.assistantID); err != nil {
		return err
	}
	where, args := batchRunScope(sub)
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM completion_batches WHERE `+where, args...).Scan(&n); err != nil { //nolint:gosec // only fixed SQL and placeholders are concatenated
		return err
	}
	if n > 0 {
		return ErrBatchBusy
	}
	return nil
}

// runningCount recovers expired runs before checking whether a batch can start.
func (s *Service) runningCount(ctx context.Context, sub *batchSubject) (int, error) {
	where, args := batchRunScope(sub)
	rows, err := s.db.R.QueryContext(ctx, `SELECT `+batchColumns+` FROM completion_batches WHERE `+where, args...) //nolint:gosec // only placeholders and fixed identifiers are concatenated; values are bound arguments
	if err != nil {
		return 0, err
	}
	var list []Batch
	for rows.Next() {
		b, err := s.scanBatch(rows)
		if err != nil {
			_ = rows.Close() //nolint:sqlclosecheck // closed eagerly: the connection is needed again below
			return 0, err
		}
		list = append(list, *b)
	}
	_ = rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	n := 0
	for i := range list {
		if err := s.settleBatch(ctx, &list[i]); err != nil {
			return 0, err
		}
		if list[i].Status == BatchRunning {
			n++
		}
	}
	return n, nil
}

// StartBatch checks the rows against the form and starts running them in the
// background. Rows that do not fit their field are recorded as failed and not
// run. One batch per visitor and app runs at a time (per API key for the
// Service API).
func (s *Service) StartBatch(ctx context.Context, v Visitor, fileName string, columns []string, rows []map[string]string) (*BatchProgress, error) {
	sub, err := s.visitorSubject(ctx, v)
	if err != nil {
		return nil, err
	}
	return s.startBatch(ctx, sub, fileName, columns, rows)
}

func (s *Service) startBatch(ctx context.Context, sub *batchSubject, fileName string, columns []string, rows []map[string]string) (*BatchProgress, error) {
	rt, o := sub.rt, sub.o
	if rt.config.Kind != KindCompletion {
		return nil, errNotTextGenerator()
	}
	if len(rows) == 0 || len(rows) > MaxBatchRows {
		return nil, csvError("too_many_rows", fmt.Sprintf("a batch has 1 to %d rows", MaxBatchRows))
	}
	if rt.config.CredentialID == "" || rt.config.Model == "" {
		return nil, ErrNotConfigured
	}
	if n, err := s.runningCount(ctx, sub); err != nil {
		return nil, err
	} else if n > 0 {
		return nil, ErrBatchBusy
	}

	id, token := newID(), newID()
	bctx, cancel := context.WithCancel(context.Background())
	if !s.batches.add(id, token, cancel) {
		cancel()
		return nil, ErrBatchBusy
	}
	colsJSON, _ := json.Marshal(columns)
	now := s.now()
	b := &BatchProgress{Batch: Batch{ID: id, Status: BatchRunning, FileName: truncateRunes(fileName, 200), Total: len(rows), Columns: columns, CreatedAt: now}}
	pending := make([]int, 0, len(rows))
	err := s.db.Tx(ctx, func(tx *sql.Tx) error {
		if err := claimBatchSlot(ctx, tx, sub); err != nil {
			return err
		}
		// The transaction may run again after a serialization conflict: start
		// every attempt from nothing, or the counts and rows would double.
		b.Done, b.Failed, b.Rows = 0, 0, nil
		pending = pending[:0]
		if _, err := tx.ExecContext(ctx, `INSERT INTO completion_batches(id, orbit_id, assistant_id, end_user, key_id, source, file_name, status, total, done, failed, columns_json, created_at, run_token, lease_until)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, 0, 0, ?, ?, ?, ?)`, id, rt.orbitID, rt.assistantID, sub.endUser, sub.keyID, o.source, b.FileName, BatchRunning, len(rows), string(colsJSON), now.UnixMilli(), token, time.Now().Add(batchLeaseDuration).UnixMilli()); err != nil {
			return err
		}
		for i, row := range rows {
			status, msg := RowPending, ""
			if _, err := varspec.Resolve(rt.specs, row); err != nil {
				status, msg = RowFailed, err.Error()
				b.Done++
				b.Failed++
			} else {
				pending = append(pending, i)
			}
			in, _ := json.Marshal(row)
			if _, err := tx.ExecContext(ctx, `INSERT INTO completion_batch_rows(batch_id, idx, inputs_json, status, error) VALUES (?, ?, ?, ?, ?)`,
				id, i, string(in), status, msg); err != nil {
				return err
			}
			b.Rows = append(b.Rows, BatchRow{Index: i, Inputs: row, Status: status, Error: msg})
		}
		_, err := tx.ExecContext(ctx, `UPDATE completion_batches SET done = ?, failed = ? WHERE id = ?`, b.Done, b.Failed, id)
		return err
	})
	if err != nil {
		cancel()
		s.batches.remove(id)
		return nil, err
	}
	s.pruneBatches(ctx, rt.assistantID, sub.endUser)
	go s.runBatch(bctx, cancel, rt, o, id, token, rows, pending)
	return b, nil
}

// runBatch runs the rows with a few workers and records each result as it comes.
func (s *Service) runBatch(ctx context.Context, cancel context.CancelFunc, rt runtime, o owner, id, token string, rows []map[string]string, pending []int) {
	defer cancel()
	defer s.batches.remove(id)
	go s.watchBatch(ctx, cancel, id, token)
	work := make(chan int)
	var wg sync.WaitGroup
	for w := 0; w < min(batchWorkers, max(len(pending), 1)); w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range work {
				s.runBatchRow(ctx, rt, o, id, token, i, rows[i])
			}
		}()
	}
feed:
	for _, i := range pending {
		select {
		case work <- i:
		case <-ctx.Done():
			break feed
		}
	}
	close(work)
	wg.Wait()

	// Finish the batch and its outstanding rows together. A failed row write is
	// recoverable via resume instead of leaving a completed batch with missing rows.
	save, stop := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer stop()
	err := s.db.TxCommitted(save, func(tx *sql.Tx) error {
		status := BatchDone
		if ctx.Err() != nil {
			status = BatchStopped
		}
		res, err := tx.ExecContext(save, `UPDATE completion_batches
			SET status = CASE WHEN stop_requested = 1 THEN ? WHEN ? = ? AND done < total THEN ? ELSE ? END,
			    finished_at = ?, run_token = '', lease_until = 0
			WHERE id = ? AND status = ? AND run_token = ?`,
			BatchStopped, status, BatchDone, BatchInterrupted, status, s.now().UnixMilli(), id, BatchRunning, token)
		if ok, err := batchUpdated(res, err); !ok || err != nil {
			return err
		}
		_, err = tx.ExecContext(save, `UPDATE completion_batch_rows SET status = ? WHERE batch_id = ? AND status IN (?, ?)`, RowStopped, id, RowPending, RowRunning)
		return err
	})
	if err != nil {
		slog.Error("could not finish completion batch", "batch", id, "err", err)
	}
}

func (s *Service) watchBatch(ctx context.Context, cancel context.CancelFunc, id, token string) {
	ticker := time.NewTicker(batchHeartbeat)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			now := time.Now()
			check, stop := context.WithTimeout(ctx, batchHeartbeat)
			var requested int
			err := s.db.W.QueryRowContext(check, `UPDATE completion_batches SET lease_until = ?
				WHERE id = ? AND status = ? AND run_token = ? AND lease_until > ? RETURNING stop_requested`,
				now.Add(batchLeaseDuration).UnixMilli(), id, BatchRunning, token, now.UnixMilli()).Scan(&requested)
			stop()
			if errors.Is(err, sql.ErrNoRows) || (err == nil && requested != 0) {
				cancel()
				return
			}
		}
	}
}

func batchUpdated(result sql.Result, err error) (bool, error) {
	if err != nil {
		return false, err
	}
	n, err := result.RowsAffected()
	return n != 0, err
}

func (s *Service) runBatchRow(ctx context.Context, rt runtime, o owner, id, token string, idx int, inputs map[string]string) {
	start, stop := context.WithTimeout(ctx, 10*time.Second)
	var started bool
	err := s.db.TxCommitted(start, func(tx *sql.Tx) error {
		locked, err := tx.ExecContext(start, `UPDATE completion_batches SET lease_until = lease_until
			WHERE id = ? AND status = ? AND run_token = ? AND stop_requested = 0`, id, BatchRunning, token)
		started, err = batchUpdated(locked, err)
		if !started || err != nil {
			return err
		}
		returned, err := tx.ExecContext(start, `UPDATE completion_batch_rows SET status = ? WHERE batch_id = ? AND idx = ? AND status = ?`,
			RowRunning, id, idx, RowPending)
		started, err = batchUpdated(returned, err)
		return err
	})
	stop()
	if err != nil || !started {
		return
	}
	res, err := s.run(ctx, rt, o, ChatInput{Inputs: inputs}, func(string, string) error { return nil }, func(string) error { return nil })
	status, answer, msg, msgID := RowDone, "", "", ""
	if res != nil {
		answer, msgID = res.Answer, res.MessageID
		switch res.Status {
		case "stopped":
			status = RowStopped
		case "error":
			status = RowFailed
		}
	}
	if err != nil && status == RowDone {
		status = RowFailed
	}
	if status == RowFailed && ctx.Err() != nil {
		// Cut short by stop (or shutdown), not failed: "run the rest" runs it again.
		status, answer = RowStopped, ""
	}
	if status == RowFailed {
		msg = batchErrorText(err)
	}
	failed := 0
	if status == RowFailed {
		failed = 1
	}
	finished := 1
	if status == RowStopped {
		finished = 0
	}
	save, stop := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer stop()
	err = s.db.TxCommitted(save, func(tx *sql.Tx) error {
		// Lock the owning batch before recording either the answer or its counters.
		updated, err := tx.ExecContext(save, `UPDATE completion_batches SET done = done + ?, failed = failed + ?
			WHERE id = ? AND status = ? AND run_token = ?`, finished, failed, id, BatchRunning, token)
		if ok, err := batchUpdated(updated, err); !ok || err != nil {
			return err
		}
		_, err = tx.ExecContext(save, `UPDATE completion_batch_rows SET status = ?, answer = ?, error = ?, message_id = ? WHERE batch_id = ? AND idx = ?`,
			status, answer, msg, msgID, id, idx)
		return err
	})
	if err != nil {
		slog.Error("could not save completion batch row", "batch", id, "row", idx, "err", err)
	}
}

// batchErrorText is what a row records about its failure: a code, never the
// provider's own words (the visitor of a public page may read it).
func batchErrorText(err error) string {
	var pf *ProviderFailure
	var ve *varspec.Error
	switch {
	case err == nil:
		return "error"
	case errors.As(err, &pf):
		return pf.Code
	case errors.As(err, &ve):
		return ve.Error()
	case errors.Is(err, ErrSpendLimit):
		return "spend_limit_reached"
	case errors.Is(err, ErrNotConfigured):
		return "assistant_not_configured"
	default:
		return "error"
	}
}

// ---- reading ----

func (s *Service) scanBatch(r scanner) (*Batch, error) {
	var b Batch
	var cols string
	var created int64
	var finished *int64
	if err := r.Scan(&b.ID, &b.Status, &b.FileName, &b.Total, &b.Done, &b.Failed, &cols, &created, &finished, &b.runToken, &b.leaseUntil); err != nil {
		return nil, err
	}
	_ = json.Unmarshal([]byte(cols), &b.Columns)
	if b.Columns == nil {
		b.Columns = []string{}
	}
	b.CreatedAt = time.UnixMilli(created)
	if finished != nil {
		t := time.UnixMilli(*finished)
		b.FinishedAt = &t
	}
	return &b, nil
}

const batchColumns = `id, status, file_name, total, done, failed, columns_json, created_at, finished_at, run_token, lease_until`

// An expired run can be recovered by any API instance. The conditional update
// protects a concurrent heartbeat, finish, or new run of the same batch.
func (s *Service) settleBatch(ctx context.Context, b *Batch) error {
	now := time.Now().UnixMilli()
	if b.Status != BatchRunning || b.leaseUntil > now {
		return nil
	}
	err := s.db.TxCommitted(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE completion_batches SET status = ?, finished_at = ?, run_token = '', lease_until = 0
			WHERE id = ? AND status = ? AND lease_until <= ?`, BatchInterrupted, s.now().UnixMilli(), b.ID, BatchRunning, now)
		if ok, err := batchUpdated(res, err); !ok || err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE completion_batch_rows SET status = ? WHERE batch_id = ? AND status IN (?, ?)`, RowStopped, b.ID, RowPending, RowRunning)
		return err
	})
	if err != nil {
		return err
	}
	fresh, err := s.scanBatch(s.db.R.QueryRowContext(ctx, `SELECT `+batchColumns+` FROM completion_batches WHERE id = ?`, b.ID))
	if err == nil {
		*b = *fresh
	}
	return notFound(err)
}

func (s *Service) listBatches(ctx context.Context, sub *batchSubject) ([]Batch, error) {
	rows, err := s.db.R.QueryContext(ctx, `SELECT `+batchColumns+` FROM completion_batches
		WHERE assistant_id = ? AND end_user = ? AND (status = ? OR id IN (
			SELECT id FROM completion_batches WHERE assistant_id = ? AND end_user = ? ORDER BY created_at DESC, id DESC LIMIT ?))
		ORDER BY created_at DESC, id DESC`, sub.rt.assistantID, sub.endUser, BatchRunning, sub.rt.assistantID, sub.endUser, maxBatchesKept)
	if err != nil {
		return nil, err
	}
	var out []Batch
	for rows.Next() {
		b, err := s.scanBatch(rows)
		if err != nil {
			_ = rows.Close() //nolint:sqlclosecheck // closed eagerly: the connection is needed again below
			return nil, err
		}
		out = append(out, *b)
	}
	_ = rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i := range out {
		if err := s.settleBatch(ctx, &out[i]); err != nil {
			return nil, err
		}
	}
	if out == nil {
		out = []Batch{}
	}
	return out, nil
}

// pruneBatches keeps the visitor's newest batches and every active run.
func (s *Service) pruneBatches(ctx context.Context, assistantID, endUser string) {
	_, _ = s.db.W.ExecContext(ctx, `DELETE FROM completion_batches WHERE assistant_id = ? AND end_user = ? AND status <> ? AND id NOT IN (
		SELECT id FROM completion_batches WHERE assistant_id = ? AND end_user = ? ORDER BY created_at DESC, id DESC LIMIT ?)`,
		assistantID, endUser, BatchRunning, assistantID, endUser, maxBatchesKept)
}

// AppBatches lists the visitor's recent batches for the app, newest first.
func (s *Service) AppBatches(ctx context.Context, v Visitor) ([]Batch, error) {
	sub, err := s.visitorSubject(ctx, v)
	if err != nil {
		return nil, err
	}
	return s.listBatches(ctx, sub)
}

// AppBatch returns one of the visitor's batches with its rows. Answers are
// cut to an excerpt unless full is set.
func (s *Service) AppBatch(ctx context.Context, v Visitor, id string, full bool) (*BatchProgress, error) {
	sub, err := s.visitorSubject(ctx, v)
	if err != nil {
		return nil, err
	}
	return s.getBatch(ctx, sub, id, full)
}

func (s *Service) getBatch(ctx context.Context, sub *batchSubject, id string, full bool) (*BatchProgress, error) {
	b, err := s.scanBatch(s.db.R.QueryRowContext(ctx, `SELECT `+batchColumns+` FROM completion_batches WHERE id = ? AND assistant_id = ? AND end_user = ?`,
		id, sub.rt.assistantID, sub.endUser))
	if err != nil {
		return nil, notFound(err)
	}
	if err := s.settleBatch(ctx, b); err != nil {
		return nil, err
	}
	rows, err := s.db.R.QueryContext(ctx, `SELECT idx, inputs_json, status, answer, error, message_id FROM completion_batch_rows WHERE batch_id = ? ORDER BY idx`, id)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	p := &BatchProgress{Batch: *b, Rows: []BatchRow{}}
	for rows.Next() {
		var r BatchRow
		var in string
		if err := rows.Scan(&r.Index, &in, &r.Status, &r.Answer, &r.Error, &r.Message); err != nil {
			return nil, err
		}
		_ = json.Unmarshal([]byte(in), &r.Inputs)
		if !full {
			r.Answer = truncateRunes(r.Answer, excerptRunes)
		}
		p.Rows = append(p.Rows, r)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	sort.Slice(p.Rows, func(i, j int) bool { return p.Rows[i].Index < p.Rows[j].Index })
	return p, nil
}

// AppStopBatch stops the visitor's running batch: rows that have not started
// are not run, and rows being answered are cut short.
func (s *Service) AppStopBatch(ctx context.Context, v Visitor, id string) error {
	sub, err := s.visitorSubject(ctx, v)
	if err != nil {
		return err
	}
	return s.stopBatch(ctx, sub, id)
}

func (s *Service) stopBatch(ctx context.Context, sub *batchSubject, id string) error {
	p, err := s.getBatch(ctx, sub, id, false)
	if err != nil {
		return err
	}
	if p.Status != BatchRunning {
		return nil
	}
	_, err = s.db.W.ExecContext(ctx, `UPDATE completion_batches SET stop_requested = 1 WHERE id = ? AND status = ? AND run_token = ?`, p.ID, BatchRunning, p.runToken)
	if err == nil {
		s.batches.cancel(p.ID, p.runToken)
	}
	return err
}

// ErrNothingToResume means a batch has no row left to run, or is still running.
var ErrNothingToResume = errors.New("this batch has nothing left to run")

// AppResumeBatch runs the rest of a batch that was stopped or cut off by a
// restart: only the rows that are not finished run again; finished rows, and
// rows that did not fit the form, keep what they have.
func (s *Service) AppResumeBatch(ctx context.Context, v Visitor, id string) (*BatchProgress, error) {
	sub, err := s.visitorSubject(ctx, v)
	if err != nil {
		return nil, err
	}
	return s.resumeBatch(ctx, sub, id)
}

func (s *Service) resumeBatch(ctx context.Context, sub *batchSubject, id string) (*BatchProgress, error) {
	p, err := s.getBatch(ctx, sub, id, false)
	if err != nil {
		return nil, err
	}
	if p.Status != BatchInterrupted && p.Status != BatchStopped {
		return nil, ErrNothingToResume
	}
	// The rest runs with the settings as they are now (the live version, or the
	// draft in the console), like a batch started now.
	rt, err := sub.reload(ctx)
	if err != nil {
		return nil, err
	}
	if rt.config.CredentialID == "" || rt.config.Model == "" {
		return nil, ErrNotConfigured
	}
	sub = &batchSubject{rt: *rt, o: sub.o, endUser: sub.endUser, keyID: sub.keyID, reload: sub.reload}
	if n, err := s.runningCount(ctx, sub); err != nil {
		return nil, err
	} else if n > 0 {
		return nil, ErrBatchBusy
	}
	token := newID()
	bctx, cancel := context.WithCancel(context.Background())
	if !s.batches.add(id, token, cancel) {
		cancel()
		return nil, ErrBatchBusy
	}
	rows := make([]map[string]string, p.Total)
	var pending []int
	var done, failed int
	err = s.db.Tx(ctx, func(tx *sql.Tx) error {
		if err := claimBatchSlot(ctx, tx, sub); err != nil {
			return err
		}
		// Safe to run twice: every statement sets a state, and what is read back
		// starts from nothing on each attempt.
		claim, err := tx.ExecContext(ctx, `UPDATE completion_batches SET status = ?, finished_at = NULL, run_token = ?, lease_until = ?, stop_requested = 0
			WHERE id = ? AND status IN (?, ?)`, BatchRunning, token, time.Now().Add(batchLeaseDuration).UnixMilli(), id, BatchInterrupted, BatchStopped)
		if ok, err := batchUpdated(claim, err); err != nil {
			return err
		} else if !ok {
			return ErrNothingToResume
		}
		pending, done, failed = pending[:0], 0, 0
		for i := range rows {
			rows[i] = nil
		}
		if _, err := tx.ExecContext(ctx, `UPDATE completion_batch_rows SET status = ?, answer = '', error = '', message_id = '' WHERE batch_id = ? AND status IN (?, ?, ?)`,
			RowPending, id, RowPending, RowRunning, RowStopped); err != nil {
			return err
		}
		res, err := tx.QueryContext(ctx, `SELECT idx, inputs_json, status FROM completion_batch_rows WHERE batch_id = ? ORDER BY idx`, id)
		if err != nil {
			return err
		}
		defer func() { _ = res.Close() }()
		for res.Next() {
			var idx int
			var in, status string
			if err := res.Scan(&idx, &in, &status); err != nil {
				return err
			}
			switch status {
			case RowPending:
				if idx >= 0 && idx < len(rows) {
					var m map[string]string
					_ = json.Unmarshal([]byte(in), &m)
					rows[idx] = m
					pending = append(pending, idx)
				}
			case RowFailed:
				done++
				failed++
			case RowDone:
				done++
			}
		}
		if err := res.Err(); err != nil {
			return err
		}
		_ = res.Close()
		if len(pending) == 0 {
			return ErrNothingToResume
		}
		_, err = tx.ExecContext(ctx, `UPDATE completion_batches SET done = ?, failed = ? WHERE id = ?`, done, failed, id)
		return err
	})
	if err != nil {
		cancel()
		s.batches.remove(id)
		return nil, err
	}
	go s.runBatch(bctx, cancel, sub.rt, sub.o, id, token, rows, pending)
	return s.getBatch(ctx, sub, id, false)
}

// ---- console ----

// ConsoleBatchForm is the form of a text generator's draft, which the console's
// batches run (the CSV's columns).
func (s *Service) ConsoleBatchForm(ctx context.Context, orbitID, actor, assistantID string) ([]varspec.Spec, error) {
	sub, err := s.consoleSubject(ctx, orbitID, actor, assistantID)
	if err != nil {
		return nil, err
	}
	return sub.rt.specs, nil
}

// ConsoleStartBatch starts a batch of the draft's form for a console member.
func (s *Service) ConsoleStartBatch(ctx context.Context, orbitID, actor, assistantID, fileName string, columns []string, rows []map[string]string) (*BatchProgress, error) {
	sub, err := s.consoleSubject(ctx, orbitID, actor, assistantID)
	if err != nil {
		return nil, err
	}
	return s.startBatch(ctx, sub, fileName, columns, rows)
}

// ConsoleBatches lists the member's own recent batches of the app.
func (s *Service) ConsoleBatches(ctx context.Context, orbitID, actor, assistantID string) ([]Batch, error) {
	sub, err := s.consoleSubject(ctx, orbitID, actor, assistantID)
	if err != nil {
		return nil, err
	}
	return s.listBatches(ctx, sub)
}

// ConsoleBatch returns one of the member's batches with its rows.
func (s *Service) ConsoleBatch(ctx context.Context, orbitID, actor, assistantID, id string, full bool) (*BatchProgress, error) {
	sub, err := s.consoleSubject(ctx, orbitID, actor, assistantID)
	if err != nil {
		return nil, err
	}
	return s.getBatch(ctx, sub, id, full)
}

// ConsoleStopBatch stops one of the member's batches.
func (s *Service) ConsoleStopBatch(ctx context.Context, orbitID, actor, assistantID, id string) error {
	sub, err := s.consoleSubject(ctx, orbitID, actor, assistantID)
	if err != nil {
		return err
	}
	return s.stopBatch(ctx, sub, id)
}

// ConsoleResumeBatch runs the rest of one of the member's stopped or interrupted batches.
func (s *Service) ConsoleResumeBatch(ctx context.Context, orbitID, actor, assistantID, id string) (*BatchProgress, error) {
	sub, err := s.consoleSubject(ctx, orbitID, actor, assistantID)
	if err != nil {
		return nil, err
	}
	return s.resumeBatch(ctx, sub, id)
}

// VisitorOrbit is the orbit behind a public page or an API key.
func (s *Service) VisitorOrbit(ctx context.Context, v Visitor) (string, error) {
	rt, _, _, err := s.resolve(ctx, v)
	if err != nil {
		return "", err
	}
	return rt.orbitID, nil
}
