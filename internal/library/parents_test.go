package library

import (
	"context"
	"strings"
	"testing"

	"mercury/internal/library/extract"
)

func sentences(word string, n int) string {
	var b strings.Builder
	for i := 0; i < n; i++ {
		b.WriteString("Это предложение про " + word + " и его подробности номер " + strings.Repeat("и", i%3+1) + ". ")
	}
	return b.String()
}

func TestSplitParentsParagraph(t *testing.T) {
	text := "# Доставка\n\n" + sentences("доставку", 6) + "\n\n" + sentences("курьера", 4) +
		"\n# Возврат\n" + sentences("возврат", 5) + "\n\n## Гарантия\n\n" + sentences("гарантию", 3)
	doc := &extract.Doc{Pages: []extract.Page{{Number: 1, Text: text}}}
	set := ChunkSettings{Mode: ModeParentChild, MaxTokens: 60, Overlap: 0, Parent: ParentSettings{By: "paragraph", MaxTokens: 400}}
	parents := SplitParents(doc, set)
	if len(parents) != 3 {
		for _, p := range parents {
			t.Logf("parent %d tok: %.60q", p.Tokens, p.Content)
		}
		t.Fatalf("want 3 sections, got %d parents", len(parents))
	}
	for i, want := range []string{"# Доставка", "# Возврат", "## Гарантия"} {
		if !strings.HasPrefix(parents[i].Content, want) {
			t.Fatalf("parent %d starts %.30q, want %q", i, parents[i].Content, want)
		}
	}
	for i, p := range parents {
		if p.Tokens > 400 {
			t.Fatalf("parent %d has %d tokens", i, p.Tokens)
		}
		if len(p.Children) == 0 {
			t.Fatalf("parent %d has no children", i)
		}
		for _, c := range p.Children {
			if c.Tokens > 66 {
				t.Fatalf("child of %d tokens", c.Tokens)
			}
			if !strings.Contains(p.Content, strings.TrimSpace(c.Content[:min(len(c.Content), 40)])) {
				t.Fatalf("child %.40q is not in its parent", c.Content)
			}
		}
	}
	if len(parents[0].Children) < 2 {
		t.Fatalf("first section cut into %d children", len(parents[0].Children))
	}

	// A section longer than a parent is cut into several parents.
	long := &extract.Doc{Pages: []extract.Page{{Number: 1, Text: "# Длинный раздел\n\n" + sentences("длину", 60)}}}
	ps := SplitParents(long, set)
	if len(ps) < 3 {
		t.Fatalf("long section: %d parents", len(ps))
	}
	for _, p := range ps {
		if p.Tokens > 400 {
			t.Fatalf("long section parent of %d tokens", p.Tokens)
		}
	}
}

func TestSplitParentsWholeAndPages(t *testing.T) {
	doc := &extract.Doc{Pages: []extract.Page{
		{Number: 1, Text: "# Раз\n\n" + sentences("первую страницу", 3)},
		{Number: 2, Text: "# Два\n\n" + sentences("вторую страницу", 3)},
	}}
	set := ChunkSettings{Mode: ModeParentChild, MaxTokens: 50, Parent: ParentSettings{By: "whole", MaxTokens: 2000}}
	ps := SplitParents(doc, set)
	if len(ps) != 1 {
		t.Fatalf("whole: %d parents", len(ps))
	}
	p := ps[0]
	if p.Page != 1 || !strings.Contains(p.Content, "# Раз") || !strings.Contains(p.Content, "# Два") {
		t.Fatalf("whole parent: page %d %q", p.Page, p.Content)
	}
	pages := map[int]bool{}
	for _, c := range p.Children {
		pages[c.Page] = true
		if strings.Contains(c.Content, "вторую") && c.Page != 2 {
			t.Fatalf("child from page 2 says page %d", c.Page)
		}
	}
	if !pages[1] || !pages[2] {
		t.Fatalf("children pages %v", pages)
	}

	// Whole documents longer than a parent are cut at the parent size.
	long := &extract.Doc{Pages: []extract.Page{{Number: 1, Text: sentences("размер", 200)}}}
	set.Parent.MaxTokens = 300
	ps = SplitParents(long, set)
	if len(ps) < 4 {
		t.Fatalf("long whole: %d parents", len(ps))
	}
	for _, p := range ps {
		if p.Tokens > 300 {
			t.Fatalf("parent of %d tokens", p.Tokens)
		}
	}

	// The child size never exceeds the parent size.
	n := ChunkSettings{Mode: ModeParentChild, MaxTokens: 2000, Parent: ParentSettings{MaxTokens: 500}}.normalized()
	if n.MaxTokens != 500 || n.Parent.By != "paragraph" || n.QA != (QASettings{}) {
		t.Fatalf("normalized: %+v", n)
	}
	if p := (ChunkSettings{Mode: "bogus", Parent: ParentSettings{MaxTokens: 900}}).normalized(); p.Mode != ModePlain || p.Parent != (ParentSettings{}) {
		t.Fatalf("plain keeps parent settings: %+v", p)
	}
}

// parentLib makes a library cutting documents into parents and children.
func parentLib(t *testing.T, e *env, semantic bool) *Library {
	t.Helper()
	in := LibraryInput{Name: "PC", Chunks: &ChunkSettings{Mode: ModeParentChild, MaxTokens: 50, Parent: ParentSettings{By: "paragraph", MaxTokens: 300}}}
	if semantic {
		in.CredentialID, in.EmbeddingModel = e.cred, "emb"
	}
	lib, err := e.s.CreateLibrary(context.Background(), e.orbit, "owner", in)
	if err != nil {
		t.Fatal(err)
	}
	return lib
}

func count(t *testing.T, e *env, q string, args ...any) int {
	t.Helper()
	var n int
	if err := e.db.R.QueryRow(q, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

const sections = "# Доставка\n\n" + "Доставка по Москве занимает два дня. Доставка в область занимает три дня. " +
	"Доставка бесплатна от пяти тысяч. Доставка ночью не работает. Доставка крупной техники до квартиры. " +
	"Доставка оплачивается курьеру. Доставка отслеживается по номеру заказа. Доставка в пункт выдачи дешевле.\n\n" +
	"# Возврат\n\nВозврат денег и доставка обратно за счёт магазина. Срок возврата четырнадцать дней.\n\n" +
	"# Гарантия\n\nГарантия один год, доставка в сервис бесплатная. Гарантийный талон не нужен."

func TestParentChildIndexAndSearch(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	lib := parentLib(t, e, true)
	d := e.upload(t, lib.ID, "faq.md", sections)
	docs := e.wait(t, lib.ID)
	if docs[0].Status != "ready" {
		t.Fatalf("indexing: %s %s", docs[0].Status, docs[0].Error)
	}
	parents := count(t, e, `SELECT COUNT(*) FROM passage_parents WHERE document_id = ?`, d.ID)
	children := count(t, e, `SELECT COUNT(*) FROM passages WHERE document_id = ?`, d.ID)
	if parents != 3 || children <= parents {
		t.Fatalf("%d parents, %d children", parents, children)
	}
	if n := count(t, e, `SELECT COUNT(*) FROM passages WHERE document_id = ? AND (parent_id IS NULL OR vec IS NULL)`, d.ID); n != 0 {
		t.Fatalf("%d children without a parent or a vector", n)
	}
	// Only children are embedded.
	if got := e.models.emb.texts.Load(); got != int64(children) {
		t.Fatalf("embedded %d texts for %d children", got, children)
	}
	if docs[0].Passages != children {
		t.Fatalf("document counts %d passages, want %d children", docs[0].Passages, children)
	}

	// The model gets parents; children of one parent fold into its best one,
	// and top_k parents come back even when one section matches many times.
	res, err := e.s.Search(ctx, e.orbit, "viewer", []string{lib.ID}, Query{Text: "доставка", Mode: "keyword", TopK: 2})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Hits) != 2 {
		t.Fatalf("want 2 parents, got %+v", res.Hits)
	}
	if res.Hits[0].ParentID == res.Hits[1].ParentID || res.Hits[0].ParentID == 0 {
		t.Fatalf("parents not deduplicated: %+v", res.Hits)
	}
	for _, h := range res.Hits {
		if !strings.HasPrefix(h.Content, "# ") || h.Match == "" || !strings.Contains(h.Content, strings.TrimSpace(h.Match[:20])) {
			t.Fatalf("hit content %.40q, match %.40q", h.Content, h.Match)
		}
	}
	if !strings.HasPrefix(res.Hits[0].Content, "# Доставка") {
		t.Fatalf("best parent: %.40q", res.Hits[0].Content)
	}

	// Parents list with child counts; the passages list names parents.
	list, total, err := e.s.ListParents(ctx, e.orbit, lib.ID, d.ID, "viewer", 0, 10)
	if err != nil || total != 3 || len(list) != 3 {
		t.Fatalf("parents: %v %d %+v", err, total, list)
	}
	sum := 0
	for _, p := range list {
		sum += p.Children
	}
	if sum != children || list[1].FirstChild != list[0].Children {
		t.Fatalf("children counts %+v", list)
	}
	ps, _, _ := e.s.ListPassages(ctx, e.orbit, lib.ID, d.ID, "viewer", 0, 100)
	if ps[0].ParentID != list[0].ID {
		t.Fatalf("passage parent %d, want %d", ps[0].ParentID, list[0].ID)
	}

	// Editing a parent changes what the model gets, without embedding.
	before := e.models.emb.texts.Load()
	if _, err := e.s.UpdateParent(ctx, e.orbit, lib.ID, d.ID, "viewer", list[0].ID, "x"); err == nil {
		t.Fatal("viewer edited a parent")
	}
	p, err := e.s.UpdateParent(ctx, e.orbit, lib.ID, d.ID, "owner", list[0].ID, "Новый текст раздела о доставке.")
	if err != nil || p.Content != "Новый текст раздела о доставке." || p.Children != list[0].Children {
		t.Fatalf("edit parent: %+v %v", p, err)
	}
	res, _ = e.s.Search(ctx, e.orbit, "viewer", []string{lib.ID}, Query{Text: "доставка", Mode: "keyword", TopK: 1})
	if len(res.Hits) != 1 || res.Hits[0].Content != p.Content || e.models.emb.texts.Load() != before {
		t.Fatalf("after parent edit: %+v", res.Hits)
	}

	// Reindex replaces both tables; no parent or child is left twice.
	if _, err := e.s.DocumentAction(ctx, e.orbit, lib.ID, d.ID, "owner", "reindex"); err != nil {
		t.Fatal(err)
	}
	e.wait(t, lib.ID)
	if n := count(t, e, `SELECT COUNT(*) FROM passage_parents WHERE document_id = ?`, d.ID); n != parents {
		t.Fatalf("after reindex %d parents", n)
	}
	if n := count(t, e, `SELECT COUNT(*) FROM passages p LEFT JOIN passage_parents pp ON pp.id = p.parent_id WHERE p.document_id = ? AND pp.id IS NULL`, d.ID); n != 0 {
		t.Fatalf("%d children point at missing parents", n)
	}

	// Back to plain: the mode change reindexes and parents disappear.
	plain := ChunkSettings{Mode: ModePlain, MaxTokens: 400, Overlap: 50}
	if _, err := e.s.UpdateLibrary(ctx, e.orbit, lib.ID, "owner", LibraryInput{Name: "PC", CredentialID: e.cred, EmbeddingModel: "emb", Chunks: &plain}); err != nil {
		t.Fatal(err)
	}
	e.wait(t, lib.ID)
	if n := count(t, e, `SELECT COUNT(*) FROM passage_parents`); n != 0 {
		t.Fatalf("%d parents left in plain mode", n)
	}
	if n := count(t, e, `SELECT COUNT(*) FROM passages WHERE parent_id IS NOT NULL`); n != 0 {
		t.Fatalf("%d passages still have parents", n)
	}
	res, _ = e.s.Search(ctx, e.orbit, "viewer", []string{lib.ID}, Query{Text: "доставка", Mode: "keyword"})
	if len(res.Hits) == 0 || res.Hits[0].Match != "" || res.Hits[0].ParentID != 0 {
		t.Fatalf("plain hits: %+v", res.Hits)
	}

	// Deleting the document removes its parents.
	if err := e.s.DeleteDocument(ctx, e.orbit, lib.ID, d.ID, "owner"); err != nil {
		t.Fatal(err)
	}
}

func TestParentPreview(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	lib, _ := e.s.CreateLibrary(ctx, e.orbit, "owner", LibraryInput{Name: "P"})
	d := e.upload(t, lib.ID, "faq.md", sections)
	e.wait(t, lib.ID)
	chunks, total, err := e.s.Preview(ctx, e.orbit, lib.ID, d.ID, "viewer",
		ChunkSettings{Mode: ModeParentChild, MaxTokens: 50, Parent: ParentSettings{MaxTokens: 300}})
	if err != nil || total != 3 || len(chunks[0].Children) < 2 {
		t.Fatalf("preview: %v %d %+v", err, total, chunks)
	}
	plain, _, _ := e.s.Preview(ctx, e.orbit, lib.ID, d.ID, "viewer", ChunkSettings{})
	if len(plain) == 0 || plain[0].Children != nil {
		t.Fatalf("plain preview: %+v", plain)
	}
}
