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
)

// maxPart bounds one XML part inside an Office file (zip bombs).
const maxPart = 256 << 20

var errNotOffice = errors.New("file is damaged or not an Office document")

func openZip(data []byte) (*zip.Reader, error) {
	z, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, errNotOffice
	}
	return z, nil
}

func zipFile(z *zip.Reader, name string) ([]byte, error) {
	for _, f := range z.File {
		if f.Name == name {
			rc, err := f.Open()
			if err != nil {
				return nil, err
			}
			defer rc.Close()
			return readAllLimited(rc, maxPart)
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
		if err == io.EOF {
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
	d := &Doc{}
	for i, s := range slides {
		b, err := zipFile(z, s.name)
		if err != nil {
			return nil, err
		}
		text := drawingText(b)
		if strings.TrimSpace(text) == "" {
			d.Empty++
		}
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
	d := &Doc{}
	for i, sh := range sheets {
		b, err := zipFile(z, sh.path)
		if err != nil {
			return nil, err
		}
		if b == nil {
			continue
		}
		rows := sheetRows(b, shared)
		text := rowsText(sh.name, rows)
		if text == "" {
			d.Empty++
		}
		d.Pages = append(d.Pages, Page{Number: i + 1, Text: text})
	}
	if len(d.Pages) == 0 {
		return nil, errNotOffice
	}
	return d, nil
}

func sharedStrings(z *zip.Reader) ([]string, error) {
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
				dec.Skip()
			}
		case xml.EndElement:
			switch t.Name.Local {
			case "t":
				inT = false
			case "si":
				out = append(out, cur.String())
				inSI = false
			}
		case xml.CharData:
			if inT {
				cur.Write(t)
			}
		}
	}
	return out, nil
}

type sheetRef struct{ name, path string }

func workbookSheets(z *zip.Reader) ([]sheetRef, error) {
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

func sheetRows(b []byte, shared []string) [][]string {
	dec := xml.NewDecoder(bytes.NewReader(b))
	var rows [][]string
	var row []string
	var cellType, ref string
	var val strings.Builder
	inV := false
	for {
		tok, err := dec.Token()
		if err != nil {
			break
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "row":
				row = nil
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
					if i, err := strconv.Atoi(v); err == nil && i >= 0 && i < len(shared) {
						v = shared[i]
					}
				}
				col := colIndex(ref)
				if col < 0 {
					col = len(row)
				}
				if col > 16384 {
					continue
				}
				for len(row) <= col {
					row = append(row, "")
				}
				row[col] = strings.TrimSpace(v)
			case "row":
				rows = append(rows, row)
			}
		case xml.CharData:
			if inV {
				val.Write(t)
			}
		}
	}
	return rows
}

// colIndex turns "C7" into 2.
func colIndex(ref string) int {
	n := 0
	i := 0
	for ; i < len(ref) && ref[i] >= 'A' && ref[i] <= 'Z'; i++ {
		n = n*26 + int(ref[i]-'A'+1)
	}
	if i == 0 {
		return -1
	}
	return n - 1
}

// rowsText writes a table as "Header: value; Header: value" lines, which
// keeps every value next to its column name for search.
func rowsText(title string, rows [][]string) string {
	var nonEmpty [][]string
	for _, r := range rows {
		if strings.Join(r, "") != "" {
			nonEmpty = append(nonEmpty, r)
		}
	}
	if len(nonEmpty) == 0 {
		return ""
	}
	var b strings.Builder
	if title != "" {
		b.WriteString("## " + title + "\n\n")
	}
	header := nonEmpty[0]
	if len(nonEmpty) == 1 {
		b.WriteString(strings.Join(header, " | ") + "\n")
		return b.String()
	}
	for _, r := range nonEmpty[1:] {
		parts := make([]string, 0, len(r))
		for i, v := range r {
			if v == "" {
				continue
			}
			if i < len(header) && header[i] != "" {
				parts = append(parts, header[i]+": "+v)
			} else {
				parts = append(parts, v)
			}
		}
		b.WriteString(strings.Join(parts, "; ") + "\n")
	}
	return b.String()
}
