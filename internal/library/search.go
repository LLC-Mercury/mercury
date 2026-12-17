package library

import (
	"context"
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"mercury/internal/identity"
	"mercury/internal/library/meta"
	"mercury/internal/llm"
)

// memIndex holds a library's sign bits in memory for the first search pass.
type memIndex struct {
	version int64
	words   int
	ids     []int64
	bits    []uint64
}

func (s *Service) dropIndex(libraryID string) {
	s.mu.Lock()
	delete(s.indexes, libraryID)
	s.mu.Unlock()
}

// memIndex returns the library's in-memory index, rebuilding it when the
// stored version moved (any process may have changed the passages). One
// rebuild runs at a time per library: searches that arrive meanwhile wait for
// it and share the result, instead of each reading every passage again (with
// 1M passages that was 32 parallel scans and 1.4 GB of memory after a restart).
func (s *Service) memIndex(ctx context.Context, lib *Library) (*memIndex, error) {
	s.mu.Lock()
	ix := s.indexes[lib.ID]
	s.mu.Unlock()
	if ix != nil && ix.version >= lib.indexVersion {
		return ix, nil
	}
	s.mu.Lock()
	lock := s.indexLoads[lib.ID]
	if lock == nil {
		lock = &sync.Mutex{}
		if s.indexLoads == nil {
			s.indexLoads = map[string]*sync.Mutex{}
		}
		s.indexLoads[lib.ID] = lock
	}
	s.mu.Unlock()
	lock.Lock()
	defer lock.Unlock()
	s.mu.Lock()
	ix = s.indexes[lib.ID]
	s.mu.Unlock()
	if ix != nil && ix.version >= lib.indexVersion {
		return ix, nil // another search built it while this one waited
	}
	if s.beforeIndexLoad != nil {
		s.beforeIndexLoad()
	}
	rows, err := s.db.R.QueryContext(ctx, `SELECT p.id, p.bits FROM passages p JOIN documents d ON d.id = p.document_id
		WHERE p.library_id = ? AND p.enabled = 1 AND d.enabled = 1 AND p.bits IS NOT NULL`, lib.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ix = &memIndex{version: lib.indexVersion, words: (lib.Dims + 63) / 64}
	if n := lib.Passages; n > 0 {
		// Room for every passage up front: growing by appends held two copies
		// at once and left garbage per row, 1M passages peaked at 425 MB for a
		// 104 MB index.
		ix.ids = make([]int64, 0, n+n/50)
		ix.bits = make([]uint64, 0, (n+n/50)*ix.words)
	}
	for rows.Next() {
		var id int64
		var b []byte
		if err := rows.Scan(&id, &b); err != nil {
			return nil, err
		}
		if len(b) != ix.words*8 {
			continue
		}
		ix.ids = append(ix.ids, id)
		for i := 0; i < len(b); i += 8 {
			ix.bits = append(ix.bits, binary.LittleEndian.Uint64(b[i:]))
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	s.indexes[lib.ID] = ix
	s.mu.Unlock()
	return ix, nil
}

// nearest returns up to n passage IDs with the fewest differing sign bits.
// Distances are bounded by the dimension count, so a counting pass finds
// the cut-off without sorting all passages.
func (ix *memIndex) nearest(q []uint64, n int) []int64 {
	total := len(ix.ids)
	if total == 0 || n <= 0 {
		return nil
	}
	if n >= total {
		return append([]int64(nil), ix.ids...)
	}
	dist := make([]uint16, total)
	counts := make([]int, ix.words*64+1)
	for i := 0; i < total; i++ {
		d := hamming(ix.bits[i*ix.words:(i+1)*ix.words], q)
		dist[i] = uint16(d)
		counts[d]++
	}
	cut, acc := 0, 0
	for ; cut < len(counts); cut++ {
		acc += counts[cut]
		if acc >= n {
			break
		}
	}
	out := make([]int64, 0, acc)
	for i, d := range dist {
		if int(d) <= cut {
			out = append(out, ix.ids[i])
		}
	}
	return out
}

// Hit is one passage found by a search.
type Hit struct {
	PassageID    int64  `json:"passage_id"`
	DocumentID   string `json:"document_id"`
	DocumentName string `json:"document_name"`
	LibraryID    string `json:"library_id"`
	Page         int    `json:"page"`
	Position     int    `json:"position"`
	Content      string `json:"content"`
	// Match is the child passage that matched when Content is its parent's text.
	Match string `json:"match,omitempty"`
	// Metadata is what the pipeline (or the external API) attached to the passage.
	Metadata map[string]any `json:"metadata,omitempty"`
	// External marks a hit that an external knowledge API returned.
	External bool    `json:"external,omitempty"`
	ParentID int64   `json:"parent_id,omitempty"`
	Score    float64 `json:"score"`
	Meaning  float64 `json:"meaning"`
	Words    float64 `json:"words"`

	// After reranking: Rerank is the rerank score (Score then equals it),
	// FirstScore and FirstRank the first pass's score and 1-based place.
	Rerank     *float64 `json:"rerank,omitempty"`
	FirstScore float64  `json:"first_score,omitempty"`
	FirstRank  int      `json:"first_rank,omitempty"`
}

// Query is a search request. Zero values take each library's own settings.
type Query struct {
	Text     string  `json:"query"`
	Mode     string  `json:"mode,omitempty"`
	Weight   float64 `json:"weight,omitempty"`
	TopK     int     `json:"top_k,omitempty"`
	MinScore float64 `json:"min_score,omitempty"`

	// Filter keeps only documents whose metadata passes it.
	Filter *meta.Filter `json:"filter,omitempty"`
	// Rerank turns the library's reranking off (false); nil follows the library.
	Rerank *bool `json:"rerank,omitempty"`
}

// SearchResult is what a search returns, with timing for the sandbox.
type SearchResult struct {
	Hits    []Hit `json:"hits"`
	TookMs  int64 `json:"took_ms"`
	Tokens  int   `json:"tokens"`
	Partial bool  `json:"partial,omitempty"`
	// Errors lists libraries that could not be searched (external ones that
	// timed out or refused); the hits are those of the others.
	Errors []LibraryError `json:"errors,omitempty"`
	// RerankError is why reranking was skipped (a stable code); the hits
	// are then in first-pass order.
	RerankError string `json:"rerank_error,omitempty"`
}

// Search tries a query against libraries (the search sandbox). Viewers may search.
func (s *Service) Search(ctx context.Context, orbitID, actor string, libraryIDs []string, q Query) (*SearchResult, error) {
	if err := s.require(ctx, orbitID, actor, identity.RoleViewer); err != nil {
		return nil, err
	}
	switch q.Mode {
	case "", "hybrid", "vector", "keyword":
	default:
		return nil, validation("mode", "invalid", "search mode is hybrid, vector or keyword")
	}
	// The sandbox names its libraries: one that is not in the orbit is an
	// error here, unlike for an assistant whose library was deleted.
	for _, id := range libraryIDs {
		if _, err := s.library(ctx, orbitID, id); err != nil {
			return nil, err
		}
	}
	res, err := s.Retrieve(ctx, orbitID, libraryIDs, q)
	if err != nil {
		return nil, err
	}
	// The sandbox asked for these libraries by name: when none of them could
	// answer, say why instead of showing an empty list.
	if len(res.Errors) > 0 && len(res.Errors) == len(dedupe(libraryIDs)) {
		return nil, &ExternalError{Code: res.Errors[0].Code, Message: res.Errors[0].Message}
	}
	return res, nil
}

// candidatesPer is how many passages per library the fast pass keeps for rescoring.
const candidatesPer = 100

// Retrieve searches libraries without a permission check; callers check.
func (s *Service) Retrieve(ctx context.Context, orbitID string, libraryIDs []string, q Query) (*SearchResult, error) {
	start := time.Now()
	q.Text = strings.TrimSpace(q.Text)
	if q.Text == "" {
		return nil, validation("query", "required", "query is required")
	}
	if utf8.RuneCountInString(q.Text) > 2000 {
		q.Text = string([]rune(q.Text)[:2000])
	}
	if len(libraryIDs) == 0 {
		return &SearchResult{Hits: []Hit{}}, nil
	}
	libs := make([]*Library, 0, len(libraryIDs))
	for _, id := range dedupe(libraryIDs) {
		l, err := s.library(ctx, orbitID, id)
		if errors.Is(err, identity.ErrNotFound) {
			continue // deleted since the assistant was set up
		}
		if err != nil {
			return nil, err
		}
		libs = append(libs, l)
	}
	if len(libs) == 0 {
		return &SearchResult{Hits: []Hit{}}, nil
	}
	var internal, external []*Library
	for _, l := range libs {
		if l.IsExternal() {
			external = append(external, l)
		} else {
			internal = append(internal, l)
		}
	}
	var res *SearchResult
	if len(internal) > 0 {
		var err error
		if res, err = s.retrieveInternal(ctx, internal, q, start); err != nil {
			return nil, err
		}
	} else {
		res = &SearchResult{Hits: []Hit{}}
	}
	if len(external) > 0 {
		hits, errs := s.retrieveExternal(ctx, external, q)
		topK := q.TopK
		if topK <= 0 {
			topK = DefaultSearch.TopK
			if len(internal) > 0 {
				topK = internal[0].Search.normalized().TopK
			} else {
				for _, l := range external {
					topK = max(topK, l.External.TopK)
				}
			}
		}
		res.Hits = append(res.Hits, hits...)
		sort.SliceStable(res.Hits, func(i, j int) bool { return res.Hits[i].Score > res.Hits[j].Score })
		if len(res.Hits) > topK {
			res.Hits = res.Hits[:topK]
		}
		markPartial(res, errs)
		res.TookMs = time.Since(start).Milliseconds()
	}
	return res, nil
}

// retrieveInternal searches libraries Mercury indexed itself.
func (s *Service) retrieveInternal(ctx context.Context, libs []*Library, q Query, start time.Time) (*SearchResult, error) {
	// One library's settings apply unless the query sets its own.
	set := libs[0].Search
	if q.Mode != "" {
		set.Mode = q.Mode
	}
	if q.Weight > 0 {
		set.Weight = q.Weight
	}
	if q.TopK > 0 {
		set.TopK = q.TopK
	}
	if q.MinScore > 0 {
		set.MinScore = q.MinScore
	}
	set = set.normalized()
	topK := set.TopK
	set.TopK = widenForParents(libs, topK) // several children may share a parent: see withParents

	res := &SearchResult{Hits: []Hit{}}
	sc, err := s.scope(ctx, libs, q.Filter)
	if err != nil {
		return nil, err
	}
	if sc.none() {
		res.TookMs = time.Since(start).Milliseconds()
		return res, nil
	}
	cands := map[int64]*Hit{}
	queryVecs := map[string][]float32{} // library ID -> unit query vector

	if set.Mode != "keyword" {
		for _, lib := range libs {
			if !lib.Semantic() || lib.Dims == 0 {
				continue
			}
			vec, tokens, err := s.queryVector(ctx, lib, q.Text)
			if err != nil {
				// Search by words still works when the embedding provider is down.
				res.Partial = true
				s.opt.Log.Warn("query embedding", "library", lib.ID, "err", err)
				continue
			}
			res.Tokens += tokens
			if len(vec) != lib.Dims {
				res.Partial = true
				continue
			}
			queryVecs[lib.ID] = vec
			ix, err := s.memIndex(ctx, lib)
			if err != nil {
				return nil, err
			}
			ids, err := sc.nearest(ctx, s, ix, signWords(vec), max(candidatesPer, set.TopK*4))
			if err != nil {
				return nil, err
			}
			for _, id := range ids {
				cands[id] = &Hit{PassageID: id}
			}
		}
	}

	if set.Mode != "vector" || len(queryVecs) == 0 {
		if err := s.wordCandidates(ctx, libraryIDsOf(libs), q.Text, max(candidatesPer, set.TopK*4), cands, sc, totalPassages(libs)); err != nil {
			return nil, err
		}
	}
	if len(cands) == 0 {
		res.TookMs = time.Since(start).Milliseconds()
		return res, nil
	}
	if err := s.rescore(ctx, libraryIDsOf(libs), cands, queryVecs); err != nil {
		return nil, err
	}

	weight := set.Weight
	for _, h := range cands {
		_, semantic := queryVecs[h.LibraryID]
		switch {
		case !semantic || set.Mode == "keyword":
			h.Score = h.Words
		case set.Mode == "vector":
			h.Score = h.Meaning
		default:
			h.Score = weight*h.Meaning + (1-weight)*h.Words
		}
		if h.Score >= set.MinScore && h.DocumentID != "" {
			res.Hits = append(res.Hits, *h)
		}
	}
	sort.Slice(res.Hits, func(i, j int) bool {
		if res.Hits[i].Score != res.Hits[j].Score {
			return res.Hits[i].Score > res.Hits[j].Score
		}
		return res.Hits[i].PassageID < res.Hits[j].PassageID
	})
	s.rerank(ctx, libs[0], set, q, res) // cuts to set.TopK, widened for parents
	res.Hits = s.withParents(ctx, res.Hits, topK)
	s.attachPassageMeta(ctx, res.Hits)
	s.countHits(res.Hits)
	res.TookMs = time.Since(start).Milliseconds()
	return res, nil
}

func dedupe(ids []string) []string {
	seen := map[string]bool{}
	out := ids[:0:0]
	for _, id := range ids {
		if !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	return out
}

func libraryIDsOf(libs []*Library) []string {
	out := make([]string, len(libs))
	for i, l := range libs {
		out[i] = l.ID
	}
	return out
}

// queryVector embeds a query, remembering recent ones (repeated questions are common).
func (s *Service) queryVector(ctx context.Context, lib *Library, text string) ([]float32, int, error) {
	key := modelKey(lib) + "\x00" + text
	if v, ok := s.queries.Load(key); ok {
		return v.([]float32), 0, nil
	}
	if err := s.models.CheckBudget(ctx, lib.orbitID); err != nil {
		return nil, 0, err
	}
	ectx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	vecs, usage, _, err := s.embedTexts(ectx, lib, []string{text}, llm.ForQuery, lib.Dims)
	if err != nil {
		return nil, 0, err
	}
	if len(vecs) != 1 {
		return nil, 0, fmt.Errorf("no embedding returned")
	}
	v := normalize(vecs[0])
	s.rememberQuery(key, v)
	return v, usage.InputTokens, nil
}

// maxCachedQueries bounds the query embedding cache (~4 KB each at 1024 dims).
const maxCachedQueries = 512

func (s *Service) rememberQuery(key string, v []float32) {
	n := 0
	s.queries.Range(func(k, _ any) bool {
		n++
		if n > maxCachedQueries {
			s.queries.Delete(k)
		}
		return true
	})
	s.queries.Store(key, v)
}

func totalPassages(libs []*Library) int {
	n := 0
	for _, l := range libs {
		n += l.Passages
	}
	return n
}

// wordScanBudget is how many word-index entries a search may score. The word
// index scores every passage that has any of the query's stems, so a query
// with common words costs time in proportion to the library (a million
// passages: half a second for three common words, whatever the limit). In a
// library bigger than this, stems are kept from the rarest up while their
// entries add up to the budget; the rarest stem is always kept. A stem that
// is in a large share of passages says little about relevance anyway.
var wordScanBudget = 50000

// dropCommonStems applies wordScanBudget to a query's stems. total is the
// number of passages in the searched libraries (0 when not known: no change).
// On PostgreSQL the entry counts are the planner's estimates, so they are as
// fresh as the table's statistics (autovacuum analyzes after a tenth of the
// rows changed).
func (s *Service) dropCommonStems(ctx context.Context, stems []string, total int) []string {
	if len(stems) < 2 || total <= wordScanBudget {
		return stems
	}
	type counted struct {
		i, n int
	}
	list := make([]counted, len(stems))
	for i, st := range stems {
		var n int
		var err error
		if s.db.PG() {
			// Counting would read the whole table for a common word (0.3 s on
			// a million passages); the planner's row estimate comes from the
			// statistics of the most common words and is close enough.
			_, w := matchTSStems([]string{st}, nil)
			var plan string
			if err = s.db.R.QueryRowContext(ctx, `EXPLAIN (FORMAT JSON) SELECT 1 FROM passages_fts WHERE terms @@ to_tsquery('simple', ?)`, w).Scan(&plan); err == nil {
				var p []struct {
					Plan struct {
						Rows float64 `json:"Plan Rows"`
					}
				}
				if err = json.Unmarshal([]byte(plan), &p); err == nil && len(p) > 0 {
					n = int(p[0].Plan.Rows)
				}
			}
		} else {
			err = s.db.R.QueryRowContext(ctx, `SELECT COUNT(*) FROM passages_fts WHERE passages_fts MATCH ?`, `"`+st+`"`).Scan(&n)
		}
		if err != nil {
			return stems // the search still works, only slower
		}
		list[i] = counted{i, n}
	}
	sort.SliceStable(list, func(a, b int) bool { return list[a].n < list[b].n })
	keep := make([]bool, len(stems))
	sum := 0
	for k, c := range list {
		if k > 0 && sum+c.n > wordScanBudget {
			break
		}
		keep[c.i] = true
		sum += c.n
	}
	out := make([]string, 0, len(stems))
	for i, st := range stems {
		if keep[i] {
			out = append(out, st)
		}
	}
	return out
}

// wordCandidates adds passages matching the query's words, scored by BM25
// relative to the best match.
func (s *Service) wordCandidates(ctx context.Context, libraryIDs []string, text string, limit int, cands map[int64]*Hit, sc *scope, total int) error {
	stems := s.dropCommonStems(ctx, queryStems(text), total)
	within, args := sc.wordClause()
	var rows *sql.Rows
	var err error
	if s.db.PG() {
		// ts_rank (negated, so the best match is the lowest as with bm25) of the
		// words alone: the library marker is in every row of the library.
		match, words := matchTSStems(stems, libraryIDs)
		if match == "" {
			return nil
		}
		rows, err = s.db.R.QueryContext(ctx, `SELECT rowid, -ts_rank(terms, to_tsquery('simple', ?), 1) AS r FROM passages_fts
			WHERE terms @@ to_tsquery('simple', ?)`+within+` ORDER BY r LIMIT ?`,
			append(append([]any{words, match}, args...), limit)...)
	} else {
		match := matchStems(stems, libraryIDs)
		if match == "" {
			return nil
		}
		if sc == nil {
			rows, err = s.db.R.QueryContext(ctx, `SELECT rowid, bm25(passages_fts) AS r FROM passages_fts WHERE passages_fts MATCH ? ORDER BY r LIMIT ?`, match, limit)
		} else {
			// A filter joins the passages instead of testing "rowid IN (subquery)"
			// per match: on a million passages the subquery form took 10 s and
			// more per search, the join half a second.
			rows, err = s.db.R.QueryContext(ctx, `SELECT passages_fts.rowid, bm25(passages_fts) AS r FROM passages_fts
				JOIN passages p ON p.id = passages_fts.rowid
				WHERE passages_fts MATCH ? AND p.document_id IN (SELECT value FROM json_each(?)) ORDER BY r LIMIT ?`, match, sc.docsJSON, limit)
		}
	}
	if err != nil {
		return err
	}
	defer rows.Close()
	best := 0.0
	type scored struct {
		id int64
		r  float64
	}
	var found []scored
	for rows.Next() {
		var sc scored
		if err := rows.Scan(&sc.id, &sc.r); err != nil {
			return err
		}
		if sc.r < best {
			best = sc.r
		}
		found = append(found, sc)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, f := range found {
		h := cands[f.id]
		if h == nil {
			h = &Hit{PassageID: f.id}
			cands[f.id] = h
		}
		if best < 0 {
			h.Words = f.r / best
		}
	}
	return nil
}

// rescore loads candidates with their int8 vectors and computes exact
// meaning scores. Disabled passages and documents drop out here, and so does
// any passage outside the searched libraries: the word index matches a
// library by a term that a document's own text could also contain.
func (s *Service) rescore(ctx context.Context, libraryIDs []string, cands map[int64]*Hit, queryVecs map[string][]float32) error {
	ids := make([]any, 0, len(cands))
	for id := range cands {
		ids = append(ids, id)
	}
	libs := strings.TrimSuffix(strings.Repeat("?,", len(libraryIDs)), ",")
	for start := 0; start < len(ids); start += 500 {
		part := ids[start:min(start+500, len(ids))]
		args := append(append([]any{}, part...), anySlice(libraryIDs)...)
		rows, err := s.db.R.QueryContext(ctx, `SELECT p.id, p.document_id, d.name, p.library_id, CASE WHEN d.pages > 1 THEN p.page ELSE 0 END, p.position, p.content, p.vec, p.scale
			FROM passages p JOIN documents d ON d.id = p.document_id
			WHERE p.id IN (`+strings.TrimSuffix(strings.Repeat("?,", len(part)), ",")+`) AND p.library_id IN (`+libs+`) AND p.enabled = 1 AND d.enabled = 1`, args...)
		if err != nil {
			return err
		}
		for rows.Next() {
			var id int64
			var vec []byte
			var scale float32
			var h Hit
			if err := rows.Scan(&id, &h.DocumentID, &h.DocumentName, &h.LibraryID, &h.Page, &h.Position, &h.Content, &vec, &scale); err != nil {
				rows.Close()
				return err
			}
			c := cands[id]
			c.DocumentID, c.DocumentName, c.LibraryID, c.Page, c.Position, c.Content = h.DocumentID, h.DocumentName, h.LibraryID, h.Page, h.Position, h.Content
			if qv := queryVecs[h.LibraryID]; qv != nil && len(vec) == len(qv) {
				c.Meaning = max(0, float64(cosine(qv, vec, scale)))
			}
		}
		if err := rows.Close(); err != nil {
			return err
		}
	}
	return nil
}

// --- passages ---

// Passage is a stored piece of a document.
type Passage struct {
	ID       int64  `json:"id"`
	Position int    `json:"position"`
	Page     int    `json:"page"`
	Content  string `json:"content"`
	Tokens   int    `json:"tokens"`
	Enabled  bool   `json:"enabled"`
	Edited   bool   `json:"edited"`
	Hits     int    `json:"hits"`
	ParentID int64  `json:"parent_id,omitempty"`
}

// ListPassages pages through a document's passages.
func (s *Service) ListPassages(ctx context.Context, orbitID, libraryID, documentID, actor string, offset, limit int) ([]Passage, int, error) {
	if err := s.require(ctx, orbitID, actor, identity.RoleViewer); err != nil {
		return nil, 0, err
	}
	if _, err := s.document(ctx, s.db.R, orbitID, libraryID, documentID); err != nil {
		return nil, 0, err
	}
	limit = min(max(limit, 1), 100)
	offset = max(offset, 0)
	var total int
	if err := s.db.R.QueryRowContext(ctx, `SELECT COUNT(*) FROM passages WHERE document_id = ?`, documentID).Scan(&total); err != nil {
		return nil, 0, err
	}
	rows, err := s.db.R.QueryContext(ctx, `SELECT id, position, page, content, tokens, enabled, edited, hits, COALESCE(parent_id, 0) FROM passages
		WHERE document_id = ? ORDER BY position LIMIT ? OFFSET ?`, documentID, limit, offset)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := []Passage{}
	for rows.Next() {
		var p Passage
		if err := rows.Scan(&p.ID, &p.Position, &p.Page, &p.Content, &p.Tokens, &p.Enabled, &p.Edited, &p.Hits, &p.ParentID); err != nil {
			return nil, 0, err
		}
		out = append(out, p)
	}
	return out, total, rows.Err()
}

// PassageInput changes a passage. Nil fields stay as they are.
type PassageInput struct {
	Content *string `json:"content"`
	Enabled *bool   `json:"enabled"`
}

// UpdatePassage edits or switches a passage. New text is embedded at once.
func (s *Service) UpdatePassage(ctx context.Context, orbitID, libraryID, documentID, actor string, id int64, in PassageInput) (*Passage, error) {
	if err := s.require(ctx, orbitID, actor, identity.RoleEditor); err != nil {
		return nil, err
	}
	if in.Content == nil && in.Enabled == nil {
		// Nothing to change would skip the updates that prove the passage
		// belongs to this document.
		return nil, validation("content", "required", "give content or enabled")
	}
	d, err := s.document(ctx, s.db.R, orbitID, libraryID, documentID)
	if err != nil {
		return nil, err
	}
	if d.indexing() {
		return nil, validation("document", "indexing", "the document is being indexed; edit it when indexing finishes")
	}
	lib, err := s.library(ctx, orbitID, libraryID)
	if err != nil {
		return nil, err
	}
	var row *passageRow
	if in.Content != nil {
		text := strings.TrimSpace(*in.Content)
		switch {
		case text == "":
			return nil, validation("content", "required", "passage text is required")
		case utf8.RuneCountInString(text) > 20000:
			return nil, validation("content", "too_long", "passage is longer than 20000 characters")
		}
		rows := []passageRow{{Chunk: Chunk{Content: text, Tokens: llm.EstimateTokens(text)}}}
		rows[0].hash = hashText(text)
		if lib.Semantic() {
			if _, err := s.embedRows(ctx, d, lib, rows, lib.Dims); err != nil {
				return nil, err
			}
		}
		row = &rows[0]
	}
	err = s.db.Tx(ctx, func(tx *sql.Tx) error {
		if row != nil {
			res, err := tx.ExecContext(ctx, `UPDATE passages SET content = ?, tokens = ?, hash = ?, vec = ?, bits = ?, scale = ?, edited = 1
				WHERE id = ? AND document_id = ?`, row.Content, row.Tokens, row.hash, nullBytes(row.vec), nullBytes(row.signs), row.scale, id, documentID)
			if err != nil {
				return err
			}
			if n, _ := res.RowsAffected(); n == 0 {
				return identity.ErrNotFound
			}
			if _, err := tx.ExecContext(ctx, `DELETE FROM passages_fts WHERE rowid = ?`, id); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, s.ftsInsertSQL(), id,
				libraryTerm(libraryID)+" "+strings.Join(terms(row.Content), " ")); err != nil {
				return err
			}
		}
		if in.Enabled != nil {
			res, err := tx.ExecContext(ctx, `UPDATE passages SET enabled = ? WHERE id = ? AND document_id = ?`, *in.Enabled, id, documentID)
			if err != nil {
				return err
			}
			if n, _ := res.RowsAffected(); n == 0 {
				return identity.ErrNotFound
			}
		}
		if _, err := tx.ExecContext(ctx, `UPDATE documents SET tokens = (SELECT COALESCE(SUM(tokens), 0) FROM passages WHERE document_id = ?), updated_at = ?
			WHERE id = ?`, documentID, s.opt.Now().UnixMilli(), documentID); err != nil {
			return err
		}
		return bumpIndex(ctx, tx, libraryID)
	})
	if err != nil {
		return nil, err
	}
	var p Passage
	err = s.db.R.QueryRowContext(ctx, `SELECT id, position, page, content, tokens, enabled, edited, hits, COALESCE(parent_id, 0) FROM passages WHERE id = ? AND document_id = ?`, id, documentID).
		Scan(&p.ID, &p.Position, &p.Page, &p.Content, &p.Tokens, &p.Enabled, &p.Edited, &p.Hits, &p.ParentID)
	return &p, notFound(err)
}

func anySlice(ss []string) []any {
	out := make([]any, len(ss))
	for i, s := range ss {
		out[i] = s
	}
	return out
}

// attachPassageMeta fills in the metadata the pipeline gave the matched passages.
func (s *Service) attachPassageMeta(ctx context.Context, hits []Hit) {
	if len(hits) == 0 {
		return
	}
	ids := make([]any, 0, len(hits))
	for _, h := range hits {
		ids = append(ids, h.PassageID)
	}
	rows, err := s.db.R.QueryContext(ctx, `SELECT id, metadata_json FROM passages WHERE metadata_json <> '' AND id IN (`+
		strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")+`)`, ids...)
	if err != nil {
		s.opt.Log.Warn("passage metadata", "err", err)
		return
	}
	defer rows.Close()
	found := map[int64]map[string]any{}
	for rows.Next() {
		var id int64
		var raw string
		if rows.Scan(&id, &raw) != nil {
			return
		}
		var m map[string]any
		if json.Unmarshal([]byte(raw), &m) == nil && len(m) > 0 {
			found[id] = m
		}
	}
	for i := range hits {
		if m, ok := found[hits[i].PassageID]; ok {
			hits[i].Metadata = m
		}
	}
}
