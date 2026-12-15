package extract

import (
	"bytes"
	"errors"
	"fmt"
	"strings"

	"github.com/ledongthuc/pdf"
)

// emptyPage is the least text a page needs to count as having a text layer.
const emptyPage = 16

func pdfText(data []byte) (d *Doc, err error) {
	// The PDF parser panics on some malformed files; treat that as damage.
	defer func() {
		if r := recover(); r != nil {
			d, err = nil, fmt.Errorf("PDF is damaged: %v", r)
		}
	}()
	r, err := pdf.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		if strings.Contains(err.Error(), "encrypt") {
			return nil, errors.New("PDF is password-protected")
		}
		return nil, errors.New("file is damaged or not a PDF")
	}
	d = &Doc{}
	n := r.NumPage()
	for i := 1; i <= n; i++ {
		p := r.Page(i)
		text := ""
		if !p.V.IsNull() {
			text = pageText(p)
		}
		if len(strings.TrimSpace(text)) < emptyPage {
			d.Empty++
		}
		d.Pages = append(d.Pages, Page{Number: i, Text: text})
	}
	return d, nil
}

// pageText rebuilds lines from positioned text runs: a new line when the
// baseline moves, a space when there is a gap between runs.
func pageText(p pdf.Page) (s string) {
	defer func() {
		if recover() != nil {
			s = ""
		}
	}()
	rows, err := p.GetTextByRow()
	if err != nil {
		t, err := p.GetPlainText(nil)
		if err != nil {
			return ""
		}
		return t
	}
	var b strings.Builder
	for _, row := range rows {
		var line strings.Builder
		var lastEnd float64
		for i, w := range row.Content {
			if i > 0 && w.X-lastEnd > w.FontSize*0.15 && !strings.HasSuffix(line.String(), " ") && !strings.HasPrefix(w.S, " ") {
				line.WriteByte(' ')
			}
			line.WriteString(w.S)
			lastEnd = w.X + w.W
		}
		if t := strings.TrimRight(line.String(), " "); t != "" {
			b.WriteString(t)
			b.WriteByte('\n')
		}
	}
	return b.String()
}
