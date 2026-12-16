package library

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"time"

	"mercury/internal/identity"
	"mercury/internal/library/extract"
	"mercury/internal/llm"
)

// OCRSettings is the vision model that reads scans and pictures. Nil means
// recognition is off: pictures cannot be uploaded and a scanned page is
// reported as a page with no text.
type OCRSettings struct {
	CredentialID string `json:"credential_id"`
	Model        string `json:"model"`
}

func (o *OCRSettings) empty() bool {
	return o == nil || (strings.TrimSpace(o.CredentialID) == "" && strings.TrimSpace(o.Model) == "")
}

func ocrJSON(o *OCRSettings) string {
	if o.empty() {
		return ""
	}
	b, _ := json.Marshal(OCRSettings{CredentialID: o.CredentialID, Model: strings.TrimSpace(o.Model)})
	return string(b)
}

func parseOCR(raw string) *OCRSettings {
	if raw == "" {
		return nil
	}
	var o OCRSettings
	if json.Unmarshal([]byte(raw), &o) != nil || o.CredentialID == "" || o.Model == "" {
		return nil
	}
	return &o
}

// checkOCR validates the recognition model of a library input.
func (s *Service) checkOCR(ctx context.Context, orbitID string, in *LibraryInput) error {
	o := in.OCR
	if o.empty() {
		return nil
	}
	o.Model = strings.TrimSpace(o.Model)
	switch {
	case o.CredentialID == "" || o.Model == "":
		return validation("ocr", "required", "choose both a provider and a vision model for recognizing scans")
	case len(o.Model) > 200:
		return validation("ocr", "too_long", "model name is too long")
	}
	var n int
	if err := s.db.R.QueryRowContext(ctx, `SELECT COUNT(*) FROM provider_credentials WHERE id = ? AND orbit_id = ?`,
		o.CredentialID, orbitID).Scan(&n); err != nil {
		return err
	}
	if n == 0 {
		return validation("ocr", "not_found", "provider not found")
	}
	return nil
}

// Recognition limits.
const (
	// maxOCRPages is how many pages of one document are sent to the model;
	// the rest stay empty pages.
	maxOCRPages = 200
	// ocrWorkers is how many pages are recognized at once.
	ocrWorkers = 2
	// ocrVersion is part of the cache key: change it with the prompt.
	ocrVersion = "ocr1"
	// ocrMaxTokens bounds the text of one page.
	ocrMaxTokens = 4096
)

// ocrBackoff are the pauses before the retries of a page when the provider
// is down or busy.
var ocrBackoff = []time.Duration{2 * time.Second, 6 * time.Second}

const ocrSystem = "You are a text recognition engine. You get a picture of a page of a document, or a part of one. " +
	"Transcribe all of its text as Markdown, in reading order and in the original language, without translating. " +
	"Use # headings for titles, lists for lists, and Markdown tables for tables. Do not describe pictures, " +
	"do not add comments, an introduction or code fences. If the picture has no text, reply with nothing."

const ocrPrompt = "Transcribe the text of this page."

func ocrKey(o *OCRSettings) string { return o.CredentialID + "|" + o.Model }

func pictureHash(pics []extract.Picture) string {
	h := sha256.New()
	h.Write([]byte(ocrVersion))
	for _, p := range pics {
		h.Write([]byte{0})
		h.Write([]byte(p.MIME))
		h.Write([]byte{0})
		h.Write(p.Data)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// recognize reads the text-less pages of doc with the library's vision
// model and fills them in. It returns how many pages got text. Pages are
// read two at a time; a page already read with this model (the cache is
// keyed by the picture's hash) is free, so a reindex or a resumed job pays
// only for what is new. The first error stops the rest.
func (s *Service) recognize(ctx context.Context, d *Document, lib *Library, doc *extract.Doc) (int, error) {
	ocr := lib.OCR
	var todo []int
	for i, p := range doc.Pages {
		if len(strings.TrimSpace(p.Text)) < extract.EmptyPage {
			todo = append(todo, i)
		}
	}
	if len(todo) > maxOCRPages {
		todo = todo[:maxOCRPages]
	}
	if len(todo) == 0 {
		return 0, nil
	}
	prov, err := s.models.Provider(ctx, d.orbitID, ocr.CredentialID)
	if err != nil {
		if errors.Is(err, identity.ErrNotFound) {
			return 0, &DocumentError{Code: "provider_error", Detail: "the provider of the recognition model was removed; choose another model in the library settings"}
		}
		return 0, s.providerError(err)
	}
	if err := s.setStatus(ctx, d, "recognizing", `, pages = ?, empty_pages = ?, passages = ?, done = 0`, len(doc.Pages), len(todo), len(todo)); err != nil {
		return 0, err
	}
	var (
		mu       sync.Mutex
		done     int
		got      int
		firstErr error
	)
	gctx, cancel := context.WithCancel(ctx)
	defer cancel()
	fail := func(err error) {
		mu.Lock()
		if firstErr == nil {
			firstErr = err
			cancel()
		}
		mu.Unlock()
	}
	jobs := make(chan int)
	var wg sync.WaitGroup
	for w := 0; w < min(ocrWorkers, len(todo)); w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range jobs {
				text, err := s.recognizePage(gctx, d, lib, prov, doc, doc.Pages[i].Number)
				if err != nil {
					fail(err)
					return
				}
				mu.Lock()
				doc.Pages[i].Text = text
				if strings.TrimSpace(text) != "" {
					got++
				}
				done++
				n := done
				mu.Unlock()
				if err := s.setStatus(gctx, d, "recognizing", `, done = ?`, n); err != nil {
					fail(err)
					return
				}
			}
		}()
	}
feed:
	for _, i := range todo {
		select {
		case jobs <- i:
		case <-gctx.Done():
			break feed
		}
	}
	close(jobs)
	wg.Wait()
	if firstErr != nil {
		return got, firstErr
	}
	if err := ctx.Err(); err != nil {
		return got, err
	}
	doc.Empty = 0
	for _, p := range doc.Pages {
		if len(strings.TrimSpace(p.Text)) < extract.EmptyPage {
			doc.Empty++
		}
	}
	return got, nil
}

// recognizePage returns the text of one page: from the cache, or from the model.
func (s *Service) recognizePage(ctx context.Context, d *Document, lib *Library, prov llm.Provider, doc *extract.Doc, page int) (string, error) {
	ocr := lib.OCR
	pics, err := doc.Pictures(page)
	if err != nil || len(pics) == 0 {
		return "", nil // nothing to read on this page: it stays empty
	}
	hash, key := pictureHash(pics), ocrKey(ocr)
	var cached string
	err = s.db.R.QueryRowContext(ctx, `SELECT text FROM ocr_cache WHERE orbit_id = ? AND model_key = ? AND hash = ?`, d.orbitID, key, hash).Scan(&cached)
	switch {
	case err == nil:
		return cached, nil
	case !errors.Is(err, sql.ErrNoRows):
		return "", err
	}
	imgs := make([]llm.Image, len(pics))
	for i, p := range pics {
		imgs[i] = llm.Image{MIME: p.MIME, Data: p.Data}
	}
	temp := 0.0
	for attempt := 0; ; attempt++ {
		if err := s.models.CheckBudget(ctx, d.orbitID); err != nil {
			return "", &DocumentError{Code: "spend_limit_reached", Detail: "the orbit's monthly spend limit is reached; recognition stopped"}
		}
		var b strings.Builder
		cctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
		reply, err := prov.Chat(cctx, llm.Request{
			Model:    ocr.Model,
			System:   ocrSystem,
			Messages: []llm.Message{{Role: "user", Content: ocrPrompt, Images: imgs}},
			Params:   llm.Params{Temperature: &temp, MaxTokens: ocrMaxTokens},
		}, func(t string) error { b.WriteString(t); return nil })
		cancel()
		if err == nil {
			if cerr := s.models.ChargeLibrary(context.WithoutCancel(ctx), d.orbitID, lib.ID, ocr.CredentialID, ocr.Model, reply.Usage); cerr != nil {
				s.opt.Log.Error("charge recognition", "library", lib.ID, "err", cerr)
			}
			text := cleanOCR(b.String())
			if _, err := s.db.W.ExecContext(context.WithoutCancel(ctx), `INSERT INTO ocr_cache(orbit_id, model_key, hash, text, created_at) VALUES (?, ?, ?, ?, ?)
				ON CONFLICT(orbit_id, model_key, hash) DO UPDATE SET text = excluded.text, created_at = excluded.created_at`,
				d.orbitID, key, hash, text, s.opt.Now().UnixMilli()); err != nil {
				s.opt.Log.Warn("recognition cache", "err", err)
			}
			return text, nil
		}
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		if !isOutage(err) || attempt >= len(ocrBackoff) {
			return "", s.providerError(err)
		}
		select {
		case <-time.After(ocrBackoff[attempt]):
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
}

// cleanOCR trims a reply and takes off a code fence a model put around all of it.
func cleanOCR(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.LastIndex(s, "</think>"); i >= 0 {
		s = strings.TrimSpace(s[i+len("</think>"):])
	}
	if strings.HasPrefix(s, "```") && strings.HasSuffix(s, "```") && strings.Count(s, "```") == 2 {
		s = s[3 : len(s)-3]
		if nl := strings.IndexByte(s, '\n'); nl >= 0 && !strings.ContainsAny(s[:nl], " \t") {
			s = s[nl+1:] // the language tag, such as "markdown"
		}
		s = strings.TrimSpace(s)
	}
	return s
}

// markOCR records on the document that its text came from recognition, with
// the model's name, or clears the marks when it did not.
func (s *Service) markOCR(ctx context.Context, documentID string, o *OCRSettings, on bool) {
	var err error
	if on {
		q := `UPDATE documents SET metadata_json = json_set(CASE WHEN json_valid(metadata_json) THEN metadata_json ELSE '{}' END,
			'$.ocr', json('true'), '$.ocr_model', ?) WHERE id = ?`
		if s.db.PG() {
			q = `UPDATE documents SET metadata_json = jsonb_set(jsonb_set(COALESCE(mercury_json(metadata_json), '{}'::jsonb),
				'{ocr}', 'true'::jsonb), '{ocr_model}', to_jsonb(CAST(? AS text)))::text WHERE id = ?`
		}
		_, err = s.db.W.ExecContext(ctx, q, o.Model, documentID)
	} else {
		q := `UPDATE documents SET metadata_json = json_remove(metadata_json, '$.ocr', '$.ocr_model')
			WHERE json_valid(metadata_json) AND json_extract(metadata_json, '$.ocr') IS NOT NULL AND id = ?`
		if s.db.PG() {
			q = `UPDATE documents SET metadata_json = (mercury_json(metadata_json) - 'ocr' - 'ocr_model')::text
				WHERE json_extract(metadata_json, '$.ocr') IS NOT NULL AND id = ?`
		}
		_, err = s.db.W.ExecContext(ctx, q, documentID)
	}
	if err != nil {
		s.opt.Log.Warn("mark recognized document", "document", documentID, "err", err)
	}
}
