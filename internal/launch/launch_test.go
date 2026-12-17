package launch

import (
	"bytes"
	"context"
	"encoding/csv"
	"errors"
	"strings"
	"testing"
	"time"

	"mercury/internal/identity"
	"mercury/internal/store"
	"mercury/internal/store/storetest"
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
	db, err := storetest.Open(ctx, t, "l.db")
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
	if _, err := s.CreateAnnotation(ctx, "o1", "vw", "a1", "q", "a"); !errors.Is(err, identity.ErrForbidden) {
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
		// PostgreSQL wants exactly the parameters a statement uses.
		args := []any{old}
		if strings.Contains(q, "?2") {
			q, args = strings.ReplaceAll(q, "?2", "?1"), []any{fresh}
		}
		if _, err := db.W.Exec(q, args...); err != nil {
			t.Fatal(err)
		}
	}
	if n, err := s.ApplyRetention(ctx); err != nil || n != 0 {
		t.Fatalf("no rule yet: %d %v", n, err)
	}
	if err := s.SetRetention(ctx, "o1", "vw", 30); !errors.Is(err, identity.ErrForbidden) {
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

func enableAnnotations(t *testing.T, s *Service) {
	t.Helper()
	site := DefaultSite()
	site.Annotations.Enabled = true
	if _, err := s.SaveSite(context.Background(), "o1", "ed", "a1", site); err != nil {
		t.Fatal(err)
	}
}

// A load that fails (here: the request was cancelled) must not leave
// "annotations off" cached for the app.
func TestAnnotationsFailedLoadNotCached(t *testing.T) {
	s, _ := setup(t)
	ctx := context.Background()
	enableAnnotations(t, s)
	if _, err := s.CreateAnnotation(ctx, "o1", "ed", "a1", "Где мой заказ?", "В кабинете."); err != nil {
		t.Fatal(err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, ok := s.MatchAnnotation(cancelled, "a1", "где мой заказ"); ok {
		t.Fatal("matched with a cancelled context")
	}
	if _, ok := s.MatchAnnotation(ctx, "a1", "где мой заказ"); !ok {
		t.Fatal("a cancelled first load poisoned the cache")
	}
}

// Another process editing the database is seen on the next match.
func TestAnnotationsSeeOutsideEdits(t *testing.T) {
	s, db := setup(t)
	ctx := context.Background()
	enableAnnotations(t, s)
	a, err := s.CreateAnnotation(ctx, "o1", "ed", "a1", "Где мой заказ?", "В кабинете.")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := s.MatchAnnotation(ctx, "a1", "где мой заказ"); !ok {
		t.Fatal("no match")
	}
	if _, err := db.W.Exec(`DELETE FROM annotations WHERE id = ?`, a.ID); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.MatchAnnotation(ctx, "a1", "где мой заказ"); ok {
		t.Fatal("an answer deleted elsewhere is still served")
	}
}

// An edit landing between the database read and the cache store must not
// leave the old set cached.
func TestAnnotationsEditDuringLoad(t *testing.T) {
	s, db := setup(t)
	ctx := context.Background()
	enableAnnotations(t, s)
	a, err := s.CreateAnnotation(ctx, "o1", "ed", "a1", "Где мой заказ?", "В кабинете.")
	if err != nil {
		t.Fatal(err)
	}
	s.afterLoad = func() {
		s.afterLoad = nil
		// Same count and the same max(updated_at): only the in-process
		// generation can tell the set is stale.
		if _, err := db.W.Exec(`UPDATE annotations SET answer = 'new' WHERE id = ?`, a.ID); err != nil {
			t.Error(err)
		}
		s.forget("a1")
	}
	if m, ok := s.MatchAnnotation(ctx, "a1", "где мой заказ"); !ok || m.Answer != "В кабинете." {
		t.Fatalf("first match %+v %v", m, ok)
	}
	if m, ok := s.MatchAnnotation(ctx, "a1", "где мой заказ"); !ok || m.Answer != "new" {
		t.Fatalf("stale set served: %+v %v", m, ok)
	}
}

// Turns sharing a millisecond at a page boundary are all reachable.
func TestLogsPagingSameTimestamp(t *testing.T) {
	s, db := setup(t)
	ctx := context.Background()
	at := time.Now().UnixMilli()
	if _, err := db.W.Exec(`INSERT INTO conversations(id, assistant_id, end_user, source, created_at, updated_at) VALUES ('c1', 'a1', 'v:x', 'web', ?1, ?1)`, at); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"m1", "m2", "m3"} {
		if _, err := db.W.Exec(`INSERT INTO messages(id, conversation_id, query, status, created_at) VALUES (?, 'c1', 'q', 'done', ?)`, id, at); err != nil {
			t.Fatal(err)
		}
	}
	seen := map[string]bool{}
	f := LogFilter{Limit: 2}
	for page := 0; page < 3; page++ {
		list, err := s.Logs(ctx, "o1", "ed", f)
		if err != nil {
			t.Fatal(err)
		}
		if len(list) == 0 {
			break
		}
		for _, x := range list {
			if seen[x.ID] {
				t.Fatalf("%s shown twice", x.ID)
			}
			seen[x.ID] = true
		}
		last := list[len(list)-1]
		f.Before, f.BeforeID = last.CreatedAt.UnixMilli(), last.ID
	}
	if len(seen) != 3 {
		t.Fatalf("saw %v, want all three turns", seen)
	}
}

// Text typed by visitors must not run as a formula when the export is opened
// in a spreadsheet.
func TestExportNeutralizesFormulas(t *testing.T) {
	s, db := setup(t)
	ctx := context.Background()
	at := time.Now().UnixMilli()
	for _, q := range []string{
		`INSERT INTO conversations(id, assistant_id, end_user, source, created_at, updated_at) VALUES ('c1', 'a1', '@visitor', 'web', ?1, ?1)`,
		`INSERT INTO messages(id, conversation_id, query, answer, status, created_at) VALUES ('m1', 'c1', '=HYPERLINK("http://evil.test","x")', '+1 maybe', 'done', ?1)`,
		`INSERT INTO messages(id, conversation_id, query, answer, status, created_at) VALUES ('m2', 'c1', 'plain question', 'plain answer', 'done', ?1)`,
		`INSERT INTO feedback(target_id, app_id, orbit_id, rating, comment, author, created_at) VALUES ('m1', 'a1', 'o1', -1, '-2+3', 'v:x', ?1)`,
	} {
		if _, err := db.W.Exec(q, at); err != nil {
			t.Fatal(err)
		}
	}
	var buf bytes.Buffer
	if err := s.Export(ctx, "o1", "ed", LogFilter{}, 30, "csv", &buf); err != nil {
		t.Fatal(err)
	}
	recs, err := csv.NewReader(strings.NewReader(strings.TrimPrefix(buf.String(), "\xef\xbb\xbf"))).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	col := map[string]int{}
	for i, h := range recs[0] {
		col[h] = i
	}
	seen := map[string]bool{}
	for _, r := range recs[1:] {
		for _, c := range []string{"user", "query", "answer", "comment"} {
			v := r[col[c]]
			if v != "" && strings.ContainsRune("=+-@\t\r", rune(v[0])) {
				t.Fatalf("%s cell starts like a formula: %q", c, v)
			}
		}
		seen[r[col["query"]]] = true
		if r[col["query"]] == "plain question" && r[col["answer"]] != "plain answer" {
			t.Fatalf("plain text changed: %q", r[col["answer"]])
		}
	}
	if !seen[`'=HYPERLINK("http://evil.test","x")`] || !seen["plain question"] {
		t.Fatalf("queries: %v", seen)
	}
}
