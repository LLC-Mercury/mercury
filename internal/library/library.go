// Package library owns libraries (knowledge bases): uploaded documents, the
// passages cut from them, their embeddings, and search over them.
package library

import (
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
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"mercury/internal/billing"
	"mercury/internal/blob"
	"mercury/internal/identity"
	"mercury/internal/jobs"
	"mercury/internal/library/extract"
	"mercury/internal/library/meta"
	"mercury/internal/llm"
	"mercury/internal/store"
)

// Roles answers "what is this account's role in this orbit".
type Roles interface {
	Role(ctx context.Context, orbitID, accountID string) (string, error)
}

// Models gives access to the orbit's provider keys for embeddings and to its spend.
type Models interface {
	Embedder(ctx context.Context, orbitID, credID string) (llm.Embedder, error)
	CheckBudget(ctx context.Context, orbitID string) error
	ChargeEmbedding(ctx context.Context, orbitID, libraryID, credID, model string, tokens int) error
	// Provider is a chat (or rerank) client of an orbit's key, for work a
	// library does with a model besides embeddings.
	Provider(ctx context.Context, orbitID, credID string) (llm.Provider, error)
	// ChargeLibrary records that work's usage under the library.
	ChargeLibrary(ctx context.Context, orbitID, libraryID, credID, model string, u llm.Usage) error
}

var rank = map[string]int{identity.RoleViewer: 1, identity.RoleEditor: 2, identity.RoleAdmin: 3, identity.RoleOwner: 4}

// JobIndex is the job kind that indexes one document.
const JobIndex = "library.index"

// Options configure the service.
type Options struct {
	// Blobs keeps uploaded files by content hash. Nil falls back to the
	// directory FilesDir (the local disk).
	Blobs blob.Store
	// FilesDir is the directory used when Blobs is nil.
	FilesDir string
	// TmpDir holds an upload while it is hashed (default: the system's
	// temporary directory). With the disk backend, put it on the same disk
	// as the data so the file is moved, not copied.
	TmpDir string
	// MaxUpload is the largest accepted file in bytes.
	MaxUpload int64
	// Notify, if set, tells open consoles that a library or document changed.
	Notify func(orbitID, typ string, data any)
	Log    *slog.Logger
	Now    func() time.Time
}

// Gate is asked before documents or bytes are added: limit is a billing
// limit name ("documents" or "storage_mb") and add the amount about to be
// used. A non-nil error (a *billing.LimitError) stops the add.
type Gate func(ctx context.Context, orbitID, limit string, add int64) error

// SetGate sets the plan check. Nil (the default) limits nothing.
func (s *Service) SetGate(g Gate) { s.gate = g }

func (s *Service) checkGate(ctx context.Context, orbitID, limit string, add int64) error {
	if s.gate == nil {
		return nil
	}
	return s.gate(ctx, orbitID, limit, add)
}

// Service is the library API.
type Service struct {
	db     *store.DB
	roles  Roles
	models Models
	queue  *jobs.Queue
	opt    Options
	blobs  blob.Store
	gate   Gate

	mu      sync.Mutex
	indexes map[string]*memIndex
	// indexLoads serializes rebuilding a library's in-memory index.
	indexLoads      map[string]*indexLoad
	inWriteTx       func()         // test hook: runs inside the transaction that writes a document's passages
	beforeIndexLoad func()         // test hook: runs before an index is read from the database
	queries         sync.Map       // query embedding cache: key -> []float32
	refreshes       sync.WaitGroup // background index updates

	src *SourceOptions   // nil until EnableSources: no website or Notion sources
	ext *externalOptions // nil until EnableSources: no external knowledge

	// files is held from storeFile until the caller's document row is in,
	// and across removeFileIfUnused's count and delete, so a delete cannot
	// count no documents for a file that is about to get one and remove it.
	files sync.Mutex

	afterStore func() // test hook: runs when storeFile has the file in place

	guard FileGuard // nil: files are stored unchecked

	hits hitCounter
}

// New wires the service and registers its job handler on queue.
func New(db *store.DB, roles Roles, models Models, queue *jobs.Queue, opt Options) *Service {
	if opt.Now == nil {
		opt.Now = time.Now
	}
	if opt.Log == nil {
		opt.Log = slog.Default()
	}
	if opt.MaxUpload <= 0 {
		opt.MaxUpload = 15 << 20
	}
	if opt.Notify == nil {
		opt.Notify = func(string, string, any) {}
	}
	blobs := opt.Blobs
	if blobs == nil {
		blobs = blob.NewFS(opt.FilesDir)
	}
	s := &Service{db: db, roles: roles, models: models, queue: queue, opt: opt, blobs: blobs, indexes: map[string]*memIndex{}}
	queue.Register(JobIndex, s.handleIndex)
	return s
}

func (s *Service) require(ctx context.Context, orbitID, actor, min string) error {
	if isKeyActor(actor) && rank[min] <= rank[identity.RoleEditor] {
		return nil // a knowledge API key: the HTTP layer checked its scope and access
	}
	role, err := s.roles.Role(ctx, orbitID, actor)
	if err != nil {
		return err
	}
	if rank[role] < rank[min] {
		return identity.ErrForbidden
	}
	return nil
}

func validation(field, reason, msg string) error {
	return &identity.ValidationError{Field: field, Reason: reason, Message: msg}
}

func notFound(err error) error {
	if errors.Is(err, sql.ErrNoRows) {
		return identity.ErrNotFound
	}
	return err
}

// --- libraries ---

// SearchSettings are a library's defaults for search.
type SearchSettings struct {
	// Mode is hybrid (meaning and words), vector (meaning) or keyword (words).
	Mode string `json:"mode"`
	// Weight is the share of meaning in a hybrid score, 0..1.
	Weight   float64 `json:"weight"`
	TopK     int     `json:"top_k"`
	MinScore float64 `json:"min_score"`
	// Rerank, when on, reorders the first pass's best candidates (rerank.go).
	Rerank *RerankSettings `json:"rerank,omitempty"`
}

// DefaultSearch is what new libraries start with.
var DefaultSearch = SearchSettings{Mode: "hybrid", Weight: 0.7, TopK: 5, MinScore: 0.3}

// check rejects settings that are plainly wrong: a person saving them should
// hear so, not find them reset. A zero weight or top_k means "the default" and
// a top_k above the maximum is cut to it (normalized).
func (s SearchSettings) check() error {
	switch s.Mode {
	case "", "hybrid", "vector", "keyword":
	default:
		return validation("search.mode", "invalid", "search mode is hybrid, vector or keyword")
	}
	if s.Weight < 0 || s.Weight > 1 {
		return validation("search.weight", "invalid", "weight is between 0 and 1")
	}
	if s.TopK < 0 {
		return validation("search.top_k", "invalid", "top_k cannot be negative")
	}
	return nil
}

func (s SearchSettings) normalized() SearchSettings {
	switch s.Mode {
	case "hybrid", "vector", "keyword":
	default:
		s.Mode = DefaultSearch.Mode
	}
	if s.Weight <= 0 || s.Weight > 1 {
		if s.Mode == "hybrid" {
			s.Weight = DefaultSearch.Weight
		}
	}
	if s.TopK <= 0 {
		s.TopK = DefaultSearch.TopK
	}
	s.TopK = min(s.TopK, 20)
	s.MinScore = min(max(s.MinScore, 0), 1)
	s.Rerank = s.Rerank.normalized()
	return s
}

// Library is a knowledge base.
type Library struct {
	ID             string `json:"id"`
	Name           string `json:"name"`
	Description    string `json:"description"`
	CredentialID   string `json:"credential_id"`
	EmbeddingModel string `json:"embedding_model"`
	Dims           int    `json:"dims"`
	// EmbeddingFallback is the provider and model that embed when the
	// primary one is down; nil when none is set.
	EmbeddingFallback *EmbeddingFallback `json:"embedding_fallback"`
	// OCR is the vision model that reads scans and pictures; nil when off.
	OCR       *OCRSettings   `json:"ocr"`
	Chunks    ChunkSettings  `json:"chunks"`
	Search    SearchSettings `json:"search"`
	Documents int            `json:"documents"`
	Passages  int            `json:"passages"`
	Size      int64          `json:"size"`
	Pending   int            `json:"pending"`
	CreatedAt time.Time      `json:"created_at"`
	UpdatedAt time.Time      `json:"updated_at"`
	// Kind is internal (documents indexed by Mercury) or external (searched
	// through an external knowledge API, see External).
	Kind     string           `json:"kind"`
	External *ExternalBinding `json:"external,omitempty"`

	orbitID      string
	indexVersion int64
}

// Semantic reports whether the library searches by meaning.
func (l *Library) Semantic() bool { return l.CredentialID != "" && l.EmbeddingModel != "" }

// IsExternal reports whether the library lives outside Mercury.
func (l *Library) IsExternal() bool { return l.Kind == KindExternal }

// LibraryInput creates or changes a library.
type LibraryInput struct {
	Name           string `json:"name"`
	Description    string `json:"description"`
	CredentialID   string `json:"credential_id"`
	EmbeddingModel string `json:"embedding_model"`
	// EmbeddingFallback: nil keeps the current fallback; an empty
	// credential_id and model remove it.
	EmbeddingFallback *EmbeddingFallback `json:"embedding_fallback"`
	// OCR: nil keeps the current setting; an empty credential_id and model
	// turn recognition off.
	OCR    *OCRSettings    `json:"ocr"`
	Chunks *ChunkSettings  `json:"chunks"`
	Search *SearchSettings `json:"search"`
	// Kind is internal (the default) or external; it cannot change. An
	// external library is bound to an external knowledge API in External.
	Kind     string           `json:"kind"`
	External *ExternalBinding `json:"external"`
}

const librarySelect = `SELECT l.id, l.orbit_id, l.name, l.description, COALESCE(l.credential_id, ''), l.embedding_model, l.dims,
	l.chunk_json, l.search_json, l.index_version, l.created_at, l.updated_at, l.embedding_fallback_json, l.ocr_json, l.kind, l.external_json,
	(SELECT COUNT(*) FROM documents d WHERE d.library_id = l.id),
	(SELECT COALESCE(SUM(d.passages), 0) FROM documents d WHERE d.library_id = l.id AND d.status = 'ready'),
	(SELECT COALESCE(SUM(d.size), 0) FROM documents d WHERE d.library_id = l.id),
	(SELECT COUNT(*) FROM documents d WHERE d.library_id = l.id AND d.status IN ('queued', 'parsing', 'chunking', 'embedding'))
	FROM libraries l`

func scanLibrary(row interface{ Scan(...any) error }) (*Library, error) {
	var l Library
	var chunks, search, fallback, ocr, external string
	var created, updated int64
	err := row.Scan(&l.ID, &l.orbitID, &l.Name, &l.Description, &l.CredentialID, &l.EmbeddingModel, &l.Dims,
		&chunks, &search, &l.indexVersion, &created, &updated, &fallback, &ocr, &l.Kind, &external, &l.Documents, &l.Passages, &l.Size, &l.Pending)
	if err != nil {
		return nil, err
	}
	l.External = parseExternal(external)
	if fallback != "" {
		var fb EmbeddingFallback
		if json.Unmarshal([]byte(fallback), &fb) == nil && fb.CredentialID != "" && fb.Model != "" {
			l.EmbeddingFallback = &fb
		}
	}
	l.OCR = parseOCR(ocr)
	l.Chunks = DefaultChunks
	_ = json.Unmarshal([]byte(chunks), &l.Chunks)
	l.Chunks = l.Chunks.normalized()
	l.Search = DefaultSearch
	_ = json.Unmarshal([]byte(search), &l.Search)
	l.Search = l.Search.normalized()
	if !l.Semantic() {
		l.Search.Mode = "keyword"
	}
	l.CreatedAt, l.UpdatedAt = time.UnixMilli(created), time.UnixMilli(updated)
	return &l, nil
}

// ListLibraries returns the orbit's libraries, oldest first.
func (s *Service) ListLibraries(ctx context.Context, orbitID, actor string) ([]Library, error) {
	if err := s.require(ctx, orbitID, actor, identity.RoleViewer); err != nil {
		return nil, err
	}
	rows, err := s.db.R.QueryContext(ctx, librarySelect+` WHERE l.orbit_id = ? ORDER BY l.created_at`, orbitID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []Library{}
	for rows.Next() {
		l, err := scanLibrary(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *l)
	}
	return out, rows.Err()
}

func (s *Service) library(ctx context.Context, orbitID, id string) (*Library, error) {
	l, err := scanLibrary(s.db.R.QueryRowContext(ctx, librarySelect+` WHERE l.id = ? AND l.orbit_id = ?`, id, orbitID))
	return l, notFound(err)
}

// GetLibrary returns one library.
func (s *Service) GetLibrary(ctx context.Context, orbitID, id, actor string) (*Library, error) {
	if err := s.require(ctx, orbitID, actor, identity.RoleViewer); err != nil {
		return nil, err
	}
	return s.library(ctx, orbitID, id)
}

func (s *Service) checkInput(ctx context.Context, orbitID string, in *LibraryInput) error {
	in.Name = strings.TrimSpace(in.Name)
	in.Description = strings.TrimSpace(in.Description)
	in.EmbeddingModel = strings.TrimSpace(in.EmbeddingModel)
	switch {
	case in.Name == "":
		return validation("name", "required", "name is required")
	case utf8.RuneCountInString(in.Name) > 80:
		return validation("name", "too_long", "name is longer than 80 characters")
	case utf8.RuneCountInString(in.Description) > 500:
		return validation("description", "too_long", "description is longer than 500 characters")
	case (in.CredentialID == "") != (in.EmbeddingModel == ""):
		return validation("embedding_model", "required", "choose both a provider and an embedding model, or neither")
	case len(in.EmbeddingModel) > 200:
		return validation("embedding_model", "too_long", "model name is too long")
	}
	if in.CredentialID != "" {
		var n int
		if err := s.db.R.QueryRowContext(ctx, `SELECT COUNT(*) FROM provider_credentials WHERE id = ? AND orbit_id = ?`,
			in.CredentialID, orbitID).Scan(&n); err != nil {
			return err
		}
		if n == 0 {
			return validation("credential_id", "not_found", "provider not found")
		}
	}
	if err := s.checkFallback(ctx, orbitID, in); err != nil {
		return err
	}
	if err := s.checkOCR(ctx, orbitID, in); err != nil {
		return err
	}
	if in.Chunks != nil && in.Chunks.Separator != "" && utf8.RuneCountInString(in.Chunks.Separator) > 20 {
		return validation("separator", "too_long", "separator is longer than 20 characters")
	}
	if in.Search != nil {
		if err := in.Search.check(); err != nil {
			return err
		}
		if err := s.checkRerank(ctx, orbitID, in.Search.Rerank); err != nil {
			return err
		}
	}
	if in.Chunks != nil {
		return s.checkStructure(ctx, orbitID, in.Chunks)
	}
	return nil
}

// CreateLibrary adds a library. Editors and above may create libraries.
func (s *Service) CreateLibrary(ctx context.Context, orbitID, actor string, in LibraryInput) (*Library, error) {
	if err := s.require(ctx, orbitID, actor, identity.RoleEditor); err != nil {
		return nil, err
	}
	if in.Kind == KindExternal {
		return s.createExternalLibrary(ctx, orbitID, actor, in)
	}
	if in.Kind != "" && in.Kind != KindInternal {
		return nil, validation("kind", "invalid", "kind is internal or external")
	}
	if in.External != nil {
		return nil, validation("external", "invalid", "only an external library has an external knowledge API")
	}
	if err := s.checkInput(ctx, orbitID, &in); err != nil {
		return nil, err
	}
	chunks, search := DefaultChunks, DefaultSearch
	if in.Chunks != nil {
		chunks = in.Chunks.normalized()
	}
	if in.Search != nil {
		search = in.Search.normalized()
	}
	cj, _ := json.Marshal(chunks)
	sj, _ := json.Marshal(search)
	id := uuid.Must(uuid.NewV7()).String()
	now := s.opt.Now().UnixMilli()
	_, err := s.db.W.ExecContext(ctx, `INSERT INTO libraries(id, orbit_id, name, description, credential_id, embedding_model, chunk_json, search_json, embedding_fallback_json, ocr_json, created_by, created_at, updated_at)
		VALUES (?, ?, ?, ?, NULLIF(?, ''), ?, ?, ?, ?, ?, ?, ?, ?)`,
		id, orbitID, in.Name, in.Description, in.CredentialID, in.EmbeddingModel, string(cj), string(sj), fallbackJSON(in.EmbeddingFallback), ocrJSON(in.OCR), actor, now, now)
	if err != nil {
		return nil, err
	}
	return s.library(ctx, orbitID, id)
}

// UpdateLibrary changes a library. A new embedding model or new chunk
// settings reindex every document; the embedding cache keeps unchanged
// passages free.
func (s *Service) UpdateLibrary(ctx context.Context, orbitID, id, actor string, in LibraryInput) (*Library, error) {
	if err := s.require(ctx, orbitID, actor, identity.RoleEditor); err != nil {
		return nil, err
	}
	old, err := s.library(ctx, orbitID, id)
	if err != nil {
		return nil, err
	}
	if in.Kind != "" && in.Kind != old.Kind {
		return nil, validation("kind", "immutable", "the kind of a knowledge base cannot change")
	}
	if old.IsExternal() {
		return s.updateExternalLibrary(ctx, orbitID, id, actor, in)
	}
	if in.External != nil {
		return nil, validation("external", "invalid", "only an external library has an external knowledge API")
	}
	if err := s.checkInput(ctx, orbitID, &in); err != nil {
		return nil, err
	}
	chunks, search := old.Chunks, old.Search
	if in.Chunks != nil {
		chunks = in.Chunks.normalized()
	}
	if in.Search != nil {
		// The search object replaces the old one whole: a missing rerank is off.
		search = in.Search.normalized()
	}
	modelChanged := in.CredentialID != old.CredentialID || in.EmbeddingModel != old.EmbeddingModel
	// The compatibility of a fallback was declared against the old primary
	// model: a new primary drops it unless the client sends a fallback again.
	fallback := fallbackJSON(old.EmbeddingFallback)
	switch {
	case in.EmbeddingFallback != nil:
		fallback = fallbackJSON(in.EmbeddingFallback)
	case modelChanged:
		fallback = ""
	}
	ocr := ocrJSON(old.OCR)
	if in.OCR != nil {
		ocr = ocrJSON(in.OCR)
	}
	ocrOn := ocr != "" && ocr != ocrJSON(old.OCR)
	reindex := modelChanged || chunks != old.Chunks
	var pipeRaw string
	var pipeSteps *Pipeline
	if chunks != old.Chunks {
		// A saved pipeline follows the cutting settings people change here.
		if cur, err := s.currentPipeline(ctx, old); err == nil && !cur.Default {
			next := cur.withChunks(chunks)
			next.Version = cur.Version + 1
			pipeSteps = &next
			raw, _ := json.Marshal(next.Steps)
			pipeRaw = string(raw)
		}
	}
	cj, _ := json.Marshal(chunks)
	sj, _ := json.Marshal(search)
	now := s.opt.Now().UnixMilli()
	var docs []string
	err = s.db.Tx(ctx, func(tx *sql.Tx) error {
		dims := "dims"
		if modelChanged {
			dims = "0"
		}
		if _, err := tx.ExecContext(ctx, `UPDATE libraries SET name = ?, description = ?, credential_id = NULLIF(?, ''), embedding_model = ?,
			chunk_json = ?, search_json = ?, embedding_fallback_json = ?, ocr_json = ?, dims = `+dims+`, updated_at = ? WHERE id = ?`,
			in.Name, in.Description, in.CredentialID, in.EmbeddingModel, string(cj), string(sj), fallback, ocr, now, id); err != nil {
			return err
		}
		var err error
		docs = nil // the transaction may run again
		if pipeSteps != nil {
			if _, err := tx.ExecContext(ctx, `INSERT INTO library_pipelines(library_id, version, steps_json, created_by, created_at) VALUES (?, ?, ?, ?, ?)`,
				id, pipeSteps.Version, pipeRaw, actor, now); err != nil {
				return err
			}
		}
		if reindex {
			docs, err = requeueAll(ctx, tx, id, now)
			return err
		}
		if ocrOn {
			// Files that failed for having no text can be read now.
			docs, err = requeueNoText(ctx, tx, id, now)
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	s.enqueue(ctx, docs)
	l, err := s.library(ctx, orbitID, id)
	if err == nil {
		s.opt.Notify(orbitID, "library.updated", l)
	}
	return l, err
}

// requeueNoText marks the documents that failed for having no text for indexing again.
func requeueNoText(ctx context.Context, tx *sql.Tx, libraryID string, now int64) ([]string, error) {
	rows, err := tx.QueryContext(ctx, `UPDATE documents SET status = 'queued', error = '', done = 0, generation = generation + 1, updated_at = ?
		WHERE library_id = ? AND status = 'error' AND error LIKE 'no_text%' RETURNING id`, now, libraryID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// requeueAll marks every document of a library for indexing again.
func requeueAll(ctx context.Context, tx *sql.Tx, libraryID string, now int64) ([]string, error) {
	rows, err := tx.QueryContext(ctx, `UPDATE documents SET status = 'queued', error = '', done = 0, generation = generation + 1, updated_at = ?
		WHERE library_id = ? RETURNING id`, now, libraryID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// DeleteLibrary removes a library with its documents, passages and pipelines.
//
// Deletion rule: nothing may keep pointing at what is deleted here. Tables
// with one kind of parent have ON DELETE CASCADE; columns that name an app
// (an assistant or a flow) are cleared by delete triggers (migrations 0011,
// 0110); files in blob storage are removed by the caller after the commit.
// storetest.Leftovers checks the whole schema for this.
func (s *Service) DeleteLibrary(ctx context.Context, orbitID, id, actor string) error {
	if err := s.require(ctx, orbitID, actor, identity.RoleEditor); err != nil {
		return err
	}
	var hashes []string
	err := s.db.Tx(ctx, func(tx *sql.Tx) error {
		hashes = nil // the transaction may run again
		rows, err := tx.QueryContext(ctx, `SELECT DISTINCT sha256 FROM documents WHERE library_id = ?`, id)
		if err != nil {
			return err
		}
		for rows.Next() {
			var h string
			if err := rows.Scan(&h); err != nil {
				_ = rows.Close() //nolint:sqlclosecheck // closed eagerly: the connection is needed again below
				return err
			}
			hashes = append(hashes, h)
		}
		_ = rows.Close()
		res, err := tx.ExecContext(ctx, `DELETE FROM libraries WHERE id = ? AND orbit_id = ?`, id, orbitID)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return identity.ErrNotFound
		}
		return nil
	})
	if err != nil {
		return err
	}
	s.dropIndex(id)
	for _, h := range hashes {
		s.removeFileIfUnused(ctx, h)
	}
	return nil
}

// --- files ---

// fileKey is where a file with this hash lives: <first two hex digits>/<hash>.
func fileKey(sha string) string { return sha[:2] + "/" + sha }

// readFile reads a stored file whole.
func (s *Service) readFile(sha string) ([]byte, error) {
	return blob.ReadAll(context.Background(), s.blobs, fileKey(sha))
}

// storeFile writes r to the content-addressed store and returns its hash and
// size. On success it holds s.files: the caller calls release once the
// document row that uses the file is written (or failed to be).
func (s *Service) storeFile(ctx context.Context, r io.Reader, scan *FileInfo, check func(size int64) error) (sha string, size int64, release func(), err error) {
	// The upload is spooled to a temporary file first: its hash is its name
	// and its size must be known before it goes to object storage.
	if s.opt.TmpDir != "" {
		if err := os.MkdirAll(s.opt.TmpDir, 0o700); err != nil {
			return "", 0, nil, err
		}
	}
	tmp, err := os.CreateTemp(s.opt.TmpDir, "upload-*")
	if err != nil {
		return "", 0, nil, err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(tmp, h), io.LimitReader(r, s.opt.MaxUpload+1))
	if err == nil && n <= s.opt.MaxUpload && n > 0 && scan != nil && s.guard != nil {
		// The scan sees the whole file, before anything is stored or processed.
		f := *scan
		f.Size, f.R = n, tmp
		err = s.guard(ctx, f)
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return "", 0, nil, err
	}
	if n > s.opt.MaxUpload {
		return "", 0, nil, validation("file", "too_large", fmt.Sprintf("file is larger than %d MB", s.opt.MaxUpload>>20))
	}
	if n == 0 {
		return "", 0, nil, validation("file", "empty", "file is empty")
	}
	if check != nil {
		// The real size is known only now; nothing is in the store yet, so a
		// refusal leaves nothing behind (the spool file goes with the defer).
		if err := check(n); err != nil {
			return "", 0, nil, err
		}
	}
	sha = hex.EncodeToString(h.Sum(nil))
	ctx = context.Background()
	s.files.Lock()
	if _, err := s.blobs.Stat(ctx, fileKey(sha)); err != nil {
		if !errors.Is(err, blob.ErrNotFound) {
			s.files.Unlock()
			return "", 0, nil, err
		}
		if err := blob.PutFile(ctx, s.blobs, fileKey(sha), tmp.Name()); err != nil {
			s.files.Unlock()
			return "", 0, nil, err
		}
	}
	if s.afterStore != nil {
		s.afterStore()
	}
	return sha, n, s.files.Unlock, nil
}

func (s *Service) removeFileIfUnused(ctx context.Context, sha string) {
	s.files.Lock()
	defer s.files.Unlock()
	var n int
	if err := s.db.R.QueryRowContext(ctx, `SELECT COUNT(*) FROM documents WHERE sha256 = ?`, sha).Scan(&n); err == nil && n == 0 {
		if err := s.blobs.Delete(ctx, fileKey(sha)); err != nil {
			s.opt.Log.Warn("library: removing a file", "err", err)
		}
	}
}

// --- documents ---

// Document is an uploaded file and its indexing state.
type Document struct {
	ID         string    `json:"id"`
	LibraryID  string    `json:"library_id"`
	Name       string    `json:"name"`
	Size       int64     `json:"size"`
	Status     string    `json:"status"`
	Error      string    `json:"error,omitempty"`
	Enabled    bool      `json:"enabled"`
	Pages      int       `json:"pages"`
	EmptyPages int       `json:"empty_pages"`
	Chars      int       `json:"chars"`
	Passages   int       `json:"passages"`
	Tokens     int       `json:"tokens"`
	Done       int       `json:"done"`
	CreatedAt  time.Time `json:"created_at"`
	UpdatedAt  time.Time `json:"updated_at"`
	// SourceID and SourceURL are set on documents a source made (ListDocuments).
	SourceID  string `json:"source_id,omitempty"`
	SourceURL string `json:"source_url,omitempty"`

	// Metadata are the document's key -> value pairs (see meta); search can filter on them.
	Metadata map[string]any `json:"metadata"`

	// PipelineVersion is the pipeline the document was last processed with
	// (0: the default pipeline).
	PipelineVersion int `json:"pipeline_version"`

	orbitID    string
	sha        string
	generation int64
	pipeVer    int
}

const documentSelect = `SELECT id, library_id, orbit_id, name, size, sha256, status, error, enabled, pages, empty_pages, chars,
	passages, tokens, done, generation, created_at, updated_at, phase, metadata_json, pipeline_version FROM documents`

func scanDocument(row interface{ Scan(...any) error }) (*Document, error) {
	var d Document
	var created, updated int64
	var phase, metadata string
	err := row.Scan(&d.ID, &d.LibraryID, &d.orbitID, &d.Name, &d.Size, &d.sha, &d.Status, &d.Error, &d.Enabled, &d.Pages,
		&d.EmptyPages, &d.Chars, &d.Passages, &d.Tokens, &d.Done, &d.generation, &created, &updated, &phase, &metadata, &d.PipelineVersion)
	if err != nil {
		return nil, err
	}
	if (d.Status == "chunking" || d.Status == "parsing") && phase != "" {
		d.Status = phase // "generating": see setStatus
	}
	d.Metadata = meta.Parse(metadata)
	d.CreatedAt, d.UpdatedAt = time.UnixMilli(created), time.UnixMilli(updated)
	return &d, nil
}

func (s *Service) document(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, orbitID, libraryID, id string) (*Document, error) {
	d, err := scanDocument(q.QueryRowContext(ctx, documentSelect+` WHERE id = ? AND library_id = ? AND orbit_id = ?`, id, libraryID, orbitID))
	return d, notFound(err)
}

// ListDocuments returns a library's documents, newest first.
func (s *Service) ListDocuments(ctx context.Context, orbitID, libraryID, actor string) ([]Document, error) {
	if err := s.require(ctx, orbitID, actor, identity.RoleViewer); err != nil {
		return nil, err
	}
	if _, err := s.library(ctx, orbitID, libraryID); err != nil {
		return nil, err
	}
	rows, err := s.db.R.QueryContext(ctx, documentSelect+` WHERE library_id = ? ORDER BY created_at DESC`, libraryID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []Document{}
	for rows.Next() {
		d, err := scanDocument(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *d)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, s.attachSources(ctx, libraryID, out)
}

// uploadTarget cleans an uploaded file's name and checks that the library
// takes files of that type.
func (s *Service) uploadTarget(ctx context.Context, orbitID, libraryID, name string) (string, error) {
	name = strings.TrimSpace(filepath.Base(strings.ReplaceAll(name, `\`, "/")))
	switch {
	case name == "" || name == "." || name == "/":
		return "", validation("file", "required", "file name is required")
	case utf8.RuneCountInString(name) > 200:
		return "", validation("file", "too_long", "file name is longer than 200 characters")
	}
	if lib, err := s.library(ctx, orbitID, libraryID); err != nil {
		return "", err
	} else if err := requireInternal(lib); err != nil {
		return "", err
	} else if !extract.SupportedWith(name, lib.OCR != nil) {
		if extract.IsImage(name) {
			return "", validation("file", "unsupported", "pictures can be uploaded when scan recognition is on in the library settings")
		}
		return "", validation("file", "unsupported", "this file type is not supported")
	}
	return name, nil
}

// Upload stores a file and queues it for indexing.
func (s *Service) Upload(ctx context.Context, orbitID, libraryID, actor, name string, r io.Reader) (*Document, error) {
	if err := s.require(ctx, orbitID, actor, identity.RoleEditor); err != nil {
		return nil, err
	}
	name, err := s.uploadTarget(ctx, orbitID, libraryID, name)
	if err != nil {
		return nil, err
	}
	if err := s.checkGate(ctx, orbitID, billing.LimitDocuments, 1); err != nil {
		return nil, err
	}
	sha, size, release, err := s.storeFile(ctx, r, &FileInfo{OrbitID: orbitID, Actor: actor, Name: name, Source: "library"}, func(n int64) error { return s.checkGate(ctx, orbitID, billing.LimitStorage, n) })
	if err != nil {
		return nil, err
	}
	id := uuid.Must(uuid.NewV7()).String()
	now := s.opt.Now().UnixMilli()
	_, err = s.db.W.ExecContext(ctx, `INSERT INTO documents(id, library_id, orbit_id, name, size, sha256, status, created_by, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, 'queued', ?, ?, ?)`, id, libraryID, orbitID, name, size, sha, actor, now, now)
	release()
	if err != nil {
		return nil, err
	}
	s.enqueue(ctx, []string{id})
	d, err := s.document(ctx, s.db.R, orbitID, libraryID, id)
	if err == nil {
		s.opt.Notify(orbitID, "document.updated", d)
	}
	return d, err
}

// ReplaceDocument swaps a document's file (and name) for a new one and
// indexes it again with the library's pipeline. The document keeps its ID and
// metadata; its old passages stay searchable until the new ones are in.
func (s *Service) ReplaceDocument(ctx context.Context, orbitID, libraryID, id, actor, name string, r io.Reader) (*Document, error) {
	if err := s.require(ctx, orbitID, actor, identity.RoleEditor); err != nil {
		return nil, err
	}
	old, err := s.document(ctx, s.db.R, orbitID, libraryID, id)
	if err != nil {
		return nil, err
	}
	name, err = s.uploadTarget(ctx, orbitID, libraryID, name)
	if err != nil {
		return nil, err
	}
	sha, size, release, err := s.storeFile(ctx, r, &FileInfo{OrbitID: orbitID, Actor: actor, Name: name, Source: "library"}, func(n int64) error {
		return s.checkGate(ctx, orbitID, billing.LimitStorage, n)
	})
	if err != nil {
		return nil, err
	}
	now := s.opt.Now().UnixMilli()
	res, err := s.db.W.ExecContext(ctx, `UPDATE documents SET name = ?, size = ?, sha256 = ?, status = 'queued', phase = '', error = '', done = 0,
		generation = generation + 1, updated_at = ? WHERE id = ? AND library_id = ? AND orbit_id = ?`, name, size, sha, now, id, libraryID, orbitID)
	release()
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		s.removeFileIfUnused(ctx, sha)
		return nil, identity.ErrNotFound
	}
	if old.sha != sha {
		s.removeFileIfUnused(ctx, old.sha)
	}
	s.enqueue(ctx, []string{id})
	d, err := s.document(ctx, s.db.R, orbitID, libraryID, id)
	if err == nil {
		s.opt.Notify(orbitID, "document.updated", d)
	}
	return d, err
}

func (s *Service) enqueue(ctx context.Context, ids []string) {
	for _, id := range ids {
		if _, err := s.queue.Enqueue(ctx, JobIndex, indexJob{DocumentID: id}, jobs.EnqueueOptions{MaxAttempts: 3}); err != nil {
			s.opt.Log.Error("enqueue index", "document", id, "err", err)
		}
	}
}

// DocumentAction changes a document: pause, resume, reindex, enable, disable.
func (s *Service) DocumentAction(ctx context.Context, orbitID, libraryID, id, actor, action string) (*Document, error) {
	if err := s.require(ctx, orbitID, actor, identity.RoleEditor); err != nil {
		return nil, err
	}
	d, err := s.document(ctx, s.db.R, orbitID, libraryID, id)
	if err != nil {
		return nil, err
	}
	now := s.opt.Now().UnixMilli()
	requeue := false
	switch action {
	case "pause":
		if !d.indexing() {
			return d, nil
		}
		_, err = s.db.W.ExecContext(ctx, `UPDATE documents SET status = 'paused', generation = generation + 1, updated_at = ? WHERE id = ?`, now, id)
	case "resume", "reindex":
		if action == "resume" && d.Status != "paused" {
			return d, nil
		}
		_, err = s.db.W.ExecContext(ctx, `UPDATE documents SET status = 'queued', error = '', done = 0, generation = generation + 1, updated_at = ? WHERE id = ?`, now, id)
		requeue = true
	case "enable", "disable":
		err = s.db.Tx(ctx, func(tx *sql.Tx) error {
			if _, err := tx.ExecContext(ctx, `UPDATE documents SET enabled = ?, updated_at = ? WHERE id = ?`, action == "enable", now, id); err != nil {
				return err
			}
			return bumpIndex(ctx, tx, libraryID, id)
		})
	default:
		return nil, validation("action", "invalid", "unknown action")
	}
	if err != nil {
		return nil, err
	}
	if requeue {
		s.enqueue(ctx, []string{id})
	}
	d, err = s.document(ctx, s.db.R, orbitID, libraryID, id)
	if err == nil {
		s.opt.Notify(orbitID, "document.updated", d)
	}
	return d, err
}

func (d *Document) indexing() bool {
	switch d.Status {
	case "queued", "parsing", "chunking", "generating", "recognizing", "embedding":
		return true
	}
	return false
}

// DeleteDocument removes a document and its passages.
func (s *Service) DeleteDocument(ctx context.Context, orbitID, libraryID, id, actor string) error {
	if err := s.require(ctx, orbitID, actor, identity.RoleEditor); err != nil {
		return err
	}
	d, err := s.document(ctx, s.db.R, orbitID, libraryID, id)
	if err != nil {
		return err
	}
	err = s.db.Tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM documents WHERE id = ?`, id); err != nil {
			return err
		}
		return bumpIndex(ctx, tx, libraryID, id)
	})
	if err != nil {
		return err
	}
	s.removeFileIfUnused(ctx, d.sha)
	s.opt.Notify(orbitID, "document.deleted", map[string]string{"id": id, "library_id": libraryID})
	return nil
}

// changeLogKeep is how many index versions of a library keep their rows in
// library_changes. A process whose index is older than that rebuilds it whole.
const changeLogKeep = 20000

// bumpIndex moves the library's index version and logs which documents
// changed in it (see library_changes). Called with no documents it marks the
// version "anything may have changed". The version row is locked until the
// transaction ends, so the log has no gaps in commit order.
func bumpIndex(ctx context.Context, tx *sql.Tx, libraryID string, documentIDs ...string) error {
	var version int64
	if err := tx.QueryRowContext(ctx, `UPDATE libraries SET index_version = index_version + 1 WHERE id = ? RETURNING index_version`, libraryID).Scan(&version); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil // the library is gone
		}
		return err
	}
	if len(documentIDs) == 0 {
		documentIDs = []string{""}
	}
	for _, id := range documentIDs {
		if _, err := tx.ExecContext(ctx, `INSERT INTO library_changes(library_id, version, document_id) VALUES (?, ?, ?) ON CONFLICT DO NOTHING`, libraryID, version, id); err != nil {
			return err
		}
	}
	if version > changeLogKeep {
		if _, err := tx.ExecContext(ctx, `DELETE FROM library_changes WHERE library_id = ? AND version <= ?`, libraryID, version-changeLogKeep); err != nil {
			return err
		}
	}
	return nil
}

// Preview cuts a stored document with the given settings without saving,
// so people can tune chunking before reindexing.
func (s *Service) Preview(ctx context.Context, orbitID, libraryID, id, actor string, set ChunkSettings) ([]Chunk, int, error) {
	if err := s.require(ctx, orbitID, actor, identity.RoleViewer); err != nil {
		return nil, 0, err
	}
	switch set.Mode {
	case "", ModePlain, ModeParentChild, ModeQA:
	default:
		return nil, 0, validation("mode", "invalid", "mode is plain, parent_child or qa")
	}
	d, err := s.document(ctx, s.db.R, orbitID, libraryID, id)
	if err != nil {
		return nil, 0, err
	}
	chunks, err := s.previewChunks(ctx, d, set)
	if err != nil {
		return nil, 0, err
	}
	total := len(chunks)
	return chunks[:min(total, 30)], total, nil
}

// DocumentError is why a document could not be indexed. Code is stable.
type DocumentError struct {
	Code   string
	Detail string
}

func (e *DocumentError) Error() string {
	if e.Detail == "" {
		return e.Code
	}
	return e.Code + ": " + e.Detail
}

func (s *Service) extract(d *Document) (*extract.Doc, error) {
	data, err := s.readFile(d.sha)
	if err != nil {
		return nil, &DocumentError{Code: "file_missing"}
	}
	doc, err := extract.File(s.sourceParseName(d), data)
	switch {
	case errors.Is(err, extract.ErrTruncated):
	case errors.Is(err, extract.ErrUnsupported):
		return nil, &DocumentError{Code: "unsupported"}
	case err != nil && strings.Contains(err.Error(), "password"):
		return nil, &DocumentError{Code: "encrypted"}
	case err != nil:
		return nil, &DocumentError{Code: "damaged", Detail: err.Error()}
	}
	return doc, nil
}

// FileInfo describes a file that is about to be stored, for the FileGuard.
type FileInfo struct {
	OrbitID string
	Actor   string // who uploaded it; empty for a source sync
	Name    string
	Source  string // library, qa_import or source
	Size    int64
	R       io.ReaderAt // the whole file
}

// FileGuard checks a file before it is stored or processed. A non-nil error
// refuses it and is returned to the caller as is.
type FileGuard func(ctx context.Context, f FileInfo) error

// SetFileGuard sets the security scan every uploaded file goes through; nil
// (the default) stores files unchecked.
func (s *Service) SetFileGuard(g FileGuard) { s.guard = g }
