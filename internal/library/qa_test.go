package library

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"mercury/internal/identity"
	"mercury/internal/library/extract"
	"mercury/internal/llm"
)

// fakeChat writes one question per passage from its first sentence. junk
// makes the first reply to each passage prose (or every reply, if always).
type fakeChat struct {
	calls  atomic.Int64
	junk   atomic.Bool
	always atomic.Bool
	mu     sync.Mutex
	seen   map[string]int
	gate   chan struct{} // if set, each call waits for it
	temps  []float64
}

func (f *fakeChat) Models(context.Context) ([]llm.Model, error) { return nil, nil }
func (f *fakeChat) Stream(ctx context.Context, req llm.Request, on func(string) error) (llm.Usage, error) {
	r, err := f.Chat(ctx, req, on)
	return r.Usage, err
}

func (f *fakeChat) Chat(ctx context.Context, req llm.Request, on func(string) error) (llm.Reply, error) {
	f.calls.Add(1)
	if f.gate != nil {
		select {
		case <-f.gate:
		case <-ctx.Done():
			return llm.Reply{}, ctx.Err()
		}
	}
	prompt := req.Messages[0].Content
	passage := prompt[strings.Index(prompt, `"""`)+4:]
	passage = passage[:strings.Index(passage, "\n\"\"\"")]
	f.mu.Lock()
	if f.seen == nil {
		f.seen = map[string]int{}
	}
	f.seen[passage]++
	n := f.seen[passage]
	if req.Params.Temperature != nil {
		f.temps = append(f.temps, *req.Params.Temperature)
	}
	f.mu.Unlock()
	usage := llm.Usage{InputTokens: 100, OutputTokens: 20}
	if f.always.Load() || (f.junk.Load() && n == 1) {
		return llm.Reply{Usage: usage}, on("Конечно! Вот вопросы по тексту: первый, второй.")
	}
	first, _, _ := strings.Cut(passage, ".")
	reply := fmt.Sprintf("```json\n[{\"q\": \"Что сказано: %s?\", \"a\": \"%s.\"}, {\"question\": \"\", \"answer\": \"пусто\"}]\n```", first, first)
	return llm.Reply{Usage: usage}, on(reply)
}

const qaText = "Магазин открыт с девяти до девяти. Выходных нет.\n\n" +
	"Доставка по городу стоит двести рублей. Курьер звонит заранее.\n\n" +
	"Возврат возможен две недели. Нужен чек."

func qaLib(t *testing.T, e *env) *Library {
	t.Helper()
	lib, err := e.s.CreateLibrary(context.Background(), e.orbit, "owner", LibraryInput{
		Name: "QA", CredentialID: e.cred, EmbeddingModel: "emb",
		Chunks: &ChunkSettings{Mode: ModeQA, MaxTokens: 50, QA: QASettings{CredentialID: e.cred, Model: "chat", Language: "ru", PerChunk: 3}},
	})
	if err != nil {
		t.Fatal(err)
	}
	return lib
}

func TestQAGenerateAndCache(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	chat := &fakeChat{}
	chat.junk.Store(true) // every passage first gets prose, then JSON
	e.models.chat = chat
	lib := qaLib(t, e)
	if lib.Chunks.Mode != ModeQA || lib.Chunks.QA.PerChunk != 3 {
		t.Fatalf("settings: %+v", lib.Chunks)
	}
	d := e.upload(t, lib.ID, "shop.md", qaText)
	docs := e.wait(t, lib.ID)
	if docs[0].Status != "ready" {
		t.Fatalf("qa indexing: %s %s", docs[0].Status, docs[0].Error)
	}
	chunks := len(Split(&extract.Doc{Pages: []extract.Page{{Number: 1, Text: qaText}}}, lib.Chunks))
	if chunks < 2 {
		t.Fatalf("only %d chunks; the test wants several", chunks)
	}
	if got := chat.calls.Load(); got != int64(2*chunks) {
		t.Fatalf("%d chat calls for %d chunks with one retry each", got, chunks)
	}
	for _, temp := range chat.temps {
		if temp != 0.2 {
			t.Fatalf("temperature %v", temp)
		}
	}
	if e.models.usage.InputTokens != 200*chunks {
		t.Fatalf("charged %+v", e.models.usage)
	}
	parents, total, _ := e.s.ListParents(ctx, e.orbit, lib.ID, d.ID, "viewer", 0, 50)
	if total != chunks {
		t.Fatalf("%d pairs for %d chunks (empty pairs must be dropped)", total, chunks)
	}
	if !strings.HasPrefix(parents[0].Content, "Вопрос: Что сказано: Магазин открыт") || !strings.Contains(parents[0].Content, "\nОтвет: Магазин открыт") {
		t.Fatalf("pair text %q", parents[0].Content)
	}
	ps, _, _ := e.s.ListPassages(ctx, e.orbit, lib.ID, d.ID, "viewer", 0, 50)
	if len(ps) != chunks || !strings.HasPrefix(ps[0].Content, "Что сказано:") || ps[0].ParentID == 0 {
		t.Fatalf("questions: %+v", ps)
	}
	res, err := e.s.Search(ctx, e.orbit, "viewer", []string{lib.ID}, Query{Text: "возврат возможен", Mode: "keyword"})
	if err != nil || len(res.Hits) == 0 {
		t.Fatalf("search: %v %+v", err, res)
	}
	if h := res.Hits[0]; !strings.HasPrefix(h.Content, "Вопрос:") || !strings.Contains(h.Content, "Ответ: Возврат") || !strings.HasPrefix(h.Match, "Что сказано: Возврат") {
		t.Fatalf("hit %+v", h)
	}

	// A reindex takes every pair from the cache.
	before := chat.calls.Load()
	if _, err := e.s.DocumentAction(ctx, e.orbit, lib.ID, d.ID, "owner", "reindex"); err != nil {
		t.Fatal(err)
	}
	if docs = e.wait(t, lib.ID); docs[0].Status != "ready" || chat.calls.Load() != before {
		t.Fatalf("reindex: %s, %d new calls", docs[0].Status, chat.calls.Load()-before)
	}

	// A model that never replies with JSON leaves nothing to search: a clear error.
	chat.always.Store(true)
	d2 := e.upload(t, lib.ID, "other.md", "Совсем другой текст про погоду. Завтра дождь.")
	for _, x := range e.wait(t, lib.ID) {
		if x.ID == d2.ID && (x.Status != "error" || !strings.Contains(x.Error, "no question-answer pairs")) {
			t.Fatalf("junk model: %s %q", x.Status, x.Error)
		}
	}
}

func TestQABudgetAndMissingModel(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	e.models.chat = &fakeChat{}
	lib := qaLib(t, e)
	e.models.over = true
	e.upload(t, lib.ID, "shop.md", qaText)
	docs := e.wait(t, lib.ID)
	if docs[0].Status != "error" || !strings.HasPrefix(docs[0].Error, "spend_limit_reached: ") || !strings.Contains(docs[0].Error, "spend limit") {
		t.Fatalf("over budget: %s %q", docs[0].Status, docs[0].Error)
	}
	e.models.over = false

	// A Q&A library needs a chat model of this orbit.
	bad := ChunkSettings{Mode: ModeQA, QA: QASettings{CredentialID: "nope", Model: "m"}}
	_, err := e.s.CreateLibrary(ctx, e.orbit, "owner", LibraryInput{Name: "x", Chunks: &bad})
	var ve *identity.ValidationError
	if !errors.As(err, &ve) || ve.Field != "qa_model" {
		t.Fatalf("unknown provider: %v", err)
	}
	bad.QA = QASettings{}
	if _, err := e.s.CreateLibrary(ctx, e.orbit, "owner", LibraryInput{Name: "x", Chunks: &bad}); !errors.As(err, &ve) || ve.Reason != "required" {
		t.Fatalf("no model: %v", err)
	}
	if _, err := e.s.CreateLibrary(ctx, e.orbit, "owner", LibraryInput{Name: "x", Chunks: &ChunkSettings{Mode: "tree"}}); !errors.As(err, &ve) || ve.Field != "mode" {
		t.Fatalf("bad mode: %v", err)
	}
}

func TestQAPauseAndResume(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	chat := &fakeChat{gate: make(chan struct{})}
	e.models.chat = chat
	lib := qaLib(t, e)
	var long strings.Builder
	for i := 0; i < 8; i++ {
		fmt.Fprintf(&long, "Раздел номер %d про правила магазина. Здесь подробно описано, что делать покупателю в случае номер %d.\n\n", i, i)
	}
	d := e.upload(t, lib.ID, "shop.md", long.String())

	// While questions are written the document says so.
	deadline := time.Now().Add(5 * time.Second)
	for {
		cur, _ := e.s.document(ctx, e.db.R, e.orbit, lib.ID, d.ID)
		if cur.Status == "generating" && chat.calls.Load() > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("never generating: %s", cur.Status)
		}
		time.Sleep(10 * time.Millisecond)
	}
	paused, err := e.s.DocumentAction(ctx, e.orbit, lib.ID, d.ID, "owner", "pause")
	if err != nil || paused.Status != "paused" {
		t.Fatalf("pause: %+v %v", paused, err)
	}
	close(chat.gate) // the calls in flight finish; their pairs are cached
	time.Sleep(100 * time.Millisecond)
	cur, _ := e.s.document(ctx, e.db.R, e.orbit, lib.ID, d.ID)
	if cur.Status != "paused" || count(t, e, `SELECT COUNT(*) FROM passages WHERE document_id = ?`, d.ID) != 0 {
		t.Fatalf("after pause: %s", cur.Status)
	}
	calls := chat.calls.Load()
	if _, err := e.s.DocumentAction(ctx, e.orbit, lib.ID, d.ID, "owner", "resume"); err != nil {
		t.Fatal(err)
	}
	docs := e.wait(t, lib.ID)
	if docs[0].Status != "ready" || docs[0].Passages == 0 {
		t.Fatalf("resume: %s %s", docs[0].Status, docs[0].Error)
	}
	if after := chat.calls.Load(); after <= calls || calls >= int64(docs[0].Passages) {
		t.Fatalf("%d calls before resume, %d after, %d passages: the test wants passages left for after", calls, after, docs[0].Passages)
	}
	chat.mu.Lock()
	defer chat.mu.Unlock()
	if len(chat.seen) != docs[0].Passages {
		t.Fatalf("%d passages asked, %d questions", len(chat.seen), docs[0].Passages)
	}
	for passage, n := range chat.seen {
		if n > 1 {
			t.Fatalf("passage %.30q generated %d times despite the cache", passage, n)
		}
	}
}

func TestParsePairs(t *testing.T) {
	cases := []struct {
		reply string
		n     int
		ok    bool
	}{
		{`[{"q":"A?","a":"B"}]`, 1, true},
		{"<think>[maybe]</think>\nHere you go:\n```json\n[{\"q\":\"A?\",\"a\":\"B\"},{\"q\":\"C?\",\"a\":\"D\"}]\n```", 2, true},
		{`{"pairs": [{"question": "A?", "answer": "B"}]}`, 1, true},
		{`[{"вопрос": "А?", "ответ": "Б"}, {"q": "a?", "a": "dup"}, {"q": "A?", "a": "dup"}]`, 2, true},
		{`[]`, 0, true},
		{`Sorry, I cannot.`, 0, false},
		{`[{"q": "A?", "a": "B"`, 0, false},
	}
	for _, c := range cases {
		got, ok := parsePairs(c.reply, 5)
		if ok != c.ok || len(got) != c.n {
			t.Errorf("%q: %d pairs, ok %v", c.reply, len(got), ok)
		}
	}
	many := "[" + strings.TrimSuffix(strings.Repeat(`{"q":"x?","a":"y"},`, 1), ",") + `,{"q":"z?","a":"y"},{"q":"w?","a":"y"}]`
	if got, _ := parsePairs(many, 2); len(got) != 2 {
		t.Errorf("limit: %d", len(got))
	}
}

func TestParseQACSV(t *testing.T) {
	ok := []struct{ name, csv string }{
		{"comma", "question,answer\nКак вернуть?,Через форму\n"},
		{"semicolon BOM CRLF", "\xEF\xBB\xBFВопрос;Ответ\r\nКак вернуть?;Через форму, за 14 дней\r\n"},
		{"quotes", "question,answer\n\"Сколько, если много?\",\"Строка один\nстрока \"\"два\"\"\"\n\n"},
		{"extra columns", "id;answer;question\n1;Через форму;Как вернуть?\n"},
	}
	for _, c := range ok {
		pairs, err := ParseQA([]byte(c.csv))
		if err != nil || len(pairs) != 1 {
			t.Fatalf("%s: %v %+v", c.name, err, pairs)
		}
		if c.name == "quotes" && (pairs[0].Q != "Сколько, если много?" || pairs[0].A != "Строка один\nстрока \"два\"") {
			t.Fatalf("quotes: %+v", pairs[0])
		}
		if c.name == "extra columns" && pairs[0].Q != "Как вернуть?" {
			t.Fatalf("columns: %+v", pairs[0])
		}
	}
	bad := []struct{ csv, reason, msg string }{
		{"", "empty", ""},
		{"q1,q2\na,b\n", "bad_header", ""},
		{"question,answer\nКак?,\n", "empty_cell", "row 2"},
		{"question,answer\nОдин,Да\n,Нет\n", "empty_cell", "row 3"},
		{"question,answer\n", "no_rows", ""},
		{"question,answer\n" + strings.Repeat("Вопрос?,Ответ\n", maxQARows+1), "too_many_rows", ""},
	}
	for _, c := range bad {
		_, err := ParseQA([]byte(c.csv))
		var ve *identity.ValidationError
		if !errors.As(err, &ve) || ve.Reason != c.reason || !strings.Contains(ve.Message, c.msg) {
			t.Errorf("%.30q: %v", c.csv, err)
		}
	}
	if _, err := ParseQA([]byte("question,answer\n" + strings.Repeat("Вопрос?,Ответ\n", maxQARows))); err != nil {
		t.Errorf("exactly %d rows: %v", maxQARows, err)
	}
}

func TestImportQA(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	lib, _ := e.s.CreateLibrary(ctx, e.orbit, "owner", LibraryInput{Name: "Plain", CredentialID: e.cred, EmbeddingModel: "emb"})
	csv := "question;answer\nКак вернуть товар?;Через форму на сайте в течение 14 дней.\nWhen do you open?;At nine.\n"
	if _, err := e.s.ImportQA(ctx, e.orbit, lib.ID, "viewer", "faq.csv", strings.NewReader(csv)); !errors.Is(err, identity.ErrForbidden) {
		t.Fatalf("viewer import: %v", err)
	}
	if _, err := e.s.ImportQA(ctx, e.orbit, lib.ID, "owner", "faq.csv", strings.NewReader("question,answer\nx,\n")); err == nil {
		t.Fatal("empty answer accepted")
	}
	d, err := e.s.ImportQA(ctx, e.orbit, lib.ID, "owner", "faq.csv", strings.NewReader(csv))
	if err != nil {
		t.Fatal(err)
	}
	docs := e.wait(t, lib.ID)
	if docs[0].Status != "ready" || docs[0].Passages != 2 {
		t.Fatalf("import: %+v", docs[0])
	}
	if e.models.chat != nil {
		t.Fatal("import must not need a chat model")
	}
	parents, _, _ := e.s.ListParents(ctx, e.orbit, lib.ID, d.ID, "viewer", 0, 10)
	if len(parents) != 2 || parents[0].Content != "Вопрос: Как вернуть товар?\nОтвет: Через форму на сайте в течение 14 дней." ||
		parents[1].Content != "Question: When do you open?\nAnswer: At nine." {
		t.Fatalf("pairs: %+v", parents)
	}
	res, _ := e.s.Search(ctx, e.orbit, "viewer", []string{lib.ID}, Query{Text: "вернуть товар", Mode: "keyword"})
	if len(res.Hits) != 1 || res.Hits[0].Match != "Как вернуть товар?" || res.Hits[0].Content != parents[0].Content {
		t.Fatalf("search: %+v", res.Hits)
	}
	// A reindex keeps the pairs: the file is read as pairs again, not cut.
	if _, err := e.s.DocumentAction(ctx, e.orbit, lib.ID, d.ID, "owner", "reindex"); err != nil {
		t.Fatal(err)
	}
	if docs = e.wait(t, lib.ID); docs[0].Status != "ready" || count(t, e, `SELECT COUNT(*) FROM passage_parents WHERE document_id = ?`, d.ID) != 2 {
		t.Fatalf("reindex import: %+v", docs[0])
	}
	pre, _, err := e.s.Preview(ctx, e.orbit, lib.ID, d.ID, "viewer", lib.Chunks)
	if err != nil || len(pre) != 2 || pre[0].Children[0].Content != "Как вернуть товар?" {
		t.Fatalf("preview import: %v %+v", err, pre)
	}
}
