package library

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"mercury/internal/identity"
	"mercury/internal/jobs"
	"mercury/internal/llm"
	"mercury/internal/store"
	"mercury/internal/studio"
)

type indexJob struct {
	DocumentID string `json:"document_id"`
}

// embedBatch is how many passages are embedded between pause checks.
const embedBatch = 32

// errStale means the document was paused, reindexed or deleted while this
// job ran; the job stops without writing.
var errStale = errors.New("document changed while indexing")

// handleIndex parses, cuts and embeds one document. Passages are written in
// one transaction at the end, so search never sees half a document and a
// failure leaves the previous version in place. Embeddings are cached by
// text hash, so a resumed or repeated job pays only for new passages.
func (s *Service) handleIndex(ctx context.Context, job jobs.Job) error {
	var p indexJob
	if err := json.Unmarshal(job.Payload, &p); err != nil {
		return jobs.Permanent(err)
	}
	d, err := scanDocument(s.db.R.QueryRowContext(ctx, documentSelect+` WHERE id = ?`, p.DocumentID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if d.Status != "queued" && (!d.indexing() || job.Attempt <= 1) {
		return nil
	}
	err = s.index(ctx, d)
	switch {
	case err == nil, errors.Is(err, errStale):
		return nil
	case errors.Is(err, context.Canceled):
		return err
	}
	var de *DocumentError
	if !errors.As(err, &de) {
		if job.Attempt < job.MaxAttempts {
			return err // retried with backoff; the document keeps its status
		}
		de = &DocumentError{Code: "internal", Detail: err.Error()}
	}
	s.fail(context.WithoutCancel(ctx), d, de)
	return nil
}

func (s *Service) fail(ctx context.Context, d *Document, de *DocumentError) {
	msg := cutBytes(de.Error(), 500)
	_, err := s.db.W.ExecContext(ctx, `UPDATE documents SET status = 'error', error = ?, updated_at = ? WHERE id = ? AND generation = ?`,
		msg, s.opt.Now().UnixMilli(), d.ID, d.generation)
	if err != nil {
		s.opt.Log.Error("mark document failed", "document", d.ID, "err", err)
	}
	s.notifyDocument(ctx, d)
}

// setStatus moves the document to the next phase, unless it changed meanwhile.
// "generating" is stored as status 'chunking' with phase 'generating' (see
// migration 0018) and "recognizing" as 'parsing' with phase 'recognizing';
// every other status clears the phase.
func (s *Service) setStatus(ctx context.Context, d *Document, status string, extra string, args ...any) error {
	phase := ""
	switch status {
	case "generating":
		status, phase = "chunking", "generating"
	case "recognizing":
		status, phase = "parsing", "recognizing"
	}
	q := `UPDATE documents SET status = ?, phase = ?, updated_at = ?` + extra + ` WHERE id = ? AND generation = ? AND status NOT IN ('paused', 'error')` //nolint:gosec // only placeholders and fixed identifiers are concatenated; values are bound arguments
	all := append([]any{status, phase, s.opt.Now().UnixMilli()}, args...)
	all = append(all, d.ID, d.generation)
	res, err := s.db.W.ExecContext(ctx, q, all...)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return errStale
	}
	s.notifyDocument(ctx, d)
	return nil
}

func (s *Service) notifyDocument(ctx context.Context, d *Document) {
	if fresh, err := scanDocument(s.db.R.QueryRowContext(ctx, documentSelect+` WHERE id = ?`, d.ID)); err == nil {
		s.opt.Notify(d.orbitID, "document.updated", fresh)
	}
}

type passageRow struct {
	Chunk
	// parent is the 1-based index of the row's parent among the document's
	// parents; 0 means none.
	parent int
	hash   string
	vec    []byte
	signs  []byte
	scale  float32
	// meta is what the pipeline added to the passage's metadata.
	meta map[string]any
}

func (s *Service) index(ctx context.Context, d *Document) error {
	lib, err := s.library(ctx, d.orbitID, d.LibraryID)
	if err != nil {
		return errStale
	}
	if err := s.setStatus(ctx, d, "parsing", ""); err != nil {
		return err
	}
	if kind, err := s.documentKind(ctx, d.ID); err != nil {
		return err
	} else if kind == kindQA {
		return s.indexImported(ctx, d, lib)
	}
	doc, err := s.extract(d)
	if err != nil {
		return err
	}
	if lib.OCR != nil && doc.Empty > 0 && doc.Pictures != nil {
		n, err := s.recognize(ctx, d, lib, doc)
		if err != nil {
			return err
		}
		s.markOCR(ctx, d.ID, lib.OCR, n > 0)
	} else {
		s.markOCR(ctx, d.ID, nil, false)
	}
	if len(doc.Pages) > 0 && doc.Empty == len(doc.Pages) {
		return &DocumentError{Code: "no_text"}
	}
	chars := 0
	for _, p := range doc.Pages {
		chars += len([]rune(p.Text))
	}
	if err := s.setStatus(ctx, d, "chunking", `, pages = ?, empty_pages = ?, chars = ?`, len(doc.Pages), doc.Empty, chars); err != nil {
		return err
	}
	pipe, err := s.currentPipeline(ctx, lib)
	if err != nil {
		return err
	}
	d.pipeVer = pipe.Version
	out, err := s.chunkWith(ctx, chunkRun{orbitID: d.orbitID, lib: lib, pipe: pipe, d: d}, doc)
	doc = nil
	if err != nil {
		return err
	}
	rows, parents := out.rows, out.parents
	if len(rows) == 0 {
		return &DocumentError{Code: "no_text"}
	}
	return s.embedAndWrite(ctx, d, lib, rows, parents)
}

// embedAndWrite embeds the searched passages (children, if there are
// parents) and replaces the document's passages and parents.
func (s *Service) embedAndWrite(ctx context.Context, d *Document, lib *Library, rows []passageRow, parents []Chunk) error {
	tokens := 0
	for _, r := range rows {
		tokens += r.Tokens
	}
	if err := s.setStatus(ctx, d, "embedding", `, passages = ?, tokens = ?, done = 0`, len(rows), tokens); err != nil {
		return err
	}
	dims := lib.Dims
	if lib.Semantic() {
		var err error
		if dims, err = s.embedAll(ctx, d, lib, rows); err != nil {
			return err
		}
	}
	return s.writePassages(ctx, d, lib, rows, parents, dims)
}

// embedAll fills in vectors batch by batch, reporting progress and
// stopping between batches if the document was paused.
func (s *Service) embedAll(ctx context.Context, d *Document, lib *Library, rows []passageRow) (int, error) {
	dims := lib.Dims
	for start := 0; start < len(rows); start += embedBatch {
		n, err := s.embedRows(ctx, d, lib, rows[start:min(start+embedBatch, len(rows))], dims)
		if err != nil {
			return 0, err
		}
		dims = n
		if err := s.setStatus(ctx, d, "embedding", `, done = ?`, min(start+embedBatch, len(rows))); err != nil {
			return 0, err
		}
	}
	return dims, nil
}

// embedRows fills in vectors for a few passages, from the cache where possible.
func (s *Service) embedRows(ctx context.Context, d *Document, lib *Library, batch []passageRow, dims int) (int, error) {
	key := modelKey(lib)
	if err := s.cached(ctx, d.orbitID, key, batch); err != nil {
		return 0, err
	}
	var missing []int
	for i := range batch {
		if batch[i].vec == nil {
			missing = append(missing, i)
		}
	}
	if len(missing) > 0 {
		if err := s.models.CheckBudget(ctx, d.orbitID); err != nil {
			return 0, &DocumentError{Code: "spend_limit_reached"}
		}
		texts := make([]string, len(missing))
		for j, i := range missing {
			texts[j] = batch[i].Content
		}
		vecs, _, usedKey, err := s.embedTexts(ctx, lib, texts, llm.ForDocument, dims)
		if err != nil {
			return 0, s.providerError(err)
		}
		if len(vecs) != len(texts) {
			return 0, &DocumentError{Code: "provider_error", Detail: "wrong number of embeddings"}
		}
		key = usedKey
		for j, i := range missing {
			if len(vecs[j]) == 0 {
				return 0, &DocumentError{Code: "provider_error", Detail: "empty embedding"}
			}
			batch[i].vec, batch[i].scale, batch[i].signs = quantize(vecs[j])
		}
		if err := s.remember(ctx, d.orbitID, key, batch, missing); err != nil {
			s.opt.Log.Warn("embedding cache", "err", err)
		}
	}
	for i := range batch {
		if dims == 0 {
			dims = len(batch[i].vec)
		}
		if len(batch[i].vec) != dims {
			return 0, &DocumentError{Code: "dims_mismatch"}
		}
	}
	return dims, nil
}

func hashText(t string) string {
	sum := sha256.Sum256([]byte(t))
	return hex.EncodeToString(sum[:])
}

func (s *Service) providerError(err error) error {
	var pf *studio.ProviderFailure
	switch {
	case errors.Is(err, context.Canceled):
		return err
	case errors.Is(err, studio.ErrLocalOnly):
		return &DocumentError{Code: "local_only"}
	case errors.Is(err, identity.ErrNotFound):
		return &DocumentError{Code: "provider_missing"}
	case errors.As(studio.Classify(err), &pf):
		return &DocumentError{Code: pf.Code, Detail: pf.Detail}
	}
	return &DocumentError{Code: "provider_error", Detail: err.Error()}
}

func modelKey(lib *Library) string { return lib.CredentialID + "|" + lib.EmbeddingModel }

// cached loads vectors already computed for these texts.
func (s *Service) cached(ctx context.Context, orbitID, key string, batch []passageRow) error {
	args := []any{orbitID, key}
	marks := make([]string, len(batch))
	for i, r := range batch {
		marks[i] = "?"
		args = append(args, r.hash)
	}
	rows, err := s.db.R.QueryContext(ctx, `SELECT hash, vec, scale FROM embedding_cache WHERE orbit_id = ? AND model_key = ? AND hash IN (`+ //nolint:gosec // only placeholders and fixed identifiers are concatenated; values are bound arguments
		strings.Join(marks, ",")+`)`, args...)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	found := map[string]struct {
		vec   []byte
		scale float32
	}{}
	for rows.Next() {
		var h string
		var v []byte
		var sc float32
		if err := rows.Scan(&h, &v, &sc); err != nil {
			return err
		}
		found[h] = struct {
			vec   []byte
			scale float32
		}{v, sc}
	}
	for i := range batch {
		if f, ok := found[batch[i].hash]; ok {
			batch[i].vec, batch[i].scale = f.vec, f.scale
			batch[i].signs = signsOfInt8(f.vec)
		}
	}
	return rows.Err()
}

func signsOfInt8(q []byte) []byte {
	words := make([]uint64, (len(q)+63)/64)
	for i, b := range q {
		//nolint:gosec // vector packing: deliberate reinterpretation of the byte
		if int8(b) > 0 {
			words[i/64] |= 1 << (i % 64)
		}
	}
	out := make([]byte, len(words)*8)
	for i, w := range words {
		for k := 0; k < 8; k++ {
			out[i*8+k] = byte(w >> (8 * k)) //nolint:gosec // vector packing: deliberate reinterpretation of the byte
		}
	}
	return out
}

func (s *Service) remember(ctx context.Context, orbitID, key string, batch []passageRow, idx []int) error {
	now := s.opt.Now().UnixMilli()
	return s.db.Tx(ctx, func(tx *sql.Tx) error {
		for _, i := range idx {
			if _, err := tx.ExecContext(ctx, `INSERT INTO embedding_cache(orbit_id, model_key, hash, vec, scale, created_at) VALUES (?, ?, ?, ?, ?, ?)
				ON CONFLICT(orbit_id, model_key, hash) DO UPDATE SET vec = excluded.vec, scale = excluded.scale, created_at = excluded.created_at`,
				orbitID, key, batch[i].hash, batch[i].vec, batch[i].scale, now); err != nil {
				return err
			}
		}
		return nil
	})
}

// writePassages replaces the document's passages and parents in one transaction.
func (s *Service) writePassages(ctx context.Context, d *Document, lib *Library, rows []passageRow, parents []Chunk, dims int) error {
	libTerm := libraryTerm(lib.ID)
	now := s.opt.Now().UnixMilli()
	// READ COMMITTED on PostgreSQL: under SERIALIZABLE the workers writing
	// different documents of one library failed each other with 40001 through
	// predicate locks on the passages indexes (135 documents: 740 repeats of
	// whole transactions, 2 documents left in "error"). Writing one document is
	// safe without it: the guarded update below takes the document's row lock,
	// so a pause, reindex or delete waits for this transaction, and only this
	// transaction writes the document's passages.
	err := s.db.TxCommitted(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE documents SET updated_at = ? WHERE id = ? AND generation = ? AND status <> 'paused'`, now, d.ID, d.generation)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return errStale
		}
		if lib.Semantic() && lib.Dims == 0 {
			// The first document fixes the library's dimensions. Later ones
			// were embedded to the same size already (embedRows checks), and
			// must not write the library's row: under SERIALIZABLE any
			// concurrent commit to it fails this long transaction.
			res, err := tx.ExecContext(ctx, `UPDATE libraries SET dims = ? WHERE id = ? AND (dims = 0 OR dims = ?)`, dims, lib.ID, dims)
			if err != nil {
				return err
			}
			if n, _ := res.RowsAffected(); n == 0 {
				return &DocumentError{Code: "dims_mismatch"}
			}
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM passages WHERE document_id = ?`, d.ID); err != nil {
			return err
		}
		parentIDs, err := writeParents(ctx, s.db, tx, d.ID, lib.ID, parents)
		if err != nil {
			return err
		}
		ins, err := tx.PrepareContext(ctx, s.db.WithReturningID(`INSERT INTO passages(document_id, library_id, position, page, content, tokens, hash, vec, bits, scale, parent_id, metadata_json)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`))
		if err != nil {
			return err
		}
		defer func() { _ = ins.Close() }()
		fts, err := tx.PrepareContext(ctx, s.ftsInsertSQL())
		if err != nil {
			return err
		}
		defer func() { _ = fts.Close() }()
		for i, r := range rows {
			var parentID any
			if r.parent > 0 {
				parentID = parentIDs[r.parent-1]
			}
			pid, err := s.db.StmtInsertID(ctx, ins, d.ID, lib.ID, i, r.Page, r.Content, r.Tokens, r.hash, nullBytes(r.vec), nullBytes(r.signs), r.scale, parentID, r.metaJSON())
			if err != nil {
				return err
			}
			if _, err := fts.ExecContext(ctx, pid, libTerm+" "+strings.Join(terms(r.Content), " ")); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, `UPDATE documents SET status = 'ready', error = '', done = passages, pipeline_version = ?, updated_at = ? WHERE id = ?`, d.pipeVer, now, d.ID); err != nil {
			return err
		}
		if s.inWriteTx != nil {
			s.inWriteTx()
		}
		// The index version moves in the same transaction, as its last write:
		// a document is never "ready" while searches cannot see it yet. At READ
		// COMMITTED this only waits for the library row's lock until another
		// document's commit (under SERIALIZABLE it failed them with 40001).
		return bumpIndex(ctx, tx, lib.ID, d.ID)
	})
	if err != nil {
		return err
	}
	s.notifyDocument(ctx, d)
	return nil
}

func nullBytes(b []byte) any {
	if b == nil {
		return nil
	}
	return b
}

// writeParents replaces a document's parents inside tx and returns their IDs in order.
func writeParents(ctx context.Context, db *store.DB, tx *sql.Tx, documentID, libraryID string, parents []Chunk) ([]int64, error) {
	if _, err := tx.ExecContext(ctx, `DELETE FROM passage_parents WHERE document_id = ?`, documentID); err != nil {
		return nil, err
	}
	if len(parents) == 0 {
		return nil, nil
	}
	ins, err := tx.PrepareContext(ctx, db.WithReturningID(`INSERT INTO passage_parents(document_id, library_id, position, page, content, tokens) VALUES (?, ?, ?, ?, ?, ?)`))
	if err != nil {
		return nil, err
	}
	defer func() { _ = ins.Close() }()
	ids := make([]int64, len(parents))
	for i, p := range parents {
		id, err := db.StmtInsertID(ctx, ins, documentID, libraryID, i, p.Page, p.Content, p.Tokens)
		if err != nil {
			return nil, err
		}
		ids[i] = id
	}
	return ids, nil
}

// stuckAfter is how long a document or source may sit in a working state
// with no live job before the recovery sweep treats it as abandoned. It
// covers the moment between marking a row and queueing its job.
const stuckAfter = time.Minute

// maxRecoveries is how many failed index jobs a document may have before
// the sweep gives up on it: one that crashes the worker every time must not
// be requeued forever.
const maxRecoveries = 3

// RecoverStuck finds documents left in an indexing state and sources left
// syncing with no queued or running job: the queue fails a job for good
// after shutdown cancellations or expired leases without telling the
// document, which then refuses edits and counts as pending forever.
// Documents are queued again; sources are marked interrupted. It returns
// how many rows it changed.
func (s *Service) RecoverStuck(ctx context.Context) (int, error) {
	before := s.opt.Now().Add(-stuckAfter).UnixMilli()
	rows, err := s.db.R.QueryContext(ctx, `SELECT d.id, d.orbit_id, d.library_id,
		(SELECT COUNT(*) FROM jobs j WHERE j.kind = ?1 AND j.status = 'failed' AND json_extract(j.payload_json, '$.document_id') = d.id)
		FROM documents d
		WHERE d.status IN ('queued', 'parsing', 'chunking', 'generating', 'embedding') AND d.updated_at < ?2
		AND NOT EXISTS (SELECT 1 FROM jobs j WHERE j.kind = ?1 AND j.status IN ('queued', 'running')
			AND json_extract(j.payload_json, '$.document_id') = d.id)
		LIMIT 500`, JobIndex, before)
	if err != nil {
		return 0, err
	}
	type stuck struct {
		id, orbit, library string
		failed             int
	}
	var list []stuck
	for rows.Next() {
		var x stuck
		if err := rows.Scan(&x.id, &x.orbit, &x.library, &x.failed); err != nil {
			_ = rows.Close() //nolint:sqlclosecheck // closed eagerly: the connection is needed again below
			return 0, err
		}
		list = append(list, x)
	}
	_ = rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	n := 0
	now := s.opt.Now().UnixMilli()
	for _, x := range list {
		// The status check keeps a document a user paused or reindexed meanwhile.
		q := `UPDATE documents SET status = 'queued', error = '', done = 0, generation = generation + 1, updated_at = ?
			WHERE id = ? AND status IN ('queued', 'parsing', 'chunking', 'generating', 'embedding')`
		args := []any{now, x.id}
		if x.failed >= maxRecoveries {
			q = `UPDATE documents SET status = 'error', error = ?, updated_at = ?
				WHERE id = ? AND status IN ('queued', 'parsing', 'chunking', 'generating', 'embedding')`
			args = []any{"internal: indexing was interrupted again and again; reindex to try once more", now, x.id}
		}
		res, err := s.db.W.ExecContext(ctx, q, args...)
		if err != nil {
			return n, err
		}
		if k, _ := res.RowsAffected(); k == 0 {
			continue
		}
		n++
		if x.failed < maxRecoveries {
			s.enqueue(ctx, []string{x.id})
		}
		if d, err := s.document(ctx, s.db.R, x.orbit, x.library, x.id); err == nil {
			s.opt.Notify(x.orbit, "document.updated", d)
		}
	}
	m, err := s.recoverSources(ctx, before)
	return n + m, err
}

// RunRecovery runs RecoverStuck at start and then every interval until ctx
// is cancelled.
func (s *Service) RunRecovery(ctx context.Context, interval time.Duration) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		if n, err := s.RecoverStuck(ctx); err != nil && ctx.Err() == nil {
			s.opt.Log.Error("library: recover stuck work", "err", err)
		} else if n > 0 {
			s.opt.Log.Info("library: recovered stuck work", "count", n)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}
