package extract

import (
	"archive/zip"
	"bytes"
	"errors"
	"fmt"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"mercury/internal/testenv"
)

func xlsxBomb(sharedLen, refs, wideRows int) []byte {
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	add := func(name, s string) { w, _ := z.Create(name); w.Write([]byte(s)) }
	add("xl/workbook.xml", `<workbook xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships"><sheets><sheet name="S" r:id="rId1"/></sheets></workbook>`)
	add("xl/_rels/workbook.xml.rels", `<Relationships><Relationship Id="rId1" Target="worksheets/sheet1.xml"/></Relationships>`)
	add("xl/sharedStrings.xml", `<sst><si><t>`+strings.Repeat("A", sharedLen)+`</t></si></sst>`)
	var sh strings.Builder
	sh.WriteString(`<worksheet><sheetData><row><c r="A1"><v>h</v></c></row>`)
	for i := 0; i < refs; i++ {
		sh.WriteString(`<row><c t="s"><v>0</v></c></row>`)
	}
	for i := 0; i < wideRows; i++ {
		sh.WriteString(`<row><c r="XFD` + strconv.Itoa(i+2) + `"/></row>`)
	}
	sh.WriteString(`</sheetData></worksheet>`)
	add("xl/worksheets/sheet1.xml", sh.String())
	z.Close()
	return b.Bytes()
}

func allocated(f func()) uint64 {
	var m0, m1 runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&m0)
	f()
	runtime.ReadMemStats(&m1)
	return m1.TotalAlloc - m0.TotalAlloc
}

func TestXlsxAmplificationIsBounded(t *testing.T) {
	cases := map[string][]byte{
		"wide rows":     xlsxBomb(10, 0, 20000),
		"big shared":    xlsxBomb(12<<20, 50, 0),
		"many refs":     xlsxBomb(50000, 20000, 0),
		"wide and refs": xlsxBomb(1000, 2000, 5000),
	}
	// Nothing in this package runs in parallel, so TotalAlloc is this call's.
	// Measured without the race detector: 61 MB for the "big shared" case (a
	// 12 MB string: 12 MB for the unpacked part, about 32 MB for the XML
	// decoder's text buffer, the rest for the output). The race-built run on
	// CI measured about 1.5 times what the plain build does for the same code,
	// so the bound is doubled there.
	bound := testenv.Scale[uint64](100<<20, 2)
	for name, data := range cases {
		var d *Doc
		var err error
		n := allocated(func() { d, err = File("x.xlsx", data) })
		if err != nil && !errors.Is(err, ErrTruncated) {
			t.Fatalf("%s: %v", name, err)
		}
		if n > bound {
			t.Errorf("%s: %d-byte file allocated %d MB (bound %d MB)", name, len(data), n>>20, bound>>20)
		}
		if d == nil || len(d.Text()) > MaxChars+64 {
			t.Errorf("%s: output not bounded", name)
		}
	}
}

func TestXlsxTruncatesLargeSheet(t *testing.T) {
	d, err := File("x.xlsx", xlsxBomb(60000, 2000, 0))
	if !errors.Is(err, ErrTruncated) || d == nil || len(d.Text()) != MaxChars {
		t.Fatalf("err=%v, doc=%v", err, d != nil)
	}
}

func TestZipTotalBudget(t *testing.T) {
	// Parts that are each fine but together exceed the budget.
	files := map[string]string{
		"xl/workbook.xml":          `<workbook xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships"><sheets><sheet name="S" r:id="rId1"/></sheets></workbook>`,
		"xl/sharedStrings.xml":     `<sst>` + strings.Repeat(" ", 40<<20) + `</sst>`,
		"xl/worksheets/sheet1.xml": `<worksheet>` + strings.Repeat(" ", 40<<20) + `</worksheet>`,
	}
	if _, err := File("x.xlsx", zipOf(t, files)); err == nil {
		t.Fatal("total unpacked size not capped")
	}
}

func TestSheetAndSlideCaps(t *testing.T) {
	files := map[string]string{}
	var sheets, rels strings.Builder
	for i := 1; i <= maxSheets+50; i++ {
		fmt.Fprintf(&sheets, `<sheet name="S%d" r:id="r%d"/>`, i, i)
		fmt.Fprintf(&rels, `<Relationship Id="r%d" Target="worksheets/sheet%d.xml"/>`, i, i)
		files[fmt.Sprintf("xl/worksheets/sheet%d.xml", i)] = `<worksheet><sheetData><row><c><v>a</v></c></row></sheetData></worksheet>`
	}
	files["xl/workbook.xml"] = `<workbook xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships"><sheets>` + sheets.String() + `</sheets></workbook>`
	files["xl/_rels/workbook.xml.rels"] = `<Relationships>` + rels.String() + `</Relationships>`
	d, err := File("x.xlsx", zipOf(t, files))
	if err != nil || len(d.Pages) != maxSheets {
		t.Fatalf("pages=%d err=%v", len(d.Pages), err)
	}
}

// pdfWithRuns builds one page with n text runs, each at its own Y.
func pdfWithRuns(n int) []byte {
	var c strings.Builder
	c.WriteString("BT /F1 1 Tf\n")
	for i := 0; i < n; i++ {
		fmt.Fprintf(&c, "1 0 0 1 0 %d Tm(a)Tj\n", i)
	}
	c.WriteString("ET")
	var b bytes.Buffer
	var offs []int
	obj := func(body string) {
		offs = append(offs, b.Len())
		fmt.Fprintf(&b, "%d 0 obj\n%s\nendobj\n", len(offs), body)
	}
	b.WriteString("%PDF-1.4\n")
	obj("<< /Type /Catalog /Pages 2 0 R >>")
	obj("<< /Type /Pages /Kids [4 0 R] /Count 1 >>")
	obj("<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>")
	obj("<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Resources << /Font << /F1 3 0 R >> >> /Contents 5 0 R >>")
	obj(fmt.Sprintf("<< /Length %d >>\nstream\n%s\nendstream", c.Len(), c.String()))
	x := b.Len()
	fmt.Fprintf(&b, "xref\n0 %d\n0000000000 65535 f \n", len(offs)+1)
	for _, o := range offs {
		fmt.Fprintf(&b, "%010d 00000 n \n", o)
	}
	fmt.Fprintf(&b, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(offs)+1, x)
	return b.Bytes()
}

func TestPDFManyRunsIsFast(t *testing.T) {
	data := pdfWithRuns(160000)
	start := time.Now()
	d, err := File("x.pdf", data)
	el := time.Since(start)
	if el > testenv.Scale(3*time.Second, 5) { // the race detector slows the parser several times
		t.Fatalf("160k runs took %v", el)
	}
	if err != nil && !errors.Is(err, ErrTruncated) {
		t.Fatal(err)
	}
	if d == nil || len(d.Pages) != 1 {
		t.Fatal("no page")
	}
}

func TestPDFRowsStillOrdered(t *testing.T) {
	d, err := File("x.pdf", minimalPDF("Hello world"))
	if err != nil || !strings.Contains(d.Text(), "Hello world") {
		t.Fatalf("%v %+v", err, d)
	}
}
