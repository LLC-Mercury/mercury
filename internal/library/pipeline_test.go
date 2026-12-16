package library

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"mercury/internal/identity"
	"mercury/internal/library/extract"
	"mercury/internal/llm"
)

const pipeText = "Доставка заказов.   Курьер привозит заказ за два дня.\n\n\n\nПишите на help@shop.ru или смотрите https://shop.ru/help/delivery подробнее.\n\n" +
	"Возврат тов-\nара возможен 14 дней. Нужен чек и упаковка товара, иначе деньги не вернут.\n\n" +
	"## Парковка\n\nАвтомобили клиентов можно оставить на подземной парковке бесплатно, пока вы делаете покупки."

func pipeDoc(texts ...string) *extract.Doc {
	d := &extract.Doc{}
	for i, t := range texts {
		d.Pages = append(d.Pages, extract.Page{Number: i + 1, Text: t})
	}
	return d
}

func contents(rows []passageRow) []string {
	out := make([]string, len(rows))
	for i, r := range rows {
		out[i] = r.Content
	}
	return out
}

// The default pipeline must cut a document exactly as the fixed code did.
func TestDefaultPipelineEqualsOldBehaviour(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	cases := map[string]ChunkSettings{
		"plain":           {Mode: ModePlain, MaxTokens: 60, Overlap: 10},
		"links removed":   {Mode: ModePlain, MaxTokens: 60, Overlap: 10, RemoveLinks: true},
		"separator":       {Mode: ModePlain, MaxTokens: 80, Separator: "\n\n"},
		"parent child":    {Mode: ModeParentChild, MaxTokens: 60, Overlap: 10, Parent: ParentSettings{By: "paragraph", MaxTokens: 300}},
		"parent separate": {Mode: ModeParentChild, MaxTokens: 60, RemoveLinks: true, Parent: ParentSettings{By: "whole", MaxTokens: 600}},
	}
	for name, set := range cases {
		t.Run(name, func(t *testing.T) {
			lib := &Library{ID: "l", Chunks: set.normalized()}
			lib.orbitID = e.orbit
			pipe := &Pipeline{Default: true, Steps: DefaultSteps(lib.Chunks)}
			out, err := e.s.chunkWith(ctx, chunkRun{orbitID: e.orbit, lib: lib, pipe: pipe}, pipeDoc(pipeText, "Вторая страница. Ещё текст для проверки."))
			if err != nil {
				t.Fatal(err)
			}
			doc := pipeDoc(pipeText, "Вторая страница. Ещё текст для проверки.")
			var want []passageRow
			var wantParents []Chunk
			if lib.Chunks.Mode == ModeParentChild {
				wantParents, want = parentRows(SplitParents(doc, lib.Chunks))
			} else {
				for _, c := range Split(doc, lib.Chunks) {
					want = append(want, passageRow{Chunk: c, hash: hashText(c.Content)})
				}
			}
			if len(want) == 0 {
				t.Fatal("test text gives no passages")
			}
			if !reflect.DeepEqual(contents(out.rows), contents(want)) {
				t.Fatalf("passages differ:\n got %q\nwant %q", contents(out.rows), contents(want))
			}
			for i := range want {
				if out.rows[i].Page != want[i].Page || out.rows[i].Tokens != want[i].Tokens || out.rows[i].parent != want[i].parent {
					t.Fatalf("passage %d differs: %+v vs %+v", i, out.rows[i], want[i])
				}
			}
			if !reflect.DeepEqual(out.parents, wantParents) {
				t.Fatalf("parents differ")
			}
		})
	}
}

func TestPipelineCleanStep(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	run := func(c CleanStep, text string) string {
		lib := &Library{ID: "l", Chunks: DefaultChunks}
		steps := DefaultSteps(DefaultChunks)
		steps[1].Clean = &c
		out, err := e.s.chunkWith(ctx, chunkRun{orbitID: e.orbit, lib: lib, pipe: &Pipeline{Steps: steps}}, pipeDoc(text))
		if err != nil {
			t.Fatal(err)
		}
		return strings.Join(contents(out.rows), "|")
	}
	text := "Пишите  на  help@shop.ru или   смотрите https://shop.ru/x тут.\n\n\n\nКонец    текста."
	if got := run(CleanStep{StripWhitespace: true}, text); got != "Пишите на help@shop.ru или смотрите https://shop.ru/x тут.\n\nКонец текста." {
		t.Errorf("whitespace: %q", got)
	}
	if got := run(CleanStep{StripWhitespace: true, StripURLs: true}, text); strings.Contains(got, "https") || !strings.Contains(got, "help@shop.ru") {
		t.Errorf("urls only: %q", got)
	}
	if got := run(CleanStep{StripWhitespace: true, StripEmails: true}, text); strings.Contains(got, "help@") || !strings.Contains(got, "https://shop.ru/x") {
		t.Errorf("emails only: %q", got)
	}
	if got := run(CleanStep{}, "Много    пробелов   тут."); !strings.Contains(got, "Много    пробелов") {
		t.Errorf("whitespace kept when off: %q", got)
	}
	got := run(CleanStep{StripWhitespace: true, Rules: []ReplaceRule{{Pattern: `№\s*\d+`, Replace: "[номер]"}, {Pattern: `(?i)конец`, Replace: "финал"}}}, text+" Заказ № 4521.")
	if !strings.Contains(got, "Заказ [номер].") || !strings.Contains(got, "финал текста") {
		t.Errorf("rules: %q", got)
	}
	// a disabled clean step still keeps line endings and control characters sane
	lib := &Library{ID: "l", Chunks: DefaultChunks}
	steps := DefaultSteps(DefaultChunks)
	steps[1].Enabled = false
	out, err := e.s.chunkWith(ctx, chunkRun{orbitID: e.orbit, lib: lib, pipe: &Pipeline{Steps: steps}}, pipeDoc("Строка один.\r\nСтрока\x00 два   тут."))
	if err != nil || strings.Contains(out.rows[0].Content, "\r") || strings.Contains(out.rows[0].Content, "\x00") || !strings.Contains(out.rows[0].Content, "два   тут") {
		t.Errorf("disabled clean: %v %+v", err, out)
	}
}

func TestPipelineSplitStep(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	long := strings.Repeat("Это предложение для проверки нарезки на куски. ", 60)
	steps := DefaultSteps(DefaultChunks)
	steps[2].Split = &SplitStep{Mode: SplitGeneral, MaxTokens: 100, Overlap: 0}
	lib := &Library{ID: "l", Chunks: DefaultChunks}
	out, err := e.s.chunkWith(ctx, chunkRun{orbitID: e.orbit, lib: lib, pipe: &Pipeline{Steps: steps}}, pipeDoc(long))
	if err != nil {
		t.Fatal(err)
	}
	if len(out.rows) < 5 {
		t.Fatalf("small chunks expected, got %d", len(out.rows))
	}
	for _, r := range out.rows {
		if r.Tokens > 100 {
			t.Fatalf("passage of %d tokens over the limit", r.Tokens)
		}
	}
	steps[2].Split = &SplitStep{Mode: SplitParentChild, MaxTokens: 100, Parent: ParentSettings{By: "whole", MaxTokens: 600}}
	out, err = e.s.chunkWith(ctx, chunkRun{orbitID: e.orbit, lib: lib, pipe: &Pipeline{Steps: steps}}, pipeDoc(long))
	if err != nil || len(out.parents) == 0 || len(out.rows) <= len(out.parents) || out.rows[0].parent != 1 {
		t.Fatalf("parent-child: %v parents %d rows %d", err, len(out.parents), len(out.rows))
	}
	// the separator cuts first
	steps[2].Split = &SplitStep{Mode: SplitGeneral, MaxTokens: 400, Separator: "###"}
	out, err = e.s.chunkWith(ctx, chunkRun{orbitID: e.orbit, lib: lib, pipe: &Pipeline{Steps: steps}}, pipeDoc("Первая часть текста.###Вторая часть текста.###Третья часть текста."))
	if err != nil || len(out.rows) != 3 {
		t.Fatalf("separator: %v %q", err, contents(out.rows))
	}
}

func TestPipelineMetadataStep(t *testing.T) {
	e := setup(t)
	steps := DefaultSteps(DefaultChunks)
	steps[4] = PipelineStep{Type: StepMetadata, Enabled: true, Meta: []MetaPair{{Key: "team", Value: "support"}, {Key: "lang", Value: "ru"}}}
	lib := &Library{ID: "l", Chunks: DefaultChunks}
	out, err := e.s.chunkWith(context.Background(), chunkRun{orbitID: e.orbit, lib: lib, pipe: &Pipeline{Steps: steps}}, pipeDoc(pipeText))
	if err != nil || len(out.rows) == 0 {
		t.Fatal(err)
	}
	for _, r := range out.rows {
		if r.meta["team"] != "support" || r.meta["lang"] != "ru" {
			t.Fatalf("metadata missing: %v", r.meta)
		}
	}
	steps[4].Enabled = false
	out, _ = e.s.chunkWith(context.Background(), chunkRun{orbitID: e.orbit, lib: lib, pipe: &Pipeline{Steps: steps}}, pipeDoc(pipeText))
	if out.rows[0].meta != nil {
		t.Fatalf("a disabled step added metadata: %v", out.rows[0].meta)
	}
}

// summaryChat answers every passage with "Кратко: <first word>".
type summaryChat struct {
	fakeChat
	calls2 atomic.Int64
}

func (f *summaryChat) Chat(_ context.Context, req llm.Request, on func(string) error) (llm.Reply, error) {
	f.calls2.Add(1)
	prompt := req.Messages[0].Content
	passage := prompt[strings.Index(prompt, `"""`)+4:]
	first, _, _ := strings.Cut(strings.TrimSpace(passage), " ")
	return llm.Reply{Usage: llm.Usage{InputTokens: 50, OutputTokens: 10}}, on("Кратко: " + first)
}

func TestPipelineModelSteps(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	chat := &summaryChat{}
	e.models.chat = chat
	lib, err := e.s.CreateLibrary(ctx, e.orbit, "owner", LibraryInput{Name: "P", CredentialID: e.cred, EmbeddingModel: "emb"})
	if err != nil {
		t.Fatal(err)
	}
	steps := DefaultSteps(lib.Chunks)
	steps[2].Split = &SplitStep{Mode: SplitGeneral, MaxTokens: 60}
	steps[3] = PipelineStep{Type: StepLLM, Enabled: true, LLM: &LLMStep{Task: TaskSummary, CredentialID: e.cred, Model: "chat", Language: "ru"}}
	steps[4] = PipelineStep{Type: StepMetadata, Enabled: true, Meta: []MetaPair{{Key: "team", Value: "support"}}}
	if _, err := e.s.SavePipeline(ctx, e.orbit, lib.ID, "owner", steps); err != nil {
		t.Fatal(err)
	}
	d := e.upload(t, lib.ID, "help.md", pipeText)
	e.wait(t, lib.ID)
	res, err := e.s.Search(ctx, e.orbit, "viewer", []string{lib.ID}, Query{Text: "доставка курьер"})
	if err != nil || len(res.Hits) == 0 {
		t.Fatalf("search: %v %+v", err, res)
	}
	h := res.Hits[0]
	if h.Metadata["team"] != "support" || !strings.HasPrefix(h.Metadata["summary"].(string), "Кратко: ") {
		t.Fatalf("hit metadata: %v", h.Metadata)
	}
	got, _ := e.s.GetDocument(ctx, e.orbit, lib.ID, d.ID, "viewer")
	if got.PipelineVersion != 1 || got.Status != "ready" {
		t.Fatalf("document: version %d status %s %s", got.PipelineVersion, got.Status, got.Error)
	}
	if chat.calls2.Load() == 0 || e.models.usage.InputTokens == 0 {
		t.Fatalf("the model step was not called or charged")
	}

	// A question-answer step in a pipeline works as the Q&A mode did.
	qa := &fakeChat{}
	e.models.chat = qa
	steps[3] = PipelineStep{Type: StepLLM, Enabled: true, LLM: &LLMStep{Task: TaskQA, CredentialID: e.cred, Model: "chat", Language: "ru", PerChunk: 3}}
	steps[4].Enabled = false
	if _, err := e.s.SavePipeline(ctx, e.orbit, lib.ID, "owner", steps); err != nil {
		t.Fatal(err)
	}
	if n, err := e.s.ReprocessPipeline(ctx, e.orbit, lib.ID, "owner"); err != nil || n != 1 {
		t.Fatalf("reprocess: %d %v", n, err)
	}
	e.wait(t, lib.ID)
	if qa.calls.Load() == 0 {
		t.Fatal("no question-answer calls")
	}
	got, _ = e.s.GetDocument(ctx, e.orbit, lib.ID, d.ID, "viewer")
	if got.PipelineVersion != 2 || got.Status != "ready" {
		t.Fatalf("after qa: version %d %s %s", got.PipelineVersion, got.Status, got.Error)
	}
	parents, total, err := e.s.ListParents(ctx, e.orbit, lib.ID, d.ID, "viewer", 0, 20)
	if err != nil || total == 0 || !strings.HasPrefix(parents[0].Content, "Вопрос:") {
		t.Fatalf("qa parents: %v %d %+v", err, total, parents)
	}
	// the library settings page sees the same cutting settings
	l, _ := e.s.GetLibrary(ctx, e.orbit, lib.ID, "owner")
	if l.Chunks.Mode != ModeQA || l.Chunks.QA.Model != "chat" {
		t.Fatalf("library chunks not mirrored: %+v", l.Chunks)
	}
}

func TestPipelineSaveReprocessAndVersions(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	lib, _ := e.s.CreateLibrary(ctx, e.orbit, "owner", LibraryInput{Name: "P", CredentialID: e.cred, EmbeddingModel: "emb"})
	d := e.upload(t, lib.ID, "a.md", pipeText)
	e.upload(t, lib.ID, "b.md", delivery)
	e.wait(t, lib.ID)

	p, err := e.s.GetPipeline(ctx, e.orbit, lib.ID, "viewer")
	if err != nil || !p.Default || p.Version != 0 || len(p.Steps) != 6 || p.Outdated != 0 {
		t.Fatalf("default pipeline: %v %+v", err, p)
	}
	if p.Steps[5].Type != StepEmbed || p.Steps[5].Info == nil || p.Steps[5].Info.Model != "emb" {
		t.Fatalf("embed step: %+v", p.Steps[5])
	}
	got, _ := e.s.GetDocument(ctx, e.orbit, lib.ID, d.ID, "viewer")
	if got.PipelineVersion != 0 {
		t.Fatalf("a document made by the default pipeline has version %d", got.PipelineVersion)
	}

	steps := p.Steps
	for i := range steps {
		steps[i].Info = nil
	}
	steps[4] = PipelineStep{Type: StepMetadata, Enabled: true, Meta: []MetaPair{{Key: "kind", Value: "faq"}}}
	if _, err := e.s.SavePipeline(ctx, e.orbit, lib.ID, "viewer", steps); !errors.Is(err, identity.ErrForbidden) {
		t.Fatalf("viewer save: %v", err)
	}
	saved, err := e.s.SavePipeline(ctx, e.orbit, lib.ID, "owner", steps)
	if err != nil || saved.Version != 1 || saved.Default || saved.Outdated != 2 {
		t.Fatalf("save: %v %+v", err, saved)
	}
	again, err := e.s.SavePipeline(ctx, e.orbit, lib.ID, "owner", saved.Steps)
	if err != nil || again.Version != 2 {
		t.Fatalf("second save: %v %+v", err, again)
	}
	// documents keep their passages until reprocessed
	if got, _ := e.s.GetDocument(ctx, e.orbit, lib.ID, d.ID, "viewer"); got.PipelineVersion != 0 || got.Status != "ready" {
		t.Fatalf("save changed a document: %+v", got)
	}
	if _, err := e.s.ReprocessPipeline(ctx, e.orbit, lib.ID, "viewer"); !errors.Is(err, identity.ErrForbidden) {
		t.Fatalf("viewer reprocess: %v", err)
	}
	if n, err := e.s.ReprocessPipeline(ctx, e.orbit, lib.ID, "owner"); err != nil || n != 2 {
		t.Fatalf("reprocess: %d %v", n, err)
	}
	for _, doc := range e.wait(t, lib.ID) {
		if doc.PipelineVersion != 2 || doc.Status != "ready" {
			t.Fatalf("after reprocess: %+v", doc)
		}
	}
	if p, _ := e.s.GetPipeline(ctx, e.orbit, lib.ID, "viewer"); p.Outdated != 0 || p.Version != 2 {
		t.Fatalf("after reprocess: %+v", p)
	}
	res, _ := e.s.Search(ctx, e.orbit, "viewer", []string{lib.ID}, Query{Text: "доставка"})
	if len(res.Hits) == 0 || res.Hits[0].Metadata["kind"] != "faq" {
		t.Fatalf("reprocessed passages lack metadata: %+v", res.Hits)
	}

	// changing chunk settings on the library page follows into the pipeline
	chunks := ChunkSettings{Mode: ModePlain, MaxTokens: 123, Overlap: 5, RemoveLinks: true}
	if _, err := e.s.UpdateLibrary(ctx, e.orbit, lib.ID, "owner", LibraryInput{Name: "P", CredentialID: e.cred, EmbeddingModel: "emb", Chunks: &chunks}); err != nil {
		t.Fatal(err)
	}
	e.wait(t, lib.ID)
	p, _ = e.s.GetPipeline(ctx, e.orbit, lib.ID, "viewer")
	if p.Version != 3 || p.Steps[2].Split.MaxTokens != 123 || !p.Steps[1].Clean.StripURLs || p.Steps[4].Meta[0].Key != "kind" {
		t.Fatalf("pipeline did not follow the library settings: %+v / %+v", p.Steps[2].Split, p.Steps[4])
	}
}

func TestPipelineValidation(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	lib, _ := e.s.CreateLibrary(ctx, e.orbit, "owner", LibraryInput{Name: "P", CredentialID: e.cred, EmbeddingModel: "emb"})
	base := func() []PipelineStep { return DefaultSteps(DefaultChunks) }
	bad := map[string]func(s []PipelineStep) []PipelineStep{
		"empty":              func(s []PipelineStep) []PipelineStep { return nil },
		"embed first":        func(s []PipelineStep) []PipelineStep { s[0], s[5] = s[5], s[0]; return s },
		"split before clean": func(s []PipelineStep) []PipelineStep { s[1], s[2] = s[2], s[1]; return s },
		"duplicate":          func(s []PipelineStep) []PipelineStep { return append(s[:5], s[1], s[5]) },
		"no split":           func(s []PipelineStep) []PipelineStep { return append(s[:2], s[3:]...) },
		"unknown step":       func(s []PipelineStep) []PipelineStep { s[4].Type = "ocr"; return s },
		"bad regex":          func(s []PipelineStep) []PipelineStep { s[1].Clean.Rules = []ReplaceRule{{Pattern: "("}}; return s },
		"bad split mode":     func(s []PipelineStep) []PipelineStep { s[2].Split.Mode = "magic"; return s },
		"llm no model":       func(s []PipelineStep) []PipelineStep { s[3].Enabled = true; return s },
		"llm no provider": func(s []PipelineStep) []PipelineStep {
			s[3] = PipelineStep{Type: StepLLM, Enabled: true, LLM: &LLMStep{Task: TaskSummary, CredentialID: "nope", Model: "m"}}
			return s
		},
		"qa with parent-child": func(s []PipelineStep) []PipelineStep {
			s[2].Split = &SplitStep{Mode: SplitParentChild, MaxTokens: 100}
			s[3] = PipelineStep{Type: StepLLM, Enabled: true, LLM: &LLMStep{Task: TaskQA, CredentialID: "c1", Model: "m"}}
			return s
		},
		"bad meta key": func(s []PipelineStep) []PipelineStep { s[4].Meta = []MetaPair{{Key: "Bad Key", Value: "x"}}; return s },
		"dup meta key": func(s []PipelineStep) []PipelineStep {
			s[4].Meta = []MetaPair{{Key: "a", Value: "x"}, {Key: "a", Value: "y"}}
			return s
		},
	}
	for name, mod := range bad {
		if _, err := e.s.SavePipeline(ctx, e.orbit, lib.ID, "owner", mod(base())); err == nil {
			t.Errorf("%s: saved", name)
		} else {
			var ve *identity.ValidationError
			if !errors.As(err, &ve) {
				t.Errorf("%s: %v is not a validation error", name, err)
			}
		}
	}
	// llm and metadata may trade places
	s := base()
	s[3], s[4] = s[4], s[3]
	if _, err := e.s.SavePipeline(ctx, e.orbit, lib.ID, "owner", s); err != nil {
		t.Errorf("swapped model and metadata steps: %v", err)
	}
	if p, _ := e.s.GetPipeline(ctx, e.orbit, lib.ID, "viewer"); p.Version != 1 {
		t.Errorf("failed saves left versions behind: %d", p.Version)
	}
}

func TestPipelinePreview(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	chat := &summaryChat{}
	e.models.chat = chat
	lib, _ := e.s.CreateLibrary(ctx, e.orbit, "owner", LibraryInput{Name: "P", CredentialID: e.cred, EmbeddingModel: "emb"})
	var scanned []FileInfo
	e.s.SetFileGuard(func(_ context.Context, f FileInfo) error { scanned = append(scanned, f); return nil })
	d := e.upload(t, lib.ID, "a.md", pipeText)
	e.wait(t, lib.ID)
	scanned = nil
	embedCalls := e.models.emb.calls.Load()
	before, _ := e.s.GetLibrary(ctx, e.orbit, lib.ID, "viewer")

	steps := DefaultSteps(DefaultChunks)
	steps[1].Clean.StripEmails, steps[1].Clean.StripURLs = true, true
	steps[2].Split = &SplitStep{Mode: SplitGeneral, MaxTokens: 50}
	steps[3] = PipelineStep{Type: StepLLM, Enabled: true, LLM: &LLMStep{Task: TaskSummary, CredentialID: e.cred, Model: "chat"}}
	steps[4] = PipelineStep{Type: StepMetadata, Enabled: true, Meta: []MetaPair{{Key: "team", Value: "support"}}}

	// an uploaded sample
	long := strings.Repeat("Курьер привозит заказ за два дня по Москве. Пишите help@shop.ru. ", 30)
	pv, err := e.s.PreviewPipeline(ctx, e.orbit, lib.ID, "viewer", PreviewInput{Name: "sample.txt", Data: strings.NewReader(long), Steps: steps})
	if err != nil {
		t.Fatal(err)
	}
	if len(scanned) != 1 || scanned[0].Source != "pipeline_preview" || scanned[0].Name != "sample.txt" {
		t.Fatalf("the sample was not scanned: %+v", scanned)
	}
	if pv.Total < 5 || len(pv.Chunks) == 0 || strings.Contains(pv.Chunks[0].Content, "help@shop.ru") {
		t.Fatalf("preview chunks: total %d first %+v", pv.Total, pv.Chunks)
	}
	if pv.Chunks[0].Metadata["team"] != "support" || pv.Chunks[0].Metadata["summary"] == nil {
		t.Fatalf("first chunk metadata: %v", pv.Chunks[0].Metadata)
	}
	if !pv.ModelLimited || pv.Chunks[previewModelChunks].Metadata["summary"] != nil || pv.Chunks[previewModelChunks].Metadata["team"] != "support" {
		t.Fatalf("model step should run on the first %d passages only: %+v", previewModelChunks, pv.Chunks[previewModelChunks])
	}
	if got := chat.calls2.Load(); got != previewModelChunks {
		t.Fatalf("%d model calls in a preview", got)
	}
	if len(pv.Steps) != 6 || pv.Steps[5].Type != StepEmbed || pv.Steps[5].Enabled {
		t.Fatalf("step stats: %+v", pv.Steps)
	}

	// an existing document, saved pipeline
	pv, err = e.s.PreviewPipeline(ctx, e.orbit, lib.ID, "viewer", PreviewInput{DocumentID: d.ID})
	if err != nil || pv.Total == 0 {
		t.Fatalf("document preview: %v %+v", err, pv)
	}

	// rejections
	if _, err := e.s.PreviewPipeline(ctx, e.orbit, lib.ID, "viewer", PreviewInput{Name: "a.exe", Data: strings.NewReader("x")}); err == nil {
		t.Error("an unsupported sample was accepted")
	}
	e.s.SetFileGuard(func(context.Context, FileInfo) error { return errors.New("blocked") })
	if _, err := e.s.PreviewPipeline(ctx, e.orbit, lib.ID, "viewer", PreviewInput{Name: "s.txt", Data: strings.NewReader("hello world")}); err == nil || err.Error() != "blocked" {
		t.Errorf("the scan verdict did not stop the preview: %v", err)
	}
	if _, err := e.s.PreviewPipeline(ctx, e.orbit, lib.ID, "stranger", PreviewInput{DocumentID: d.ID}); err == nil {
		t.Error("a stranger previewed")
	}

	// nothing was stored or embedded
	after, _ := e.s.GetLibrary(ctx, e.orbit, lib.ID, "viewer")
	if after.Documents != before.Documents || after.Passages != before.Passages || e.models.emb.calls.Load() != embedCalls {
		t.Fatalf("a preview stored or embedded something: %+v vs %+v", after, before)
	}
	if p, _ := e.s.GetPipeline(ctx, e.orbit, lib.ID, "viewer"); p.Version != 0 {
		t.Fatalf("a preview saved the pipeline")
	}
}
