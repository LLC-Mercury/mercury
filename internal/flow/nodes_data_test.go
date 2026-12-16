package flow

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"mercury/internal/egress"
)

// ---- list_op ----

func people() []any {
	v, _ := parseJSONValue(`[
		{"name": "Bob", "age": 30, "city": "Paris", "user": {"tag": "b"}},
		{"name": "alice", "age": 25, "city": "Rome", "user": {"tag": "a"}},
		{"name": "Carl", "age": "41", "city": "paris", "user": {"tag": "c"}},
		{"name": "dave", "city": "Oslo"}
	]`)
	return v.([]any)
}

func runListOp(t *testing.T, items any, ops ...ListOp) (map[string]any, error) {
	t.Helper()
	sc := newScope(nil)
	sc.set("src", map[string]any{"items": items, "min": float64(26), "city": "PARIS"})
	n := &listOpNode{Items: "{{src.items}}", Ops: ops}
	res, err := n.run(context.Background(), &exec{r: &runState{}, sc: sc})
	if err != nil {
		return nil, err
	}
	return res.outputs, nil
}

func names(t *testing.T, out map[string]any) string {
	t.Helper()
	var s []string
	for _, it := range out["result"].([]any) {
		if m, ok := it.(map[string]any); ok {
			s = append(s, toText(m["name"]))
		} else {
			s = append(s, toText(it))
		}
	}
	return strings.Join(s, ",")
}

func intp(n int) *int { return &n }

func TestListOps(t *testing.T) {
	cases := []struct {
		name string
		ops  []ListOp
		want string
	}{
		{"no ops", nil, "Bob,alice,Carl,dave"},
		{"filter equals", []ListOp{{Kind: "filter", Field: "city", Op: "equals", Value: "{{src.city}}"}}, "Bob,Carl"},
		{"filter gt ref", []ListOp{{Kind: "filter", Field: "age", Op: "gt", Value: "{{src.min}}"}}, "Bob,Carl"},
		{"filter empty", []ListOp{{Kind: "filter", Field: "age", Op: "empty"}}, "dave"},
		{"filter starts_with", []ListOp{{Kind: "filter", Field: "name", Op: "starts_with", Value: "c"}}, "Carl"},
		{"filter nested", []ListOp{{Kind: "filter", Field: "user.tag", Op: "equals", Value: "a"}}, "alice"},
		{"sort numbers asc", []ListOp{{Kind: "sort", Field: "age"}}, "alice,Bob,Carl,dave"},
		{"sort numbers desc", []ListOp{{Kind: "sort", Field: "age", Order: "desc"}}, "Carl,Bob,alice,dave"},
		{"sort text ignores case", []ListOp{{Kind: "sort", Field: "name"}}, "alice,Bob,Carl,dave"},
		{"sort text desc", []ListOp{{Kind: "sort", Field: "name", Order: "desc"}}, "dave,Carl,Bob,alice"},
		{"unique by field", []ListOp{{Kind: "unique", Field: "city"}}, "Bob,alice,Carl,dave"},
		{"slice", []ListOp{{Kind: "slice", Offset: 1, Limit: intp(2)}}, "alice,Carl"},
		{"slice to end", []ListOp{{Kind: "slice", Offset: 2}}, "Carl,dave"},
		{"slice past end", []ListOp{{Kind: "slice", Offset: 10, Limit: intp(3)}}, ""},
		{"slice zero", []ListOp{{Kind: "slice", Limit: intp(0)}}, ""},
		{"pluck", []ListOp{{Kind: "pluck", Field: "name"}}, "Bob,alice,Carl,dave"},
		{"chain", []ListOp{
			{Kind: "filter", Field: "age", Op: "not_empty"},
			{Kind: "sort", Field: "age", Order: "desc"},
			{Kind: "pluck", Field: "name"},
			{Kind: "slice", Limit: intp(2)},
		}, "Carl,Bob"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			in := people()
			out, err := runListOp(t, in, c.ops...)
			if err != nil {
				t.Fatal(err)
			}
			if got := names(t, out); got != c.want {
				t.Fatalf("got %q, want %q", got, c.want)
			}
			if out["count"] != float64(len(out["result"].([]any))) {
				t.Fatalf("count %v", out["count"])
			}
			// The input array is left as it was.
			if !reflect.DeepEqual(in, people()) {
				t.Fatal("the input was changed")
			}
		})
	}

	// unique tells 1 from "1"; unique city is case-sensitive on text.
	out, err := runListOp(t, []any{float64(1), "1", float64(1), float64(2)}, ListOp{Kind: "unique"})
	if err != nil || !reflect.DeepEqual(out["result"], []any{float64(1), "1", float64(2)}) {
		t.Fatalf("unique items: %v %v", out, err)
	}
	// The item itself, with numbers.
	out, err = runListOp(t, []any{float64(3), float64(1), float64(10), float64(2)},
		ListOp{Kind: "filter", Op: "gt", Value: "1"}, ListOp{Kind: "sort"})
	if err != nil || !reflect.DeepEqual(out["result"], []any{float64(2), float64(3), float64(10)}) {
		t.Fatalf("numbers: %v %v", out, err)
	}
	if out["first"] != float64(2) || out["last"] != float64(10) {
		t.Fatalf("first/last: %v %v", out["first"], out["last"])
	}
	// JSON text is read as an array, like the loop does.
	out, err = runListOp(t, `["b", "a"]`, ListOp{Kind: "sort"})
	if err != nil || names(t, out) != "a,b" {
		t.Fatalf("json text: %v %v", out, err)
	}
	// Empty result: first and last are null.
	out, _ = runListOp(t, []any{}, ListOp{Kind: "sort"})
	if out["first"] != nil || out["last"] != nil || out["count"] != float64(0) {
		t.Fatalf("empty: %v", out)
	}
	// Not an array.
	for _, bad := range []any{"hello", map[string]any{"a": 1.0}, float64(3), nil} {
		if _, err := runListOp(t, bad, ListOp{Kind: "sort"}); err == nil || !strings.Contains(err.Error(), "need an array") {
			t.Fatalf("%v: %v", bad, err)
		}
	}
}

func TestListOpCheck(t *testing.T) {
	start := node("start", "start", startNode{Inputs: []InputField{{Name: "items", Type: "json"}}})
	end := node("end", "end", endNode{Outputs: []NamedValue{{Name: "r", Value: "{{list.result}}"}}})
	graph := func(l listOpNode) *Graph {
		return &Graph{Nodes: []Node{start, node("list", "list_op", l), end},
			Edges: []Edge{edge("start", "", "list"), edge("list", "", "end")}}
	}
	eleven := make([]ListOp, 11)
	for i := range eleven {
		eleven[i] = ListOp{Kind: "sort"}
	}
	cases := []struct {
		name string
		l    listOpNode
		want string
	}{
		{"ok", listOpNode{Items: "{{start.items}}", Ops: []ListOp{{Kind: "filter", Field: "a", Op: "gte", Value: "{{start.items}}"},
			{Kind: "sort", Order: "desc"}, {Kind: "unique"}, {Kind: "slice", Limit: intp(0)}, {Kind: "pluck", Field: "a.b"}}}, ""},
		{"no items", listOpNode{}, "required@list"},
		{"unknown kind", listOpNode{Items: "{{start.items}}", Ops: []ListOp{{Kind: "shuffle"}}}, "bad_op@list"},
		{"unknown operator", listOpNode{Items: "{{start.items}}", Ops: []ListOp{{Kind: "filter", Op: "like"}}}, "bad_op@list"},
		{"bad order", listOpNode{Items: "{{start.items}}", Ops: []ListOp{{Kind: "sort", Order: "up"}}}, "bad_op@list"},
		{"pluck needs field", listOpNode{Items: "{{start.items}}", Ops: []ListOp{{Kind: "pluck"}}}, "required@list"},
		{"negative limit", listOpNode{Items: "{{start.items}}", Ops: []ListOp{{Kind: "slice", Limit: intp(-1)}}}, "bad_range@list"},
		{"negative offset", listOpNode{Items: "{{start.items}}", Ops: []ListOp{{Kind: "slice", Offset: -2}}}, "bad_range@list"},
		{"ref in field", listOpNode{Items: "{{start.items}}", Ops: []ListOp{{Kind: "sort", Field: "{{start.items}}"}}}, "bad_field@list"},
		{"too many", listOpNode{Items: "{{start.items}}", Ops: eleven}, "too_many@list"},
		{"missing ref in value", listOpNode{Items: "{{start.items}}", Ops: []ListOp{{Kind: "filter", Op: "equals", Value: "{{nope.x}}"}}}, "missing_ref@list"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := codes(Check(graph(c.l), "flow"))
			if c.want == "" && got != "" || c.want != "" && !strings.Contains(got, c.want) {
				t.Fatalf("issues %q, want %q", got, c.want)
			}
		})
	}
}

// ---- doc_extract ----

func zipBytes(t *testing.T, files map[string]string) []byte {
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
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func runDoc(t *testing.T, d docExtractNode) (map[string]any, error) {
	t.Helper()
	sc := newScope(nil)
	res, err := d.run(context.Background(), &exec{r: &runState{svc: &fakeServices{}}, sc: sc})
	if res == nil && err == nil {
		t.Fatal("no result")
	}
	if err != nil {
		return nil, err
	}
	return res.outputs, nil
}

func errCode(err error) string {
	if err == nil {
		return ""
	}
	return codeOf(err)
}

func TestDocExtract(t *testing.T) {
	const page = `<!doctype html><html><head><title>Delivery  terms</title><style>p{}</style></head>
<body><h1>Delivery</h1><p>The courier comes in two days.</p><script>alert(1)</script></body></html>`
	const table = "city;days\nKazan;3\nOmsk;5\n"
	docx := zipBytes(t, map[string]string{
		"word/document.xml": `<w:document xmlns:w="w"><w:body><w:p><w:r><w:t>Hello from Word</w:t></w:r></w:p></w:body></w:document>`,
		"docProps/core.xml": `<cp:coreProperties xmlns:cp="cp" xmlns:dc="dc"><dc:title>Quarterly plan</dc:title></cp:coreProperties>`,
	})
	png := append([]byte("\x89PNG\r\n\x1a\n"), make([]byte, 64)...)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/page":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			fmt.Fprint(w, page)
		case "/table.csv":
			w.Header().Set("Content-Type", "text/csv")
			fmt.Fprint(w, table)
		case "/download":
			w.Header().Set("Content-Type", "application/octet-stream")
			fmt.Fprint(w, table)
		case "/plan":
			w.Header().Set("Content-Type", "application/octet-stream")
			w.Write(docx)
		case "/report.txt":
			w.Header().Set("Content-Type", "text/plain")
			w.Header().Set("Content-Disposition", `attachment; filename="report.csv"`)
			fmt.Fprint(w, table)
		case "/picture":
			w.Header().Set("Content-Type", "image/png")
			w.Write(png)
		case "/big":
			w.Header().Set("Content-Type", "text/plain")
			chunk := bytes.Repeat([]byte("a"), 1<<20)
			for i := 0; i < 21; i++ {
				if _, err := w.Write(chunk); err != nil {
					return
				}
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	t.Run("html", func(t *testing.T) {
		out, err := runDoc(t, docExtractNode{Source: srv.URL + "/page"})
		if err != nil {
			t.Fatal(err)
		}
		text := out["text"].(string)
		if out["format"] != "html" || out["title"] != "Delivery terms" || !strings.Contains(text, "The courier comes in two days.") ||
			strings.Contains(text, "alert") || out["truncated"] != false || out["pages"] != nil {
			t.Fatalf("%+v", out)
		}
		if out["chars"] != float64(len([]rune(text))) {
			t.Fatalf("chars %v for %d", out["chars"], len([]rune(text)))
		}
	})
	t.Run("csv by content type", func(t *testing.T) {
		out, err := runDoc(t, docExtractNode{Source: srv.URL + "/table.csv"})
		if err != nil || out["format"] != "csv" || !strings.Contains(out["text"].(string), "Kazan") {
			t.Fatalf("%+v %v", out, err)
		}
	})
	t.Run("csv by filename hint", func(t *testing.T) {
		out, err := runDoc(t, docExtractNode{Source: srv.URL + "/download", Filename: "cities.CSV"})
		if err != nil || out["format"] != "csv" {
			t.Fatalf("%+v %v", out, err)
		}
		// Without the hint the bytes look like plain text.
		out, err = runDoc(t, docExtractNode{Source: srv.URL + "/download"})
		if err != nil || out["format"] != "txt" {
			t.Fatalf("%+v %v", out, err)
		}
	})
	t.Run("content-disposition beats text/plain", func(t *testing.T) {
		out, err := runDoc(t, docExtractNode{Source: srv.URL + "/report.txt"})
		if err != nil || out["format"] != "csv" {
			t.Fatalf("%+v %v", out, err)
		}
	})
	t.Run("docx by magic bytes", func(t *testing.T) {
		out, err := runDoc(t, docExtractNode{Source: srv.URL + "/plan"})
		if err != nil || out["format"] != "docx" || out["title"] != "Quarterly plan" || !strings.Contains(out["text"].(string), "Hello from Word") {
			t.Fatalf("%+v %v", out, err)
		}
	})
	t.Run("max chars", func(t *testing.T) {
		out, err := runDoc(t, docExtractNode{Source: srv.URL + "/page", MaxChars: 10})
		if err != nil {
			t.Fatal(err)
		}
		if out["truncated"] != true || len([]rune(out["text"].(string))) != 10 || out["chars"].(float64) <= 10 {
			t.Fatalf("%+v", out)
		}
	})
	t.Run("unsupported", func(t *testing.T) {
		_, err := runDoc(t, docExtractNode{Source: srv.URL + "/picture"})
		if errCode(err) != "unsupported_format" || !strings.Contains(err.Error(), "image/png") {
			t.Fatalf("%v", err)
		}
	})
	t.Run("too large", func(t *testing.T) {
		_, err := runDoc(t, docExtractNode{Source: srv.URL + "/big"})
		if errCode(err) != "too_large" {
			t.Fatalf("%v", err)
		}
	})
	t.Run("not found", func(t *testing.T) {
		_, err := runDoc(t, docExtractNode{Source: srv.URL + "/nothing"})
		if errCode(err) != "http_status" || !strings.Contains(err.Error(), "404") {
			t.Fatalf("%v", err)
		}
	})
	t.Run("unreachable", func(t *testing.T) {
		_, err := runDoc(t, docExtractNode{Source: "http://127.0.0.1:1/x.pdf"})
		if errCode(err) != "unreachable" {
			t.Fatalf("%v", err)
		}
	})

	b64 := base64.StdEncoding.EncodeToString
	t.Run("data url base64", func(t *testing.T) {
		out, err := runDoc(t, docExtractNode{Source: "data:text/csv;base64," + b64([]byte(table))})
		if err != nil || out["format"] != "csv" || !strings.Contains(out["text"].(string), "Omsk") {
			t.Fatalf("%+v %v", out, err)
		}
	})
	t.Run("data url plain", func(t *testing.T) {
		out, err := runDoc(t, docExtractNode{Source: "data:,hello%20world"})
		if err != nil || out["format"] != "txt" || out["text"] != "hello world" {
			t.Fatalf("%+v %v", out, err)
		}
	})
	t.Run("data url docx", func(t *testing.T) {
		out, err := runDoc(t, docExtractNode{Source: "data:application/octet-stream;base64," + b64(docx)})
		if err != nil || out["format"] != "docx" {
			t.Fatalf("%+v %v", out, err)
		}
	})
	t.Run("raw base64 with hint", func(t *testing.T) {
		enc := b64([]byte(page))
		// Line breaks, as mail clients add them, are fine.
		enc = enc[:40] + "\n" + enc[40:]
		out, err := runDoc(t, docExtractNode{Source: enc, Filename: "terms.htm"})
		if err != nil || out["format"] != "html" || out["title"] != "Delivery terms" {
			t.Fatalf("%+v %v", out, err)
		}
	})
	t.Run("base64 too large", func(t *testing.T) {
		_, err := runDoc(t, docExtractNode{Source: strings.Repeat("QUFB", 7<<20+1)})
		if errCode(err) != "too_large" {
			t.Fatalf("%v", err)
		}
	})
	t.Run("not a source", func(t *testing.T) {
		_, err := runDoc(t, docExtractNode{Source: "just some words"})
		if errCode(err) != "bad_source" {
			t.Fatalf("%v", err)
		}
	})
	t.Run("unsupported data", func(t *testing.T) {
		_, err := runDoc(t, docExtractNode{Source: "data:image/png;base64," + b64(png)})
		if errCode(err) != "unsupported_format" {
			t.Fatalf("%v", err)
		}
	})
}

func TestDocExtractCheck(t *testing.T) {
	start := node("start", "start", startNode{Inputs: []InputField{{Name: "url", Type: "text"}}})
	graph := func(d docExtractNode) *Graph {
		return &Graph{Nodes: []Node{start, node("doc", "doc_extract", d),
			node("end", "end", endNode{Outputs: []NamedValue{{Name: "t", Value: "{{doc.text}}"}, {Name: "p", Value: "{{doc.pages}}"}}})},
			Edges: []Edge{edge("start", "", "doc"), edge("doc", "", "end")}}
	}
	for _, c := range []struct {
		d    docExtractNode
		want string
	}{
		{docExtractNode{Source: "{{start.url}}", MaxChars: 1000}, ""},
		{docExtractNode{}, "required@doc"},
		{docExtractNode{Source: "{{start.url}}", MaxChars: 500001}, "bad_range@doc"},
		{docExtractNode{Source: "{{start.url}}", Filename: "{{ghost.name}}"}, "missing_ref@doc"},
	} {
		got := codes(Check(graph(c.d), "flow"))
		if c.want == "" && got != "" || c.want != "" && !strings.Contains(got, c.want) {
			t.Fatalf("%+v: issues %q, want %q", c.d, got, c.want)
		}
	}
}

// Both steps run inside a real flow and feed each other.
func TestDataStepsInAFlow(t *testing.T) {
	s, _, _ := setup(t)
	ctx := context.Background()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/csv")
		fmt.Fprint(w, "name,score\nann,7\nbob,9\n")
	}))
	defer srv.Close()
	g := &Graph{
		Nodes: []Node{
			node("start", "start", startNode{Inputs: []InputField{{Name: "url", Type: "text"}, {Name: "rows", Type: "json"}}}),
			node("doc", "doc_extract", docExtractNode{Source: "{{start.url}}"}),
			node("top", "list_op", listOpNode{Items: "{{start.rows}}", Ops: []ListOp{
				{Kind: "filter", Field: "score", Op: "gte", Value: "5"},
				{Kind: "sort", Field: "score", Order: "desc"},
				{Kind: "pluck", Field: "name"},
			}}),
			node("end", "end", endNode{Outputs: []NamedValue{
				{Name: "format", Value: "{{doc.format}}"}, {Name: "text", Value: "{{doc.text}}"},
				{Name: "best", Value: "{{top.first}}"}, {Name: "names", Value: "{{top.result}}"}, {Name: "n", Value: "{{top.count}}"}}}),
		},
		Edges: []Edge{edge("start", "", "doc"), edge("doc", "", "top"), edge("top", "", "end")},
	}
	id := create(t, s, "flow", g)
	rows := `[{"name": "ann", "score": 7}, {"name": "bob", "score": 9}, {"name": "cid", "score": 2}]`
	res, err := s.Run(ctx, "o1", "vw", id, RunInput{Inputs: map[string]any{"url": srv.URL + "/scores", "rows": rows}}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != "succeeded" || res.Outputs["format"] != "csv" || !strings.Contains(toText(res.Outputs["text"]), "bob") ||
		res.Outputs["best"] != "bob" || res.Outputs["n"] != float64(2) {
		t.Fatalf("%+v", res)
	}
	if b, _ := json.Marshal(res.Outputs["names"]); string(b) != `["bob","ann"]` {
		t.Fatalf("names %s", b)
	}
	// A non-array fails the step with a clear message.
	res, err = s.Run(ctx, "o1", "vw", id, RunInput{Inputs: map[string]any{"url": srv.URL, "rows": `{"a": 1}`}}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != "failed" || res.ErrorNode != "top" || !strings.Contains(res.Error, "array") {
		t.Fatalf("%+v", res)
	}
}

func TestDocExtractUsesHTTPNodeClientChoice(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		fmt.Fprint(w, "hello")
	}))
	defer srv.Close() // listens on 127.0.0.1
	run := func(source string, vars map[string]any) (*fakeServices, error) {
		f := &fakeServices{}
		sc := newScope(nil)
		for k, v := range vars {
			sc.set(k, v.(map[string]any))
		}
		d := docExtractNode{Source: source}
		_, err := d.run(context.Background(), &exec{r: &runState{svc: f}, sc: sc})
		return f, err
	}
	f, err := run(srv.URL+"/a.txt", nil)
	if err != nil || len(f.httpStatic) != 1 || !f.httpStatic[0] {
		t.Fatalf("static address: %v %v", f.httpStatic, err)
	}
	f, _ = run("{{start.url}}", map[string]any{"start": map[string]any{"url": srv.URL + "/a.txt"}})
	if len(f.httpStatic) != 1 || f.httpStatic[0] {
		t.Fatalf("templated address must use the public client: %v", f.httpStatic)
	}
}

// egressServices picks the client like the production wiring does.
type egressServices struct {
	fakeServices
	private, public HTTPDoer
}

func (e *egressServices) HTTP(static bool) HTTPDoer {
	if static {
		return e.private
	}
	return e.public
}

func TestDocExtractHonoursPrivateEgress(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		fmt.Fprint(w, "hello")
	}))
	defer srv.Close()
	run := func(allow bool) error {
		e := &egressServices{
			private: egress.NewClient(egress.Options{AllowPrivate: allow}),
			public:  egress.NewClient(egress.Options{}),
		}
		d := docExtractNode{Source: srv.URL + "/a.txt"}
		_, err := d.run(context.Background(), &exec{r: &runState{svc: e}, sc: newScope(nil)})
		return err
	}
	if err := run(true); err != nil {
		t.Fatalf("flag on: %v", err)
	}
	if err := run(false); err == nil {
		t.Fatal("flag off: 127.0.0.1 must be refused")
	}
}
