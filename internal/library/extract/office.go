package extract

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"
)

// maxUnpacked bounds everything read out of one Office file, summed over all
// parts (zip bombs). Sheets and slides are capped too, and so is one cell.
const (
	maxUnpacked = 64 << 20
	maxSheets   = 256
	maxSlides   = 2000
	maxCell     = 64 << 10
	maxShared   = 2 << 20
	maxColumn   = 16384
)

var errNotOffice = errors.New("file is damaged or not an Office document")

// zipBox is an opened archive with a budget of bytes left to unpack.
type zipBox struct {
	*zip.Reader
	left int64
}

func openZip(data []byte) (*zipBox, error) {
	z, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, errNotOffice
	}
	return &zipBox{z, maxUnpacked}, nil
}

func zipFile(z *zipBox, name string) ([]byte, error) {
	for _, f := range z.File {
		if f.Name == name {
			rc, err := f.Open()
			if err != nil {
				return nil, err
			}
			defer func() { _ = rc.Close() }()
			buf := bytes.NewBuffer(make([]byte, 0, min(int64(f.UncompressedSize64)+bytes.MinRead, z.left+1))) //nolint:gosec // capacity hint only; the read is limited separately
			if _, err := buf.ReadFrom(io.LimitReader(rc, z.left+1)); err != nil {
				return nil, err
			}
			b := buf.Bytes()
			if int64(len(b)) > z.left {
				return nil, fmt.Errorf("file is larger than %d MB when unpacked", maxUnpacked>>20)
			}
			z.left -= int64(len(b))
			return b, nil
		}
	}
	return nil, nil
}

// --- docx ---

func docxText(data []byte) (*Doc, error) {
	z, err := openZip(data)
	if err != nil {
		return nil, err
	}
	body, err := zipFile(z, "word/document.xml")
	if err != nil {
		return nil, err
	}
	if body == nil {
		return nil, errNotOffice
	}
	var out strings.Builder
	dec := xml.NewDecoder(bytes.NewReader(body))
	var (
		para    strings.Builder
		heading int
		inText  bool
		cells   []string
		inCell  int
		cell    strings.Builder
	)
	flushPara := func() {
		t := strings.TrimSpace(para.String())
		para.Reset()
		if inCell > 0 {
			if t != "" {
				if cell.Len() > 0 {
					cell.WriteByte(' ')
				}
				cell.WriteString(t)
			}
			return
		}
		if t == "" {
			return
		}
		if heading > 0 {
			out.WriteString(strings.Repeat("#", min(heading, 6)) + " ")
		}
		out.WriteString(t)
		out.WriteString("\n\n")
	}
	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, errNotOffice
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "p":
				heading = 0
			case "pStyle":
				heading = headingLevel(attr(t, "val"))
			case "t":
				inText = true
			case "tab":
				para.WriteByte('\t')
			case "br", "cr":
				para.WriteByte('\n')
			case "tc":
				inCell++
				cell.Reset()
			case "tr":
				cells = cells[:0]
			}
		case xml.EndElement:
			switch t.Name.Local {
			case "t":
				inText = false
			case "p":
				flushPara()
			case "tc":
				inCell--
				cells = append(cells, strings.ReplaceAll(cell.String(), "\n", " "))
				cell.Reset()
			case "tr":
				if row := strings.Join(cells, " | "); strings.Trim(row, " |") != "" {
					out.WriteString("| " + row + " |\n")
				}
			case "tbl":
				out.WriteString("\n")
			}
		case xml.CharData:
			if inText {
				para.Write(t)
			}
		}
	}
	return &Doc{Pages: []Page{{Number: 1, Text: out.String()}}}, nil
}

func attr(e xml.StartElement, local string) string {
	for _, a := range e.Attr {
		if a.Name.Local == local {
			return a.Value
		}
	}
	return ""
}

var headingRe = regexp.MustCompile(`(?i)^(heading|заголовок)\s*(\d)$`)

func headingLevel(style string) int {
	if strings.EqualFold(style, "Title") {
		return 1
	}
	if m := headingRe.FindStringSubmatch(strings.TrimSpace(style)); m != nil {
		n, _ := strconv.Atoi(m[2])
		return n
	}
	return 0
}

// --- pptx ---

var slideRe = regexp.MustCompile(`^ppt/slides/slide(\d+)\.xml$`)

func pptxText(data []byte) (*Doc, error) {
	z, err := openZip(data)
	if err != nil {
		return nil, err
	}
	type slide struct {
		n    int
		name string
	}
	var slides []slide
	for _, f := range z.File {
		if m := slideRe.FindStringSubmatch(f.Name); m != nil {
			n, _ := strconv.Atoi(m[1])
			slides = append(slides, slide{n, f.Name})
		}
	}
	if len(slides) == 0 {
		return nil, errNotOffice
	}
	sort.Slice(slides, func(i, j int) bool { return slides[i].n < slides[j].n })
	if len(slides) > maxSlides {
		slides = slides[:maxSlides]
	}
	d := &Doc{}
	total := 0
	for i, s := range slides {
		if total > MaxChars {
			break // the caller cuts the text at MaxChars anyway
		}
		b, err := zipFile(z, s.name)
		if err != nil {
			return nil, err
		}
		text := drawingText(b)
		if strings.TrimSpace(text) == "" {
			d.Empty++
		}
		total += len(text)
		d.Pages = append(d.Pages, Page{Number: i + 1, Text: text})
	}
	return d, nil
}

// drawingText reads DrawingML paragraphs (<a:p><a:r><a:t>).
func drawingText(b []byte) string {
	dec := xml.NewDecoder(bytes.NewReader(b))
	var out, para strings.Builder
	inText := false
	for {
		tok, err := dec.Token()
		if err != nil {
			break
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "t":
				inText = true
			case "br":
				para.WriteByte('\n')
			}
		case xml.EndElement:
			switch t.Name.Local {
			case "t":
				inText = false
			case "p":
				if s := strings.TrimSpace(para.String()); s != "" {
					out.WriteString(s)
					out.WriteByte('\n')
				}
				para.Reset()
			}
		case xml.CharData:
			if inText {
				para.Write(t)
			}
		}
	}
	return out.String()
}

// --- xlsx ---

func xlsxText(data []byte) (*Doc, error) {
	z, err := openZip(data)
	if err != nil {
		return nil, err
	}
	shared, err := sharedStrings(z)
	if err != nil {
		return nil, err
	}
	sheets, err := workbookSheets(z)
	if err != nil {
		return nil, err
	}
	if len(sheets) > maxSheets {
		sheets = sheets[:maxSheets]
	}
	d := &Doc{}
	total := 0
	for i, sh := range sheets {
		if total > MaxChars {
			break // the caller cuts the text at MaxChars anyway
		}
		b, err := zipFile(z, sh.path)
		if err != nil {
			return nil, err
		}
		if b == nil {
			continue
		}
		text := sheetText(sh.name, b, shared, MaxChars+1-total)
		if text == "" {
			d.Empty++
		}
		total += len(text)
		d.Pages = append(d.Pages, Page{Number: i + 1, Text: text})
	}
	if len(d.Pages) == 0 {
		return nil, errNotOffice
	}
	return d, nil
}

func sharedStrings(z *zipBox) ([]string, error) {
	b, err := zipFile(z, "xl/sharedStrings.xml")
	if err != nil || b == nil {
		return nil, err
	}
	dec := xml.NewDecoder(bytes.NewReader(b))
	var out []string
	var cur strings.Builder
	inT, inSI := false, false
	for {
		tok, err := dec.Token()
		if err != nil {
			break
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "si":
				inSI = true
				cur.Reset()
			case "t":
				inT = inSI
			case "rPh": // phonetic hints, not content
				_ = dec.Skip()
			}
		case xml.EndElement:
			switch t.Name.Local {
			case "t":
				inT = false
			case "si":
				out = append(out, cur.String())
				inSI = false
				if len(out) >= maxShared {
					return out, nil
				}
			}
		case xml.CharData:
			if inT {
				writeCapped(&cur, t, maxCell)
			}
		}
	}
	return out, nil
}

// writeCapped appends p to b but keeps b at no more than max bytes, cutting at
// a character boundary. A single text token can be as large as the whole part
// (the XML decoder hands over a long text in one piece), so checking the
// length before the write bounds nothing.
func writeCapped(b *strings.Builder, p []byte, max int) {
	room := max - b.Len()
	if room <= 0 || len(p) == 0 {
		return
	}
	if len(p) > room {
		p = p[:room]
		for i := 0; i < utf8.UTFMax-1 && len(p) > 0; i++ { // drop a cut-off last character
			if r, size := utf8.DecodeLastRune(p); r != utf8.RuneError || size != 1 {
				break
			}
			p = p[:len(p)-1]
		}
	}
	b.Write(p)
}

type sheetRef struct{ name, path string }

func workbookSheets(z *zipBox) ([]sheetRef, error) {
	wb, err := zipFile(z, "xl/workbook.xml")
	if err != nil {
		return nil, err
	}
	rels, err := zipFile(z, "xl/_rels/workbook.xml.rels")
	if err != nil {
		return nil, err
	}
	var w struct {
		Sheets []struct {
			Name string `xml:"name,attr"`
			RID  string `xml:"http://schemas.openxmlformats.org/officeDocument/2006/relationships id,attr"`
		} `xml:"sheets>sheet"`
	}
	var r struct {
		Rel []struct {
			ID     string `xml:"Id,attr"`
			Target string `xml:"Target,attr"`
		} `xml:"Relationship"`
	}
	if wb == nil || xml.Unmarshal(wb, &w) != nil {
		return nil, errNotOffice
	}
	_ = xml.Unmarshal(rels, &r)
	targets := map[string]string{}
	for _, rel := range r.Rel {
		t := strings.TrimPrefix(rel.Target, "/")
		if !strings.HasPrefix(t, "xl/") {
			t = "xl/" + t
		}
		targets[rel.ID] = t
	}
	out := make([]sheetRef, 0, len(w.Sheets))
	for i, s := range w.Sheets {
		p := targets[s.RID]
		if p == "" {
			p = fmt.Sprintf("xl/worksheets/sheet%d.xml", i+1)
		}
		out = append(out, sheetRef{s.Name, p})
	}
	return out, nil
}

type xcell struct {
	col int
	v   string
}

// sheetText writes a table as "Header: value; Header: value" lines, which
// keeps every value next to its column name for search. Rows are sparse (no
// padding to the widest column) and the output stops at about limit bytes.
func sheetText(title string, b []byte, shared []string, limit int) string {
	dec := xml.NewDecoder(bytes.NewReader(b))
	var out strings.Builder
	if title != "" {
		out.WriteString("## " + title + "\n\n")
	}
	head := out.Len()
	var (
		header   map[int]string
		headCols []xcell
		row      []xcell
		nextCol  int
		cellType string
		ref      string
		val      strings.Builder
		inV      bool
	)
	endRow := func() {
		if len(row) == 0 {
			return
		}
		sort.SliceStable(row, func(i, j int) bool { return row[i].col < row[j].col })
		if header == nil {
			header = make(map[int]string, len(row))
			for _, c := range row {
				header[c.col] = c.v
			}
			headCols = row
			row = nil
			return
		}
		for n, c := range row {
			if n > 0 {
				out.WriteString("; ")
			}
			if h := header[c.col]; h != "" {
				out.WriteString(h)
				out.WriteString(": ")
			}
			out.WriteString(c.v)
			if out.Len() > limit {
				return
			}
		}
		out.WriteByte('\n')
		row = row[:0]
	}
	for out.Len() <= limit {
		tok, err := dec.Token()
		if err != nil {
			break
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "row":
				row = row[:0]
				nextCol = 0
			case "c":
				cellType, ref = attr(t, "t"), attr(t, "r")
				val.Reset()
			case "v", "t":
				inV = true
			}
		case xml.EndElement:
			switch t.Name.Local {
			case "v", "t":
				inV = false
			case "c":
				v := val.String()
				if cellType == "s" {
					if i, err := strconv.Atoi(strings.TrimSpace(v)); err == nil && i >= 0 && i < len(shared) {
						v = shared[i]
					}
				}
				col := colIndex(ref)
				if col < 0 {
					col = nextCol
				}
				nextCol = col + 1
				if col >= maxColumn {
					continue
				}
				if v = strings.TrimSpace(v); v != "" {
					row = append(row, xcell{col, v})
				}
			case "row":
				endRow()
			}
		case xml.CharData:
			if inV {
				writeCapped(&val, t, maxCell)
			}
		}
	}
	if header == nil {
		return ""
	}
	if out.Len() == head {
		// Only one non-empty row: it is data, not a header.
		parts := make([]string, 0, len(headCols))
		for _, c := range headCols {
			parts = append(parts, c.v)
		}
		out.WriteString(strings.Join(parts, " | ") + "\n")
	}
	return out.String()
}

// colIndex turns "C7" into 2.
func colIndex(ref string) int {
	n := 0
	i := 0
	for ; i < len(ref) && ref[i] >= 'A' && ref[i] <= 'Z'; i++ {
		if n = n*26 + int(ref[i]-'A'+1); n > maxColumn*26 {
			break
		}
	}
	if i == 0 {
		return -1
	}
	return n - 1
}
