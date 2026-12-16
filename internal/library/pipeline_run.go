package library

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"mercury/internal/identity"
	"mercury/internal/library/extract"
	"mercury/internal/llm"
)

// previewModelChunks is how many passages a preview sends to the model step:
// a preview should show what the step does, not spend a document's worth of tokens.
const previewModelChunks = 5

// StepStat says what one step did in a preview.
type StepStat struct {
	Type    string `json:"type"`
	Enabled bool   `json:"enabled"`
	// Out is what the step produced: characters after extract and clean,
	// passages after the others.
	Out int   `json:"out"`
	Ms  int64 `json:"ms"`
}

type chunkRun struct {
	orbitID string
	lib     *Library
	pipe    *Pipeline
	// d is the document being indexed; nil in a preview, which writes nothing.
	d       *Document
	preview bool
}

type chunkOut struct {
	parents []Chunk
	rows    []passageRow
	// limited is set when a preview ran the model step on the first passages only.
	limited bool
	stats   []StepStat
}

func cleanOptsOf(p *Pipeline) cleanOpts {
	st := p.step(StepClean)
	if st == nil || !st.Enabled || st.Clean == nil {
		return cleanOpts{}
	}
	o := cleanOpts{urls: st.Clean.StripURLs, emails: st.Clean.StripEmails, whitespace: st.Clean.StripWhitespace}
	for _, r := range st.Clean.Rules {
		if re, err := regexp.Compile(r.Pattern); err == nil { // checked when saved
			o.rules = append(o.rules, cleanRule{re: re, replace: r.Replace})
		}
	}
	return o
}

// chunkWith runs the pipeline's steps between extract and embed on an
// extracted document: clean, split, the model step, metadata.
func (s *Service) chunkWith(ctx context.Context, run chunkRun, doc *extract.Doc) (*chunkOut, error) {
	out := &chunkOut{}
	stat := func(typ string, enabled bool, n int, start time.Time) {
		out.stats = append(out.stats, StepStat{Type: typ, Enabled: enabled, Out: n, Ms: time.Since(start).Milliseconds()})
	}
	p := run.pipe

	t0 := time.Now()
	co := cleanOptsOf(p)
	pages := make([]extract.Page, len(doc.Pages))
	chars := 0
	for i, pg := range doc.Pages {
		pages[i] = extract.Page{Number: pg.Number, Text: cleanText(pg.Text, co)}
		chars += utf8.RuneCountInString(pg.Text)
	}
	cdoc := &extract.Doc{Pages: pages}
	cleaned := 0
	for _, pg := range pages {
		cleaned += utf8.RuneCountInString(pg.Text)
	}
	stat(StepExtract, true, chars, t0)
	cl := p.step(StepClean)
	stat(StepClean, cl != nil && cl.Enabled, cleaned, t0)

	t0 = time.Now()
	cs := p.settings()
	cs.noClean = true
	lib := run.lib
	switch cs.Mode {
	case ModeParentChild:
		out.parents, out.rows = parentRows(SplitParents(cdoc, cs))
		stat(StepSplit, true, len(out.rows), t0)
	case ModeQA:
		chunks := Split(cdoc, cs)
		if len(chunks) == 0 {
			return nil, &DocumentError{Code: "no_text"}
		}
		stat(StepSplit, true, len(chunks), t0)
		t0 = time.Now()
		withQA := *lib
		withQA.Chunks.QA = cs.QA
		var parents []Chunk
		var err error
		if run.preview {
			if len(chunks) > previewModelChunks {
				chunks, out.limited = chunks[:previewModelChunks], true
			}
			parents, err = s.previewQA(ctx, run.orbitID, &withQA, chunks)
		} else {
			parents, err = s.generateQA(ctx, run.d, &withQA, chunks)
		}
		if err != nil {
			return nil, err
		}
		out.parents, out.rows = parentRows(parents)
		stat(StepLLM, true, len(out.rows), t0)
	default:
		for _, c := range Split(cdoc, cs) {
			out.rows = append(out.rows, passageRow{Chunk: c, hash: hashText(c.Content)})
		}
		stat(StepSplit, true, len(out.rows), t0)
	}
	if len(out.rows) == 0 {
		return nil, &DocumentError{Code: "no_text"}
	}

	// The model step (summaries) and static metadata, in the pipeline's order.
	for i := range p.Steps {
		st := &p.Steps[i]
		if !st.Enabled {
			continue
		}
		t0 = time.Now()
		switch {
		case st.Type == StepLLM && st.LLM != nil && st.LLM.Task == TaskSummary:
			limit := 0
			if run.preview {
				limit = previewModelChunks
				out.limited = out.limited || len(out.rows) > limit
			}
			if err := s.summarize(ctx, run, *st.LLM, out.rows, limit); err != nil {
				return nil, err
			}
			stat(StepLLM, true, len(out.rows), t0)
		case st.Type == StepMetadata:
			for r := range out.rows {
				for _, kv := range st.Meta {
					if out.rows[r].meta == nil {
						out.rows[r].meta = map[string]any{}
					}
					out.rows[r].meta[kv.Key] = kv.Value
				}
			}
			stat(StepMetadata, true, len(out.rows), t0)
		}
	}
	return out, nil
}

func (r passageRow) metaJSON() string {
	if len(r.meta) == 0 {
		return ""
	}
	b, _ := json.Marshal(r.meta)
	return string(b)
}

// --- the model step ---

// previewQA writes pairs for a few passages without touching a document.
func (s *Service) previewQA(ctx context.Context, orbitID string, lib *Library, chunks []Chunk) ([]Chunk, error) {
	prov, err := s.models.Provider(ctx, orbitID, lib.Chunks.QA.CredentialID)
	if err != nil {
		return nil, s.qaProviderError(err)
	}
	stub := &Document{ID: "preview", orbitID: orbitID, LibraryID: lib.ID}
	var parents []Chunk
	for _, c := range chunks {
		pairs, ok, err := s.askPairs(ctx, stub, lib, prov, c.Content)
		if err != nil {
			return nil, err
		}
		if !ok {
			continue
		}
		for _, pc := range pairChunks(pairs, lib.Chunks.QA.Language) {
			pc.Page = c.Page
			pc.Children[0].Page = c.Page
			parents = append(parents, pc)
		}
	}
	if len(parents) == 0 {
		return nil, &DocumentError{Code: "provider_error", Detail: "the model wrote no question-answer pairs for these passages"}
	}
	return parents, nil
}

func summarySystemPrompt(st LLMStep) string {
	lang := "Write in the language of the passage."
	switch st.Language {
	case "ru":
		lang = "Write the summary in Russian."
	case "en":
		lang = "Write the summary in English."
	}
	return "You summarize one passage of a document for a search index. Reply with a summary of one or two sentences that " +
		"uses only facts from the passage, is complete on its own (never mention \"the passage\" or \"the text\") and has no preamble. " + lang
}

// summarize writes a summary into the metadata (key "summary") of the
// first limit rows (all when limit is 0).
func (s *Service) summarize(ctx context.Context, run chunkRun, st LLMStep, rows []passageRow, limit int) error {
	n := len(rows)
	if limit > 0 {
		n = min(n, limit)
	}
	d := run.d
	if d != nil {
		tokens := 0
		for _, r := range rows {
			tokens += r.Tokens
		}
		if err := s.setStatus(ctx, d, "generating", `, passages = ?, tokens = ?, done = 0`, len(rows), tokens); err != nil {
			return err
		}
	}
	prov, err := s.models.Provider(ctx, run.orbitID, st.CredentialID)
	if err != nil {
		return s.qaProviderError(err)
	}
	gctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var (
		mu    sync.Mutex
		first error
		done  int
		wg    sync.WaitGroup
	)
	next := make(chan int)
	for w := 0; w < min(qaWorkers, n); w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range next {
				text, err := s.askSummary(gctx, run, st, prov, rows[i].Content)
				mu.Lock()
				if err == nil && first == nil {
					if text != "" {
						if rows[i].meta == nil {
							rows[i].meta = map[string]any{}
						}
						rows[i].meta["summary"] = text
					}
					done++
					if d != nil {
						err = s.setStatus(ctx, d, "generating", `, done = ?`, done) // progress, and the pause check
					}
				}
				if err != nil && first == nil {
					first = err
					cancel()
				}
				mu.Unlock()
			}
		}()
	}
feed:
	for i := 0; i < n; i++ {
		select {
		case next <- i:
		case <-gctx.Done():
			break feed
		}
	}
	close(next)
	wg.Wait()
	if first != nil {
		return first
	}
	return ctx.Err()
}

func (s *Service) askSummary(ctx context.Context, run chunkRun, st LLMStep, prov llm.Provider, text string) (string, error) {
	if err := s.models.CheckBudget(ctx, run.orbitID); err != nil {
		return "", &DocumentError{Code: "spend_limit_reached", Detail: "the orbit's monthly spend limit is reached; summaries stopped"}
	}
	temp := 0.2
	var b strings.Builder
	cctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	reply, err := prov.Chat(cctx, llm.Request{
		Model:    st.Model,
		System:   summarySystemPrompt(st),
		Messages: []llm.Message{{Role: "user", Content: "Passage:\n\"\"\"\n" + text + "\n\"\"\""}},
		Params:   llm.Params{Temperature: &temp, MaxTokens: 300},
	}, func(t string) error {
		b.WriteString(t)
		return nil
	})
	if err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return "", s.qaProviderError(err)
	}
	if err := s.models.ChargeLibrary(context.WithoutCancel(ctx), run.orbitID, run.lib.ID, st.CredentialID, st.Model, reply.Usage); err != nil {
		s.opt.Log.Error("charge summary", "library", run.lib.ID, "err", err)
	}
	out := b.String()
	if i := strings.LastIndex(out, "</think>"); i >= 0 {
		out = out[i+len("</think>"):]
	}
	return clip(strings.Join(strings.Fields(out), " "), 500), nil
}

// --- preview ---

// PreviewInput says what a pipeline preview runs on: an existing document
// (DocumentID) or an uploaded sample (Name and Data), with the pipeline to
// try (Steps; nil means the saved one).
type PreviewInput struct {
	DocumentID string
	Name       string
	Data       io.Reader
	Steps      []PipelineStep
}

// PreviewChunk is a passage as a preview shows it.
type PreviewChunk struct {
	Page     int            `json:"page"`
	Content  string         `json:"content"`
	Tokens   int            `json:"tokens"`
	Metadata map[string]any `json:"metadata,omitempty"`
	// Parent is the larger text a passage stands for (parent-child and Q&A).
	Parent string `json:"parent,omitempty"`
}

// PipelinePreview is the result of running a pipeline without storing anything.
type PipelinePreview struct {
	Chunks []PreviewChunk `json:"chunks"`
	Total  int            `json:"total"`
	Steps  []StepStat     `json:"steps"`
	// ModelLimited tells the model step ran on the first passages only.
	ModelLimited bool `json:"model_limited,omitempty"`
}

// maxPreviewChunks is how many passages a preview returns.
const maxPreviewChunks = 50

// PreviewPipeline runs a pipeline on a sample and returns the passages with
// their metadata. Nothing is stored and nothing is embedded. Viewers may
// preview; an uploaded sample goes through the file scan first.
func (s *Service) PreviewPipeline(ctx context.Context, orbitID, libraryID, actor string, in PreviewInput) (*PipelinePreview, error) {
	if err := s.require(ctx, orbitID, actor, identity.RoleViewer); err != nil {
		return nil, err
	}
	lib, err := s.library(ctx, orbitID, libraryID)
	if err != nil {
		return nil, err
	}
	if err := requireInternal(lib); err != nil {
		return nil, err
	}
	var pipe *Pipeline
	if in.Steps != nil {
		if pipe, err = s.checkPipeline(ctx, orbitID, in.Steps); err != nil {
			return nil, err
		}
	} else if pipe, err = s.currentPipeline(ctx, lib); err != nil {
		return nil, err
	}
	var doc *extract.Doc
	switch {
	case in.DocumentID != "":
		d, err := s.document(ctx, s.db.R, orbitID, libraryID, in.DocumentID)
		if err != nil {
			return nil, err
		}
		if kind, err := s.documentKind(ctx, d.ID); err != nil {
			return nil, err
		} else if kind == kindQA {
			return nil, validation("document_id", "invalid", "an imported question-answer file has no pipeline")
		}
		if doc, err = s.extract(d); err != nil {
			return nil, err
		}
	case in.Data != nil:
		name := strings.TrimSpace(filepath.Base(strings.ReplaceAll(in.Name, `\`, "/")))
		if name == "" || name == "." || name == "/" {
			return nil, validation("file", "required", "file name is required")
		}
		if !extract.Supported(name) {
			return nil, validation("file", "unsupported", "this file type is not supported")
		}
		data, err := io.ReadAll(io.LimitReader(in.Data, s.opt.MaxUpload+1))
		if err != nil {
			return nil, err
		}
		switch {
		case len(data) == 0:
			return nil, validation("file", "empty", "file is empty")
		case int64(len(data)) > s.opt.MaxUpload:
			return nil, validation("file", "too_large", "file is too large")
		}
		if s.guard != nil {
			if err := s.guard(ctx, FileInfo{OrbitID: orbitID, Actor: actor, Name: name, Source: "pipeline_preview", Size: int64(len(data)), R: bytes.NewReader(data)}); err != nil {
				return nil, err
			}
		}
		doc, err = extract.File(name, data)
		switch {
		case errors.Is(err, extract.ErrTruncated):
		case errors.Is(err, extract.ErrUnsupported):
			return nil, &DocumentError{Code: "unsupported"}
		case err != nil && strings.Contains(err.Error(), "password"):
			return nil, &DocumentError{Code: "encrypted"}
		case err != nil:
			return nil, &DocumentError{Code: "damaged", Detail: err.Error()}
		}
	default:
		return nil, validation("file", "required", "send a sample file or the id of a document")
	}
	if len(doc.Pages) > 0 && doc.Empty == len(doc.Pages) {
		return nil, &DocumentError{Code: "no_text"}
	}
	out, err := s.chunkWith(ctx, chunkRun{orbitID: orbitID, lib: lib, pipe: pipe, preview: true}, doc)
	if err != nil {
		return nil, err
	}
	// The embed step is the last: a preview shows it as skipped.
	out.stats = append(out.stats, StepStat{Type: StepEmbed, Enabled: false})
	parents := out.parents
	res := &PipelinePreview{Chunks: []PreviewChunk{}, Total: len(out.rows), Steps: out.stats, ModelLimited: out.limited}
	for i, r := range out.rows {
		if i == maxPreviewChunks {
			break
		}
		c := PreviewChunk{Page: r.Page, Content: r.Content, Tokens: r.Tokens, Metadata: r.meta}
		if r.parent > 0 && r.parent <= len(parents) {
			c.Parent = parents[r.parent-1].Content
		}
		res.Chunks = append(res.Chunks, c)
	}
	return res, nil
}
