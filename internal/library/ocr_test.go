package library

import (
	"bytes"
	"compress/zlib"
	"context"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"mercury/internal/llm"
)

// fakeVision is a chat model that reads pictures: it answers with fixed
// Markdown for every image it receives and records what it was sent.
type fakeVision struct {
	calls atomic.Int64
	text  string
	// outages is how many calls fail with a 503 before one succeeds.
	outages atomic.Int64
	mu      sync.Mutex
	mimes   []string
	systems []string
}

func (f *fakeVision) Models(context.Context) ([]llm.Model, error) { return nil, nil }
func (f *fakeVision) Stream(ctx context.Context, req llm.Request, on func(string) error) (llm.Usage, error) {
	r, err := f.Chat(ctx, req, on)
	return r.Usage, err
}

func (f *fakeVision) Chat(_ context.Context, req llm.Request, on func(string) error) (llm.Reply, error) {
	f.calls.Add(1)
	if f.outages.Add(-1) >= 0 {
		return llm.Reply{}, &llm.ProviderError{Status: 503, Message: "busy"}
	}
	var imgs []llm.Image
	for _, m := range req.Messages {
		imgs = append(imgs, m.Images...)
	}
	if len(imgs) == 0 {
		return llm.Reply{}, &llm.ProviderError{Status: 400, Message: "no image"}
	}
	f.mu.Lock()
	for _, im := range imgs {
		f.mimes = append(f.mimes, im.MIME)
	}
	f.systems = append(f.systems, req.System)
	f.mu.Unlock()
	text := f.text
	if text == "" {
		text = "```markdown\n# Накладная\n\nНомер 4711, доставка в Казань за три дня.\n\n| Товар | Кол-во |\n|---|---|\n| Стол | 2 |\n```"
	}
	return llm.Reply{Usage: llm.Usage{InputTokens: 800, OutputTokens: 60}}, on(text)
}

func testPNG(w, h int, c color.Color) []byte {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, c)
		}
	}
	var b bytes.Buffer
	png.Encode(&b, img)
	return b.Bytes()
}

func testJPEG(w, h int, c color.Color) []byte {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, c)
		}
	}
	var b bytes.Buffer
	jpeg.Encode(&b, img, nil)
	return b.Bytes()
}

// scanPDF builds a PDF whose pages are given as their image XObject
// dictionary extras and stream bytes; a page with a nil stream has no image.
type scanPage struct {
	dict   string // extra entries of the image dictionary, without Length
	stream []byte
}

func scanPDF(pages []scanPage) []byte {
	var buf bytes.Buffer
	var offsets []int
	obj := func(body string) {
		offsets = append(offsets, buf.Len())
		fmt.Fprintf(&buf, "%d 0 obj\n%s\nendobj\n", len(offsets), body)
	}
	buf.WriteString("%PDF-1.4\n")
	kids := make([]string, len(pages))
	for i := range pages {
		kids[i] = fmt.Sprintf("%d 0 R", 3+i*3)
	}
	obj("<< /Type /Catalog /Pages 2 0 R >>")
	obj(fmt.Sprintf("<< /Type /Pages /Kids [%s] /Count %d >>", strings.Join(kids, " "), len(pages)))
	for i, p := range pages {
		res := "<< >>"
		content := ""
		if p.stream != nil {
			res = fmt.Sprintf("<< /XObject << /Im0 %d 0 R >> >>", 5+i*3)
			content = "q 200 0 0 200 0 0 cm /Im0 Do Q"
		}
		obj(fmt.Sprintf("<< /Type /Page /Parent 2 0 R /MediaBox [0 0 200 200] /Resources %s /Contents %d 0 R >>", res, 4+i*3))
		obj(fmt.Sprintf("<< /Length %d >>\nstream\n%s\nendstream", len(content), content))
		if p.stream != nil {
			offsets = append(offsets, buf.Len())
			fmt.Fprintf(&buf, "%d 0 obj\n<< /Type /XObject /Subtype /Image %s /Length %d >>\nstream\n", len(offsets), p.dict, len(p.stream))
			buf.Write(p.stream)
			buf.WriteString("\nendstream\nendobj\n")
		} else {
			obj("<< >>")
		}
	}
	xref := buf.Len()
	fmt.Fprintf(&buf, "xref\n0 %d\n0000000000 65535 f \n", len(offsets)+1)
	for _, o := range offsets {
		fmt.Fprintf(&buf, "%010d 00000 n \n", o)
	}
	fmt.Fprintf(&buf, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(offsets)+1, xref)
	return buf.Bytes()
}

func flateRGB(w, h int, c [3]byte) []byte {
	raw := make([]byte, 0, w*h*3)
	for i := 0; i < w*h; i++ {
		raw = append(raw, c[:]...)
	}
	var b bytes.Buffer
	zw := zlib.NewWriter(&b)
	zw.Write(raw)
	zw.Close()
	return b.Bytes()
}

// ocrEnv is a library with recognition on.
func ocrEnv(t *testing.T) (*env, *Library, *fakeVision) {
	t.Helper()
	e := setup(t)
	vis := &fakeVision{}
	e.models.chat = vis
	lib, err := e.s.CreateLibrary(context.Background(), e.orbit, "owner", LibraryInput{
		Name: "Сканы", CredentialID: e.cred, EmbeddingModel: "emb",
		OCR: &OCRSettings{CredentialID: e.cred, Model: " vision-1 "},
	})
	if err != nil {
		t.Fatal(err)
	}
	if lib.OCR == nil || lib.OCR.Model != "vision-1" {
		t.Fatalf("ocr setting after create: %+v", lib.OCR)
	}
	return e, lib, vis
}

func TestOCRImageIndexedAndSearchable(t *testing.T) {
	e, lib, vis := ocrEnv(t)
	ctx := context.Background()
	d := e.upload(t, lib.ID, "invoice.PNG", string(testPNG(120, 80, color.White)))
	docs := e.wait(t, lib.ID)
	if len(docs) != 1 || docs[0].ID != d.ID || docs[0].Status != "ready" || docs[0].Passages == 0 {
		t.Fatalf("document after OCR: %+v", docs)
	}
	if docs[0].Metadata["ocr"] != true || docs[0].Metadata["ocr_model"] != "vision-1" {
		t.Fatalf("metadata: %v", docs[0].Metadata)
	}
	res, err := e.s.Search(ctx, e.orbit, "viewer", []string{lib.ID}, Query{Text: "доставка в Казань"})
	if err != nil || len(res.Hits) == 0 || res.Hits[0].DocumentName != "invoice.PNG" || !strings.Contains(res.Hits[0].Content, "| Стол | 2 |") {
		t.Fatalf("search: %+v %v", res, err)
	}
	if strings.Contains(res.Hits[0].Content, "```") {
		t.Fatalf("code fence not removed: %q", res.Hits[0].Content)
	}
	if vis.calls.Load() != 1 || vis.mimes[0] != "image/png" {
		t.Fatalf("model calls %d, mimes %v", vis.calls.Load(), vis.mimes)
	}
	if e.models.usage.InputTokens != 800 {
		t.Fatalf("usage charged: %+v", e.models.usage)
	}
	// People cannot overwrite the marks.
	meta := map[string]any{"ocr": false, "dept": "ops"}
	got, err := e.s.UpdateDocument(ctx, e.orbit, lib.ID, d.ID, "owner", DocumentInput{Metadata: &meta})
	if err != nil || got.Metadata["ocr"] != true || got.Metadata["dept"] != "ops" {
		t.Fatalf("update metadata: %v %v", got, err)
	}
}

func TestOCRPDFPagesFromImages(t *testing.T) {
	e, lib, vis := ocrEnv(t)
	ctx := context.Background()
	pdf := scanPDF([]scanPage{
		{dict: "/Width 64 /Height 64 /ColorSpace /DeviceRGB /BitsPerComponent 8 /Filter /DCTDecode", stream: testJPEG(64, 64, color.RGBA{200, 30, 30, 255})},
		{dict: "/Width 40 /Height 40 /ColorSpace /DeviceRGB /BitsPerComponent 8 /Filter /FlateDecode", stream: flateRGB(40, 40, [3]byte{20, 40, 200})},
		{}, // no text, no picture: stays an empty page
	})
	d := e.upload(t, lib.ID, "scan.pdf", string(pdf))
	docs := e.wait(t, lib.ID)
	if docs[0].Status != "ready" {
		t.Fatalf("document: %s %s", docs[0].Status, docs[0].Error)
	}
	if docs[0].Pages != 3 || docs[0].EmptyPages != 1 {
		t.Fatalf("pages %d, empty %d", docs[0].Pages, docs[0].EmptyPages)
	}
	if vis.calls.Load() != 2 {
		t.Fatalf("model calls: %d", vis.calls.Load())
	}
	mimes := strings.Join(vis.mimes, ",")
	if !strings.Contains(mimes, "image/jpeg") || !strings.Contains(mimes, "image/png") {
		t.Fatalf("mimes: %s", mimes)
	}
	res, _ := e.s.Search(ctx, e.orbit, "viewer", []string{lib.ID}, Query{Text: "Казань"})
	if len(res.Hits) == 0 || res.Hits[0].DocumentID != d.ID {
		t.Fatalf("search: %+v", res)
	}

	// A reindex finds every page in the cache: the model is not called again.
	before := e.models.usage
	if _, err := e.s.DocumentAction(ctx, e.orbit, lib.ID, d.ID, "owner", "reindex"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond)
	docs = e.wait(t, lib.ID)
	if docs[0].Status != "ready" || vis.calls.Load() != 2 || e.models.usage != before {
		t.Fatalf("after reindex: %s, calls %d, usage %+v -> %+v", docs[0].Status, vis.calls.Load(), before, e.models.usage)
	}
	var n int
	e.db.R.QueryRow(`SELECT COUNT(*) FROM ocr_cache WHERE orbit_id = 'o1'`).Scan(&n)
	if n != 2 {
		t.Fatalf("cache rows: %d", n)
	}
}

func TestOCRProgressStatus(t *testing.T) {
	e, lib, _ := ocrEnv(t)
	var seen sync.Map
	e.s.opt.Notify = func(_, typ string, data any) {
		if d, ok := data.(*Document); ok && typ == "document.updated" && d.Status == "recognizing" {
			seen.Store(d.Done, d.Passages)
		}
	}
	pages := []scanPage{}
	for i := 0; i < 4; i++ {
		pages = append(pages, scanPage{dict: "/Width 64 /Height 64 /ColorSpace /DeviceRGB /BitsPerComponent 8 /Filter /DCTDecode", stream: testJPEG(64, 64, color.RGBA{uint8(40 * i), 9, 9, 255})})
	}
	e.upload(t, lib.ID, "four.pdf", string(scanPDF(pages)))
	if docs := e.wait(t, lib.ID); docs[0].Status != "ready" {
		t.Fatalf("document: %s %s", docs[0].Status, docs[0].Error)
	}
	total := -1
	seen.Range(func(_, v any) bool { total = v.(int); return false })
	if total != 4 {
		t.Fatalf("no recognizing progress with 4 pages was announced (total %d)", total)
	}
}

func TestOCROffKeepsOldErrors(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	lib, _ := e.s.CreateLibrary(ctx, e.orbit, "owner", LibraryInput{Name: "L", CredentialID: e.cred, EmbeddingModel: "emb"})
	if _, err := e.s.Upload(ctx, e.orbit, lib.ID, "owner", "a.png", bytes.NewReader(testPNG(50, 50, color.White))); err == nil || !strings.Contains(err.Error(), "recognition") {
		t.Fatalf("picture without OCR: %v", err)
	}
	pdf := scanPDF([]scanPage{{dict: "/Width 64 /Height 64 /ColorSpace /DeviceRGB /BitsPerComponent 8 /Filter /DCTDecode", stream: testJPEG(64, 64, color.White)}})
	e.upload(t, lib.ID, "scan.pdf", string(pdf))
	docs := e.wait(t, lib.ID)
	if docs[0].Status != "error" || !strings.HasPrefix(docs[0].Error, "no_text") {
		t.Fatalf("scan without OCR: %s %q", docs[0].Status, docs[0].Error)
	}

	// Turning recognition on gives such documents a second try.
	vis := &fakeVision{}
	e.models.chat = vis
	in := LibraryInput{Name: "L", CredentialID: e.cred, EmbeddingModel: "emb", OCR: &OCRSettings{CredentialID: e.cred, Model: "v"}}
	if _, err := e.s.UpdateLibrary(ctx, e.orbit, lib.ID, "owner", in); err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond)
	docs = e.wait(t, lib.ID)
	if docs[0].Status != "ready" || vis.calls.Load() != 1 {
		t.Fatalf("after enabling OCR: %s %q, calls %d", docs[0].Status, docs[0].Error, vis.calls.Load())
	}
	// A client that does not know OCR leaves it as it was; an empty one turns it off.
	in.OCR = nil
	if l, _ := e.s.UpdateLibrary(ctx, e.orbit, lib.ID, "owner", in); l.OCR == nil {
		t.Fatal("OCR dropped by an update that did not mention it")
	}
	in.OCR = &OCRSettings{}
	if l, _ := e.s.UpdateLibrary(ctx, e.orbit, lib.ID, "owner", in); l.OCR != nil {
		t.Fatal("OCR still on")
	}
	// Validation like other model pickers.
	in.OCR = &OCRSettings{CredentialID: "nope", Model: "v"}
	if _, err := e.s.UpdateLibrary(ctx, e.orbit, lib.ID, "owner", in); err == nil {
		t.Fatal("unknown provider accepted")
	}
	in.OCR = &OCRSettings{CredentialID: e.cred}
	if _, err := e.s.UpdateLibrary(ctx, e.orbit, lib.ID, "owner", in); err == nil {
		t.Fatal("missing model accepted")
	}
}

func TestOCRBudgetExhausted(t *testing.T) {
	e, lib, vis := ocrEnv(t)
	e.models.over = true
	e.upload(t, lib.ID, "invoice.png", string(testPNG(60, 60, color.White)))
	docs := e.wait(t, lib.ID)
	if docs[0].Status != "error" || !strings.HasPrefix(docs[0].Error, "spend_limit_reached") || vis.calls.Load() != 0 {
		t.Fatalf("budget: %s %q, calls %d", docs[0].Status, docs[0].Error, vis.calls.Load())
	}
}

func TestOCRRetriesOutages(t *testing.T) {
	old := ocrBackoff
	ocrBackoff = []time.Duration{time.Millisecond, time.Millisecond}
	defer func() { ocrBackoff = old }()
	e, lib, vis := ocrEnv(t)
	vis.outages.Store(2)
	e.upload(t, lib.ID, "a.png", string(testPNG(60, 60, color.White)))
	docs := e.wait(t, lib.ID)
	if docs[0].Status != "ready" || vis.calls.Load() != 3 {
		t.Fatalf("after outages: %s %q, calls %d", docs[0].Status, docs[0].Error, vis.calls.Load())
	}
	// A third outage in a row is an error of the document.
	vis.outages.Store(5)
	e.upload(t, lib.ID, "b.png", string(testPNG(61, 61, color.White)))
	var failed bool
	for _, d := range e.wait(t, lib.ID) {
		failed = failed || (d.Name == "b.png" && d.Status == "error")
	}
	if !failed {
		t.Fatal("document did not fail after repeated outages")
	}
}
