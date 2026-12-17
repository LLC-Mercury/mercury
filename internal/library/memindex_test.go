package library

import (
	"context"
	"log/slog"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"mercury/internal/identity"
	"mercury/internal/jobs"
)

// indexIDs lists the passages the in-memory index holds, sorted.
func indexIDs(ix *memIndex) []int64 {
	out := slices.Clone(ix.ids)
	slices.Sort(out)
	return out
}

// freshIDs is what a full read of the library would put in the index.
func (e *env) freshIDs(t *testing.T, s *Service, libID string) []int64 {
	t.Helper()
	lib, err := s.library(context.Background(), e.orbit, libID)
	if err != nil {
		t.Fatal(err)
	}
	ix, err := s.buildIndex(context.Background(), lib)
	if err != nil {
		t.Fatal(err)
	}
	return indexIDs(ix)
}

// vectorDocs returns the names of the documents a vector search finds.
func (e *env) vectorDocs(t *testing.T, s *Service, libID, text string) []string {
	t.Helper()
	res, err := s.Search(context.Background(), e.orbit, "viewer", []string{libID}, Query{Text: text, Mode: "vector", MinScore: 0.01, TopK: 20})
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, h := range res.Hits {
		if !slices.Contains(names, h.DocumentName) {
			names = append(names, h.DocumentName)
		}
	}
	return names
}

func (e *env) docID(t *testing.T, libID, name string) string {
	t.Helper()
	docs, _ := e.s.ListDocuments(context.Background(), e.orbit, libID, "owner")
	for _, d := range docs {
		if d.Name == name {
			return d.ID
		}
	}
	t.Fatalf("no document %s", name)
	return ""
}

// Adding, disabling, enabling, reindexing, editing a passage and deleting a
// document reach vector search without the library's passages being read again.
func TestIndexFollowsChangesWithoutRebuild(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	lib, err := e.s.CreateLibrary(ctx, e.orbit, "owner", LibraryInput{Name: "Delta", CredentialID: e.cred, EmbeddingModel: "emb"})
	if err != nil {
		t.Fatal(err)
	}
	var loads atomic.Int32
	e.s.beforeIndexLoad = func() { loads.Add(1) }
	e.upload(t, lib.ID, "delivery.md", delivery)
	e.upload(t, lib.ID, "returns.txt", returns)
	e.wait(t, lib.ID)
	if got := e.vectorDocs(t, e.s, lib.ID, "доставка заказов курьер"); len(got) == 0 || got[0] != "delivery.md" {
		t.Fatalf("first search: %v", got)
	}
	if loads.Load() != 1 {
		t.Fatalf("first search read the library %d times", loads.Load())
	}
	same := func(step string) {
		t.Helper()
		lib, _ := e.s.library(ctx, e.orbit, lib.ID)
		ix, err := e.s.memIndex(ctx, lib)
		if err != nil {
			t.Fatal(err)
		}
		if ix.version != lib.indexVersion {
			t.Fatalf("%s: index at version %d, library at %d", step, ix.version, lib.indexVersion)
		}
		if got, want := indexIDs(ix), e.freshIDs(t, e.s, lib.ID); !slices.Equal(got, want) {
			t.Fatalf("%s: index has %d passages, a full read %d", step, len(got), len(want))
		}
		if n := loads.Load(); n != 1 {
			t.Fatalf("%s: the whole library was read again (%d reads)", step, n)
		}
	}
	has := func(step, text, name string, want bool) {
		t.Helper()
		if got := slices.Contains(e.vectorDocs(t, e.s, lib.ID, text), name); got != want {
			t.Fatalf("%s: %s found = %v, want %v", step, name, got, want)
		}
	}

	e.upload(t, lib.ID, "parking.md", cars)
	e.wait(t, lib.ID)
	has("add", "автомобили парковка бесплатно", "parking.md", true)
	same("add")

	parking := e.docID(t, lib.ID, "parking.md")
	if _, err := e.s.DocumentAction(ctx, e.orbit, lib.ID, parking, "owner", "disable"); err != nil {
		t.Fatal(err)
	}
	has("disable", "автомобили парковка бесплатно", "parking.md", false)
	same("disable")
	if _, err := e.s.DocumentAction(ctx, e.orbit, lib.ID, parking, "owner", "enable"); err != nil {
		t.Fatal(err)
	}
	has("enable", "автомобили парковка бесплатно", "parking.md", true)
	same("enable")

	if _, err := e.s.DocumentAction(ctx, e.orbit, lib.ID, parking, "owner", "reindex"); err != nil {
		t.Fatal(err)
	}
	e.wait(t, lib.ID)
	has("reindex", "автомобили парковка бесплатно", "parking.md", true)
	same("reindex")

	// One passage switched off and another's text replaced.
	ps, _, err := e.s.ListPassages(ctx, e.orbit, lib.ID, parking, "owner", 0, 10)
	if err != nil || len(ps) == 0 {
		t.Fatalf("passages: %v", err)
	}
	off := false
	if _, err := e.s.UpdatePassage(ctx, e.orbit, lib.ID, parking, "owner", ps[0].ID, PassageInput{Enabled: &off}); err != nil {
		t.Fatal(err)
	}
	has("passage off", "автомобили парковка бесплатно", "parking.md", false)
	same("passage off")
	on := true
	text := "Велосипеды хранятся в подвале."
	if _, err := e.s.UpdatePassage(ctx, e.orbit, lib.ID, parking, "owner", ps[0].ID, PassageInput{Enabled: &on, Content: &text}); err != nil {
		t.Fatal(err)
	}
	has("passage edit", "велосипеды подвал", "parking.md", true)
	same("passage edit")

	if err := e.s.DeleteDocument(ctx, e.orbit, lib.ID, parking, "owner"); err != nil {
		t.Fatal(err)
	}
	has("delete", "велосипеды подвал", "parking.md", false)
	same("delete")
	if got := e.vectorDocs(t, e.s, lib.ID, "доставка заказов курьер"); len(got) == 0 || got[0] != "delivery.md" {
		t.Fatalf("untouched documents lost: %v", got)
	}
}

// A filtered meaning search takes the allowed passages from the index.
func TestFilteredVectorSearchUsesIndexDocuments(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	lib, _ := e.s.CreateLibrary(ctx, e.orbit, "owner", LibraryInput{Name: "F", CredentialID: e.cred, EmbeddingModel: "emb"})
	e.upload(t, lib.ID, "a.md", delivery)
	e.upload(t, lib.ID, "b.md", returns)
	e.wait(t, lib.ID)
	l, _ := e.s.library(ctx, e.orbit, lib.ID)
	ix, err := e.s.memIndex(ctx, l)
	if err != nil {
		t.Fatal(err)
	}
	a := e.docID(t, lib.ID, "a.md")
	allowed := ix.docs.allowed([]string{a})
	all := ix.nearestInDocs(make([]uint64, ix.words), 1000, allowed)
	if len(all) == 0 || len(all) >= len(ix.ids) {
		t.Fatalf("document a has %d of %d entries", len(all), len(ix.ids))
	}
	for _, id := range all {
		var doc string
		e.db.R.QueryRow(`SELECT document_id FROM passages WHERE id = ?`, id).Scan(&doc)
		if doc != a {
			t.Fatalf("passage %d belongs to %s", id, doc)
		}
	}
	if got := ix.nearestInDocs(make([]uint64, ix.words), 1000, ix.docs.allowed([]string{"nope"})); len(got) != 0 {
		t.Fatalf("unknown document matched %d passages", len(got))
	}
}

// A second process on the same database follows the first one's changes, and
// a process that starts later reads the library once.
func TestTwoServicesConverge(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	lib, _ := e.s.CreateLibrary(ctx, e.orbit, "owner", LibraryInput{Name: "Two", CredentialID: e.cred, EmbeddingModel: "emb"})
	e.upload(t, lib.ID, "delivery.md", delivery)
	e.wait(t, lib.ID)

	other := New(e.db, roles{"owner": identity.RoleOwner, "viewer": identity.RoleViewer}, e.models, jobs.NewQueue(e.db, slog.New(slog.DiscardHandler)), Options{FilesDir: t.TempDir()})
	t.Cleanup(other.Close)
	var loads atomic.Int32
	other.beforeIndexLoad = func() { loads.Add(1) }
	if got := e.vectorDocs(t, other, lib.ID, "доставка заказов"); len(got) != 1 {
		t.Fatalf("second service: %v", got)
	}

	e.upload(t, lib.ID, "returns.txt", returns)
	e.wait(t, lib.ID)
	if got := e.vectorDocs(t, other, lib.ID, "вернуть товар чек упаковка"); !slices.Contains(got, "returns.txt") {
		t.Fatalf("second service does not see the new document: %v", got)
	}
	if _, err := e.s.DocumentAction(ctx, e.orbit, lib.ID, e.docID(t, lib.ID, "returns.txt"), "owner", "disable"); err != nil {
		t.Fatal(err)
	}
	if got := e.vectorDocs(t, other, lib.ID, "вернуть товар чек упаковка"); slices.Contains(got, "returns.txt") {
		t.Fatalf("second service returns a disabled document: %v", got)
	}
	if loads.Load() != 1 {
		t.Fatalf("second service read the library %d times", loads.Load())
	}
	lib2, _ := other.library(ctx, e.orbit, lib.ID)
	ix, _ := other.memIndex(ctx, lib2)
	if !slices.Equal(indexIDs(ix), e.freshIDs(t, other, lib.ID)) {
		t.Fatal("second service's index differs from the table")
	}

	// A restart: a new service reads everything once and answers the same.
	again := New(e.db, roles{"owner": identity.RoleOwner, "viewer": identity.RoleViewer}, e.models, jobs.NewQueue(e.db, slog.New(slog.DiscardHandler)), Options{FilesDir: t.TempDir()})
	t.Cleanup(again.Close)
	if got := e.vectorDocs(t, again, lib.ID, "доставка заказов"); len(got) != 1 || got[0] != "delivery.md" {
		t.Fatalf("after restart: %v", got)
	}
}

// When the delta cannot be applied inline (many documents, a version missing
// from the log) searches still answer from the older index at once, never
// return a removed document, and the index catches up in the background.
func TestIndexCatchesUpInBackground(t *testing.T) {
	old := inlineChangedDocs
	inlineChangedDocs = 1
	t.Cleanup(func() { inlineChangedDocs = old })
	e := setup(t)
	ctx := context.Background()
	lib, _ := e.s.CreateLibrary(ctx, e.orbit, "owner", LibraryInput{Name: "Bg", CredentialID: e.cred, EmbeddingModel: "emb"})
	e.upload(t, lib.ID, "delivery.md", delivery)
	e.upload(t, lib.ID, "returns.txt", returns)
	e.wait(t, lib.ID)
	e.vectorDocs(t, e.s, lib.ID, "доставка")
	var loads atomic.Int32
	e.s.beforeIndexLoad = func() { loads.Add(1) }

	// Two documents changed: more than the search applies itself.
	e.upload(t, lib.ID, "parking.md", cars)
	e.upload(t, lib.ID, "extra.md", "Гарантия.\n\nГарантия на технику два года, сохраняйте чек.")
	e.wait(t, lib.ID)
	if _, err := e.s.DocumentAction(ctx, e.orbit, lib.ID, e.docID(t, lib.ID, "returns.txt"), "owner", "disable"); err != nil {
		t.Fatal(err)
	}
	for _, d := range e.vectorDocs(t, e.s, lib.ID, "вернуть товар чек упаковка") {
		if d == "returns.txt" {
			t.Fatal("a disabled document was returned from the older index")
		}
	}
	e.s.refreshes.Wait()
	l, _ := e.s.library(ctx, e.orbit, lib.ID)
	ix, _ := e.s.memIndex(ctx, l)
	if ix.version != l.indexVersion || !slices.Equal(indexIDs(ix), e.freshIDs(t, e.s, lib.ID)) {
		t.Fatalf("index did not catch up: version %d of %d", ix.version, l.indexVersion)
	}
	if loads.Load() != 0 {
		t.Fatalf("the library was read in full %d times for a few changed documents", loads.Load())
	}

	// A version the log does not cover: a full read in the background while
	// the old index answers.
	e.upload(t, lib.ID, "more.md", "Скидки.\n\nСкидка постоянным клиентам пять процентов.")
	e.wait(t, lib.ID)
	if _, err := e.db.W.Exec(`DELETE FROM library_changes WHERE library_id = ?`, lib.ID); err != nil {
		t.Fatal(err)
	}
	got := e.vectorDocs(t, e.s, lib.ID, "доставка заказов")
	if len(got) == 0 {
		t.Fatal("no answer while the index catches up")
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		e.s.refreshes.Wait()
		ix, _ = e.s.memIndex(ctx, l2(t, e, lib.ID))
		if ix.version == l.indexVersion+1 || time.Now().After(deadline) {
			break
		}
	}
	if !slices.Equal(indexIDs(ix), e.freshIDs(t, e.s, lib.ID)) || loads.Load() != 1 {
		t.Fatalf("after a gap in the log: %d passages indexed, %d full reads", len(ix.ids), loads.Load())
	}
}

func l2(t *testing.T, e *env, id string) *Library {
	t.Helper()
	l, err := e.s.library(context.Background(), e.orbit, id)
	if err != nil {
		t.Fatal(err)
	}
	return l
}
