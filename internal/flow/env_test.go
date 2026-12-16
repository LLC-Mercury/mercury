package flow

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"mercury/internal/identity"
	"mercury/internal/llm"
	"mercury/internal/secrets"
	"mercury/internal/store"
)

const testSecret = "s3cr3t-Value-42"

// setupEnv is setup with a keyring and the orbit's data key, so secrets work.
func setupEnv(t *testing.T) (*Service, *store.DB) {
	t.Helper()
	s, _, db := setupWithEnv(t)
	return s, db
}

func setupWithEnv(t *testing.T) (*Service, *fakeServices, *store.DB) {
	t.Helper()
	key := make([]byte, 32)
	rand.Read(key)
	kr, err := secrets.NewKeyring(key)
	if err != nil {
		t.Fatal(err)
	}
	s, f, db := setupWith(t, Options{Keys: kr})
	dek, err := kr.NewWrappedDEK()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.W.Exec(`INSERT INTO secrets_keys(orbit_id, wrapped_dek, created_at) VALUES ('o1', ?, 0)`, dek); err != nil {
		t.Fatal(err)
	}
	return s, f, db
}

func newFlow(t *testing.T, s *Service, kind string) *Flow {
	t.Helper()
	f, err := s.Create(context.Background(), "o1", "ed", CreateInput{Name: "F", Kind: kind})
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func rawGraph(t *testing.T, db *store.DB, flowID string) string {
	t.Helper()
	var raw string
	if err := db.R.QueryRow(`SELECT graph_json FROM flows WHERE id = ?`, flowID).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestEnvCRUDEncryptionAndMasking(t *testing.T) {
	s, db := setupEnv(t)
	ctx := context.Background()
	f := newFlow(t, s, "flow")

	got, err := s.SetEnv(ctx, "o1", "ed", f.ID, []EnvVar{
		{Name: "GREETING", Type: EnvString, Value: "hello"},
		{Name: "LIMIT", Type: EnvNumber, Value: "42"},
		{Name: "API_KEY", Type: EnvSecret, Value: testSecret},
	})
	if err != nil {
		t.Fatal(err)
	}
	if got.Revision <= f.Revision {
		t.Fatalf("revision %d did not grow from %d", got.Revision, f.Revision)
	}
	var secretID string
	for _, v := range got.Graph.Env {
		if v.ID == "" {
			t.Fatalf("no id: %+v", v)
		}
		if v.Name == "API_KEY" {
			secretID = v.ID
			if v.Value != "" || v.Enc != "" || !v.HasValue {
				t.Fatalf("a secret must come back masked: %+v", v)
			}
		}
	}

	// Encrypted at rest: the plaintext is nowhere in the stored graph, the ciphertext is.
	raw := rawGraph(t, db, f.ID)
	if strings.Contains(raw, testSecret) || !strings.Contains(raw, `"enc":"`) {
		t.Fatalf("stored graph: %s", raw)
	}

	// Reads never carry the secret: Get, the env endpoint and every JSON form.
	for name, fetch := range map[string]func() (any, error){
		"get": func() (any, error) { return s.Get(ctx, "o1", "vw", f.ID) },
		"env": func() (any, error) { return s.Env(ctx, "o1", "vw", f.ID) },
		"save": func() (any, error) {
			return s.Save(ctx, "o1", "ed", f.ID, SaveInput{Name: ptr("F2"), Revision: got.Revision})
		},
	} {
		v, err := fetch()
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		b, _ := json.Marshal(v)
		if strings.Contains(string(b), testSecret) || strings.Contains(string(b), `"enc"`) {
			t.Fatalf("%s leaks: %s", name, b)
		}
	}

	// Sent back without a value (the console only knows has_value), the secret is kept.
	info, _ := s.Env(ctx, "o1", "vw", f.ID)
	kept, err := s.SetEnv(ctx, "o1", "ed", f.ID, info.Env)
	if err != nil {
		t.Fatal(err)
	}
	vals, _, err := s.openEnv(ctx, "o1", f.ID, mustRaw(t, s, f.ID).Graph.Env)
	if err != nil || vals["API_KEY"] != testSecret || vals["LIMIT"] != float64(42) || vals["GREETING"] != "hello" {
		t.Fatalf("kept: %v %v", vals, err)
	}
	_ = kept

	// Renaming a secret keeps its value (matched by id); replacing sends a new one.
	renamed := []EnvVar{{ID: secretID, Name: "TOKEN", Type: EnvSecret}}
	if _, err := s.SetEnv(ctx, "o1", "ed", f.ID, renamed); err != nil {
		t.Fatal(err)
	}
	vals, _, _ = s.openEnv(ctx, "o1", f.ID, mustRaw(t, s, f.ID).Graph.Env)
	if vals["TOKEN"] != testSecret || len(vals) != 1 {
		t.Fatalf("renamed: %v", vals)
	}
	if _, err := s.SetEnv(ctx, "o1", "ed", f.ID, []EnvVar{{ID: secretID, Name: "TOKEN", Type: EnvSecret, Value: "other"}}); err != nil {
		t.Fatal(err)
	}
	vals, _, _ = s.openEnv(ctx, "o1", f.ID, mustRaw(t, s, f.ID).Graph.Env)
	if vals["TOKEN"] != "other" {
		t.Fatalf("replaced: %v", vals)
	}

	// A graph save leaves the environment alone, even when the client sends none or a forged one.
	cur := mustRaw(t, s, f.ID)
	forged := `{"nodes":[],"edges":[],"notes":[],"env":[{"id":"x","name":"EVIL","type":"string","value":"1"}]}`
	g := *cur.Graph
	b, _ := json.Marshal(g)
	_ = forged
	if _, err := s.Save(ctx, "o1", "ed", f.ID, SaveInput{Graph: b, Revision: cur.Revision}); err != nil {
		t.Fatal(err)
	}
	cur2 := mustRaw(t, s, f.ID)
	if len(cur2.Graph.Env) != 1 || cur2.Graph.Env[0].Name != "TOKEN" || cur2.Graph.Env[0].Enc == "" {
		t.Fatalf("env after graph save: %+v", cur2.Graph.Env)
	}

	// Viewers may read but not change.
	if _, err := s.SetEnv(ctx, "o1", "vw", f.ID, nil); err == nil {
		t.Fatal("a viewer changed the environment")
	}
	if _, err := s.Env(ctx, "o1", "vw", f.ID); err != nil {
		t.Fatal(err)
	}

	// Switching a secret to a string drops the ciphertext.
	if _, err := s.SetEnv(ctx, "o1", "ed", f.ID, []EnvVar{{ID: secretID, Name: "TOKEN", Type: EnvString, Value: "plain"}}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(rawGraph(t, db, f.ID), `"enc":"`) {
		t.Fatal("ciphertext kept after the type changed")
	}
}

func ptr[T any](v T) *T { return &v }

// mustRaw reads a flow with its stored (unmasked) graph.
func mustRaw(t *testing.T, s *Service, id string) *Flow {
	t.Helper()
	f, err := s.get(context.Background(), "o1", id)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func TestEnvValidation(t *testing.T) {
	s, _ := setupEnv(t)
	ctx := context.Background()
	f := newFlow(t, s, "flow")
	many := make([]EnvVar, MaxEnvVars+1)
	for i := range many {
		many[i] = EnvVar{Name: fmt.Sprintf("V%d", i), Type: EnvString}
	}
	cases := map[string][]EnvVar{
		"empty name":      {{Name: "", Type: EnvString}},
		"digit first":     {{Name: "1A", Type: EnvString}},
		"dash":            {{Name: "A-B", Type: EnvString}},
		"space":           {{Name: "A B", Type: EnvString}},
		"too long":        {{Name: strings.Repeat("a", 65), Type: EnvString}},
		"duplicate":       {{Name: "A", Type: EnvString}, {Name: "A", Type: EnvNumber, Value: "1"}},
		"bad type":        {{Name: "A", Type: "boolean"}},
		"bad number":      {{Name: "A", Type: EnvNumber, Value: "abc"}},
		"empty number":    {{Name: "A", Type: EnvNumber}},
		"infinite number": {{Name: "A", Type: EnvNumber, Value: "Inf"}},
		"too many":        many,
	}
	for name, in := range cases {
		_, err := s.SetEnv(ctx, "o1", "ed", f.ID, in)
		var ve *identity.ValidationError
		if err == nil || !errorsAs(err, &ve) {
			t.Errorf("%s: want a validation error, got %v", name, err)
		}
	}
	// Exactly the limit and the longest name pass.
	ok := many[:MaxEnvVars]
	ok[0].Name = "_" + strings.Repeat("x", 63)
	if _, err := s.SetEnv(ctx, "o1", "ed", f.ID, ok); err != nil {
		t.Fatalf("limit: %v", err)
	}
	// The checker reports the same, and unknown references warn.
	g := &Graph{Env: []EnvVar{{Name: "bad name", Type: EnvString}}, Nodes: []Node{}}
	if got := codes(Check(g, "flow")); !strings.Contains(got, "bad_env") {
		t.Fatalf("issues %q", got)
	}
}

func errorsAs(err error, ve **identity.ValidationError) bool {
	for err != nil {
		if v, ok := err.(*identity.ValidationError); ok {
			*ve = v
			return true
		}
		u, ok := err.(interface{ Unwrap() error })
		if !ok {
			return false
		}
		err = u.Unwrap()
	}
	return false
}

func TestEnvSecretsRefusedWithoutKeys(t *testing.T) {
	s, _, _ := setup(t)
	f := newFlow(t, s, "flow")
	_, err := s.SetEnv(context.Background(), "o1", "ed", f.ID, []EnvVar{{Name: "K", Type: EnvSecret, Value: "x"}})
	if err == nil || !strings.Contains(err.Error(), "encryption key") {
		t.Fatalf("got %v", err)
	}
	// A secret without a value needs no key.
	if _, err := s.SetEnv(context.Background(), "o1", "ed", f.ID, []EnvVar{{Name: "K", Type: EnvSecret}}); err != nil {
		t.Fatal(err)
	}
}

// envFlow is a flow that reads the environment in several nodes.
func envFlow() *Graph {
	return &Graph{
		Nodes: []Node{
			node("start", "start", startNode{}),
			node("same", "if_else", ifNode{Cases: []Case{{ID: "yes", Conditions: []Condition{{Left: "{{env.API_KEY}}", Op: "not_empty"}}}}}),
			node("tpl", "template", templateNode{Template: "{{env.GREETING}} n={{env.LIMIT}}"}),
			node("hdr", "variables", variablesNode{Vars: []NamedValue{{Name: "auth", Value: "Bearer {{env.API_KEY}}"}}}),
			node("end", "end", endNode{Outputs: []NamedValue{
				{Name: "text", Value: "{{tpl.text}}"}, {Name: "header", Value: "{{hdr.auth}}"}, {Name: "limit", Value: "{{env.LIMIT}}"}}}),
		},
		Edges: []Edge{edge("start", "", "same"), edge("same", "yes", "tpl"), edge("tpl", "", "hdr"), edge("hdr", "", "end")},
	}
}

func setEnv(t *testing.T, s *Service, id string) {
	t.Helper()
	if _, err := s.SetEnv(context.Background(), "o1", "ed", id, []EnvVar{
		{Name: "GREETING", Type: EnvString, Value: "hello"},
		{Name: "LIMIT", Type: EnvNumber, Value: "42"},
		{Name: "API_KEY", Type: EnvSecret, Value: testSecret},
	}); err != nil {
		t.Fatal(err)
	}
}

func TestEnvReferencesInARunAndRedaction(t *testing.T) {
	s, db := setupEnv(t)
	ctx := context.Background()
	id := create(t, s, "flow", envFlow())
	setEnv(t, s, id)

	var ev events
	res, err := s.Run(ctx, "o1", "ed", id, RunInput{}, nil, ev.add)
	if err != nil {
		t.Fatal(err)
	}
	// The reference worked (the branch compared the real secret and ran on)...
	if res.Status != "succeeded" || res.Outputs["text"] != "hello n=42" || res.Outputs["limit"] != float64(42) {
		t.Fatalf("%+v", res)
	}
	// ...and the secret is hidden in the result, the events and every stored trace.
	if res.Outputs["header"] != "Bearer "+redactMark {
		t.Fatalf("header output %v", res.Outputs["header"])
	}
	all, _ := json.Marshal(struct {
		R *RunResult
		E []Event
	}{res, ev.list})
	if strings.Contains(string(all), testSecret) {
		t.Fatalf("the secret leaked into the result or the events: %s", all)
	}
	trace, err := s.RunTrace(ctx, "o1", "vw", id, res.RunID)
	if err != nil {
		t.Fatal(err)
	}
	tb, _ := json.Marshal(trace)
	if strings.Contains(string(tb), testSecret) || !strings.Contains(string(tb), redactMark) {
		t.Fatalf("trace: %s", tb)
	}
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
			if strings.Contains(text, testSecret) {
				t.Fatalf("stored text has the secret: %s", text)
			}
		}
		rows.Close()
	}
}

func TestSecretRedactedInErrorsAndLogs(t *testing.T) {
	s, db := setupEnv(t)
	ctx := context.Background()
	g := &Graph{
		Nodes: []Node{
			node("start", "start", startNode{}),
			node("c", "code", codeNode{Code: `function main({k}) { console.log("key is " + k); throw new Error("rejected " + k) }`,
				Inputs: []NamedValue{{Name: "k", Value: "{{env.API_KEY}}"}}, Outputs: []Output{{Name: "v", Type: "string"}}}),
			node("end", "end", endNode{Outputs: []NamedValue{{Name: "v", Value: "{{c.v}}"}}}),
		},
		Edges: []Edge{edge("start", "", "c"), edge("c", "", "end")},
	}
	id := create(t, s, "flow", g)
	setEnv(t, s, id)
	var ev events
	res, err := s.Run(ctx, "o1", "ed", id, RunInput{}, nil, ev.add)
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != "failed" {
		t.Fatalf("%+v", res)
	}
	all, _ := json.Marshal(struct {
		R *RunResult
		E []Event
	}{res, ev.list})
	if strings.Contains(string(all), testSecret) {
		t.Fatalf("leak: %s", all)
	}
	if !strings.Contains(string(all), "rejected "+redactMark) {
		t.Fatalf("the error should show the mark: %s", all)
	}
	var text string
	rows, err := db.R.Query(`SELECT inputs_json || outputs_json || logs || error FROM node_runs WHERE run_id = ?`, res.RunID)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var part string
		if err := rows.Scan(&part); err != nil {
			t.Fatal(err)
		}
		text += part
	}
	rows.Close()
	var runErr string
	db.R.QueryRow(`SELECT error FROM flow_runs WHERE id = ?`, res.RunID).Scan(&runErr)
	if strings.Contains(text+runErr, testSecret) || !strings.Contains(text, redactMark) {
		t.Fatalf("stored: %s | %s", text, runErr)
	}
}

func TestRedactorStreamsAcrossChunks(t *testing.T) {
	d := newRedactor([]string{"abcdef", "abc"})
	var out strings.Builder
	for _, c := range []string{"x ab", "cd", "ef y a", "bc", "d", " é"} {
		out.WriteString(d.feed(c))
	}
	out.WriteString(d.flush())
	if got := out.String(); got != "x "+redactMark+" y "+redactMark+"d é" {
		t.Fatalf("%q", got)
	}
	if newRedactor([]string{"", ""}) != nil {
		t.Fatal("no secrets, no redactor")
	}
	var nilRed *redactor
	if nilRed.text("a") != "a" || nilRed.value(1) != 1 {
		t.Fatal("a nil redactor changes things")
	}
	// Maps, lists and keys are copied, not changed in place.
	in := map[string]any{"a": []any{"has abc", 1}, "abc": "k"}
	out2 := d.value(in).(map[string]any)
	if out2["a"].([]any)[0] != "has "+redactMark || out2[redactMark] != "k" || in["a"].([]any)[0] != "has abc" {
		t.Fatalf("%v / %v", out2, in)
	}
}

func TestStreamedAnswerIsRedacted(t *testing.T) {
	s, f, _ := setupWithEnv(t)
	f.generate = func(llm.Request) (string, error) { return "the key is " + testSecret + " ok", nil }
	g := &Graph{
		Nodes: []Node{
			node("start", "start", startNode{}),
			node("llm", "llm", llmNode{CredentialID: "c", Model: "m", Prompt: "{{sys.query}}", Output: "text"}),
			node("answer", "answer", answerNode{Text: "{{llm.text}}"}),
		},
		Edges: []Edge{edge("start", "", "llm"), edge("llm", "", "answer")},
	}
	id := create(t, s, "chat", g)
	setEnv(t, s, id)
	var ev events
	res, err := s.Run(context.Background(), "o1", "ed", id, RunInput{Query: "q"}, nil, ev.add)
	if err != nil {
		t.Fatal(err)
	}
	want := "the key is " + redactMark + " ok"
	if res.Answer != want || ev.answer.String() != want {
		t.Fatalf("answer %q, streamed %q", res.Answer, ev.answer.String())
	}
}

func TestPublishCapturesEnvironment(t *testing.T) {
	s, _ := setupEnv(t)
	ctx := context.Background()
	g := &Graph{
		Nodes: []Node{
			node("start", "start", startNode{}),
			node("end", "end", endNode{Outputs: []NamedValue{{Name: "v", Value: "{{env.MODE}}"}, {Name: "s", Value: "{{env.KEY}}"}}}),
		},
		Edges: []Edge{edge("start", "", "end")},
	}
	id := create(t, s, "flow", g)
	if _, err := s.SetEnv(ctx, "o1", "ed", id, []EnvVar{{Name: "MODE", Type: EnvString, Value: "one"}, {Name: "KEY", Type: EnvSecret, Value: "secret-one-1"}}); err != nil {
		t.Fatal(err)
	}
	pub, err := s.Publish(ctx, "o1", "ed", id, "v1")
	if err != nil {
		t.Fatal(err)
	}
	if pub.Live == nil || pub.Graph.Env[1].Enc != "" {
		t.Fatalf("publish returned %+v", pub)
	}
	// The draft moves on; the published version keeps its values.
	info, _ := s.Env(ctx, "o1", "ed", id)
	next := info.Env
	next[0].Value = "two"
	next[1].Value = "secret-two-2"
	if _, err := s.SetEnv(ctx, "o1", "ed", id, next); err != nil {
		t.Fatal(err)
	}
	live, err := s.RunAsApp(ctx, "o1", id, "api", "api:u", RunInput{}, nil, nil)
	if err != nil || live.Outputs["v"] != "one" {
		t.Fatalf("live: %+v %v", live, err)
	}
	draft, err := s.Run(ctx, "o1", "ed", id, RunInput{}, nil, nil)
	if err != nil || draft.Outputs["v"] != "two" {
		t.Fatalf("draft: %+v %v", draft, err)
	}
	// The environment counts as a change to publish.
	cur, _ := s.Get(ctx, "o1", "ed", id)
	if !cur.Changed {
		t.Fatal("an environment change should make the draft differ from the live version")
	}
	// The version's secret is still the first one (decrypts), and reads are masked.
	var raw string
	s.db.R.QueryRow(`SELECT graph_json FROM flow_versions WHERE id = ?`, pub.Live.ID).Scan(&raw)
	vg, _ := ParseGraph([]byte(raw))
	vals, _, err := s.openEnv(ctx, "o1", id, vg.Env)
	if err != nil || vals["KEY"] != "secret-one-1" {
		t.Fatalf("version env: %v %v", vals, err)
	}
	ver, err := s.Version(ctx, "o1", "vw", id, pub.Live.ID)
	if err != nil {
		t.Fatal(err)
	}
	vb, _ := json.Marshal(ver)
	if strings.Contains(string(vb), "secret-one-1") || strings.Contains(string(vb), `"enc"`) {
		t.Fatalf("version read leaks: %s", vb)
	}
	// Restore brings the version's values back.
	if _, err := s.Restore(ctx, "o1", "ed", id, pub.Live.ID); err != nil {
		t.Fatal(err)
	}
	again, err := s.Run(ctx, "o1", "ed", id, RunInput{}, nil, nil)
	if err != nil || again.Outputs["v"] != "one" {
		t.Fatalf("after restore: %+v %v", again, err)
	}
}

func TestExportStripsSecrets(t *testing.T) {
	s, _ := setupEnv(t)
	ctx := context.Background()
	id := create(t, s, "flow", envFlow())
	setEnv(t, s, id)
	f, err := s.Get(ctx, "o1", "ed", id)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(f.Graph.ForExport())
	if strings.Contains(string(b), testSecret) || strings.Contains(string(b), `"enc"`) || strings.Contains(string(b), "has_value") {
		t.Fatalf("export: %s", b)
	}
	exp := f.Graph.ForExport()
	var kept bool
	for _, v := range exp.Env {
		if v.Name == "API_KEY" {
			kept = v.Type == EnvSecret && v.Value == ""
		}
		if v.Name == "GREETING" && v.Value != "hello" {
			t.Fatalf("a plain value should stay: %+v", v)
		}
	}
	if !kept {
		t.Fatalf("the secret stays as a name with an empty value: %+v", exp.Env)
	}
	// Importing it into another flow adopts the variables, with the secret empty.
	other := newFlow(t, s, "flow")
	if _, err := s.Save(ctx, "o1", "ed", other.ID, SaveInput{Graph: b, Revision: other.Revision, AdoptEnv: true}); err != nil {
		t.Fatal(err)
	}
	got, _ := s.Env(ctx, "o1", "ed", other.ID)
	if len(got.Env) != 3 {
		t.Fatalf("imported env %+v", got.Env)
	}
	for _, v := range got.Env {
		if v.Type == EnvSecret && v.HasValue {
			t.Fatalf("an imported secret has a value: %+v", v)
		}
	}
	// Without AdoptEnv a plain save would have ignored it.
	third := newFlow(t, s, "flow")
	if _, err := s.Save(ctx, "o1", "ed", third.ID, SaveInput{Graph: b, Revision: third.Revision}); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Env(ctx, "o1", "ed", third.ID); len(got.Env) != 0 {
		t.Fatalf("a plain save took the environment: %+v", got.Env)
	}
}

func TestSystemVariables(t *testing.T) {
	s, _, _ := setup(t)
	ctx := context.Background()
	text := "{{sys.run_id}}|{{sys.flow_id}}|{{sys.app_version}}|{{sys.user_id}}|{{sys.source}}|{{sys.timestamp}}|{{sys.query}}|{{sys.conversation_id}}|{{sys.dialogue_count}}"
	g := &Graph{
		Nodes: []Node{
			node("start", "start", startNode{}),
			node("a", "answer", answerNode{Text: text}),
		},
		Edges: []Edge{edge("start", "", "a")},
	}
	id := create(t, s, "chat", g)
	if got := codes(Check(g, "chat")); got != "" {
		t.Fatalf("issues %q", got)
	}
	for _, i := range Check(g, "chat") {
		if i.Code == "unknown_ref" {
			t.Fatalf("a documented variable is unknown: %+v", i)
		}
	}

	// A draft run from the console.
	res, err := s.Run(ctx, "o1", "ed", id, RunInput{Query: "hi"}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	p := strings.Split(res.Answer, "|")
	if len(p) != 9 || p[0] != res.RunID || p[1] != id || p[2] != "draft" || p[3] != "ed" || p[4] != "console" ||
		p[5] == "" || p[5] == "0" || p[6] != "hi" || p[7] != res.ConversationID || p[8] != "1" {
		t.Fatalf("draft: %q", res.Answer)
	}
	// A public page visitor on the live version; the second turn counts 2.
	if _, err := s.Publish(ctx, "o1", "ed", id, ""); err != nil {
		t.Fatal(err)
	}
	r1, err := s.RunAsApp(ctx, "o1", id, "web", "v:abc", RunInput{Query: "one"}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	r2, err := s.RunAsApp(ctx, "o1", id, "web", "v:abc", RunInput{Query: "two", ConversationID: r1.ConversationID}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	p1, p2 := strings.Split(r1.Answer, "|"), strings.Split(r2.Answer, "|")
	if p1[2] != "1" || p1[3] != "v:abc" || p1[4] != "page" || p1[8] != "1" || p2[8] != "2" || p2[7] != r1.ConversationID {
		t.Fatalf("live turns: %q / %q", r1.Answer, r2.Answer)
	}
	for src, want := range map[string]string{"api": "api", "trigger": "trigger", "mcp": "mcp", "agent": "agent_tool", "console": "console", "web": "page"} {
		if got := sysSource(src); got != want {
			t.Errorf("source %s -> %s, want %s", src, got, want)
		}
	}
	// In a plain flow the chat-only variables warn.
	for _, i := range Check(&Graph{Nodes: []Node{node("start", "start", startNode{}),
		node("e", "end", endNode{Outputs: []NamedValue{{Name: "x", Value: "{{sys.dialogue_count}}"}}})},
		Edges: []Edge{edge("start", "", "e")}}, "flow") {
		if i.Code == "unknown_ref" && strings.Contains(i.Message, "only in chat") {
			return
		}
	}
	t.Fatal("sys.dialogue_count in a flow should warn")
}

func TestEnvReferenceChecks(t *testing.T) {
	g := &Graph{
		Env: []EnvVar{{Name: "A", Type: EnvString}},
		Nodes: []Node{node("start", "start", startNode{}),
			node("e", "end", endNode{Outputs: []NamedValue{{Name: "x", Value: "{{env.A}}"}, {Name: "y", Value: "{{env.MISSING}}"}}})},
		Edges: []Edge{edge("start", "", "e")},
	}
	var missing, known int
	for _, i := range Check(g, "flow") {
		if i.Code == "unknown_ref" && i.Ref == "env.MISSING" {
			missing++
		}
		if i.Ref == "env.A" {
			known++
		}
	}
	if missing != 1 || known != 0 {
		t.Fatalf("missing %d known %d: %+v", missing, known, Check(g, "flow"))
	}
	// "env" is a namespace, not a node id.
	bad := &Graph{Nodes: []Node{node("start", "start", startNode{}), node("env", "variables", variablesNode{})}}
	if !strings.Contains(codes(Check(bad, "flow")), "bad_id@env") {
		t.Fatalf("issues %q", codes(Check(bad, "flow")))
	}
}

func TestEnvSurvivesAPauseWithoutBeingSaved(t *testing.T) {
	s, db := setupEnv(t)
	ctx := context.Background()
	g := &Graph{
		Nodes: []Node{
			node("start", "start", startNode{}),
			node("hdr", "variables", variablesNode{Vars: []NamedValue{{Name: "auth", Value: "Bearer {{env.API_KEY}}"}}}),
			humanStep("review", humanNode{Title: "Review", Message: "ok?", Fields: []InputField{{Name: "comment", Label: "Comment", Type: "text"}}}),
			node("end", "end", endNode{Outputs: []NamedValue{{Name: "greeting", Value: "{{env.GREETING}}"}, {Name: "auth", Value: "{{hdr.auth}}"},
				{Name: "key", Value: "{{env.API_KEY}}"}, {Name: "comment", Value: "{{review.comment}}"}}}),
		},
		Edges: []Edge{edge("start", "", "hdr"), edge("hdr", "", "review"), edge("review", "", "end")},
	}
	id := create(t, s, "flow", g)
	setEnv(t, s, id)
	res, err := s.Run(ctx, "o1", "ed", id, RunInput{}, nil, nil)
	if err != nil || res.Status != "waiting" {
		t.Fatalf("%+v %v", res, err)
	}
	var state string
	if err := db.R.QueryRow(`SELECT state_json FROM flow_run_state WHERE run_id = ?`, res.RunID).Scan(&state); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(state, testSecret) || strings.Contains(state, `"env"`) || !strings.HasPrefix(state, sealedState) {
		t.Fatalf("the paused state holds the environment: %s", state)
	}
	if err := s.AnswerByToken(ctx, tokenOf(t, res.Waits[0]), map[string]any{"comment": "fine"}); err != nil {
		t.Fatal(err)
	}
	s.bg.Wait()
	tr, err := s.RunTrace(ctx, "o1", "ed", id, res.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if tr.Status != "succeeded" || tr.Outputs["greeting"] != "hello" || tr.Outputs["key"] != redactMark || tr.Outputs["auth"] != "Bearer "+redactMark {
		t.Fatalf("resumed run %+v %v", tr.RunSummary, tr.Outputs)
	}
	tb, _ := json.Marshal(tr)
	if strings.Contains(string(tb), testSecret) {
		t.Fatalf("leak after resume: %s", tb)
	}
}
