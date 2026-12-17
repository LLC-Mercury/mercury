package library

import (
	"context"
	"encoding/binary"
	"sync"
	"time"
)

// memIndex holds a library's sign bits in memory for the first search pass.
//
// An index is never changed once a search can see it. A library change makes
// a new memIndex that shares the old one's arrays when it only appends (the
// readers of the old one stop at their own length), or copies them when
// documents leave. Which documents changed comes from library_changes, so the
// table of passages is read only for those documents: adding a document to a
// library of a million passages costs the document, not the library.
type memIndex struct {
	version int64
	words   int
	ids     []int64
	bits    []uint64
	// doc is the document number of each entry (parallel to ids); nil for an
	// index built by hand.
	doc  []int32
	docs *docTable
}

// docTable numbers a library's documents. Numbers are never reused, so an old
// index and a newer one agree on what a number means. Shared by all versions
// of one library's index.
type docTable struct {
	mu   sync.RWMutex
	no   map[string]int32
	next int32
}

func newDocTable() *docTable { return &docTable{no: map[string]int32{}} }

func (t *docTable) number(id string) int32 {
	if n, ok := t.no[id]; ok {
		return n
	}
	n := t.next
	t.next++
	t.no[id] = n
	return n
}

// allowed marks the numbers of the given documents.
func (t *docTable) allowed(ids []string) []bool {
	t.mu.RLock()
	defer t.mu.RUnlock()
	out := make([]bool, t.next)
	for _, id := range ids {
		if n, ok := t.no[id]; ok {
			out[n] = true
		}
	}
	return out
}

// indexLoad serializes updates of one library's index.
type indexLoad struct {
	mu       sync.Mutex
	building bool // a background update runs; guarded by Service.mu
}

// Tuning of how an index follows library changes.
var (
	// inlineChangedDocs is how many changed documents a search applies itself
	// before answering; more is left to a background update.
	inlineChangedDocs = 24
	// maxChangedDocs is how many changed documents are applied one by one;
	// beyond it reading the whole library is cheaper.
	maxChangedDocs = 600
)

func (s *Service) dropIndex(libraryID string) {
	s.mu.Lock()
	delete(s.indexes, libraryID)
	s.mu.Unlock()
}

func (s *Service) indexOf(libraryID string) *memIndex {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.indexes[libraryID]
}

func (s *Service) indexLoadOf(libraryID string) *indexLoad {
	s.mu.Lock()
	defer s.mu.Unlock()
	l := s.indexLoads[libraryID]
	if l == nil {
		l = &indexLoad{}
		if s.indexLoads == nil {
			s.indexLoads = map[string]*indexLoad{}
		}
		s.indexLoads[libraryID] = l
	}
	return l
}

func wordsFor(dims int) int { return (dims + 63) / 64 }

// memIndex returns the library's in-memory index. When the stored version
// moved (any process may have changed the passages) the index follows: the
// changed documents are reloaded, and a search that finds many of them, or a
// version it cannot account for, answers from the older index while a
// background update catches up. Only a library with no index yet waits for a
// full read, and one read runs at a time per library: searches that arrive
// meanwhile share it (with 1M passages that was 32 parallel scans and 1.4 GB of
// memory after a restart). Anything the older index still holds of a removed or
// disabled passage is dropped when the hits are loaded (rescore).
func (s *Service) memIndex(ctx context.Context, lib *Library) (*memIndex, error) {
	ix := s.indexOf(lib.ID)
	if ix != nil && ix.version >= lib.indexVersion {
		return ix, nil
	}
	st := s.indexLoadOf(lib.ID)
	st.mu.Lock()
	defer st.mu.Unlock()
	ix = s.indexOf(lib.ID)
	if ix != nil && ix.version >= lib.indexVersion {
		return ix, nil // another search updated it while this one waited
	}
	if ix != nil && ix.words == wordsFor(lib.Dims) {
		s.mu.Lock()
		building := st.building
		s.mu.Unlock()
		if building {
			return ix, nil
		}
		next, err := s.applyChanges(ctx, lib, ix, inlineChangedDocs)
		switch {
		case err != nil:
			s.opt.Log.Warn("index update", "library", lib.ID, "err", err)
			s.refreshInBackground(lib, st)
			return ix, nil
		case next == nil:
			s.refreshInBackground(lib, st)
			return ix, nil
		}
		s.mu.Lock()
		s.indexes[lib.ID] = next
		s.mu.Unlock()
		return next, nil
	}
	if s.beforeIndexLoad != nil {
		s.beforeIndexLoad()
	}
	ix, err := s.buildIndex(ctx, lib)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	s.indexes[lib.ID] = ix
	s.mu.Unlock()
	return ix, nil
}

// refreshInBackground brings the library's index up to date without making a
// search wait. st.mu is held by the caller, which only starts it.
func (s *Service) refreshInBackground(lib *Library, st *indexLoad) {
	s.mu.Lock()
	if st.building {
		s.mu.Unlock()
		return
	}
	st.building = true
	s.mu.Unlock()
	l := *lib
	s.refreshes.Add(1)
	go func() {
		defer s.refreshes.Done()
		defer func() {
			s.mu.Lock()
			st.building = false
			s.mu.Unlock()
		}()
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
		defer cancel()
		cur := s.indexOf(l.ID)
		if cur == nil {
			return
		}
		next, err := s.applyChanges(ctx, &l, cur, maxChangedDocs)
		if err == nil && next == nil {
			if s.beforeIndexLoad != nil {
				s.beforeIndexLoad()
			}
			next, err = s.buildIndex(ctx, &l)
		}
		if err != nil {
			s.opt.Log.Warn("index rebuild", "library", l.ID, "err", err)
			return
		}
		st.mu.Lock()
		defer st.mu.Unlock()
		if cur := s.indexOf(l.ID); cur != nil && cur.version < next.version && cur.words == next.words {
			s.mu.Lock()
			s.indexes[l.ID] = next
			s.mu.Unlock()
		}
	}()
}

// buildIndex reads every enabled passage of the library.
func (s *Service) buildIndex(ctx context.Context, lib *Library) (*memIndex, error) {
	rows, err := s.db.R.QueryContext(ctx, `SELECT p.id, p.document_id, p.bits FROM passages p JOIN documents d ON d.id = p.document_id
		WHERE p.library_id = ? AND p.enabled = 1 AND d.enabled = 1 AND p.bits IS NOT NULL`, lib.ID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	ix := &memIndex{version: lib.indexVersion, words: wordsFor(lib.Dims), docs: newDocTable()}
	if n := lib.Passages; n > 0 {
		// Room for every passage up front: growing by appends held two copies
		// at once and left garbage per row, 1M passages peaked at 425 MB for a
		// 104 MB index. A little more for what is added next.
		room := n + n/20 + 1024
		ix.ids = make([]int64, 0, room)
		ix.doc = make([]int32, 0, room)
		ix.bits = make([]uint64, 0, room*ix.words)
	}
	lastDoc, lastNo := "", int32(-1)
	for rows.Next() {
		var id int64
		var doc string
		var b []byte
		if err := rows.Scan(&id, &doc, &b); err != nil {
			return nil, err
		}
		if len(b) != ix.words*8 {
			continue
		}
		if doc != lastDoc {
			lastDoc, lastNo = doc, ix.docs.number(doc)
		}
		ix.ids = append(ix.ids, id)
		ix.doc = append(ix.doc, lastNo)
		for i := 0; i < len(b); i += 8 {
			ix.bits = append(ix.bits, binary.LittleEndian.Uint64(b[i:]))
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return ix, nil
}

// applyChanges makes the index of the library's current version from ix and
// the documents library_changes names. It returns nil, nil when that cannot be
// done: a version has no log rows (pruned, or from before the log), a change
// says "anything", or more than maxDocs documents changed.
func (s *Service) applyChanges(ctx context.Context, lib *Library, ix *memIndex, maxDocs int) (*memIndex, error) {
	if ix.doc == nil || ix.docs == nil {
		return nil, nil
	}
	rows, err := s.db.R.QueryContext(ctx, `SELECT version, document_id FROM library_changes WHERE library_id = ? AND version > ? AND version <= ?`,
		lib.ID, ix.version, lib.indexVersion)
	if err != nil {
		return nil, err
	}
	versions := map[int64]bool{}
	seen := map[string]bool{}
	var changed []string
	for rows.Next() {
		var v int64
		var doc string
		if err := rows.Scan(&v, &doc); err != nil {
			_ = rows.Close() //nolint:sqlclosecheck // closed eagerly: the connection is needed again below
			return nil, err
		}
		if doc == "" {
			_ = rows.Close()
			return nil, nil
		}
		versions[v] = true
		if !seen[doc] {
			seen[doc] = true
			changed = append(changed, doc)
		}
	}
	_ = rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if int64(len(versions)) != lib.indexVersion-ix.version || len(changed) > maxDocs {
		return nil, nil
	}

	type entry struct {
		id int64
		b  []byte
	}
	added := map[string][]entry{}
	nAdd := 0
	for _, doc := range changed {
		rows, err := s.db.R.QueryContext(ctx, `SELECT p.id, p.bits FROM passages p JOIN documents d ON d.id = p.document_id
			WHERE p.document_id = ? AND d.library_id = ? AND p.enabled = 1 AND d.enabled = 1 AND p.bits IS NOT NULL ORDER BY p.id`, doc, lib.ID)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var e entry
			if err := rows.Scan(&e.id, &e.b); err != nil {
				_ = rows.Close() //nolint:sqlclosecheck // closed eagerly: the connection is needed again below
				return nil, err
			}
			if len(e.b) != ix.words*8 {
				continue
			}
			added[doc] = append(added[doc], e)
			nAdd++
		}
		if err := rows.Close(); err != nil {
			return nil, err
		}
	}

	// Everything is read: from here the update cannot fail.
	t := ix.docs
	drop := map[int32]bool{} // only this goroutine writes the table, so reading it needs no lock
	for _, doc := range changed {
		if n, ok := t.no[doc]; ok {
			drop[n] = true
		}
	}
	nums := make(map[string]int32, len(added))
	t.mu.Lock()
	for _, doc := range changed {
		if len(added[doc]) == 0 {
			delete(t.no, doc) // numbers are not reused: a number left in an older index matches nothing
		} else {
			nums[doc] = t.number(doc)
		}
	}
	t.mu.Unlock()
	next := &memIndex{version: lib.indexVersion, words: ix.words, docs: t, ids: ix.ids, bits: ix.bits, doc: ix.doc}
	if len(drop) > 0 {
		room := len(ix.ids) + nAdd + nAdd/2 + 1024
		next.ids = make([]int64, 0, room)
		next.doc = make([]int32, 0, room)
		next.bits = make([]uint64, 0, room*ix.words)
		for i, d := range ix.doc {
			if drop[d] {
				continue
			}
			next.ids = append(next.ids, ix.ids[i])
			next.doc = append(next.doc, d)
			next.bits = append(next.bits, ix.bits[i*ix.words:(i+1)*ix.words]...)
		}
	} else if cap(next.ids)-len(next.ids) < nAdd || cap(next.bits)-len(next.bits) < nAdd*ix.words {
		room := len(ix.ids) + nAdd + (len(ix.ids)+nAdd)/20 + 4096
		next.ids = append(make([]int64, 0, room), ix.ids...)
		next.doc = append(make([]int32, 0, room), ix.doc...)
		next.bits = append(make([]uint64, 0, room*ix.words), ix.bits...)
	}
	for _, doc := range changed {
		n := nums[doc]
		for _, e := range added[doc] {
			next.ids = append(next.ids, e.id)
			next.doc = append(next.doc, n)
			for i := 0; i < len(e.b); i += 8 {
				next.bits = append(next.bits, binary.LittleEndian.Uint64(e.b[i:]))
			}
		}
	}
	return next, nil
}
