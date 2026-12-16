package extract

import (
	"encoding/csv"
	"io"
	"strings"

	"golang.org/x/net/html"
)

func csvText(s string) (*Doc, error) {
	first, _, _ := strings.Cut(s, "\n")
	comma := ','
	best := strings.Count(first, ",")
	for _, c := range []rune{';', '\t', '|'} {
		if n := strings.Count(first, string(c)); n > best {
			comma, best = c, n
		}
	}
	r := csv.NewReader(strings.NewReader(s))
	r.Comma = comma
	r.LazyQuotes = true
	r.FieldsPerRecord = -1
	var rows [][]string
	for {
		rec, err := r.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			continue
		}
		for i := range rec {
			rec[i] = strings.TrimSpace(rec[i])
		}
		rows = append(rows, rec)
	}
	return &Doc{Pages: []Page{{Number: 1, Text: rowsText("", rows)}}}, nil
}

var (
	skipTags  = map[string]bool{"script": true, "style": true, "noscript": true, "template": true, "svg": true, "head": true, "nav": true, "footer": true, "iframe": true}
	blockTags = map[string]bool{"p": true, "div": true, "section": true, "article": true, "main": true, "header": true, "aside": true,
		"ul": true, "ol": true, "table": true, "tr": true, "blockquote": true, "pre": true, "figure": true, "dl": true, "form": true}
	headTags = map[string]int{"h1": 1, "h2": 2, "h3": 3, "h4": 4, "h5": 5, "h6": 6}
)

func htmlText(s string) (*Doc, error) {
	z := html.NewTokenizer(strings.NewReader(s))
	var b strings.Builder
	skip := 0
	title := ""
	inTitle := false
	for {
		tt := z.Next()
		switch tt {
		case html.ErrorToken:
			text := b.String()
			if title != "" && !strings.Contains(text, title) {
				text = "# " + title + "\n\n" + text
			}
			return &Doc{Pages: []Page{{Number: 1, Text: text}}}, nil
		case html.StartTagToken, html.SelfClosingTagToken:
			name, _ := z.TagName()
			tag := string(name)
			if tag == "title" {
				inTitle = true
				continue
			}
			if skipTags[tag] {
				if tt == html.StartTagToken {
					skip++
				}
				continue
			}
			switch {
			case headTags[tag] > 0:
				b.WriteString("\n\n" + strings.Repeat("#", headTags[tag]) + " ")
			case tag == "li":
				b.WriteString("\n- ")
			case tag == "br":
				b.WriteString("\n")
			case tag == "td" || tag == "th":
				b.WriteString(" | ")
			case blockTags[tag]:
				b.WriteString("\n\n")
			}
		case html.EndTagToken:
			name, _ := z.TagName()
			tag := string(name)
			if tag == "title" {
				inTitle = false
				continue
			}
			if skipTags[tag] && skip > 0 {
				skip--
				continue
			}
			if headTags[tag] > 0 || blockTags[tag] {
				b.WriteString("\n\n")
			}
		case html.TextToken:
			if inTitle {
				title = strings.TrimSpace(string(z.Text()))
				continue
			}
			if skip > 0 {
				continue
			}
			raw := z.Raw()
			words := strings.Join(strings.Fields(string(z.Text())), " ")
			if words == "" {
				if len(raw) > 0 {
					b.WriteString(" ")
				}
				continue
			}
			if strings.ContainsRune(" \t\n\r", rune(raw[0])) {
				b.WriteString(" ")
			}
			b.WriteString(words + spaceAfter(raw))
		}
	}
}

// spaceAfter keeps a separating space when the raw text ended in whitespace,
// so "<b>one</b> two" does not become "onetwo".
func spaceAfter(raw []byte) string {
	if len(raw) > 0 && strings.ContainsRune(" \t\n\r", rune(raw[len(raw)-1])) {
		return " "
	}
	return ""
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
