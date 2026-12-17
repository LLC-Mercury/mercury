package library

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"

	"mercury/internal/billing"
	"mercury/internal/identity"
	"mercury/internal/llm"
)

// kindQA marks a document imported as question-answer pairs.
const kindQA = "qa"

// qaWorkers is how many passages are sent to the chat model at once.
const qaWorkers = 3

// qaPromptVersion is part of the cache key: a new prompt writes new pairs.
const qaPromptVersion = "1"

// maxQARows bounds an imported Q&A file.
const maxQARows = 5000

type qaPair struct {
	Q string `json:"q"`
	A string `json:"a"`
}

// pairText is what the model gets for a pair: the question with its answer.
func pairText(p qaPair, lang string) string {
	if lang == "auto" || lang == "" {
		lang = guessLanguage(p.Q + " " + p.A)
	}
	if lang == "ru" {
		return "Вопрос: " + p.Q + "\nОтвет: " + p.A
	}
	return "Question: " + p.Q + "\nAnswer: " + p.A
}

// guessLanguage tells Russian from anything else by its letters.
func guessLanguage(s string) string {
	cyr, lat := 0, 0
	for _, r := range s {
		switch {
		case unicode.Is(unicode.Cyrillic, r):
			cyr++
		case unicode.IsLetter(r):
			lat++
		}
	}
	if cyr > lat {
		return "ru"
	}
	return "en"
}

// pairChunks makes one parent per pair; its only child is the question.
func pairChunks(pairs []qaPair, lang string) []Chunk {
	out := make([]Chunk, 0, len(pairs))
	for _, p := range pairs {
		text := pairText(p, lang)
		out = append(out, Chunk{Content: text, Tokens: llm.EstimateTokens(text),
			Children: []Chunk{{Content: p.Q, Tokens: llm.EstimateTokens(p.Q)}}})
	}
	return out
}

// --- generation ---

func qaKey(q QASettings) string {
	return q.CredentialID + "|" + q.Model + "|" + q.Language + "|" + strconv.Itoa(q.PerChunk) + "|v" + qaPromptVersion
}

// generateQA asks the library's chat model for question-answer pairs, a few
// passages at a time, and returns them as parents (pair) with one child
// (question) each. Pairs are cached by passage and model settings, so a
// reindex or a resumed job only pays for passages not done before.
func (s *Service) generateQA(ctx context.Context, d *Document, lib *Library, chunks []Chunk) ([]Chunk, error) {
	qa := lib.Chunks.QA
	tokens := 0
	hashes := make([]string, len(chunks))
	for i, c := range chunks {
		tokens += c.Tokens
		hashes[i] = hashText(c.Content)
	}
	if err := s.setStatus(ctx, d, "generating", `, passages = ?, tokens = ?, done = 0`, len(chunks), tokens); err != nil {
		return nil, err
	}
	key := qaKey(qa)
	cached, err := s.cachedPairs(ctx, d.orbitID, key, hashes)
	if err != nil {
		return nil, err
	}
	results := make([][]qaPair, len(chunks))
	var missing []int
	for i, h := range hashes {
		if p, ok := cached[h]; ok {
			results[i] = p
		} else {
			missing = append(missing, i)
		}
	}
	done := len(chunks) - len(missing)
	if done > 0 {
		if err := s.setStatus(ctx, d, "generating", `, done = ?`, done); err != nil {
			return nil, err
		}
	}
	if len(missing) > 0 {
		prov, err := s.models.Provider(ctx, d.orbitID, qa.CredentialID)
		if err != nil {
			return nil, s.qaProviderError(err)
		}
		gctx, cancel := context.WithCancel(ctx)
		defer cancel()
		var (
			mu    sync.Mutex
			first error
			wg    sync.WaitGroup
		)
		next := make(chan int)
		for w := 0; w < min(qaWorkers, len(missing)); w++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for i := range next {
					pairs, ok, err := s.askPairs(gctx, d, lib, prov, chunks[i].Content)
					if err == nil && ok {
						if cerr := s.rememberPairs(ctx, d.orbitID, key, hashes[i], pairs); cerr != nil {
							s.opt.Log.Warn("qa cache", "err", cerr)
						}
					}
					mu.Lock()
					if err == nil && first == nil {
						results[i] = pairs
						done++
						// Progress, and the pause check: a paused document stops here.
						err = s.setStatus(ctx, d, "generating", `, done = ?`, done)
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
		for _, i := range missing {
			select {
			case next <- i:
			case <-gctx.Done():
				break feed
			}
		}
		close(next)
		wg.Wait()
		if first != nil {
			return nil, first
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}
	var parents []Chunk
	for i, pairs := range results {
		for _, pc := range pairChunks(pairs, qa.Language) {
			pc.Page = chunks[i].Page
			pc.Children[0].Page = chunks[i].Page
			parents = append(parents, pc)
		}
	}
	if len(parents) == 0 {
		return nil, &DocumentError{Code: "provider_error", Detail: "the model wrote no question-answer pairs for this document"}
	}
	return parents, nil
}

func qaSystemPrompt(qa QASettings) string {
	lang := "Write in the language of the passage."
	switch qa.Language {
	case "ru":
		lang = "Write the questions and answers in Russian."
	case "en":
		lang = "Write the questions and answers in English."
	}
	return "You write question-answer pairs for a search index. You get one passage of a document. " +
		"Write up to " + strconv.Itoa(qa.PerChunk) + " questions that a reader could ask and that this passage answers. " +
		"Each answer uses only facts from the passage, is complete on its own (never mention \"the passage\" or \"the text\") " +
		"and short: one to three sentences. Do not invent facts; skip questions the passage does not answer. " + lang + "\n" +
		`Reply with a JSON array only, without prose or code fences: [{"q": "question", "a": "answer"}]. ` +
		"If the passage has nothing worth asking about, reply []."
}

// askPairs asks for one passage's pairs. A reply that is not the JSON asked
// for is retried once; a second bad reply skips the passage (ok is false,
// so nothing is cached and a reindex tries again).
func (s *Service) askPairs(ctx context.Context, d *Document, lib *Library, prov llm.Provider, text string) ([]qaPair, bool, error) {
	qa := lib.Chunks.QA
	prompt := "Passage:\n\"\"\"\n" + text + "\n\"\"\""
	temp := 0.2
	for attempt := 0; attempt < 2; attempt++ {
		if attempt > 0 {
			prompt += "\n\nYour previous reply was not valid JSON. Reply with the JSON array only."
		}
		if err := s.models.CheckBudget(ctx, d.orbitID); err != nil {
			return nil, false, &DocumentError{Code: "spend_limit_reached", Detail: "the orbit's monthly spend limit is reached; question generation stopped"}
		}
		var b strings.Builder
		cctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
		reply, err := prov.Chat(cctx, llm.Request{
			Model:    qa.Model,
			System:   qaSystemPrompt(qa),
			Messages: []llm.Message{{Role: "user", Content: prompt}},
			Params:   llm.Params{Temperature: &temp, MaxTokens: 600 + 250*qa.PerChunk},
		}, func(t string) error {
			b.WriteString(t)
			return nil
		})
		cancel()
		if err != nil {
			if ctx.Err() != nil {
				return nil, false, ctx.Err()
			}
			return nil, false, s.qaProviderError(err)
		}
		if err := s.models.ChargeLibrary(context.WithoutCancel(ctx), d.orbitID, lib.ID, qa.CredentialID, qa.Model, reply.Usage); err != nil {
			s.opt.Log.Error("charge qa", "library", lib.ID, "err", err)
		}
		if pairs, ok := parsePairs(b.String(), qa.PerChunk); ok {
			return pairs, true, nil
		}
	}
	s.opt.Log.Warn("qa: the model replied without the JSON asked for, twice; passage skipped", "document", d.ID)
	return nil, false, nil
}

func (s *Service) qaProviderError(err error) error {
	if errors.Is(err, identity.ErrNotFound) {
		return &DocumentError{Code: "provider_error", Detail: "the provider of the Q&A model was removed; choose another model in the library settings"}
	}
	return s.providerError(err)
}

// parsePairs reads a model's reply: a JSON array of {q, a} objects, maybe
// wrapped in prose, a code fence, a thinking block or an object such as
// {"pairs": [...]}. Keys question/answer (and Russian ones) work too.
// ok is false when no JSON array could be read.
func parsePairs(reply string, limit int) ([]qaPair, bool) {
	s := reply
	if i := strings.LastIndex(s, "</think>"); i >= 0 {
		s = s[i+len("</think>"):]
	}
	var items []map[string]any
	ok := false
	if start, end := strings.IndexByte(s, '['), strings.LastIndexByte(s, ']'); start >= 0 && end > start {
		ok = json.Unmarshal([]byte(s[start:end+1]), &items) == nil
	}
	if !ok {
		if start, end := strings.IndexByte(s, '{'), strings.LastIndexByte(s, '}'); start >= 0 && end > start {
			var obj map[string]json.RawMessage
			if json.Unmarshal([]byte(s[start:end+1]), &obj) == nil {
				for _, v := range obj {
					if json.Unmarshal(v, &items) == nil {
						ok = true
						break
					}
				}
			}
		}
	}
	if !ok {
		return nil, false
	}
	pick := func(m map[string]any, keys ...string) string {
		for k, v := range m {
			for _, want := range keys {
				if strings.EqualFold(strings.TrimSpace(k), want) {
					if str, isStr := v.(string); isStr {
						return strings.Join(strings.Fields(str), " ")
					}
				}
			}
		}
		return ""
	}
	seen := map[string]bool{}
	out := []qaPair{}
	for _, m := range items {
		p := qaPair{Q: pick(m, "q", "question", "вопрос"), A: pick(m, "a", "answer", "ответ")}
		if p.Q == "" || p.A == "" || seen[strings.ToLower(p.Q)] {
			continue
		}
		seen[strings.ToLower(p.Q)] = true
		p.Q, p.A = clip(p.Q, 1000), clip(p.A, 4000)
		out = append(out, p)
		if len(out) == limit {
			break
		}
	}
	return out, true
}

func clip(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n])
}

// cutBytes keeps at most n bytes of s without splitting a character, so a
// cut Russian message stays valid UTF-8.
func cutBytes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

func (s *Service) cachedPairs(ctx context.Context, orbitID, key string, hashes []string) (map[string][]qaPair, error) {
	found := map[string][]qaPair{}
	for start := 0; start < len(hashes); start += 500 {
		part := hashes[start:min(start+500, len(hashes))]
		args := []any{orbitID, key}
		for _, h := range part {
			args = append(args, h)
		}
		rows, err := s.db.R.QueryContext(ctx, `SELECT hash, pairs_json FROM qa_cache WHERE orbit_id = ? AND model_key = ? AND hash IN (`+ //nolint:gosec // only placeholders and fixed identifiers are concatenated; values are bound arguments
			strings.TrimSuffix(strings.Repeat("?,", len(part)), ",")+`)`, args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var h, js string
			if err := rows.Scan(&h, &js); err != nil {
				_ = rows.Close() //nolint:sqlclosecheck // closed eagerly: the connection is needed again below
				return nil, err
			}
			var pairs []qaPair
			if json.Unmarshal([]byte(js), &pairs) == nil {
				found[h] = pairs
			}
		}
		if err := rows.Close(); err != nil {
			return nil, err
		}
	}
	return found, nil
}

func (s *Service) rememberPairs(ctx context.Context, orbitID, key, hash string, pairs []qaPair) error {
	if pairs == nil {
		pairs = []qaPair{}
	}
	js, _ := json.Marshal(pairs)
	_, err := s.db.W.ExecContext(context.WithoutCancel(ctx), `INSERT INTO qa_cache(orbit_id, model_key, hash, pairs_json, created_at) VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(orbit_id, model_key, hash) DO UPDATE SET pairs_json = excluded.pairs_json, created_at = excluded.created_at`,
		orbitID, key, hash, string(js), s.opt.Now().UnixMilli())
	return err
}

// --- import ---

// ParseQA reads a CSV of question-answer pairs: a header row naming the
// question and answer columns (question,answer or вопрос,ответ), then one
// pair per row. Commas, semicolons or tabs separate cells; quotes and a
// byte order mark are fine.
func ParseQA(data []byte) ([]qaPair, error) {
	data = bytes.TrimPrefix(data, []byte("\xEF\xBB\xBF"))
	if len(bytes.TrimSpace(data)) == 0 {
		return nil, validation("file", "empty", "file is empty")
	}
	if !utf8.Valid(data) {
		return nil, validation("file", "not_utf8", "save the file as UTF-8")
	}
	first, _, _ := bytes.Cut(data, []byte("\n"))
	sep := ','
	if n := bytes.Count(first, []byte(";")); n > bytes.Count(first, []byte(",")) {
		sep = ';'
	}
	if n := bytes.Count(first, []byte("\t")); n > bytes.Count(first, []byte(string(sep))) {
		sep = '\t'
	}
	r := csv.NewReader(bytes.NewReader(data))
	r.Comma = sep
	r.FieldsPerRecord = -1
	r.LazyQuotes = true
	header, err := r.Read()
	if err != nil {
		return nil, validation("file", "bad_csv", "the file is not a readable CSV: "+err.Error())
	}
	qi, ai := -1, -1
	for i, h := range header {
		switch strings.ToLower(strings.TrimSpace(h)) {
		case "question", "q", "вопрос":
			qi = i
		case "answer", "a", "ответ":
			ai = i
		}
	}
	if qi < 0 || ai < 0 {
		return nil, validation("file", "bad_header", "the first row must be the header question,answer")
	}
	var out []qaPair
	for {
		rec, err := r.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		line, _ := r.FieldPos(0)
		if err != nil {
			return nil, validation("file", "bad_csv", "the file is not a readable CSV: "+err.Error())
		}
		cell := func(i int) string {
			if i < len(rec) {
				return strings.TrimSpace(rec[i])
			}
			return ""
		}
		q, a := cell(qi), cell(ai)
		if q == "" && a == "" {
			continue
		}
		switch {
		case q == "" || a == "":
			return nil, validation("file", "empty_cell", fmt.Sprintf("row %d: the question or the answer is empty", line))
		case utf8.RuneCountInString(q) > 2000:
			return nil, validation("file", "too_long", fmt.Sprintf("row %d: the question is longer than 2000 characters", line))
		case utf8.RuneCountInString(a) > 20000:
			return nil, validation("file", "too_long", fmt.Sprintf("row %d: the answer is longer than 20000 characters", line))
		}
		if len(out) == maxQARows {
			return nil, validation("file", "too_many_rows", fmt.Sprintf("the file has more than %d rows", maxQARows))
		}
		out = append(out, qaPair{Q: q, A: a})
	}
	if len(out) == 0 {
		return nil, validation("file", "no_rows", "the file has no question-answer rows")
	}
	return out, nil
}

// ImportQA adds a document of question-answer pairs from a CSV file (see
// ParseQA) without calling a model. Each question is searched; the pair is
// what the model gets. It works in libraries of any mode.
func (s *Service) ImportQA(ctx context.Context, orbitID, libraryID, actor, name string, r io.Reader) (*Document, error) {
	if err := s.require(ctx, orbitID, actor, identity.RoleEditor); err != nil {
		return nil, err
	}
	if lib, err := s.library(ctx, orbitID, libraryID); err != nil {
		return nil, err
	} else if err := requireInternal(lib); err != nil {
		return nil, err
	}
	name = strings.TrimSpace(filepath.Base(strings.ReplaceAll(name, `\`, "/")))
	switch {
	case name == "" || name == "." || name == "/":
		return nil, validation("file", "required", "file name is required")
	case utf8.RuneCountInString(name) > 200:
		return nil, validation("file", "too_long", "file name is longer than 200 characters")
	}
	data, err := io.ReadAll(io.LimitReader(r, s.opt.MaxUpload+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > s.opt.MaxUpload {
		return nil, validation("file", "too_large", fmt.Sprintf("file is larger than %d MB", s.opt.MaxUpload>>20))
	}
	if s.guard != nil && len(data) > 0 { // scanned before it is parsed or stored
		if err := s.guard(ctx, FileInfo{OrbitID: orbitID, Actor: actor, Name: name, Source: "qa_import", Size: int64(len(data)), R: bytes.NewReader(data)}); err != nil {
			return nil, err
		}
	}
	if _, err := ParseQA(data); err != nil {
		return nil, err
	}
	if err := s.checkGate(ctx, orbitID, billing.LimitDocuments, 1); err != nil {
		return nil, err
	}
	sha, size, release, err := s.storeFile(ctx, bytes.NewReader(data), nil, func(n int64) error { return s.checkGate(ctx, orbitID, billing.LimitStorage, n) })
	if err != nil {
		return nil, err
	}
	id := uuid.Must(uuid.NewV7()).String()
	now := s.opt.Now().UnixMilli()
	_, err = s.db.W.ExecContext(ctx, `INSERT INTO documents(id, library_id, orbit_id, name, size, sha256, status, kind, created_by, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, 'queued', ?, ?, ?, ?)`, id, libraryID, orbitID, name, size, sha, kindQA, actor, now, now)
	release()
	if err != nil {
		return nil, err
	}
	s.enqueue(ctx, []string{id})
	d, err := s.document(ctx, s.db.R, orbitID, libraryID, id)
	if err == nil {
		s.opt.Notify(orbitID, "document.updated", d)
	}
	return d, err
}

// importedPairs reads an imported Q&A document's pairs from its file.
func (s *Service) importedPairs(d *Document) ([]qaPair, error) {
	data, err := s.readFile(d.sha)
	if err != nil {
		return nil, &DocumentError{Code: "file_missing"}
	}
	pairs, err := ParseQA(data)
	if err != nil {
		return nil, &DocumentError{Code: "damaged", Detail: err.Error()}
	}
	return pairs, nil
}

// indexImported indexes an imported Q&A document: no cutting, no model.
func (s *Service) indexImported(ctx context.Context, d *Document, lib *Library) error {
	pairs, err := s.importedPairs(d)
	if err != nil {
		return err
	}
	chars := 0
	for _, p := range pairs {
		chars += utf8.RuneCountInString(p.Q) + utf8.RuneCountInString(p.A)
	}
	if err := s.setStatus(ctx, d, "chunking", `, pages = 1, empty_pages = 0, chars = ?`, chars); err != nil {
		return err
	}
	lang := "auto"
	if lib.Chunks.Mode == ModeQA {
		lang = lib.Chunks.QA.Language
	}
	parents, rows := parentRows(pairChunks(pairs, lang))
	return s.embedAndWrite(ctx, d, lib, rows, parents)
}

// checkStructure checks the mode settings of a library: a Q&A library
// needs a chat model of the orbit.
func (s *Service) checkStructure(ctx context.Context, orbitID string, c *ChunkSettings) error {
	switch c.Mode {
	case "", ModePlain, ModeParentChild, ModeQA:
	default:
		return validation("mode", "invalid", "mode is plain, parent_child or qa")
	}
	if utf8.RuneCountInString(c.Parent.Separator) > 20 {
		return validation("separator", "too_long", "separator is longer than 20 characters")
	}
	if c.Mode != ModeQA {
		return nil
	}
	c.QA.Model = strings.TrimSpace(c.QA.Model)
	switch {
	case c.QA.CredentialID == "" || c.QA.Model == "":
		return validation("qa_model", "required", "choose a provider and a chat model that writes the questions")
	case len(c.QA.Model) > 200:
		return validation("qa_model", "too_long", "model name is too long")
	}
	var n int
	if err := s.db.R.QueryRowContext(ctx, `SELECT COUNT(*) FROM provider_credentials WHERE id = ? AND orbit_id = ?`,
		c.QA.CredentialID, orbitID).Scan(&n); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if n == 0 {
		return validation("qa_model", "not_found", "provider not found")
	}
	return nil
}
