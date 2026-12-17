// Package extract turns uploaded files into plain text, page by page.
// Everything runs in-process in Go; nothing is sent anywhere.
package extract

import (
	"bytes"
	"errors"
	"path/filepath"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

// Page is the text of one page, slide or sheet. Number starts at 1;
// formats without pages have a single page.
type Page struct {
	Number int
	Text   string
}

// Doc is an extracted document.
type Doc struct {
	Pages []Page
	// Empty counts pages with no text layer (scans, pictures).
	Empty int
	// Pictures, if set, gives the pictures a text-less page is made of, so
	// a vision model can read it. It may be called from several goroutines.
	// No pictures (or an error) means the page cannot be recognized.
	Pictures func(page int) ([]Picture, error)
}

// Text joins all pages.
func (d *Doc) Text() string {
	var b strings.Builder
	for i, p := range d.Pages {
		if i > 0 {
			b.WriteString("\n\n")
		}
		b.WriteString(p.Text)
	}
	return b.String()
}

// MaxChars bounds the text taken from one file, so a huge spreadsheet
// cannot exhaust memory. The rest is dropped and Truncated is reported.
const MaxChars = 8 << 20

// ErrUnsupported means the file type is not supported.
var ErrUnsupported = errors.New("unsupported file type")

// ErrTruncated is returned with a usable Doc when the file had more text than MaxChars.
var ErrTruncated = errors.New("text truncated")

// Formats lists the supported extensions.
var Formats = []string{".pdf", ".docx", ".pptx", ".xlsx", ".html", ".htm", ".md", ".markdown", ".txt", ".csv"}

// Supported reports whether a file name has a supported extension.
func Supported(name string) bool {
	ext := strings.ToLower(filepath.Ext(name))
	for _, f := range Formats {
		if f == ext {
			return true
		}
	}
	return false
}

// File extracts text from data, choosing the parser by file name.
func File(name string, data []byte) (*Doc, error) {
	var (
		d   *Doc
		err error
	)
	switch strings.ToLower(filepath.Ext(name)) {
	case ".pdf":
		d, err = pdfText(data)
	case ".docx":
		d, err = docxText(data)
	case ".pptx":
		d, err = pptxText(data)
	case ".xlsx":
		d, err = xlsxText(data)
	case ".html", ".htm":
		d, err = htmlText(Decode(data))
	case ".csv":
		d, err = csvText(Decode(data))
	case ".png", ".jpg", ".jpeg", ".webp", ".gif":
		d, err = imageDoc(data)
	case ".md", ".markdown", ".txt":
		d = &Doc{Pages: []Page{{Number: 1, Text: Decode(data)}}}
	default:
		return nil, ErrUnsupported
	}
	if err != nil {
		return nil, err
	}
	return limit(d)
}

// imageDoc is a picture file: one page with no text, whose picture is the file.
func imageDoc(data []byte) (*Doc, error) {
	pic, err := PreparePicture(data)
	if err != nil {
		return nil, err
	}
	return &Doc{Pages: []Page{{Number: 1}}, Empty: 1,
		Pictures: func(int) ([]Picture, error) { return []Picture{pic}, nil }}, nil
}

func limit(d *Doc) (*Doc, error) {
	total := 0
	for i := range d.Pages {
		d.Pages[i].Text = strings.ToValidUTF8(d.Pages[i].Text, "")
		if total+len(d.Pages[i].Text) > MaxChars {
			cut := MaxChars - total
			for cut > 0 && !utf8.RuneStart(d.Pages[i].Text[cut]) {
				cut--
			}
			d.Pages[i].Text = d.Pages[i].Text[:cut]
			d.Pages = d.Pages[:i+1]
			return d, ErrTruncated
		}
		total += len(d.Pages[i].Text)
	}
	return d, nil
}

// Decode turns bytes of unknown encoding into a string: UTF-8 (with or
// without BOM), UTF-16 with BOM, or Windows-1251, which many Russian
// documents still use.
func Decode(b []byte) string {
	switch {
	case bytes.HasPrefix(b, []byte{0xEF, 0xBB, 0xBF}):
		return string(b[3:])
	case bytes.HasPrefix(b, []byte{0xFF, 0xFE}), bytes.HasPrefix(b, []byte{0xFE, 0xFF}):
		be := b[0] == 0xFE
		b = b[2:]
		u := make([]uint16, 0, len(b)/2)
		for i := 0; i+1 < len(b); i += 2 {
			if be {
				u = append(u, uint16(b[i])<<8|uint16(b[i+1]))
			} else {
				u = append(u, uint16(b[i+1])<<8|uint16(b[i]))
			}
		}
		return string(utf16.Decode(u))
	case utf8.Valid(b):
		return string(b)
	}
	return cp1251(b)
}

// cp1251High maps bytes 0x80–0xBF of Windows-1251; 0xC0–0xFF are А–я in order.
var cp1251High = []rune("ЂЃ‚ѓ„…†‡€‰Љ‹ЊЌЋЏђ‘’“”•–—\uFFFD™љ›њќћџ\u00A0ЎўЈ¤Ґ¦§Ё©Є«¬\u00AD®Ї°±Ііґµ¶·ё№є»јЅѕї")

func cp1251(b []byte) string {
	var s strings.Builder
	s.Grow(len(b) * 2)
	for _, c := range b {
		switch {
		case c < 0x80:
			s.WriteByte(c)
		case c >= 0xC0:
			s.WriteRune(rune('А' + int(c) - 0xC0)) //nolint:gosec // offset inside the Cyrillic block stays within the rune range
		default:
			s.WriteRune(cp1251High[c-0x80])
		}
	}
	return s.String()
}
