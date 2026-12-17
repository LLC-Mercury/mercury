package launch

import (
	"context"
	"database/sql"
	"math"
	"strings"
	"time"
	"unicode"

	"mercury/internal/identity"
)

// Annotation is a ready answer to a question.
type Annotation struct {
	ID        string     `json:"id"`
	AppID     string     `json:"app_id"`
	Question  string     `json:"question"`
	Answer    string     `json:"answer"`
	Hits      int        `json:"hits"`
	LastHitAt *time.Time `json:"last_hit_at,omitempty"`
	CreatedAt time.Time  `json:"created_at"`
	UpdatedAt time.Time  `json:"updated_at"`
}

const maxAnnotations = 2000

// Annotations lists an app's ready answers, newest first; q filters by text.
func (s *Service) Annotations(ctx context.Context, orbitID, actor, appID, q string) ([]Annotation, error) {
	if err := s.require(ctx, orbitID, actor, identity.RoleViewer); err != nil {
		return nil, err
	}
	if _, err := s.app(ctx, orbitID, appID); err != nil {
		return nil, err
	}
	where, args := "app_id = ?", []any{appID}
	if q = strings.TrimSpace(q); q != "" {
		where += ` AND (question LIKE ? ESCAPE '\' OR answer LIKE ? ESCAPE '\')`
		like := "%" + escapeLike(q) + "%"
		args = append(args, like, like)
	}
	//nolint:gosec // only placeholders and fixed identifiers are concatenated; values are bound arguments
	rows, err := s.db.R.QueryContext(ctx, `SELECT id, app_id, question, answer, hits, last_hit_at, created_at, updated_at
		FROM annotations WHERE `+where+` ORDER BY updated_at DESC LIMIT 500`, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []Annotation{}
	for rows.Next() {
		var a Annotation
		var hit sql.NullInt64
		var created, updated int64
		if err := rows.Scan(&a.ID, &a.AppID, &a.Question, &a.Answer, &a.Hits, &hit, &created, &updated); err != nil {
			return nil, err
		}
		a.CreatedAt, a.UpdatedAt = time.UnixMilli(created), time.UnixMilli(updated)
		if hit.Valid {
			t := time.UnixMilli(hit.Int64)
			a.LastHitAt = &t
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

func escapeLike(s string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s)
}

func cleanPair(question, answer string) (string, string, error) {
	question, err := cleanText("question", question, 1, 2000)
	if err != nil {
		return "", "", err
	}
	answer, err = cleanText("answer", answer, 1, 20000)
	return question, answer, err
}

// CreateAnnotation adds a ready answer.
func (s *Service) CreateAnnotation(ctx context.Context, orbitID, actor, appID, question, answer string) (*Annotation, error) {
	if err := s.require(ctx, orbitID, actor, identity.RoleEditor); err != nil {
		return nil, err
	}
	if _, err := s.app(ctx, orbitID, appID); err != nil {
		return nil, err
	}
	question, answer, err := cleanPair(question, answer)
	if err != nil {
		return nil, err
	}
	var n int
	if err := s.db.R.QueryRowContext(ctx, `SELECT COUNT(*) FROM annotations WHERE app_id = ?`, appID).Scan(&n); err != nil {
		return nil, err
	}
	if n >= maxAnnotations {
		return nil, validation("question", "too_many", "at most 2000 ready answers per app")
	}
	now := s.now()
	a := &Annotation{ID: newID(), AppID: appID, Question: question, Answer: answer, CreatedAt: now, UpdatedAt: now}
	_, err = s.db.W.ExecContext(ctx, `INSERT INTO annotations(id, orbit_id, app_id, question, answer, created_by, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`, a.ID, orbitID, appID, question, answer, actor, now.UnixMilli(), now.UnixMilli())
	if err != nil {
		return nil, err
	}
	s.forget(appID)
	return a, nil
}

// UpdateAnnotation changes a ready answer.
func (s *Service) UpdateAnnotation(ctx context.Context, orbitID, actor, appID, id, question, answer string) error {
	if err := s.require(ctx, orbitID, actor, identity.RoleEditor); err != nil {
		return err
	}
	question, answer, err := cleanPair(question, answer)
	if err != nil {
		return err
	}
	res, err := s.db.W.ExecContext(ctx, `UPDATE annotations SET question = ?, answer = ?, updated_at = ? WHERE id = ? AND app_id = ? AND orbit_id = ?`,
		question, answer, s.now().UnixMilli(), id, appID, orbitID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return identity.ErrNotFound
	}
	s.forget(appID)
	return nil
}

// DeleteAnnotation removes a ready answer.
func (s *Service) DeleteAnnotation(ctx context.Context, orbitID, actor, appID, id string) error {
	if err := s.require(ctx, orbitID, actor, identity.RoleEditor); err != nil {
		return err
	}
	res, err := s.db.W.ExecContext(ctx, `DELETE FROM annotations WHERE id = ? AND app_id = ? AND orbit_id = ?`, id, appID, orbitID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return identity.ErrNotFound
	}
	s.forget(appID)
	return nil
}

// Match is a ready answer chosen for a question.
type Match struct {
	ID     string
	Answer string
	Score  float64
}

// annotationSet is an app's annotations with their questions pre-split into
// trigrams, loaded once and dropped whenever they change.
type annotationSet struct {
	site    Site
	entries []annotationEntry
	stamp   string // annotationStamp at load time
}

type annotationEntry struct {
	id, answer string
	norm       string
	grams      map[string]float64
	length     float64
}

func (s *Service) forget(appID string) {
	s.mu.Lock()
	delete(s.cache, appID)
	s.gens[appID]++
	s.mu.Unlock()
}

// annotationStamp changes whenever the app's ready answers or settings do,
// also when another process made the edit: count and newest updated_at of the
// annotations plus the settings row's updated_at. Both lookups use indexes.
func (s *Service) annotationStamp(ctx context.Context, appID string) (string, error) {
	var stamp string
	err := s.db.R.QueryRowContext(ctx, `SELECT
		(SELECT COUNT(*) || ':' || IFNULL(MAX(updated_at), 0) FROM annotations WHERE app_id = ?1) || ':' ||
		IFNULL((SELECT updated_at FROM sites WHERE app_id = ?1), 0)`, appID).Scan(&stamp)
	return stamp, err
}

func (s *Service) annotationSet(ctx context.Context, appID string) (*annotationSet, error) {
	stamp, err := s.annotationStamp(ctx, appID)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	set, gen := s.cache[appID], s.gens[appID]
	s.mu.Unlock()
	if set != nil && set.stamp == stamp {
		return set, nil
	}
	// The stamp is read before the rows: an edit in between leaves the set
	// newer than its stamp, so the next use reloads; it is never older.
	set = &annotationSet{stamp: stamp}
	if set.site, err = s.site(ctx, appID); err != nil {
		return nil, err // nothing is cached: the next request tries again
	}
	if set.site.Annotations.Enabled {
		if set.entries, err = s.loadAnnotations(ctx, appID); err != nil {
			return nil, err
		}
	}
	if s.afterLoad != nil {
		s.afterLoad()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.gens[appID] != gen {
		return set, nil // edited while loading: serve once, don't keep it
	}
	if len(s.cache) > 1000 {
		s.cache = map[string]*annotationSet{}
	}
	s.cache[appID] = set
	return set, nil
}

func (s *Service) loadAnnotations(ctx context.Context, appID string) ([]annotationEntry, error) {
	rows, err := s.db.R.QueryContext(ctx, `SELECT id, question, answer FROM annotations WHERE app_id = ? LIMIT ?`, appID, maxAnnotations)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []annotationEntry
	for rows.Next() {
		var id, q, a string
		if err := rows.Scan(&id, &q, &a); err != nil {
			return nil, err
		}
		e := annotationEntry{id: id, answer: a, norm: normalize(q)}
		e.grams, e.length = trigrams(e.norm)
		out = append(out, e)
	}
	// A list cut short by an error must not be cached as the whole list.
	return out, rows.Err()
}

// MatchAnnotation finds the ready answer whose question is closest to query,
// if annotations are on for the app and it is close enough. Similarity is
// the cosine of character trigrams: cheap, local and good at catching the
// same question asked with small changes.
func (s *Service) MatchAnnotation(ctx context.Context, appID, query string) (*Match, bool) {
	set, err := s.annotationSet(ctx, appID)
	if err != nil {
		s.log.Warn("annotations: loading", "app", appID, "err", err)
		return nil, false
	}
	if !set.site.Annotations.Enabled || len(set.entries) == 0 {
		return nil, false
	}
	norm := normalize(query)
	grams, length := trigrams(norm)
	var best *annotationEntry
	bestScore := 0.0
	for i := range set.entries {
		e := &set.entries[i]
		score := 0.0
		if e.norm == norm {
			score = 1
		} else if length > 0 && e.length > 0 {
			dot := 0.0
			for g, c := range grams {
				dot += c * e.grams[g]
			}
			score = dot / (length * e.length)
		}
		if score > bestScore {
			best, bestScore = e, score
		}
	}
	if best == nil || bestScore < set.site.Annotations.Threshold {
		return nil, false
	}
	// The hit counter is best effort: a failed write must not fail the answer.
	_, _ = s.db.W.ExecContext(context.WithoutCancel(ctx), `UPDATE annotations SET hits = hits + 1, last_hit_at = ? WHERE id = ?`,
		s.now().UnixMilli(), best.id)
	return &Match{ID: best.id, Answer: best.answer, Score: bestScore}, true
}

// normalize lowercases text and keeps letters and digits split by single spaces.
func normalize(s string) string {
	var b strings.Builder
	space := true
	for _, r := range strings.ToLower(s) {
		switch {
		case r == 'ё':
			r = 'е'
			fallthrough
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			b.WriteRune(r)
			space = false
		case !space:
			b.WriteByte(' ')
			space = true
		}
	}
	return strings.TrimSpace(b.String())
}

func trigrams(norm string) (map[string]float64, float64) {
	r := []rune(" " + norm + " ")
	out := map[string]float64{}
	for i := 0; i+3 <= len(r); i++ {
		out[string(r[i:i+3])]++
	}
	sum := 0.0
	for _, c := range out {
		sum += c * c
	}
	return out, math.Sqrt(sum)
}

// Annotated adapts MatchAnnotation for the assistant runtime.
func (s *Service) Annotated(ctx context.Context, appID, query string) (string, string, bool) {
	m, ok := s.MatchAnnotation(ctx, appID, query)
	if !ok {
		return "", "", false
	}
	return m.ID, m.Answer, true
}
