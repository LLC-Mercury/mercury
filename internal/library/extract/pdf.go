package extract

import (
	"bytes"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/ledongthuc/pdf"
)

// EmptyPage is the least text a page needs to count as having a text layer.
const EmptyPage = 16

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
	pp := &pdfPictures{r: r, data: data}
	d.Pictures = pp.pictures
	n := r.NumPage()
	bud := &pdfBudget{}
	for i := 1; i <= n && !bud.spent(); i++ {
		p := r.Page(i)
		text := ""
		if !p.V.IsNull() {
			text = pageText(p, bud)
		}
		if len(strings.TrimSpace(text)) < EmptyPage {
			d.Empty++
		}
		d.Pages = append(d.Pages, Page{Number: i, Text: text})
	}
	return d, nil
}

// Limits on what one PDF may cost: text runs over the whole file, and the
// characters kept (the same cut File applies later).
const (
	maxPDFRuns  = 200000
	maxPDFChars = MaxChars + 1
)

// pdfBudget is shared by all pages of one file.
type pdfBudget struct{ runs, chars int }

func (b *pdfBudget) spent() bool { return b.runs >= maxPDFRuns || b.chars >= maxPDFChars }

type pdfRun struct {
	x float64
	s string
}

type pdfStop struct{}

// pageText rebuilds lines from positioned text runs: a new line when the
// baseline moves, a space when there is a gap between runs. Runs are bucketed
// by baseline in a map, so a page costs O(n log n) however many distinct
// baselines it has, and reading stops when the budget is spent.
func pageText(p pdf.Page, bud *pdfBudget) (s string) {
	rows := map[int64][]pdfRun{}
	var order []int64
	walkErr := func() (err any) {
		defer func() {
			if r := recover(); r != nil {
				if _, ok := r.(pdfStop); ok {
					err = nil
					return
				}
				err = r
			}
		}()
		if p.V.IsNull() || p.V.Key("Contents").Kind() == pdf.Null {
			return nil
		}
		fonts := map[string]*pdf.Font{}
		var enc pdf.TextEncoding
		// x, y is the text position; lx, ly the start of the current line,
		// which Td, TD, T* and the quote operators move.
		var x, y, lx, ly, lead float64
		move := func(tx, ty float64) {
			lx, ly = lx+tx, ly+ty
			x, y = lx, ly
		}
		show := func(raw string) {
			if bud.spent() {
				panic(pdfStop{})
			}
			text := raw
			if enc != nil {
				text = enc.Decode(raw)
			}
			text = strings.ToValidUTF8(text, "\uFFFD")
			bud.runs++
			bud.chars += len(text)
			k := int64(y)
			if _, ok := rows[k]; !ok {
				order = append(order, k)
			}
			rows[k] = append(rows[k], pdfRun{x, text})
		}
		pdf.Interpret(p.V.Key("Contents"), func(stk *pdf.Stack, op string) {
			n := stk.Len()
			args := make([]pdf.Value, n)
			for i := n - 1; i >= 0; i-- {
				args[i] = stk.Pop()
			}
			switch op {
			case "Tf":
				if len(args) != 2 {
					panic("bad Tf")
				}
				name := args[0].Name()
				f, ok := fonts[name]
				if !ok {
					v := p.Font(name)
					f = &v
					fonts[name] = f
				}
				enc = f.Encoder()
			case "\"", "'", "Tj":
				if len(args) < 1 {
					panic("bad text operator")
				}
				if op != "Tj" {
					move(0, -lead)
				}
				show(args[len(args)-1].RawString())
			case "TJ":
				if len(args) < 1 {
					panic("bad TJ")
				}
				v := args[0]
				for i := 0; i < v.Len(); i++ {
					if e := v.Index(i); e.Kind() == pdf.String {
						show(e.RawString())
					}
				}
			case "BT":
				x, y, lx, ly = 0, 0, 0, 0
			case "Td", "TD":
				if len(args) < 2 {
					panic("bad " + op)
				}
				if op == "TD" {
					lead = -args[1].Float64()
				}
				move(args[0].Float64(), args[1].Float64())
			case "T*":
				move(0, -lead)
			case "TL":
				if len(args) < 1 {
					panic("bad TL")
				}
				lead = args[0].Float64()
			case "Tm":
				if len(args) < 6 {
					panic("bad Tm")
				}
				lx, ly = args[4].Float64(), args[5].Float64()
				x, y = lx, ly
			}
		})
		return nil
	}()
	if walkErr != nil {
		// A malformed content stream: take whatever the plain reader finds.
		defer func() {
			if recover() != nil {
				s = ""
			}
		}()
		t, err := p.GetPlainText(nil)
		if err != nil {
			return ""
		}
		bud.chars += len(t)
		return t
	}
	sort.Slice(order, func(i, j int) bool { return order[i] > order[j] })
	var b strings.Builder
	for _, k := range order {
		row := rows[k]
		sort.SliceStable(row, func(i, j int) bool { return row[i].x < row[j].x })
		var line strings.Builder
		var lastX float64
		for i, w := range row {
			if i > 0 && w.x-lastX > 0 && !strings.HasSuffix(line.String(), " ") && !strings.HasPrefix(w.s, " ") {
				line.WriteByte(' ')
			}
			line.WriteString(w.s)
			lastX = w.x
		}
		if t := strings.TrimRight(line.String(), " "); t != "" {
			b.WriteString(t)
			b.WriteByte('\n')
		}
	}
	return b.String()
}
