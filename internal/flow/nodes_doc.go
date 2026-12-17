package flow

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"path"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/net/html"

	"mercury/internal/library/extract"
)

// ---- Document to text ----

type docExtractNode struct {
	Source   string `json:"source"`   // an http(s) URL, a data: URL or base64
	Filename string `json:"filename"` // optional, helps to tell the format
	MaxChars int    `json:"max_chars"`
}

const (
	maxDocBytes      = 20 << 20
	defaultDocChars  = 50000
	maxDocChars      = 500000
	docFetchTimeout  = 60 * time.Second
	docFormatsInWord = "PDF, DOCX, PPTX, XLSX, HTML, CSV, TXT, MD"
)

func (d *docExtractNode) check(c *checker, n *cnode, cg *compiled) {
	c.required(n.ID, "source", d.Source)
	checkRefs(c, n, cg, "source", d.Source)
	checkRefs(c, n, cg, "filename", d.Filename)
	if d.MaxChars < 0 || d.MaxChars > maxDocChars {
		c.err("bad_range", n.ID, "max_chars", fmt.Sprintf("from 0 (the default, %d) to %d characters", defaultDocChars, maxDocChars))
	}
}

func (d *docExtractNode) outputs(*cnode) []Output {
	return []Output{{"text", "string"}, {"truncated", "boolean"}, {"chars", "number"}, {"format", "string"},
		{"title", "string"}, {"pages", "number"}}
}
func (d *docExtractNode) handles() []string { return plainHandle }

func (d *docExtractNode) run(ctx context.Context, x *exec) (*result, error) {
	src := strings.TrimSpace(x.render(d.Source))
	name := strings.TrimSpace(x.render(d.Filename))
	inputs := map[string]any{}
	if name != "" {
		inputs["filename"] = name
	}
	var (
		data  []byte
		ctype string
		err   error
	)
	lower := strings.ToLower(src)
	switch {
	case src == "":
		return &result{inputs: inputs}, &codedError{"bad_source", "the source is empty"}
	case strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://"):
		inputs["source"] = firstChars(src, 2000)
		var guess string
		data, ctype, guess, err = fetchDoc(ctx, x, src, staticHost(strings.TrimSpace(d.Source)))
		if name == "" {
			name = guess
		}
	case strings.HasPrefix(lower, "data:"):
		inputs["source"] = firstChars(src, 80)
		var guess string
		data, ctype, guess, err = decodeDataURL(src)
		if name == "" {
			name = guess
		}
	default:
		inputs["source"] = fmt.Sprintf("base64, %d characters", len(src))
		data, err = decodeBase64(src)
	}
	if err != nil {
		return &result{inputs: inputs}, err
	}
	inputs["bytes"] = float64(len(data))
	if ctype != "" {
		inputs["content_type"] = ctype
	}

	format := docFormat(ctype, name, data)
	if format == "" {
		what := ctype
		if what == "" {
			what = http.DetectContentType(data)
		}
		return &result{inputs: inputs}, &codedError{"unsupported_format",
			fmt.Sprintf("this document format is not supported (%s); use %s", what, docFormatsInWord)}
	}
	doc, err := extract.File("document."+format, data)
	truncated := false
	if errors.Is(err, extract.ErrTruncated) {
		truncated, err = true, nil
	}
	if err != nil {
		if errors.Is(err, extract.ErrUnsupported) {
			return &result{inputs: inputs}, &codedError{"unsupported_format", "this document format is not supported; use " + docFormatsInWord}
		}
		return &result{inputs: inputs}, &codedError{"extract_failed", "could not read the " + strings.ToUpper(format) + " file: " + err.Error()}
	}

	text := strings.TrimSpace(doc.Text())
	chars := utf8.RuneCountInString(text)
	limit := d.MaxChars
	if limit <= 0 {
		limit = defaultDocChars
	}
	limit = min(limit, maxDocChars)
	if chars > limit {
		text = string([]rune(text)[:limit])
		truncated = true
	}
	out := map[string]any{"text": text, "truncated": truncated, "chars": float64(chars), "format": format, "title": "", "pages": nil}
	switch format {
	case "pdf", "pptx", "xlsx":
		out["pages"] = float64(len(doc.Pages))
	}
	switch format {
	case "html":
		out["title"] = htmlTitle(data)
	case "docx", "pptx", "xlsx":
		out["title"] = officeTitle(data)
	}
	return &result{inputs: inputs, outputs: out}, nil
}

// fetchDoc downloads a document through the egress-protected client. A static
// address (written in the node, not taken from run values) uses the same
// client as the http node, which reaches private networks when the server
// allows that; link-local and metadata addresses stay blocked either way.
func fetchDoc(ctx context.Context, x *exec, raw string, static bool) (data []byte, ctype, name string, err error) {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, "", "", &codedError{"bad_source", fmt.Sprintf("the address %q is not an http(s) URL", firstChars(raw, 200))}
	}
	ctx, cancel := context.WithTimeout(ctx, docFetchTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, "", "", err
	}
	req.Header.Set("User-Agent", "Mercury-Flow/1")
	resp, err := x.r.svc.HTTP(static).Do(req)
	if err != nil {
		return nil, "", "", httpFailure(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= 400 {
		return nil, "", "", &codedError{"http_status", fmt.Sprintf("the server answered HTTP %d", resp.StatusCode)}
	}
	if resp.ContentLength > maxDocBytes {
		return nil, "", "", tooLarge()
	}
	data, err = io.ReadAll(io.LimitReader(resp.Body, maxDocBytes+1))
	if err != nil {
		return nil, "", "", httpFailure(err)
	}
	if len(data) > maxDocBytes {
		return nil, "", "", tooLarge()
	}
	if _, params, err := mime.ParseMediaType(resp.Header.Get("Content-Disposition")); err == nil && params["filename"] != "" {
		name = path.Base(params["filename"])
	} else if base := path.Base(u.Path); base != "/" && base != "." {
		name = base
	}
	return data, resp.Header.Get("Content-Type"), name, nil
}

// decodeDataURL reads data:[<media type>][;base64],<data>.
func decodeDataURL(s string) (data []byte, ctype, name string, err error) {
	meta, payload, ok := strings.Cut(s[len("data:"):], ",")
	if !ok {
		return nil, "", "", &codedError{"bad_source", "the data: URL has no comma before the data"}
	}
	isBase64 := false
	parts := strings.Split(meta, ";")
	if n := len(parts); n > 0 && strings.EqualFold(strings.TrimSpace(parts[n-1]), "base64") {
		isBase64 = true
		parts = parts[:n-1]
	}
	ctype = strings.TrimSpace(strings.Join(parts, ";"))
	if _, params, err := mime.ParseMediaType(ctype); err == nil {
		if n := params["filename"]; n != "" {
			name = path.Base(n)
		} else if n := params["name"]; n != "" {
			name = path.Base(n)
		}
	}
	if isBase64 {
		data, err = decodeBase64(payload)
		return data, ctype, name, err
	}
	if len(payload) > maxDocBytes*3 {
		return nil, "", "", tooLarge()
	}
	text, err := url.PathUnescape(payload)
	if err != nil {
		return nil, "", "", &codedError{"bad_source", "the data: URL is not correctly escaped"}
	}
	if len(text) > maxDocBytes {
		return nil, "", "", tooLarge()
	}
	return []byte(text), ctype, name, nil
}

// decodeBase64 accepts standard and URL-safe base64, with or without padding
// and line breaks.
func decodeBase64(s string) ([]byte, error) {
	s = strings.Map(func(r rune) rune {
		if r == ' ' || r == '\n' || r == '\r' || r == '\t' {
			return -1
		}
		return r
	}, s)
	if base64.StdEncoding.DecodedLen(len(s)) > maxDocBytes+3 {
		return nil, tooLarge()
	}
	for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding, base64.URLEncoding, base64.RawURLEncoding} {
		if b, err := enc.DecodeString(s); err == nil {
			if len(b) > maxDocBytes {
				return nil, tooLarge()
			}
			return b, nil
		}
	}
	return nil, &codedError{"bad_source", "the source is not an http(s) URL, a data: URL or base64 data"}
}

func tooLarge() error {
	return &codedError{"too_large", fmt.Sprintf("the document is larger than %d MB", maxDocBytes>>20)}
}

// docFormat names the format: by the Content-Type first, then the file
// name, then the first bytes. "" means unsupported. Generic types
// (text/plain, application/octet-stream) give way to a known file extension.
func docFormat(ctype, name string, data []byte) string {
	mt, _, _ := mime.ParseMediaType(ctype)
	byType := map[string]string{
		"application/pdf": "pdf",
		"application/vnd.openxmlformats-officedocument.wordprocessingml.document":   "docx",
		"application/vnd.openxmlformats-officedocument.presentationml.presentation": "pptx",
		"application/vnd.openxmlformats-officedocument.spreadsheetml.sheet":         "xlsx",
		"text/html":                   "html",
		"application/xhtml+xml":       "html",
		"text/csv":                    "csv",
		"application/csv":             "csv",
		"text/comma-separated-values": "csv",
		"text/markdown":               "md",
		"text/x-markdown":             "md",
	}[strings.ToLower(mt)]
	if byType != "" {
		return byType
	}
	if name != "" && extract.Supported(name) {
		ext := strings.TrimPrefix(strings.ToLower(path.Ext(name)), ".")
		switch ext {
		case "htm":
			return "html"
		case "markdown":
			return "md"
		}
		return ext
	}
	if strings.EqualFold(mt, "text/plain") {
		return "txt"
	}
	return sniffFormat(data)
}

// sniffFormat looks at the first bytes.
func sniffFormat(data []byte) string {
	switch {
	case bytes.HasPrefix(data, []byte("%PDF-")):
		return "pdf"
	case bytes.HasPrefix(data, []byte("PK\x03\x04")):
		z, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
		if err != nil {
			return ""
		}
		for _, f := range z.File {
			switch f.Name {
			case "word/document.xml":
				return "docx"
			case "ppt/presentation.xml":
				return "pptx"
			case "xl/workbook.xml":
				return "xlsx"
			}
		}
		return ""
	}
	mt, _, _ := mime.ParseMediaType(http.DetectContentType(data))
	switch mt {
	case "text/html":
		return "html"
	case "text/plain":
		return "txt"
	}
	return ""
}

// htmlTitle reads the page's <title>.
func htmlTitle(data []byte) string {
	z := html.NewTokenizer(strings.NewReader(extract.Decode(data)))
	in := false
	for {
		switch z.Next() {
		case html.ErrorToken:
			return ""
		case html.StartTagToken:
			name, _ := z.TagName()
			switch string(name) {
			case "title":
				in = true
			case "body":
				return ""
			}
		case html.EndTagToken:
			if name, _ := z.TagName(); string(name) == "title" {
				return ""
			}
		case html.TextToken:
			if in {
				return firstChars(strings.Join(strings.Fields(string(z.Text())), " "), 500)
			}
		}
	}
}

// officeTitle reads dc:title from an Office file's docProps/core.xml.
func officeTitle(data []byte) string {
	z, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return ""
	}
	for _, f := range z.File {
		if f.Name != "docProps/core.xml" {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			return ""
		}
		defer func() { _ = rc.Close() }()
		dec := xml.NewDecoder(io.LimitReader(rc, 1<<20))
		in := false
		for {
			tok, err := dec.Token()
			if err != nil {
				return ""
			}
			switch t := tok.(type) {
			case xml.StartElement:
				in = t.Name.Local == "title"
			case xml.EndElement:
				in = false
			case xml.CharData:
				if in {
					return firstChars(strings.TrimSpace(string(t)), 500)
				}
			}
		}
	}
	return ""
}
