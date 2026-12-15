package launch

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"mercury/internal/identity"
	"mercury/internal/store"
)

type roles map[string]string

func (r roles) Role(_ context.Context, _, account string) (string, error) {
	if role, ok := r[account]; ok {
		return role, nil
	}
	return "", identity.ErrNotFound
}

func setup(t *testing.T) (*Service, *store.DB) {
	t.Helper()
	ctx := context.Background()
	db, err := store.Open(ctx, filepath.Join(t.TempDir(), "l.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err := db.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`INSERT INTO orbits(id, name, created_at) VALUES ('o1', 'Orbit', 0)`,
		`INSERT INTO accounts(id, email, password_hash, name, created_at) VALUES ('ed', 'ed@x.test', 'h', 'n', 0)`,
		`INSERT INTO assistants(id, orbit_id, name, config_json, created_by, created_at, updated_at) VALUES ('a1', 'o1', 'Help', '{}', 'ed', 0, 0)`,
	} {
		if _, err := db.W.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	return New(db, roles{"ed": identity.RoleAdmin, "vw": identity.RoleViewer}, nil), db
}

func TestSimilarity(t *testing.T) {
	cases := []struct {
		a, b string
		min  float64
		max  float64
	}{
		{"Как вернуть товар?", "как вернуть товар", 1, 1},
		{"Как вернуть товар?", "Как можно вернуть товар", 0.75, 0.99},
		{"Как вернуть товар?", "Сколько стоит доставка", 0, 0.3},
		{"Ёлка", "елка", 1, 1},
	}
	for _, c := range cases {
		na, nb := normalize(c.a), normalize(c.b)
		ga, la := trigrams(na)
		gb, lb := trigrams(nb)
		score := 1.0
		if na != nb {
			dot := 0.0
			for g, n := range ga {
				dot += n * gb[g]
			}
			score = dot / (la * lb)
		}
		if score < c.min || score > c.max {
			t.Errorf("%q vs %q: %.2f, want %.2f..%.2f", c.a, c.b, score, c.min, c.max)
		}
	}
}

func TestAnnotationsFollowSettings(t *testing.T) {
	s, _ := setup(t)
	ctx := context.Background()
	if _, err := s.CreateAnnotation(ctx, "o1", "vw", "a1", "q", "a"); err != identity.ErrForbidden {
		t.Fatalf("viewer wrote: %v", err)
	}
	a, err := s.CreateAnnotation(ctx, "o1", "ed", "a1", "Где мой заказ?", "Посмотрите в личном кабинете.")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := s.MatchAnnotation(ctx, "a1", "где мой заказ"); ok {
		t.Fatal("annotations are off until turned on")
	}
	site := DefaultSite()
	site.Annotations.Enabled = true
	if _, err := s.SaveSite(ctx, "o1", "ed", "a1", site); err != nil {
		t.Fatal(err)
	}
	m, ok := s.MatchAnnotation(ctx, "a1", "где мой заказ")
	if !ok || m.ID != a.ID {
		t.Fatalf("match %+v %v", m, ok)
	}
	if _, ok := s.MatchAnnotation(ctx, "a1", "как оплатить картой"); ok {
		t.Fatal("an unrelated question matched")
	}
	// Edits apply at once: the cache is dropped.
	if err := s.UpdateAnnotation(ctx, "o1", "ed", "a1", a.ID, "Как оплатить картой?", "Картой на сайте."); err != nil {
		t.Fatal(err)
	}
	if m, ok := s.MatchAnnotation(ctx, "a1", "как оплатить картой"); !ok || m.Answer != "Картой на сайте." {
		t.Fatalf("after edit %+v %v", m, ok)
	}
	if err := s.DeleteAnnotation(ctx, "o1", "ed", "a1", a.ID); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.MatchAnnotation(ctx, "a1", "как оплатить картой"); ok {
		t.Fatal("deleted annotation matched")
	}
}

func TestRetentionDeletesOldLogs(t *testing.T) {
	s, db := setup(t)
	ctx := context.Background()
	now := time.Now()
	old, fresh := now.Add(-40*24*time.Hour).UnixMilli(), now.UnixMilli()
	for _, q := range []string{
		`INSERT INTO conversations(id, assistant_id, end_user, source, created_at, updated_at) VALUES ('c-old', 'a1', 'v:x', 'web', ?1, ?1)`,
		`INSERT INTO conversations(id, assistant_id, end_user, source, created_at, updated_at) VALUES ('c-new', 'a1', 'v:x', 'web', ?2, ?2)`,
		`INSERT INTO messages(id, conversation_id, query, status, created_at) VALUES ('m-old', 'c-old', 'q', 'done', ?1)`,
		`INSERT INTO messages(id, conversation_id, query, status, created_at) VALUES ('m-new', 'c-new', 'q', 'done', ?2)`,
		`INSERT INTO feedback(target_id, app_id, orbit_id, rating, author, created_at) VALUES ('m-old', 'a1', 'o1', 1, 'v:x', ?1)`,
	} {
		if _, err := db.W.Exec(q, old, fresh); err != nil {
			t.Fatal(err)
		}
	}
	if n, err := s.ApplyRetention(ctx); err != nil || n != 0 {
		t.Fatalf("no rule yet: %d %v", n, err)
	}
	if err := s.SetRetention(ctx, "o1", "vw", 30); err != identity.ErrForbidden {
		t.Fatalf("viewer set retention: %v", err)
	}
	if err := s.SetRetention(ctx, "o1", "ed", 30); err != nil {
		t.Fatal(err)
	}
	n, err := s.ApplyRetention(ctx)
	if err != nil || n != 3 {
		t.Fatalf("deleted %d, %v", n, err)
	}
	var left int
	db.R.QueryRow(`SELECT COUNT(*) FROM messages`).Scan(&left)
	if left != 1 {
		t.Fatalf("messages left %d", left)
	}
}
