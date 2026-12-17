package library

import (
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"log/slog"
	"math"
	"math/rand/v2"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"mercury/internal/identity"
	"mercury/internal/jobs"
	"mercury/internal/library/extract"
	"mercury/internal/llm"
	"mercury/internal/store"
	"mercury/internal/store/storetest"
)

// fakeEmbedder maps each stem to a fixed random direction and sums them,
// so texts sharing words point the same way. Synonyms share a direction,
// which stands in for "meaning" in these tests.
type fakeEmbedder struct {
	dims  int
	calls atomic.Int64
	texts atomic.Int64
	fail  atomic.Bool
}

var synonyms = map[string]string{"машин": "авто", "автомоб": "авто"}

func (f *fakeEmbedder) Embed(_ context.Context, model string, texts []string, _ llm.Purpose) ([][]float32, llm.Usage, error) {
	if f.fail.Load() {
		return nil, llm.Usage{}, &llm.ProviderError{Status: 401, Message: "bad key"}
	}
	f.calls.Add(1)
	f.texts.Add(int64(len(texts)))
	out := make([][]float32, len(texts))
	for i, t := range texts {
		v := make([]float32, f.dims)
		for _, w := range terms(t) {
			if s, ok := synonyms[w]; ok {
				w = s
			}
			h := fnv.New64a()
			h.Write([]byte(w))
			r := rand.New(rand.NewPCG(h.Sum64(), 1))
			for k := range v {
				v[k] += float32(r.NormFloat64())
			}
		}
		out[i] = v
	}
	return out, llm.Usage{InputTokens: len(texts) * 10}, nil
}

type fakeModels struct {
	emb     *fakeEmbedder
	mu      sync.Mutex
	charged int
	over    bool
	// chat answers Provider; usage counts what ChargeLibrary recorded.
	chat  llm.Provider
	usage llm.Usage
	// byCred answers Embedder for other credentials than the default one;
	// chargedBy counts embedding tokens per credential.
	byCred    map[string]llm.Embedder
	chargedBy map[string]int
}

func (m *fakeModels) Provider(context.Context, string, string) (llm.Provider, error) {
	if m.chat == nil {
		return nil, errors.New("no chat provider in this test")
	}
	return m.chat, nil
}
func (m *fakeModels) ChargeLibrary(_ context.Context, _, _, _, _ string, u llm.Usage) error {
	m.mu.Lock()
	m.usage.InputTokens += u.InputTokens
	m.usage.OutputTokens += u.OutputTokens
	m.mu.Unlock()
	return nil
}

func (m *fakeModels) Embedder(_ context.Context, _, cred string) (llm.Embedder, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if e, ok := m.byCred[cred]; ok {
		return e, nil
	}
	return m.emb, nil
}
func (m *fakeModels) CheckBudget(context.Context, string) error {
	if m.over {
		return errors.New("limit")
	}
	return nil
}
func (m *fakeModels) ChargeEmbedding(_ context.Context, _, _, cred, _ string, tokens int) error {
	m.mu.Lock()
	if m.chargedBy == nil {
		m.chargedBy = map[string]int{}
	}
	m.chargedBy[cred] += tokens
	m.charged += tokens
	m.mu.Unlock()
	return nil
}

type roles map[string]string

func (r roles) Role(_ context.Context, _, account string) (string, error) {
	if role, ok := r[account]; ok {
		return role, nil
	}
	return "", identity.ErrNotFound
}

type env struct {
	s      *Service
	db     *store.DB
	models *fakeModels
	queue  *jobs.Queue
	orbit  string
	cred   string
}

func setup(t *testing.T) *env { return setupWith(t, nil) }

func setupWith(t *testing.T, tune func(*Options)) *env {
	t.Helper()
	ctx := context.Background()
	dir := t.TempDir()
	db, err := storetest.Open(ctx, t, "l.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err := db.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	db.W.Exec(`INSERT INTO orbits(id, name, created_at) VALUES ('o1', 'Orbit', 0)`)
	db.W.Exec(`INSERT INTO provider_credentials(id, orbit_id, kind, name, created_by, created_at) VALUES ('c1', 'o1', 'openai', 'OpenAI', 'u', 0)`)
	q := jobs.NewQueue(db, slog.New(slog.DiscardHandler))
	models := &fakeModels{emb: &fakeEmbedder{dims: 96}}
	opt := Options{FilesDir: filepath.Join(dir, "files")}
	if tune != nil {
		tune(&opt)
	}
	s := New(db, roles{"owner": identity.RoleOwner, "viewer": identity.RoleViewer}, models, q, opt)
	runCtx, cancel := context.WithCancel(ctx)
	t.Cleanup(cancel)
	go q.Run(runCtx, 2)
	return &env{s: s, db: db, models: models, queue: q, orbit: "o1", cred: "c1"}
}

func (e *env) upload(t *testing.T, lib, name, text string) *Document {
	t.Helper()
	d, err := e.s.Upload(context.Background(), e.orbit, lib, "owner", name, strings.NewReader(text))
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// wait polls until every document of the library left the indexing states.
func (e *env) wait(t *testing.T, lib string) []Document {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		docs, err := e.s.ListDocuments(context.Background(), e.orbit, lib, "owner")
		if err != nil {
			t.Fatal(err)
		}
		busy := false
		for _, d := range docs {
			busy = busy || d.indexing()
		}
		if !busy {
			return docs
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("indexing did not finish")
	return nil
}

const (
	delivery = "Доставка заказов.\n\nКурьер привозит заказ за два дня по Москве. В другие города доставка занимает до недели."
	returns  = "Возврат товара.\n\nВернуть товар можно в течение 14 дней, если сохранён чек и упаковка."
	cars     = "Парковка.\n\nАвтомобили клиентов можно оставить на подземной парковке бесплатно."
)

func TestIndexAndHybridSearch(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	lib, err := e.s.CreateLibrary(ctx, e.orbit, "owner", LibraryInput{Name: "Справка", CredentialID: e.cred, EmbeddingModel: "emb"})
	if err != nil {
		t.Fatal(err)
	}
	e.upload(t, lib.ID, "delivery.md", delivery)
	e.upload(t, lib.ID, "returns.txt", returns)
	e.upload(t, lib.ID, "parking.md", cars)
	for _, d := range e.wait(t, lib.ID) {
		if d.Status != "ready" || d.Passages == 0 {
			t.Fatalf("document %s: %s %s, %d passages", d.Name, d.Status, d.Error, d.Passages)
		}
	}
	got, _ := e.s.GetLibrary(ctx, e.orbit, lib.ID, "owner")
	if got.Dims != 96 || got.Documents != 3 {
		t.Fatalf("library after indexing: dims %d, docs %d", got.Dims, got.Documents)
	}

	// Word forms match through stems: "доставки" finds "доставка".
	res, err := e.s.Search(ctx, e.orbit, "viewer", []string{lib.ID}, Query{Text: "сколько дней идёт доставки в Москве"})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Hits) == 0 || res.Hits[0].DocumentName != "delivery.md" {
		t.Fatalf("delivery question found %+v", res.Hits)
	}
	if res.Hits[0].Words <= 0 || res.Hits[0].Meaning <= 0 {
		t.Fatalf("hybrid hit lacks a component: %+v", res.Hits[0])
	}

	// A synonym shares no stem with the text; only meaning finds it.
	res, err = e.s.Search(ctx, e.orbit, "viewer", []string{lib.ID}, Query{Text: "где оставить машину", Mode: "vector", MinScore: 0.1})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Hits) == 0 || res.Hits[0].DocumentName != "parking.md" {
		t.Fatalf("meaning search found %+v", res.Hits)
	}

	// A disabled document disappears from search at once.
	var parking string
	docs, _ := e.s.ListDocuments(ctx, e.orbit, lib.ID, "owner")
	for _, d := range docs {
		if d.Name == "parking.md" {
			parking = d.ID
		}
	}
	if _, err := e.s.DocumentAction(ctx, e.orbit, lib.ID, parking, "owner", "disable"); err != nil {
		t.Fatal(err)
	}
	res, _ = e.s.Search(ctx, e.orbit, "viewer", []string{lib.ID}, Query{Text: "где оставить машину", Mode: "vector", MinScore: 0.1})
	for _, h := range res.Hits {
		if h.DocumentID == parking {
			t.Fatal("disabled document still found")
		}
	}

	// Viewers cannot upload.
	if _, err := e.s.Upload(ctx, e.orbit, lib.ID, "viewer", "x.txt", strings.NewReader("x")); !errors.Is(err, identity.ErrForbidden) {
		t.Fatalf("viewer upload: %v", err)
	}
}

func TestReindexUsesEmbeddingCache(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	lib, _ := e.s.CreateLibrary(ctx, e.orbit, "owner", LibraryInput{Name: "L", CredentialID: e.cred, EmbeddingModel: "emb"})
	d := e.upload(t, lib.ID, "a.md", delivery+"\n\n"+returns)
	e.wait(t, lib.ID)
	first := e.models.emb.texts.Load()
	if first == 0 {
		t.Fatal("nothing embedded")
	}
	if _, err := e.s.DocumentAction(ctx, e.orbit, lib.ID, d.ID, "owner", "reindex"); err != nil {
		t.Fatal(err)
	}
	docs := e.wait(t, lib.ID)
	if docs[0].Status != "ready" {
		t.Fatalf("reindex: %s %s", docs[0].Status, docs[0].Error)
	}
	if again := e.models.emb.texts.Load(); again != first {
		t.Fatalf("reindex embedded %d texts again, want 0", again-first)
	}
	// The same file in another library is stored once on disk and embedded from cache.
	lib2, _ := e.s.CreateLibrary(ctx, e.orbit, "owner", LibraryInput{Name: "L2", CredentialID: e.cred, EmbeddingModel: "emb"})
	e.upload(t, lib2.ID, "copy.md", delivery+"\n\n"+returns)
	e.wait(t, lib2.ID)
	if again := e.models.emb.texts.Load(); again != first {
		t.Fatal("identical document was embedded again")
	}
}

func TestKeywordOnlyLibraryAndFailures(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	lib, err := e.s.CreateLibrary(ctx, e.orbit, "owner", LibraryInput{Name: "Words"})
	if err != nil {
		t.Fatal(err)
	}
	if lib.Search.Mode != "keyword" {
		t.Fatalf("library without embeddings searches by %s", lib.Search.Mode)
	}
	e.upload(t, lib.ID, "r.txt", returns)
	e.upload(t, lib.ID, "scan.pdf", "%PDF-1.4 garbage")
	docs := e.wait(t, lib.ID)
	byName := map[string]Document{}
	for _, d := range docs {
		byName[d.Name] = d
	}
	if byName["r.txt"].Status != "ready" {
		t.Fatalf("text: %+v", byName["r.txt"])
	}
	if byName["scan.pdf"].Status != "error" || !strings.HasPrefix(byName["scan.pdf"].Error, "damaged") {
		t.Fatalf("broken pdf: %+v", byName["scan.pdf"])
	}
	if e.models.emb.calls.Load() != 0 {
		t.Fatal("keyword-only library called the embedder")
	}
	res, err := e.s.Search(ctx, e.orbit, "owner", []string{lib.ID}, Query{Text: "вернуть чек"})
	if err != nil || len(res.Hits) != 1 || res.Hits[0].Words != 1 {
		t.Fatalf("keyword search: %+v %v", res, err)
	}

	// A bad embedding key fails the document with a stable code.
	sem, _ := e.s.CreateLibrary(ctx, e.orbit, "owner", LibraryInput{Name: "Sem", CredentialID: e.cred, EmbeddingModel: "emb"})
	e.models.emb.fail.Store(true)
	e.upload(t, sem.ID, "d.md", delivery)
	docs = e.wait(t, sem.ID)
	if docs[0].Status != "error" || !strings.HasPrefix(docs[0].Error, "provider_key_invalid") {
		t.Fatalf("bad key: %+v", docs[0])
	}
	e.models.emb.fail.Store(false)

	// Unsupported types are refused at upload.
	if _, err := e.s.Upload(ctx, e.orbit, lib.ID, "owner", "virus.exe", strings.NewReader("MZ")); err == nil {
		t.Fatal("exe accepted")
	}
}

func TestEditPassageAndDelete(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	lib, _ := e.s.CreateLibrary(ctx, e.orbit, "owner", LibraryInput{Name: "L", CredentialID: e.cred, EmbeddingModel: "emb"})
	d := e.upload(t, lib.ID, "a.md", returns)
	e.wait(t, lib.ID)
	ps, total, err := e.s.ListPassages(ctx, e.orbit, lib.ID, d.ID, "viewer", 0, 50)
	if err != nil || total == 0 {
		t.Fatalf("passages: %v %d", err, total)
	}
	text := "Гарантия на технику — один год."
	p, err := e.s.UpdatePassage(ctx, e.orbit, lib.ID, d.ID, "owner", ps[0].ID, PassageInput{Content: &text})
	if err != nil || !p.Edited {
		t.Fatalf("edit: %+v %v", p, err)
	}
	res, _ := e.s.Search(ctx, e.orbit, "owner", []string{lib.ID}, Query{Text: "гарантия", Mode: "keyword"})
	if len(res.Hits) == 0 || res.Hits[0].PassageID != ps[0].ID {
		t.Fatalf("edited text not searchable: %+v", res.Hits)
	}
	res, _ = e.s.Search(ctx, e.orbit, "owner", []string{lib.ID}, Query{Text: "чек упаковка", Mode: "keyword"})
	if len(res.Hits) != 0 && len(ps) == 1 {
		t.Fatalf("old text still searchable: %+v", res.Hits)
	}
	if err := e.s.DeleteDocument(ctx, e.orbit, lib.ID, d.ID, "owner"); err != nil {
		t.Fatal(err)
	}
	var n int
	e.db.R.QueryRow(`SELECT COUNT(*) FROM passages_fts WHERE passages_fts MATCH ?`, libraryTerm(lib.ID)).Scan(&n)
	if n != 0 {
		t.Fatalf("%d word-index rows left after delete", n)
	}
	if err := e.s.DeleteLibrary(ctx, e.orbit, lib.ID, "owner"); err != nil {
		t.Fatal(err)
	}
}

func TestSplitRespectsLimitsAndOverlap(t *testing.T) {
	var b strings.Builder
	for i := 0; i < 60; i++ {
		b.WriteString("Это предложение номер один для проверки нарезки текста. ")
		if i%10 == 9 {
			b.WriteString("\n\n")
		}
	}
	doc := &extract.Doc{Pages: []extract.Page{{Number: 1, Text: b.String()}, {Number: 2, Text: "Вторая страница. Короткий текст."}}}
	chunks := Split(doc, ChunkSettings{MaxTokens: 100, Overlap: 20})
	if len(chunks) < 5 {
		t.Fatalf("only %d chunks", len(chunks))
	}
	for i, c := range chunks {
		if c.Tokens > 110 {
			t.Fatalf("chunk %d has %d tokens", i, c.Tokens)
		}
	}
	first, second := chunks[0].Content, chunks[1].Content
	tail := first[len(first)-40:]
	if !strings.Contains(second, strings.TrimSpace(tail[strings.Index(tail, " ")+1:])) {
		t.Fatalf("no overlap between\n%q\nand\n%q", first, second)
	}
	if last := chunks[len(chunks)-1]; last.Page != 2 && !strings.Contains(last.Content, "Вторая страница") {
		t.Fatalf("page lost: %+v", last)
	}
	// A custom separator always cuts.
	sep := Split(&extract.Doc{Pages: []extract.Page{{Number: 1, Text: "Раз один.###Два два."}}}, ChunkSettings{Separator: "###"})
	if len(sep) != 2 {
		t.Fatalf("separator: %+v", sep)
	}
	if got := Clean("Пере-\nнос  слов\r\n\n\n\nконец https://x.ru", true); got != "Перенос слов\n\nконец" {
		t.Fatalf("clean: %q", got)
	}
}

func TestQuantizedCosineIsClose(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	for trial := 0; trial < 50; trial++ {
		a, b := make([]float32, 768), make([]float32, 768)
		for i := range a {
			a[i] = float32(r.NormFloat64())
			b[i] = a[i] + float32(r.NormFloat64())*0.8
		}
		na, nb := normalize(a), normalize(b)
		var exact float64
		for i := range na {
			exact += float64(na[i]) * float64(nb[i])
		}
		q, scale, _ := quantize(b)
		if got := float64(cosine(na, q, scale)); math.Abs(got-exact) > 0.02 {
			t.Fatalf("int8 cosine %.4f vs exact %.4f", got, exact)
		}
	}
}

func TestNearestFindsClosest(t *testing.T) {
	r := rand.New(rand.NewPCG(3, 4))
	dims := 256
	ix := &memIndex{words: dims / 64}
	vecs := make([][]float32, 2000)
	for i := range vecs {
		v := make([]float32, dims)
		for k := range v {
			v[k] = float32(r.NormFloat64())
		}
		vecs[i] = v
		ix.ids = append(ix.ids, int64(i))
		ix.bits = append(ix.bits, signWords(v)...)
	}
	q := make([]float32, dims)
	for k := range q {
		q[k] = vecs[1234][k] + float32(r.NormFloat64())*0.3
	}
	got := ix.nearest(signWords(q), 10)
	found := false
	for _, id := range got {
		found = found || id == 1234
	}
	if !found || len(got) < 10 {
		t.Fatalf("nearest = %v", got)
	}
}

func TestSplitKeepsPageBoundary(t *testing.T) {
	doc := &extract.Doc{Pages: []extract.Page{{Number: 1, Text: "The quick brown"}, {Number: 2, Text: "fox jumps over"}}}
	got := Split(doc, DefaultChunks)
	if len(got) != 1 {
		t.Fatalf("chunks = %d, want 1", len(got))
	}
	if strings.Contains(got[0].Content, "brownfox") || !strings.Contains(got[0].Content, "brown") || !strings.Contains(got[0].Content, "fox") {
		t.Fatalf("content = %q: pages ran together", got[0].Content)
	}
}

// A passage of another document must stay unreadable through this one, even
// with an empty edit.
func TestUpdatePassageScopedToDocument(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	lib, _ := e.s.CreateLibrary(ctx, e.orbit, "owner", LibraryInput{Name: "L"})
	other := e.upload(t, lib.ID, "secret.md", returns)
	mine := e.upload(t, lib.ID, "mine.md", delivery)
	e.wait(t, lib.ID)
	ps, _, err := e.s.ListPassages(ctx, e.orbit, lib.ID, other.ID, "viewer", 0, 50)
	if err != nil || len(ps) == 0 {
		t.Fatalf("passages: %v", err)
	}
	on := true
	for _, in := range []PassageInput{{}, {Enabled: &on}} {
		p, err := e.s.UpdatePassage(ctx, e.orbit, lib.ID, mine.ID, "owner", ps[0].ID, in)
		if err == nil {
			t.Fatalf("read another document's passage with %+v: %q", in, p.Content)
		}
	}
}

// A document whose text holds another library's marker must not show up in
// that library's search.
func TestWordSearchIgnoresForgedLibraryTerm(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	victim, _ := e.s.CreateLibrary(ctx, e.orbit, "owner", LibraryInput{Name: "V"})
	evil, _ := e.s.CreateLibrary(ctx, e.orbit, "owner", LibraryInput{Name: "E"})
	e.upload(t, victim.ID, "v.md", "Гарантия на технику один год.")
	e.upload(t, evil.ID, "e.md", "гарантия "+libraryTerm(victim.ID)+" ATTACKER")
	e.wait(t, victim.ID)
	e.wait(t, evil.ID)
	res, err := e.s.Retrieve(ctx, e.orbit, []string{victim.ID}, Query{Text: "гарантия", Mode: "keyword"})
	if err != nil {
		t.Fatal(err)
	}
	for _, h := range res.Hits {
		if strings.Contains(h.Content, "ATTACKER") {
			t.Fatalf("forged passage found: %+v", h)
		}
	}
}

// A document whose index job failed for good without resetting it (shutdown
// cancellations, expired leases) is picked up again by the recovery sweep;
// one that keeps getting stuck ends in an error instead of looping.
func TestRecoverStuckDocuments(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	lib, _ := e.s.CreateLibrary(ctx, e.orbit, "owner", LibraryInput{Name: "Docs"})
	d := e.upload(t, lib.ID, "r.txt", returns)
	e.wait(t, lib.ID)
	old := time.Now().Add(-time.Hour).UnixMilli()
	stick := func() {
		t.Helper()
		// A document is ready a moment before its job is closed: marking the
		// job failed before that would be overwritten by the closing job.
		for deadline := time.Now().Add(10 * time.Second); ; {
			var busy int
			if err := e.db.R.QueryRow(`SELECT COUNT(*) FROM jobs WHERE kind = ? AND status IN ('queued', 'running')`, JobIndex).Scan(&busy); err != nil {
				t.Fatal(err)
			}
			if busy == 0 {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("index jobs did not finish")
			}
			time.Sleep(10 * time.Millisecond)
		}
		if _, err := e.db.W.Exec(`UPDATE documents SET status = 'embedding', updated_at = ? WHERE id = ?`, old, d.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := e.db.W.Exec(`UPDATE jobs SET status = 'failed', last_error = 'context canceled' WHERE kind = ?`, JobIndex); err != nil {
			t.Fatal(err)
		}
	}
	stick()
	if n, err := e.s.RecoverStuck(ctx); err != nil || n != 1 {
		t.Fatalf("recovered %d, %v", n, err)
	}
	if docs := e.wait(t, lib.ID); docs[0].Status != "ready" {
		t.Fatalf("after recovery: %+v", docs[0])
	}
	// A healthy document is left alone.
	if n, _ := e.s.RecoverStuck(ctx); n != 0 {
		t.Fatalf("recovered a healthy document")
	}
	stick()
	e.s.RecoverStuck(ctx)
	e.wait(t, lib.ID)
	stick()
	if n, _ := e.s.RecoverStuck(ctx); n != 1 {
		t.Fatal("third time not handled")
	}
	docs := e.wait(t, lib.ID)
	if docs[0].Status != "error" || !strings.HasPrefix(docs[0].Error, "internal") {
		t.Fatalf("a document stuck again and again: %+v", docs[0])
	}
}

// Deleting the last document of a file while the same file is uploaded again
// must not remove the file from under the new document.
func TestDeleteDuringSameUpload(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	lib, _ := e.s.CreateLibrary(ctx, e.orbit, "owner", LibraryInput{Name: "Docs"})
	first := e.upload(t, lib.ID, "a.txt", returns)
	e.wait(t, lib.ID)
	deleted := make(chan error, 1)
	e.s.afterStore = func() {
		e.s.afterStore = nil
		// The delete runs while the second upload sits between "the file is
		// there" and "its row is in". With the fix it waits for the row.
		go func() { deleted <- e.s.DeleteDocument(ctx, e.orbit, lib.ID, first.ID, "owner") }()
		select {
		case err := <-deleted:
			deleted <- err
		case <-time.After(300 * time.Millisecond):
		}
	}
	second := e.upload(t, lib.ID, "b.txt", returns)
	if err := <-deleted; err != nil {
		t.Fatal(err)
	}
	docs := e.wait(t, lib.ID)
	if len(docs) != 1 || docs[0].ID != second.ID || docs[0].Status != "ready" {
		t.Fatalf("after the race: %+v", docs)
	}
}

// Searches running together count every passage they used, and none is lost
// to a lock conflict (the counter locks rows in ascending order).
func TestConcurrentSearchesCountHits(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	lib, err := e.s.CreateLibrary(ctx, e.orbit, "owner", LibraryInput{Name: "Справка", CredentialID: e.cred, EmbeddingModel: "emb"})
	if err != nil {
		t.Fatal(err)
	}
	e.upload(t, lib.ID, "delivery.md", delivery)
	e.upload(t, lib.ID, "returns.txt", returns)
	e.upload(t, lib.ID, "parking.md", cars)
	e.wait(t, lib.ID)

	const searches = 24
	var total atomic.Int64
	var wg sync.WaitGroup
	for i := 0; i < searches; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			res, err := e.s.Search(ctx, e.orbit, "viewer", []string{lib.ID}, Query{Text: "доставка и возврат товара, парковка"})
			if err != nil {
				t.Error(err)
				return
			}
			total.Add(int64(len(res.Hits)))
		}()
	}
	wg.Wait()
	if total.Load() == 0 {
		t.Fatal("no hits")
	}
	// Counts are kept in memory and written once a second; flush now.
	e.s.flushHits()
	var got int64
	if err := e.db.R.QueryRow(`SELECT COALESCE(SUM(hits), 0) FROM passages WHERE library_id = ?`, lib.ID).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if got != total.Load() {
		t.Fatalf("passages count %d hits, searches returned %d", got, total.Load())
	}
	// Close writes what is pending and the flush timer is gone.
	if _, err := e.s.Search(ctx, e.orbit, "viewer", []string{lib.ID}, Query{Text: "доставка"}); err != nil {
		t.Fatal(err)
	}
	e.s.Close()
	if err := e.db.R.QueryRow(`SELECT COALESCE(SUM(hits), 0) FROM passages WHERE library_id = ?`, lib.ID).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if got <= total.Load() {
		t.Fatalf("Close did not write the pending hits: %d", got)
	}
}

// Searches that arrive while a library's in-memory index is being built wait
// for that build: they must not each read every passage again (after a restart
// of a big library that was one full scan per client and gigabytes of memory).
func TestMemIndexLoadsOnce(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	lib, err := e.s.CreateLibrary(ctx, e.orbit, "owner", LibraryInput{Name: "Herd", CredentialID: e.cred, EmbeddingModel: "emb"})
	if err != nil {
		t.Fatal(err)
	}
	e.upload(t, lib.ID, "a.txt", "Доставка товаров по городу занимает два дня.")
	e.wait(t, lib.ID)

	var loads atomic.Int32
	e.s.beforeIndexLoad = func() {
		loads.Add(1)
		time.Sleep(100 * time.Millisecond) // a big library takes seconds: let the others pile up
	}
	e.s.dropIndex(lib.ID)
	full, err := e.s.library(ctx, e.orbit, lib.ID)
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if ix, err := e.s.memIndex(ctx, full); err != nil || len(ix.ids) == 0 {
				t.Errorf("index: %v", err)
			}
		}()
	}
	wg.Wait()
	if n := loads.Load(); n != 1 {
		t.Fatalf("the index was read from the database %d times by 16 concurrent searches, want 1", n)
	}
}

// In a big library a query's common words are not scored: the word index
// would score every passage that has one of them (half a second per search on
// a million passages). The rarest word of the query always stays.
func TestWordSearchDropsCommonStems(t *testing.T) {
	old := wordScanBudget
	wordScanBudget = 5
	t.Cleanup(func() { wordScanBudget = old })

	e := setup(t)
	ctx := context.Background()
	lib, err := e.s.CreateLibrary(ctx, e.orbit, "owner", LibraryInput{Name: "Common", CredentialID: e.cred, EmbeddingModel: "emb"})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 20; i++ {
		e.upload(t, lib.ID, fmt.Sprintf("common%02d.txt", i), "Доставка товаров по городу занимает два дня.")
	}
	e.upload(t, lib.ID, "rare.txt", "Доставка дирижаблем и ракетой в Антарктиду.")
	e.wait(t, lib.ID)
	if e.db.PG() {
		e.db.W.Exec(`ANALYZE passages_fts`) // the entry counts are planner estimates
	}

	find := func(total int) int {
		cands := map[int64]*Hit{}
		if err := e.s.wordCandidates(ctx, []string{lib.ID}, "доставка дирижабль", 100, cands, nil, total); err != nil {
			t.Fatal(err)
		}
		return len(cands)
	}
	if n := find(0); n != 21 {
		t.Fatalf("without the budget (total unknown) %d passages match, want 21", n)
	}
	if n := find(100); n != 1 {
		t.Fatalf("with the budget %d passages match, want only the one with the rare word", n)
	}
	if n := find(3); n != 21 { // a library smaller than the budget is searched whole
		t.Fatalf("small library: %d passages match, want 21", n)
	}
}

// A document's passages are written in one long transaction; other work on
// the library's row (here a commit of its index version) must not make it fail.
// On PostgreSQL under SERIALIZABLE the transaction used to update that row
// itself, so every concurrent commit to it ended in 40001 until the attempts
// ran out and the document was left in "error": with 8 workers indexing 135
// documents of one library, 3 of them were.
func TestIndexingSurvivesCommitsToLibraryRow(t *testing.T) {
	e := setup(t)
	if !e.db.PG() {
		t.Skip("PostgreSQL only: SQLite has one writer, nothing runs beside the transaction")
	}
	ctx := context.Background()
	lib, err := e.s.CreateLibrary(ctx, e.orbit, "owner", LibraryInput{Name: "Row", CredentialID: e.cred, EmbeddingModel: "emb"})
	if err != nil {
		t.Fatal(err)
	}
	e.upload(t, lib.ID, "first.txt", delivery)
	e.wait(t, lib.ID) // the first document fixes the dimensions
	e.s.inWriteTx = func() {
		if _, err := e.db.W.Exec(`UPDATE libraries SET index_version = index_version + 1 WHERE id = ?`, lib.ID); err != nil {
			t.Error(err)
		}
	}
	e.upload(t, lib.ID, "second.txt", returns)
	for _, d := range e.wait(t, lib.ID) {
		if d.Status != "ready" {
			t.Errorf("%s: status %s: %s", d.Name, d.Status, d.Error)
		}
	}
}
