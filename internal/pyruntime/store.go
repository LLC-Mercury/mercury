package pyruntime

import (
	"context"
	"sort"
	"sync"
	"time"

	"mercury/internal/store"
)

// Wanted is one library of the wanted list.
type Wanted struct {
	Name      string    `json:"name"` // normalized
	Spec      string    `json:"spec"` // what pip is given
	AddedBy   string    `json:"added_by,omitempty"`
	CreatedAt time.Time `json:"created_at"`
}

// Store keeps the wanted library list, so the environment can be rebuilt.
type Store interface {
	List(ctx context.Context) ([]Wanted, error)
	Put(ctx context.Context, w Wanted) error
	Delete(ctx context.Context, name string) error
}

// NewDBStore keeps the list in the python_packages table.
func NewDBStore(db *store.DB) Store { return dbStore{db} }

type dbStore struct{ db *store.DB }

func (s dbStore) List(ctx context.Context) ([]Wanted, error) {
	rows, err := s.db.R.QueryContext(ctx, `SELECT name, spec, added_by, created_at FROM python_packages ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []Wanted
	for rows.Next() {
		var w Wanted
		var at int64
		if err := rows.Scan(&w.Name, &w.Spec, &w.AddedBy, &at); err != nil {
			return nil, err
		}
		w.CreatedAt = time.UnixMilli(at).UTC()
		out = append(out, w)
	}
	return out, rows.Err()
}

func (s dbStore) Put(ctx context.Context, w Wanted) error {
	if w.CreatedAt.IsZero() {
		w.CreatedAt = time.Now()
	}
	_, err := s.db.W.ExecContext(ctx, `INSERT INTO python_packages(name, spec, added_by, created_at) VALUES (?, ?, ?, ?)
		ON CONFLICT(name) DO UPDATE SET spec = excluded.spec, added_by = excluded.added_by`,
		w.Name, w.Spec, w.AddedBy, w.CreatedAt.UnixMilli())
	return err
}

func (s dbStore) Delete(ctx context.Context, name string) error {
	_, err := s.db.W.ExecContext(ctx, `DELETE FROM python_packages WHERE name = ?`, name)
	return err
}

// NewMemoryStore keeps the list in memory (tests, and a Manager without a database).
func NewMemoryStore() Store { return &memStore{m: map[string]Wanted{}} }

type memStore struct {
	mu sync.Mutex
	m  map[string]Wanted
}

func (s *memStore) List(context.Context) ([]Wanted, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Wanted, 0, len(s.m))
	for _, w := range s.m {
		out = append(out, w)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func (s *memStore) Put(_ context.Context, w Wanted) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if w.CreatedAt.IsZero() {
		w.CreatedAt = time.Now()
	}
	s.m[w.Name] = w
	return nil
}

func (s *memStore) Delete(_ context.Context, name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.m, name)
	return nil
}
