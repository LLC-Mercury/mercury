package library

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"testing"

	"mercury/internal/identity"
	"mercury/internal/library/meta"
)

func setMeta(t *testing.T, e *env, lib string, d *Document, m map[string]any) *Document {
	t.Helper()
	got, err := e.s.UpdateDocument(context.Background(), e.orbit, lib, d.ID, "owner", DocumentInput{Metadata: &m})
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func found(t *testing.T, e *env, lib string, f *meta.Filter) string {
	t.Helper()
	res, err := e.s.Search(context.Background(), e.orbit, "viewer", []string{lib}, Query{Text: "доставка", TopK: 20, Filter: f})
	if err != nil {
		t.Fatalf("filter %+v: %v", f, err)
	}
	seen := map[string]bool{}
	var out []string
	for _, h := range res.Hits {
		n := strings.TrimSuffix(h.DocumentName, ".txt")
		if !seen[n] {
			seen[n] = true
			out = append(out, n)
		}
	}
	sort.Strings(out)
	return strings.Join(out, ",")
}

func TestFilterOps(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	lib, _ := e.s.CreateLibrary(ctx, e.orbit, "owner", LibraryInput{Name: "F"})
	docs := map[string]*Document{}
	for _, n := range []string{"a", "b", "c", "d"} {
		docs[n] = e.upload(t, lib.ID, n+".txt", "Доставка заказов, документ "+n)
	}
	e.wait(t, lib.ID)
	setMeta(t, e, lib.ID, docs["a"], map[string]any{"dept": "sales", "year": 2023.0, "public": true, "region": "Москва"})
	setMeta(t, e, lib.ID, docs["b"], map[string]any{"dept": "Support", "year": 2024.0, "public": false})
	setMeta(t, e, lib.ID, docs["c"], map[string]any{"dept": "sales", "year": "2024"})

	all := func(c ...meta.Cond) *meta.Filter { return &meta.Filter{All: c} }
	for _, tc := range []struct {
		f    *meta.Filter
		want string
	}{
		{nil, "a,b,c,d"},
		{all(meta.Cond{Key: "dept", Op: "eq", Value: "SALES"}), "a,c"},
		{all(meta.Cond{Key: "year", Op: "eq", Value: 2024.0}), "b,c"}, // a number matches "2024" stored as text too
		{all(meta.Cond{Key: "year", Op: "eq", Value: "2023"}), "a"},   // text from a form matches a stored number
		{all(meta.Cond{Key: "dept", Op: "ne", Value: "sales"}), "b,d"},
		{all(meta.Cond{Key: "dept", Op: "in", Value: []any{"support", "x"}}), "b"},
		{all(meta.Cond{Key: "dept", Op: "not_in", Value: []any{"sales"}}), "b,d"},
		{all(meta.Cond{Key: "region", Op: "contains", Value: "моск"}), "a"}, // Cyrillic, any case
		{all(meta.Cond{Key: "year", Op: "gt", Value: 2023.0}), "b"},         // numbers compare with numbers only
		{all(meta.Cond{Key: "year", Op: "gte", Value: "2023"}), "a,b"},
		{all(meta.Cond{Key: "year", Op: "lt", Value: 2024.0}), "a"},
		{all(meta.Cond{Key: "year", Op: "lte", Value: 2024.0}), "a,b"},
		{all(meta.Cond{Key: "region", Op: "exists"}), "a"},
		{all(meta.Cond{Key: "region", Op: "not_exists"}), "b,c,d"},
		{all(meta.Cond{Key: "public", Op: "eq", Value: true}), "a"},
		{all(meta.Cond{Key: "public", Op: "eq", Value: "false"}), "b"},
		{all(meta.Cond{Key: "nothing", Op: "eq", Value: "x"}), ""},
		// Built-in keys.
		{all(meta.Cond{Key: "document_name", Op: "eq", Value: "B.TXT"}), "b"},
		{all(meta.Cond{Key: "document_name", Op: "contains", Value: ".txt"}), "a,b,c,d"},
		{all(meta.Cond{Key: "document_id", Op: "eq", Value: docs["d"].ID}), "d"},
		{all(meta.Cond{Key: "uploaded_at", Op: "gte", Value: float64(docs["a"].CreatedAt.Unix())}), "a,b,c,d"},
		{all(meta.Cond{Key: "uploaded_at", Op: "lt", Value: 1000.0}), ""},
		{all(meta.Cond{Key: "document_name", Op: "exists"}), "a,b,c,d"},
		// All and any.
		{all(meta.Cond{Key: "dept", Op: "eq", Value: "sales"}, meta.Cond{Key: "year", Op: "eq", Value: 2024.0}), "c"},
		{&meta.Filter{Any: []meta.Cond{{Key: "dept", Op: "eq", Value: "support"}, {Key: "region", Op: "exists"}}}, "a,b"},
	} {
		if got := found(t, e, lib.ID, tc.f); got != tc.want {
			t.Fatalf("filter %+v: got %q, want %q", tc.f, got, tc.want)
		}
	}

	// A disabled document is left out even if it matches.
	if _, err := e.s.DocumentAction(ctx, e.orbit, lib.ID, docs["a"].ID, "owner", "disable"); err != nil {
		t.Fatal(err)
	}
	if got := found(t, e, lib.ID, all(meta.Cond{Key: "dept", Op: "eq", Value: "sales"})); got != "c" {
		t.Fatalf("disabled: %q", got)
	}

	for _, tc := range []struct {
		f     *meta.Filter
		field string
	}{
		{all(meta.Cond{Key: "Bad-Key", Op: "eq", Value: "x"}), "filter.all.0.key"},
		{all(meta.Cond{Key: "dept", Op: "like", Value: "x"}), "filter.all.0.op"},
		{all(meta.Cond{Key: "dept", Op: "eq"}), "filter.all.0.value"},
		{all(meta.Cond{Key: "dept", Op: "eq", Value: "x"}, meta.Cond{Key: "dept", Op: "in", Value: "x"}), "filter.all.1.value"},
		{&meta.Filter{Any: []meta.Cond{{Key: "year", Op: "gt", Value: true}}}, "filter.any.0.value"},
		{all(meta.Cond{Key: "dept", Op: "contains", Value: ""}), "filter.all.0.value"},
		{all(meta.Cond{Key: "dept", Op: "eq", Value: map[string]any{"x": 1}}), "filter.all.0.value"},
		{&meta.Filter{All: []meta.Cond{{Key: "a", Op: "exists"}}, Any: []meta.Cond{{Key: "b", Op: "exists"}}}, "filter"},
	} {
		_, err := e.s.Search(ctx, e.orbit, "viewer", []string{lib.ID}, Query{Text: "доставка", Filter: tc.f})
		var ve *identity.ValidationError
		if !errors.As(err, &ve) || ve.Field != tc.field {
			t.Fatalf("filter %+v: %v", tc.f, err)
		}
	}
}

func TestFilterDates(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	lib, _ := e.s.CreateLibrary(ctx, e.orbit, "owner", LibraryInput{Name: "F"})
	a := e.upload(t, lib.ID, "a.txt", "доставка")
	b := e.upload(t, lib.ID, "b.txt", "доставка")
	e.wait(t, lib.ID)
	setMeta(t, e, lib.ID, a, map[string]any{"date": "2024-03-01"})
	setMeta(t, e, lib.ID, b, map[string]any{"date": "2025-01-15"})
	if got := found(t, e, lib.ID, &meta.Filter{All: []meta.Cond{{Key: "date", Op: "gte", Value: "2024-12-01"}}}); got != "b" {
		t.Fatalf("dates: %q", got)
	}
}

// TestFilterRestrictsCandidates checks that a filter narrows the search
// before the candidate limit, not after: three matching documents rank far
// below 120 others in both passes, yet all three come back.
func TestFilterRestrictsCandidates(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	lib, _ := e.s.CreateLibrary(ctx, e.orbit, "owner", LibraryInput{Name: "Big", CredentialID: e.cred, EmbeddingModel: "emb"})
	for i := 0; i < 120; i++ {
		e.upload(t, lib.ID, fmt.Sprintf("filler%03d.txt", i), "доставка доставка доставка")
	}
	var keep []*Document
	for i := 0; i < 3; i++ {
		keep = append(keep, e.upload(t, lib.ID, fmt.Sprintf("keep%d.txt", i),
			fmt.Sprintf("Доставка. Склад номер %d, погрузка, упаковка, маркировка, накладные, инвентаризация, хранение.", i)))
	}
	e.wait(t, lib.ID)
	for _, d := range keep {
		setMeta(t, e, lib.ID, d, map[string]any{"keep": true})
	}
	f := &meta.Filter{All: []meta.Cond{{Key: "keep", Op: "eq", Value: true}}}

	// Without the filter, neither pass makes the kept documents candidates,
	// so filtering the candidates afterwards would find nothing.
	isKept := func(ids []int64) bool {
		for _, id := range ids {
			var name string
			e.db.R.QueryRow(`SELECT d.name FROM passages p JOIN documents d ON d.id = p.document_id WHERE p.id = ?`, id).Scan(&name)
			if strings.HasPrefix(name, "keep") {
				return true
			}
		}
		return false
	}
	full, _ := e.s.library(ctx, e.orbit, lib.ID)
	vec, _, err := e.s.queryVector(ctx, full, "доставка")
	if err != nil {
		t.Fatal(err)
	}
	ix, _ := e.s.memIndex(ctx, full)
	if ids := ix.nearest(signWords(vec), candidatesPer); len(ids) < candidatesPer || isKept(ids) {
		t.Fatalf("meaning candidates include kept documents (%d)", len(ids))
	}
	cands := map[int64]*Hit{}
	e.s.wordCandidates(ctx, []string{lib.ID}, "доставка", candidatesPer, cands, nil, 0)
	var wordIDs []int64
	for id := range cands {
		wordIDs = append(wordIDs, id)
	}
	if len(wordIDs) != candidatesPer || isKept(wordIDs) {
		t.Fatalf("word candidates include kept documents (%d)", len(wordIDs))
	}

	for _, mode := range []string{"vector", "keyword", "hybrid"} {
		// Without the filter the kept documents are not even candidates.
		res, err := e.s.Search(ctx, e.orbit, "viewer", []string{lib.ID}, Query{Text: "доставка", Mode: mode, TopK: 3, MinScore: 0.01})
		if err != nil {
			t.Fatal(err)
		}
		for _, h := range res.Hits {
			if strings.HasPrefix(h.DocumentName, "keep") {
				t.Fatalf("%s: the test needs kept documents to rank low, got %v", mode, names(res.Hits))
			}
		}
		res, err = e.s.Search(ctx, e.orbit, "viewer", []string{lib.ID}, Query{Text: "доставка", Mode: mode, TopK: 3, MinScore: 0.01, Filter: f})
		if err != nil {
			t.Fatal(err)
		}
		if len(res.Hits) != 3 {
			t.Fatalf("%s: filtered search found %v", mode, names(res.Hits))
		}
		for _, h := range res.Hits {
			if !strings.HasPrefix(h.DocumentName, "keep") {
				t.Fatalf("%s: %s passed the filter", mode, h.DocumentName)
			}
		}
	}
}

func TestDocumentMetadata(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	lib, _ := e.s.CreateLibrary(ctx, e.orbit, "owner", LibraryInput{Name: "M"})
	d := e.upload(t, lib.ID, "a.txt", "доставка")
	e.wait(t, lib.ID)
	if d.Metadata == nil || len(d.Metadata) != 0 {
		t.Fatalf("new document metadata %v", d.Metadata)
	}
	// A source wrote its keys.
	e.db.W.Exec(`UPDATE documents SET metadata_json = '{"url":"https://x.ru/a","title":"A"}' WHERE id = ?`, d.ID)

	m := map[string]any{"dept": "sales", "year": 2024.0, "url": "https://evil", "ok": true}
	got := setMeta(t, e, lib.ID, d, m)
	if got.Metadata["dept"] != "sales" || got.Metadata["url"] != "https://x.ru/a" || got.Metadata["title"] != "A" || got.Metadata["ok"] != true {
		t.Fatalf("metadata %v", got.Metadata)
	}
	// Full replace of people's keys; reserved keys stay.
	got = setMeta(t, e, lib.ID, d, map[string]any{"year": 2025.0})
	if len(got.Metadata) != 3 || got.Metadata["dept"] != nil || got.Metadata["year"] != 2025.0 {
		t.Fatalf("replace %v", got.Metadata)
	}
	again, _ := e.s.GetDocument(ctx, e.orbit, lib.ID, d.ID, "viewer")
	if again.Metadata["year"] != 2025.0 {
		t.Fatalf("get %v", again.Metadata)
	}

	tooMany := map[string]any{}
	for i := 0; i < 31; i++ {
		tooMany[fmt.Sprintf("k%d", i)] = 1.0
	}
	for _, tc := range []struct {
		m     map[string]any
		field string
	}{
		{map[string]any{"Dept": "x"}, "metadata"},
		{map[string]any{"9x": "x"}, "metadata"},
		{map[string]any{"document_name": "x"}, "metadata.document_name"},
		{map[string]any{"x": strings.Repeat("я", 501)}, "metadata.x"},
		{map[string]any{"x": []any{1.0}}, "metadata.x"},
		{map[string]any{"x": nil}, "metadata.x"},
		{tooMany, "metadata"},
	} {
		_, err := e.s.UpdateDocument(ctx, e.orbit, lib.ID, d.ID, "owner", DocumentInput{Metadata: &tc.m})
		var ve *identity.ValidationError
		if !errors.As(err, &ve) || ve.Field != tc.field {
			t.Fatalf("%v: %v", tc.m, err)
		}
	}
	m = map[string]any{"x": "y"}
	if _, err := e.s.UpdateDocument(ctx, e.orbit, lib.ID, d.ID, "viewer", DocumentInput{Metadata: &m}); !errors.Is(err, identity.ErrForbidden) {
		t.Fatalf("viewer edit: %v", err)
	}

	d2 := e.upload(t, lib.ID, "b.txt", "доставка")
	e.wait(t, lib.ID)
	setMeta(t, e, lib.ID, d2, map[string]any{"year": "старый", "dept": "support"})
	keys, err := e.s.MetadataKeys(ctx, e.orbit, lib.ID, "viewer")
	if err != nil {
		t.Fatal(err)
	}
	byKey := map[string]MetadataKey{}
	for _, k := range keys {
		byKey[k.Key] = k
	}
	if keys[0].Key != "document_name" || !keys[0].Builtin || len(keys[0].Examples) != 2 {
		t.Fatalf("built-ins first: %+v", keys[0])
	}
	if y := byKey["year"]; y.Type != "mixed" || y.Count != 2 || len(y.Examples) != 2 {
		t.Fatalf("year %+v", y)
	}
	if u := byKey["url"]; !u.Reserved || u.Type != "string" || u.Count != 1 {
		t.Fatalf("url %+v", u)
	}
	if byKey["uploaded_at"].Type != "number" || byKey["dept"].Count != 1 {
		t.Fatalf("keys %+v", keys)
	}
}
