package library

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"mercury/internal/identity"
	"mercury/internal/llm"
)

// judgeChat is a chat provider whose answer is computed from the request.
type judgeChat struct {
	answer func(req llm.Request) (string, error)
	calls  atomic.Int64
	block  bool // wait for the context to end
}

func (f *judgeChat) Models(context.Context) ([]llm.Model, error) { return nil, nil }
func (f *judgeChat) Stream(ctx context.Context, req llm.Request, onDelta func(string) error) (llm.Usage, error) {
	r, err := f.Chat(ctx, req, onDelta)
	return r.Usage, err
}
func (f *judgeChat) Chat(ctx context.Context, req llm.Request, onDelta func(string) error) (llm.Reply, error) {
	f.calls.Add(1)
	if f.block {
		<-ctx.Done()
		return llm.Reply{}, ctx.Err()
	}
	text, err := f.answer(req)
	if err != nil {
		return llm.Reply{}, err
	}
	// Streamed in two pieces, like a real provider.
	half := len(text) / 2
	onDelta(text[:half])
	onDelta(text[half:])
	return llm.Reply{Usage: llm.Usage{InputTokens: 100, OutputTokens: 20}}, nil
}

// fakeReranker is a provider with a /rerank endpoint.
type fakeReranker struct {
	judgeChat
	score func(doc string) float64
	skip  string // documents containing this are left out of the answer
}

func (f *fakeReranker) Rerank(_ context.Context, model, query string, docs []string, topN int) ([]llm.RerankResult, llm.Usage, error) {
	f.calls.Add(1)
	var out []llm.RerankResult
	for i, d := range docs {
		if f.skip != "" && strings.Contains(d, f.skip) {
			continue
		}
		out = append(out, llm.RerankResult{Index: i, Score: f.score(d)})
	}
	return out, llm.Usage{InputTokens: 30}, nil
}

var passageRe = regexp.MustCompile(`(?s)<passage i="(\d+)">\n(.*?)\n</passage>`)

// judgeBy answers a judge request, rating each passage with rate.
func judgeBy(rate func(text string) int) func(req llm.Request) (string, error) {
	return func(req llm.Request) (string, error) {
		var parts []string
		for _, m := range passageRe.FindAllStringSubmatch(req.Messages[0].Content, -1) {
			parts = append(parts, fmt.Sprintf(`{"i":%s,"s":%d}`, m[1], rate(m[2])))
		}
		return "[" + strings.Join(parts, ",") + "]", nil
	}
}

// rerankLibrary makes a word-search library with six documents about delivery.
// The first pass ranks "много доставки" documents first; the one with the
// answer ("секрет") ranks last.
func rerankLibrary(t *testing.T, e *env, rr *RerankSettings) *Library {
	t.Helper()
	ctx := context.Background()
	set := DefaultSearch
	set.TopK, set.MinScore, set.Rerank = 3, 0, rr
	lib, err := e.s.CreateLibrary(ctx, e.orbit, "owner", LibraryInput{Name: "R", Search: &set})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 5; i++ {
		e.upload(t, lib.ID, fmt.Sprintf("noise%d.txt", i), fmt.Sprintf("Доставка доставка доставка, номер %d. Курьер приезжает.", i))
	}
	e.upload(t, lib.ID, "answer.txt", "Секрет: доставка в выходные стоит 500 рублей, а в остальном у нас много разных правил и условий работы магазина.")
	e.wait(t, lib.ID)
	return lib
}

func names(hits []Hit) []string {
	out := make([]string, len(hits))
	for i, h := range hits {
		out[i] = h.DocumentName
	}
	return out
}

func TestRerankWithJudge(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	chat := &judgeChat{answer: judgeBy(func(text string) int {
		if strings.Contains(text, "Секрет") {
			return 9
		}
		n, _ := strconv.Atoi(regexp.MustCompile(`номер (\d)`).FindStringSubmatch(text)[1])
		return 1 + n // noise4 > noise3 > …
	})}
	e.models.chat = chat
	lib := rerankLibrary(t, e, &RerankSettings{Mode: RerankLLM, CredentialID: e.cred, Model: "judge"})
	if lib.Search.Rerank == nil || lib.Search.Rerank.Candidates != DefaultRerankCandidates {
		t.Fatalf("rerank settings %+v", lib.Search.Rerank)
	}

	// Without reranking (query override) the answer is not in the top 3.
	off := false
	first, err := e.s.Search(ctx, e.orbit, "viewer", []string{lib.ID}, Query{Text: "доставка", Rerank: &off})
	if err != nil {
		t.Fatal(err)
	}
	if len(first.Hits) != 3 || first.Hits[0].Rerank != nil || chat.calls.Load() != 0 {
		t.Fatalf("first pass: %v", names(first.Hits))
	}
	for _, h := range first.Hits {
		if h.DocumentName == "answer.txt" {
			t.Fatalf("answer already in the first pass top 3: %v", names(first.Hits))
		}
	}

	res, err := e.s.Search(ctx, e.orbit, "viewer", []string{lib.ID}, Query{Text: "доставка"})
	if err != nil {
		t.Fatal(err)
	}
	if got := names(res.Hits); len(got) != 3 || got[0] != "answer.txt" || got[1] != "noise4.txt" || got[2] != "noise3.txt" {
		t.Fatalf("reranked order %v", got)
	}
	top := res.Hits[0]
	if top.Rerank == nil || *top.Rerank != 0.9 || top.Score != 0.9 || top.FirstRank != 6 || top.FirstScore <= 0 {
		t.Fatalf("top hit %+v", top)
	}
	if res.Partial || res.RerankError != "" || res.Tokens != 120 || chat.calls.Load() != 1 {
		t.Fatalf("result %+v, calls %d", res, chat.calls.Load())
	}
	if e.models.usage.InputTokens != 100 || e.models.usage.OutputTokens != 20 {
		t.Fatalf("charged %+v", e.models.usage)
	}

	// The rerank minimum drops weak hits even below top_k.
	set := lib.Search
	set.Rerank = &RerankSettings{Mode: RerankLLM, CredentialID: e.cred, Model: "judge", MinScore: 0.5}
	if _, err := e.s.UpdateLibrary(ctx, e.orbit, lib.ID, "owner", LibraryInput{Name: lib.Name, Search: &set}); err != nil {
		t.Fatal(err)
	}
	res, _ = e.s.Search(ctx, e.orbit, "viewer", []string{lib.ID}, Query{Text: "доставка"})
	if got := names(res.Hits); len(got) != 2 || got[0] != "answer.txt" || got[1] != "noise4.txt" {
		t.Fatalf("min score: %v", got)
	}

	// Extra prose and code fences around the JSON, and missing items, are fine.
	chat.answer = func(req llm.Request) (string, error) {
		i := strings.Index(req.Messages[0].Content, "Секрет")
		n := strings.Count(req.Messages[0].Content[:i], "<passage ")
		return fmt.Sprintf("Вот оценки:\n```json\n[{\"i\": %d, \"s\": 10}]\n```\nГотово.", n-1), nil
	}
	res, _ = e.s.Search(ctx, e.orbit, "viewer", []string{lib.ID}, Query{Text: "доставка"})
	if got := names(res.Hits); len(got) != 1 || got[0] != "answer.txt" || res.Partial {
		t.Fatalf("missing items keep the lowest score: %v %+v", got, res)
	}
}

func TestRerankFallsBack(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	chat := &judgeChat{}
	e.models.chat = chat
	lib := rerankLibrary(t, e, &RerankSettings{Mode: RerankLLM, CredentialID: e.cred, Model: "judge", Candidates: 10})
	off := false
	first, _ := e.s.Search(ctx, e.orbit, "viewer", []string{lib.ID}, Query{Text: "доставка", Rerank: &off})

	check := func(name, code string) {
		t.Helper()
		res, err := e.s.Search(ctx, e.orbit, "viewer", []string{lib.ID}, Query{Text: "доставка"})
		if err != nil {
			t.Fatalf("%s: search failed: %v", name, err)
		}
		if !res.Partial || res.RerankError != code {
			t.Fatalf("%s: partial %v code %q", name, res.Partial, res.RerankError)
		}
		if strings.Join(names(res.Hits), ",") != strings.Join(names(first.Hits), ",") || res.Hits[0].Rerank != nil {
			t.Fatalf("%s: not the first-pass order: %v vs %v", name, names(res.Hits), names(first.Hits))
		}
	}

	chat.answer = func(llm.Request) (string, error) {
		return "", &llm.ProviderError{Status: 500, Message: "overloaded"}
	}
	check("provider error", "provider_error")
	chat.answer = func(llm.Request) (string, error) {
		return "", &llm.ProviderError{Status: 401, Message: "bad key"}
	}
	check("bad key", "provider_key_invalid")
	chat.answer = func(llm.Request) (string, error) { return "I think the second one is best.", nil }
	check("unreadable", "bad_response")

	calls := chat.calls.Load()
	e.models.over = true
	check("budget", "spend_limit")
	if chat.calls.Load() != calls {
		t.Fatal("the judge was called over the spend limit")
	}
	e.models.over = false

	old := rerankTimeout
	rerankTimeout = 50 * time.Millisecond
	t.Cleanup(func() { rerankTimeout = old })
	chat.block = true
	start := time.Now()
	check("timeout", "timeout")
	if time.Since(start) > 5*time.Second {
		t.Fatal("timeout not respected")
	}
	chat.block = false

	// A provider without a rerank endpoint in model mode.
	set := lib.Search
	set.Rerank = &RerankSettings{Mode: RerankModel, CredentialID: e.cred, Model: "rerank-2"}
	if _, err := e.s.UpdateLibrary(ctx, e.orbit, lib.ID, "owner", LibraryInput{Name: lib.Name, Search: &set}); err != nil {
		t.Fatal(err)
	}
	check("no rerank endpoint", "provider_no_rerank")

	// A missing provider key.
	e.models.chat = nil
	check("no provider", "provider_unreachable")
}

func TestRerankModel(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	rk := &fakeReranker{score: func(d string) float64 {
		if strings.Contains(d, "Секрет") {
			return 0.97
		}
		if strings.Contains(d, "номер 2") {
			return 0.5
		}
		return 0.1
	}, skip: "номер 0"}
	e.models.chat = rk
	lib := rerankLibrary(t, e, &RerankSettings{Mode: RerankModel, CredentialID: e.cred, Model: "jina-reranker-v2-base-multilingual", Candidates: 5})
	res, err := e.s.Search(ctx, e.orbit, "viewer", []string{lib.ID}, Query{Text: "доставка"})
	if err != nil {
		t.Fatal(err)
	}
	// Only 5 candidates are reranked: the answer, 6th in the first pass, is not among them.
	if got := names(res.Hits); len(got) != 3 || got[0] != "noise2.txt" || res.Tokens != 30 {
		t.Fatalf("reranked %v tokens %d", got, res.Tokens)
	}
	for _, h := range res.Hits {
		if h.DocumentName == "noise0.txt" && *h.Rerank != 0 {
			t.Fatalf("a document the reranker left out scored %v", *h.Rerank)
		}
	}

	set := lib.Search
	set.Rerank.Candidates = 20
	if _, err := e.s.UpdateLibrary(ctx, e.orbit, lib.ID, "owner", LibraryInput{Name: lib.Name, Search: &set}); err != nil {
		t.Fatal(err)
	}
	res, _ = e.s.Search(ctx, e.orbit, "viewer", []string{lib.ID}, Query{Text: "доставка"})
	if got := names(res.Hits); got[0] != "answer.txt" || res.Hits[0].FirstRank != 6 {
		t.Fatalf("20 candidates: %v %+v", got, res.Hits[0])
	}
	// A search object without rerank replaces the old one whole: rerank is off.
	plain := lib.Search
	plain.Rerank = nil
	l2, err := e.s.UpdateLibrary(ctx, e.orbit, lib.ID, "owner", LibraryInput{Name: lib.Name, Search: &plain})
	if err != nil || l2.Search.Rerank.On() {
		t.Fatalf("rerank kept on a save without it: %+v %v", l2.Search.Rerank, err)
	}
	// No search object at all leaves the settings alone.
	plain.Rerank = &RerankSettings{Mode: RerankModel, CredentialID: lib.Search.Rerank.CredentialID, Model: lib.Search.Rerank.Model}
	if _, err = e.s.UpdateLibrary(ctx, e.orbit, lib.ID, "owner", LibraryInput{Name: lib.Name, Search: &plain}); err != nil {
		t.Fatal(err)
	}
	l2, err = e.s.UpdateLibrary(ctx, e.orbit, lib.ID, "owner", LibraryInput{Name: lib.Name})
	if err != nil || !l2.Search.Rerank.On() {
		t.Fatalf("rerank lost on a save without search: %+v %v", l2.Search.Rerank, err)
	}
	plain.Rerank = &RerankSettings{Mode: RerankOff}
	l2, _ = e.s.UpdateLibrary(ctx, e.orbit, lib.ID, "owner", LibraryInput{Name: lib.Name, Search: &plain})
	if l2.Search.Rerank.On() {
		t.Fatalf("rerank still on: %+v", l2.Search.Rerank)
	}
}

func TestRerankSettingsValidation(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	e.db.W.Exec(`INSERT INTO orbits(id, name, created_at) VALUES ('o2', 'Other', 0)`)
	e.db.W.Exec(`INSERT INTO provider_credentials(id, orbit_id, kind, name, created_by, created_at) VALUES ('c2', 'o2', 'openai', 'X', 'u', 0)`)
	for _, tc := range []struct {
		rr    RerankSettings
		field string
	}{
		{RerankSettings{Mode: "magic", CredentialID: "c1", Model: "m"}, "rerank.mode"},
		{RerankSettings{Mode: RerankModel, Model: "m"}, "rerank.credential_id"},
		{RerankSettings{Mode: RerankLLM, CredentialID: "c1"}, "rerank.model"},
		{RerankSettings{Mode: RerankLLM, CredentialID: "c2", Model: "m"}, "rerank.credential_id"},
		{RerankSettings{Mode: RerankLLM, CredentialID: "c1", Model: "m", Candidates: 80}, "rerank.candidates"},
		{RerankSettings{Mode: RerankLLM, CredentialID: "c1", Model: "m", MinScore: 2}, "rerank.min_score"},
	} {
		set := DefaultSearch
		set.Rerank = &tc.rr
		_, err := e.s.CreateLibrary(ctx, e.orbit, "owner", LibraryInput{Name: "X", Search: &set})
		var ve *identity.ValidationError
		if !errors.As(err, &ve) || ve.Field != tc.field {
			t.Fatalf("%+v: %v", tc.rr, err)
		}
	}
	// Off needs nothing.
	set := DefaultSearch
	set.Rerank = &RerankSettings{Mode: RerankOff}
	if _, err := e.s.CreateLibrary(ctx, e.orbit, "owner", LibraryInput{Name: "X", Search: &set}); err != nil {
		t.Fatal(err)
	}
}

func TestParseRatings(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want map[int]float64
	}{
		{`[{"i":0,"s":7},{"i":1,"s":2}]`, map[int]float64{0: 7, 1: 2}},
		{"Sure!\n```json\n[{\"i\": 0, \"s\": 7.5}]\n```", map[int]float64{0: 7.5}},
		{`{"i":"2","s":"9"} and {"i":3,"s":1}`, map[int]float64{2: 9, 3: 1}},
		{`[{"i":0,"s":7},{"i":0,"s":1}]`, map[int]float64{0: 7}},
		{`[1, 2]`, nil},
		{`no idea`, nil},
	} {
		got, ok := parseRatings(tc.in)
		if ok != (tc.want != nil) || len(got) != len(tc.want) {
			t.Fatalf("%q: %v %v", tc.in, got, ok)
		}
		for k, v := range tc.want {
			if got[k] != v {
				t.Fatalf("%q: %v", tc.in, got)
			}
		}
	}
}
