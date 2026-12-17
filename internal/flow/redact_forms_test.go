package flow

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/url"
	"strings"
	"testing"
)

// A secret with a quote, a backslash, a slash, a control character, non-ASCII
// text and HTML characters.
const trickySecret = "pa\"ss\\wo/rd\té<&>😀 +x"

func redactStream(d *redactor, chunks []string) string {
	var out strings.Builder
	for _, c := range chunks {
		out.WriteString(d.feed(c))
	}
	out.WriteString(d.flush())
	return out.String()
}

func formsOf(t *testing.T, secret string) map[string]string {
	t.Helper()
	jb, _ := json.Marshal(secret)
	raw := []byte(secret)
	return map[string]string{
		"json":      string(jb[1 : len(jb)-1]),
		"query":     url.QueryEscape(secret),
		"path":      url.PathEscape(secret),
		"base64":    base64.StdEncoding.EncodeToString(raw),
		"base64url": base64.URLEncoding.EncodeToString(raw),
		"base64raw": base64.RawStdEncoding.EncodeToString(raw),
		"jsonascii": `pa\"ss\\wo/rd\té<&>😀 +x`,
		"jsonupper": `pa\"ss\\wo/rd\té<&>😀 +x`,
		"lowerhex":  strings.ToLower(url.QueryEscape(secret)),
	}
}

func TestRedactorHidesEncodedForms(t *testing.T) {
	d := newRedactor([]string{trickySecret})
	for name, form := range formsOf(t, trickySecret) {
		in := `{"note": "before ` + form + ` after"} ` + form
		got := d.text(in)
		if strings.Contains(got, form) || strings.Count(got, redactMark) != 2 {
			t.Errorf("%s: %q", name, got)
		}
	}
	// A secret every character of which is \u-escaped.
	var all strings.Builder
	for _, r := range trickySecret {
		writeU(&all, r, "0123456789abcdef")
	}
	if got := d.text("x" + all.String() + "y"); got != "x"+redactMark+"y" {
		t.Errorf("fully escaped: %q", got)
	}
	// Embedded in a longer base64 text at each of the three alignments.
	for k := 0; k < 3; k++ {
		long := base64.StdEncoding.EncodeToString(append([]byte(strings.Repeat("Q", 30+k)), trickySecret+"zzzzz"...))
		if got := d.text(long); strings.Contains(got, base64.StdEncoding.EncodeToString([]byte(trickySecret))[4:20]) || !strings.Contains(got, redactMark) {
			t.Errorf("embedded base64 at %d: %s", k, got)
		}
	}
	// Plain text is left alone.
	if got := d.text("nothing to see"); got != "nothing to see" {
		t.Fatal(got)
	}
}

func TestRedactorShortSecretKeepsOnlyItself(t *testing.T) {
	d := newRedactor([]string{"ab\"c"})
	if len(d.vals) != 1 {
		t.Fatalf("a short secret has no encoded forms: %v", d.vals)
	}
	d = newRedactor([]string{"abcde1"})
	if len(d.vals) < 3 {
		t.Fatalf("a secret of 6 characters has forms: %v", d.vals)
	}
}

func TestRedactorStreamsEveryFormAcrossChunks(t *testing.T) {
	for name, form := range formsOf(t, trickySecret) {
		text := "lead " + form + " mid " + trickySecret + " end"
		// Every way of cutting the text in two, and into single bytes.
		for cut := 0; cut <= len(text); cut++ {
			d := newRedactor([]string{trickySecret})
			got := redactStream(d, []string{text[:cut], text[cut:]})
			if got != "lead "+redactMark+" mid "+redactMark+" end" {
				t.Fatalf("%s cut at %d: %q", name, cut, got)
			}
		}
		var chunks []string
		for i := 0; i < len(text); i++ {
			chunks = append(chunks, text[i:i+1])
		}
		if got := redactStream(newRedactor([]string{trickySecret}), chunks); got != "lead "+redactMark+" mid "+redactMark+" end" {
			t.Fatalf("%s byte by byte: %q", name, got)
		}
	}
}

func TestRedactorStreamMatchEndingInsideAnotherHold(t *testing.T) {
	// "abcdef" ends where "efgh12" could start: the cut must not split it.
	d := newRedactor([]string{"abcdef", "efgh12"})
	got := redactStream(d, []string{"xxabcdefgh", " tail"})
	if strings.Contains(got, "abcd") || strings.Contains(got, "abc") {
		t.Fatalf("%q", got)
	}
}

func TestEncodedSecretsNeverReachRunRecords(t *testing.T) {
	s, db := setupEnv(t)
	ctx := context.Background()
	forms := formsOf(t, trickySecret)
	g := &Graph{
		Nodes: []Node{
			node("start", "start", startNode{}),
			node("tpl", "template", templateNode{Template: `{"token": "{{env.API_KEY}}", "esc": "{{env.JSON}}", "q": "?k={{env.QUERY}}", "p": "/{{env.PATH}}", "b": "{{env.B64}}", "u": "{{env.B64U}}"}`}),
			node("end", "end", endNode{Outputs: []NamedValue{{Name: "text", Value: "{{tpl.text}}"}}}),
		},
		Edges: []Edge{edge("start", "", "tpl"), edge("tpl", "", "end")},
	}
	id := create(t, s, "flow", g)
	if _, err := s.SetEnv(ctx, "o1", "ed", id, []EnvVar{
		{Name: "API_KEY", Type: EnvSecret, Value: trickySecret},
		{Name: "JSON", Type: EnvString, Value: forms["json"]},
		{Name: "QUERY", Type: EnvString, Value: forms["query"]},
		{Name: "PATH", Type: EnvString, Value: forms["path"]},
		{Name: "B64", Type: EnvString, Value: forms["base64"]},
		{Name: "B64U", Type: EnvString, Value: forms["base64url"]},
	}); err != nil {
		t.Fatal(err)
	}
	var ev events
	res, err := s.Run(ctx, "o1", "ed", id, RunInput{}, nil, ev.add)
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != "succeeded" {
		t.Fatalf("%+v", res)
	}
	all, _ := json.Marshal(struct {
		R *RunResult
		E []Event
	}{res, ev.list})
	trace, _ := s.RunTrace(ctx, "o1", "vw", id, res.RunID)
	tb, _ := json.Marshal(trace)
	texts := []string{string(all), string(tb)}
	for _, q := range []string{
		`SELECT inputs_json || outputs_json || logs || error FROM node_runs WHERE run_id = ?`,
		`SELECT inputs_json || outputs_json || answer || error FROM flow_runs WHERE id = ?`,
	} {
		rows, err := db.R.Query(q, res.RunID)
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var text string
			rows.Scan(&text)
			texts = append(texts, text)
		}
		rows.Close() //nolint:sqlclosecheck // closed eagerly: the connection is needed again below
	}
	// The stored JSON is itself escaped once more, so look for the forms as
	// they are and as one more JSON layer writes them.
	for i, text := range texts {
		for name, form := range forms {
			if name == "jsonascii" || name == "jsonupper" || name == "lowerhex" {
				continue
			}
			jb, _ := json.Marshal(form)
			for _, f := range []string{form, string(jb[1 : len(jb)-1])} {
				if strings.Contains(text, f) {
					t.Errorf("text %d holds the %s form of the secret: %s", i, name, text)
				}
			}
		}
		if strings.Contains(text, trickySecret) {
			t.Errorf("text %d holds the secret", i)
		}
	}
	if res.Outputs["text"] == nil || !strings.Contains(res.Outputs["text"].(string), redactMark) {
		t.Fatalf("%v", res.Outputs)
	}
}
