package extract

import (
	"archive/zip"
	"bytes"
	"errors"
	"fmt"
	"strings"
	"testing"
)

func zipOf(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	z := zip.NewWriter(&buf)
	for name, body := range files {
		w, err := z.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		w.Write([]byte(body))
	}
	z.Close()
	return buf.Bytes()
}

func mustText(t *testing.T, name string, data []byte) string {
	t.Helper()
	d, err := File(name, data)
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return d.Text()
}

func TestDocx(t *testing.T) {
	doc := `<w:document xmlns:w="w"><w:body>
<w:p><w:pPr><w:pStyle w:val="Heading1"/></w:pPr><w:r><w:t>Доставка</w:t></w:r></w:p>
<w:p><w:r><w:t xml:space="preserve">Курьер привозит </w:t></w:r><w:r><w:t>за два дня.</w:t></w:r></w:p>
<w:tbl><w:tr><w:tc><w:p><w:r><w:t>Город</w:t></w:r></w:p></w:tc><w:tc><w:p><w:r><w:t>Срок</w:t></w:r></w:p></w:tc></w:tr>
<w:tr><w:tc><w:p><w:r><w:t>Казань</w:t></w:r></w:p></w:tc><w:tc><w:p><w:r><w:t>3 дня</w:t></w:r></w:p></w:tc></w:tr></w:tbl>
</w:body></w:document>`
	got := mustText(t, "a.docx", zipOf(t, map[string]string{"word/document.xml": doc}))
	for _, want := range []string{"# Доставка", "Курьер привозит за два дня.", "| Казань | 3 дня |"} {
		if !strings.Contains(got, want) {
			t.Errorf("docx text lacks %q:\n%s", want, got)
		}
	}
}

func TestXlsxRowsKeepHeaders(t *testing.T) {
	files := map[string]string{
		"xl/workbook.xml":            `<workbook xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships"><sheets><sheet name="Цены" r:id="rId1"/></sheets></workbook>`,
		"xl/_rels/workbook.xml.rels": `<Relationships><Relationship Id="rId1" Target="worksheets/sheet1.xml"/></Relationships>`,
		"xl/sharedStrings.xml":       `<sst><si><t>Товар</t></si><si><t>Цена</t></si><si><t>Чайник</t></si></sst>`,
		"xl/worksheets/sheet1.xml": `<worksheet><sheetData>
<row><c r="A1" t="s"><v>0</v></c><c r="B1" t="s"><v>1</v></c></row>
<row><c r="A2" t="s"><v>2</v></c><c r="C2"><v>7</v></c><c r="B2"><v>1990</v></c></row>
</sheetData></worksheet>`,
	}
	got := mustText(t, "p.xlsx", zipOf(t, files))
	if !strings.Contains(got, "## Цены") || !strings.Contains(got, "Товар: Чайник; Цена: 1990; 7") {
		t.Fatalf("xlsx text:\n%s", got)
	}
}

func TestPptxSlidesArePages(t *testing.T) {
	slide := func(s string) string {
		return `<p:sld xmlns:a="a" xmlns:p="p"><a:p><a:r><a:t>` + s + `</a:t></a:r></a:p></p:sld>`
	}
	d, err := File("s.pptx", zipOf(t, map[string]string{
		"ppt/slides/slide2.xml":  slide("Второй"),
		"ppt/slides/slide10.xml": slide("Десятый"),
		"ppt/slides/slide1.xml":  slide("Первый"),
	}))
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Pages) != 3 || !strings.Contains(d.Pages[0].Text, "Первый") || !strings.Contains(d.Pages[2].Text, "Десятый") {
		t.Fatalf("slides out of order: %+v", d.Pages)
	}
}

func TestHTMLDropsScriptsKeepsStructure(t *testing.T) {
	page := `<html><head><title>Справка</title><script>var x="секрет"</script></head><body>
<nav>Меню</nav><h2>Возврат</h2><p>Вернуть товар можно <b>в течение</b> 14 дней.</p><ul><li>чек</li><li>паспорт</li></ul></body></html>`
	got := mustText(t, "a.html", []byte(page))
	for _, want := range []string{"# Справка", "## Возврат", "Вернуть товар можно в течение 14 дней.", "- чек"} {
		if !strings.Contains(got, want) {
			t.Errorf("html lacks %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "секрет") || strings.Contains(got, "Меню") {
		t.Errorf("html kept script or nav:\n%s", got)
	}
}

func TestCSVDelimiterAndCP1251(t *testing.T) {
	got := mustText(t, "a.csv", []byte("Имя;Город\nАнна;Москва\n"))
	if !strings.Contains(got, "Имя: Анна; Город: Москва") {
		t.Fatalf("csv: %q", got)
	}
	// "Привет" in Windows-1251
	cp := []byte{0xCF, 0xF0, 0xE8, 0xE2, 0xE5, 0xF2, 0x20, 0xA8, 0xEB, 0xEA, 0xE0}
	if got := mustText(t, "a.txt", cp); got != "Привет Ёлка" {
		t.Fatalf("cp1251: %q", got)
	}
}

// minimalPDF builds a valid one-page PDF per text, with a correct xref table.
func minimalPDF(pages ...string) []byte {
	var b bytes.Buffer
	var offsets []int
	obj := func(body string) {
		offsets = append(offsets, b.Len())
		fmt.Fprintf(&b, "%d 0 obj\n%s\nendobj\n", len(offsets), body)
	}
	b.WriteString("%PDF-1.4\n")
	n := len(pages)
	kids := make([]string, n)
	for i := range pages {
		kids[i] = fmt.Sprintf("%d 0 R", 4+i*2)
	}
	obj("<< /Type /Catalog /Pages 2 0 R >>")
	obj(fmt.Sprintf("<< /Type /Pages /Kids [%s] /Count %d >>", strings.Join(kids, " "), n))
	obj("<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica /Encoding /WinAnsiEncoding >>")
	for i, text := range pages {
		obj(fmt.Sprintf("<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Resources << /Font << /F1 3 0 R >> >> /Contents %d 0 R >>", 5+i*2))
		stream := ""
		if text != "" {
			stream = fmt.Sprintf("BT /F1 12 Tf 72 720 Td (%s) Tj ET", text)
		}
		obj(fmt.Sprintf("<< /Length %d >>\nstream\n%s\nendstream", len(stream), stream))
	}
	xref := b.Len()
	fmt.Fprintf(&b, "xref\n0 %d\n0000000000 65535 f \n", len(offsets)+1)
	for _, o := range offsets {
		fmt.Fprintf(&b, "%010d 00000 n \n", o)
	}
	fmt.Fprintf(&b, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(offsets)+1, xref)
	return b.Bytes()
}

func TestPDFPagesAndScans(t *testing.T) {
	d, err := File("a.pdf", minimalPDF("Delivery takes two days", ""))
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Pages) != 2 || !strings.Contains(d.Pages[0].Text, "Delivery takes two days") {
		t.Fatalf("pdf pages: %+v", d.Pages)
	}
	if d.Empty != 1 {
		t.Fatalf("empty pages = %d, want 1", d.Empty)
	}
	if _, err := File("b.pdf", []byte("not a pdf")); err == nil {
		t.Fatal("garbage PDF accepted")
	}
}

func TestUnsupported(t *testing.T) {
	if _, err := File("a.exe", []byte("MZ")); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("err = %v", err)
	}
}

// pdfWithStream is a one-page PDF whose content stream is given as is.
func pdfWithStream(stream string) []byte {
	var b bytes.Buffer
	var offsets []int
	obj := func(body string) {
		offsets = append(offsets, b.Len())
		fmt.Fprintf(&b, "%d 0 obj\n%s\nendobj\n", len(offsets), body)
	}
	b.WriteString("%PDF-1.4\n")
	obj("<< /Type /Catalog /Pages 2 0 R >>")
	obj("<< /Type /Pages /Kids [4 0 R] /Count 1 >>")
	obj("<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica /Encoding /WinAnsiEncoding >>")
	obj("<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Resources << /Font << /F1 3 0 R >> >> /Contents 5 0 R >>")
	obj(fmt.Sprintf("<< /Length %d >>\nstream\n%s\nendstream", len(stream), stream))
	xref := b.Len()
	fmt.Fprintf(&b, "xref\n0 %d\n0000000000 65535 f \n", len(offsets)+1)
	for _, o := range offsets {
		fmt.Fprintf(&b, "%010d 00000 n \n", o)
	}
	fmt.Fprintf(&b, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(offsets)+1, xref)
	return b.Bytes()
}

// Text moved with Td, TD, T* and the quote operators (and not only Tm) must
// land on separate lines, or the last word of one line sticks to the first of
// the next ("March.They") and neither is found by a search.
func TestPDFLineMovingOperators(t *testing.T) {
	for name, stream := range map[string]string{
		"Td":    "BT /F1 12 Tf 72 720 Td (alpha line one) Tj 0 -16 Td (beta line two) Tj ET",
		"TD":    "BT /F1 12 Tf 72 720 Td (alpha line one) Tj 0 -16 TD (beta line two) Tj ET",
		"T*":    "BT /F1 12 Tf 16 TL 72 720 Td (alpha line one) Tj T* (beta line two) Tj ET",
		"quote": "BT /F1 12 Tf 16 TL 72 720 Td (alpha line one) Tj (beta line two) ' ET",
	} {
		d, err := File("a.pdf", pdfWithStream(stream))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		got := d.Pages[0].Text
		if got != "alpha line one\nbeta line two\n" {
			t.Errorf("%s: text = %q", name, got)
		}
	}
}
