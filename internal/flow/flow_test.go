package flow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"mercury/internal/identity"
	"mercury/internal/llm"
	"mercury/internal/sandbox"
	"mercury/internal/store"
	"mercury/internal/store/storetest"
)

// ---- fakes ----

type roles map[string]string

func (r roles) Role(_ context.Context, _, account string) (string, error) {
	if role, ok := r[account]; ok {
		return role, nil
	}
	return "", identity.ErrNotFound
}

type fakeServices struct {
	box      *sandbox.Sandbox
	calls    atomic.Int64
	lastReq  llm.Request
	mu       sync.Mutex
	generate func(req llm.Request) (string, error)
	honorCtx bool
	// lastSearch is the last knowledge search a step made.
	lastSearch SearchCall
	// httpStatic records the staticHost argument of every HTTP call.
	httpStatic []bool
}

func (f *fakeServices) Generate(ctx context.Context, c GenerateCall) (*GenerateResult, error) {
	f.calls.Add(1)
	f.mu.Lock()
	f.lastReq = c.Request
	gen := f.generate
	f.mu.Unlock()
	text := "reply: " + c.Request.Messages[len(c.Request.Messages)-1].Content
	var err error
	if gen != nil {
		if f.honorCtx {
			done := make(chan struct{})
			go func() { text, err = gen(c.Request); close(done) }()
			select {
			case <-done:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		} else {
			text, err = gen(c.Request)
		}
	}
	if err != nil {
		return nil, err
	}
	if c.OnDelta != nil {
		for _, w := range strings.SplitAfter(text, " ") {
			if err := c.OnDelta(w); err != nil {
				return nil, err
			}
		}
	}
	return &GenerateResult{Text: text, Usage: llm.Usage{InputTokens: 10, OutputTokens: 5}, Cost: 30, Priced: true}, nil
}

func (f *fakeServices) Agent(ctx context.Context, c AgentCall) (*AgentResult, error) {
	return &AgentResult{Text: "agent: " + c.Prompt, Steps: []any{map[string]any{"tool": "x"}}}, nil
}

func (f *fakeServices) Search(ctx context.Context, orbitID string, c SearchCall) ([]Passage, error) {
	f.mu.Lock()
	f.lastSearch = c
	f.mu.Unlock()
	return []Passage{{N: 1, Document: "doc.pdf", Content: "found " + c.Query, Score: 0.9}}, nil
}

func (f *fakeServices) Tool(ctx context.Context, orbitID, connector, tool string, args map[string]any) (string, bool, error) {
	b, _ := json.Marshal(args)
	if tool == "broken" {
		return "it broke", true, nil
	}
	if tool == "openapi" {
		return "HTTP 200\n{\"city\":\"Paris\",\"temp\":21}", false, nil
	}
	return string(b), false, nil
}

func (f *fakeServices) HTTP(static bool) HTTPDoer {
	f.mu.Lock()
	f.httpStatic = append(f.httpStatic, static)
	f.mu.Unlock()
	return http.DefaultClient
}

func (f *fakeServices) Code(ctx context.Context, code string, input map[string]any, timeout time.Duration) (map[string]any, string, error) {
	res, err := f.box.Run(ctx, code, input, timeout)
	if err != nil {
		return nil, "", err
	}
	return res.Output, res.Logs, nil
}

var sharedBox struct {
	once sync.Once
	box  *sandbox.Sandbox
	err  error
}

func setup(t *testing.T) (*Service, *fakeServices, *store.DB) {
	t.Helper()
	return setupWith(t, Options{})
}

func setupWith(t *testing.T, o Options) (*Service, *fakeServices, *store.DB) {
	t.Helper()
	ctx := context.Background()
	db, err := storetest.Open(ctx, t, "f.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err := db.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	db.W.Exec(`INSERT INTO orbits(id, name, created_at) VALUES ('o1', 'Orbit', 0)`)
	for _, a := range []string{"ed", "vw"} {
		db.W.Exec(`INSERT INTO accounts(id, email, password_hash, name, created_at) VALUES (?, ?, 'h', 'n', 0)`, a, a+"@x.test")
	}
	sharedBox.once.Do(func() {
		dir, err := os.MkdirTemp("", "mercury-flow-test")
		if err != nil {
			sharedBox.err = err
			return
		}
		sharedBox.box, sharedBox.err = sandbox.New(dir, 4)
		if sharedBox.err == nil {
			// Compiling the module on the first run takes longer than a Code
			// step's time limit under the race detector.
			sharedBox.box.Warm()
		}
	})
	if sharedBox.err != nil {
		t.Fatal(sharedBox.err)
	}
	f := &fakeServices{box: sharedBox.box}
	s := New(db, roles{"ed": identity.RoleEditor, "vw": identity.RoleViewer}, f, o)
	return s, f, db
}

// ---- graph builder ----

func node(id, typ string, data any) Node {
	b, _ := json.Marshal(data)
	return Node{ID: id, Type: typ, Title: strings.ToUpper(id[:1]) + id[1:], Data: b}
}

func edge(src, handle, dst string) Edge {
	return Edge{ID: src + ">" + dst + ":" + handle, Source: src, SourceHandle: handle, Target: dst}
}

func create(t *testing.T, s *Service, kind string, g *Graph) string {
	t.Helper()
	ctx := context.Background()
	f, err := s.Create(ctx, "o1", "ed", CreateInput{Name: "Test", Kind: kind})
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(g)
	if _, err := s.Save(ctx, "o1", "ed", f.ID, SaveInput{Graph: raw, Revision: f.Revision}); err != nil {
		t.Fatal(err)
	}
	return f.ID
}

type events struct {
	mu     sync.Mutex
	list   []Event
	answer strings.Builder
}

func (e *events) add(ev Event) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.list = append(e.list, ev)
	if ev.Type == "answer" {
		e.answer.WriteString(ev.Answer)
	}
}

func (e *events) status(nodeID string) []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	var out []string
	for _, ev := range e.list {
		if ev.Type == "node" && ev.Node.NodeID == nodeID {
			out = append(out, ev.Node.Status)
		}
	}
	return out
}

func codes(issues []Issue) string {
	var out []string
	for _, i := range issues {
		if i.Severity == "error" {
			out = append(out, i.Code+"@"+i.Node)
		}
	}
	return strings.Join(out, ",")
}

// ---- tests ----

func TestCheck(t *testing.T) {
	start := node("start", "start", startNode{Inputs: []InputField{{Name: "q", Type: "text"}}})
	end := node("end", "end", endNode{Outputs: []NamedValue{{Name: "r", Value: "{{start.q}}"}}})
	cases := []struct {
		name string
		g    Graph
		want string
	}{
		{"ok", Graph{Nodes: []Node{start, end}, Edges: []Edge{edge("start", "", "end")}}, ""},
		{"no start", Graph{Nodes: []Node{end}}, "no_start"},
		{"unknown type", Graph{Nodes: []Node{start, node("x", "teleport", map[string]any{})}}, "unknown_type"},
		{"cycle", Graph{Nodes: []Node{start,
			node("a", "variables", variablesNode{Vars: []NamedValue{{Name: "v", Value: "1"}}}),
			node("b", "variables", variablesNode{Vars: []NamedValue{{Name: "v", Value: "1"}}})},
			Edges: []Edge{edge("start", "", "a"), edge("a", "", "b"), edge("b", "", "a")}}, "cycle"},
		{"ref not ancestor", Graph{Nodes: []Node{start,
			node("a", "variables", variablesNode{Vars: []NamedValue{{Name: "v", Value: "{{b.v}}"}}}),
			node("b", "variables", variablesNode{Vars: []NamedValue{{Name: "v", Value: "1"}}})},
			Edges: []Edge{edge("start", "", "a"), edge("start", "", "b")}}, "not_ancestor"},
		{"template ref not ancestor", Graph{Nodes: []Node{start,
			node("a", "template", templateNode{Template: "{{b.v}} {% for x in start.q %}{{x.y}}{% endfor %}"}),
			node("b", "variables", variablesNode{Vars: []NamedValue{{Name: "v", Value: "1"}}})},
			Edges: []Edge{edge("start", "", "a"), edge("start", "", "b")}}, "not_ancestor@a"},
		{"template input shadows a step", Graph{Nodes: []Node{start,
			node("a", "template", templateNode{Template: "{{b.v}}", Inputs: []NamedValue{{Name: "b", Value: "{{start.q}}"}}}),
			node("b", "variables", variablesNode{Vars: []NamedValue{{Name: "v", Value: "1"}}})},
			Edges: []Edge{edge("start", "", "a"), edge("start", "", "b")}}, ""},
		{"unknown handle", Graph{Nodes: []Node{start, end}, Edges: []Edge{edge("start", "maybe", "end")}}, "bad_handle"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := codes(Check(&c.g, "flow"))
			if c.want == "" && got != "" || c.want != "" && !strings.Contains(got, c.want) {
				t.Fatalf("issues %q, want %q", got, c.want)
			}
		})
	}
}

func TestRunBranches(t *testing.T) {
	s, _, db := setup(t)
	ctx := context.Background()
	g := &Graph{
		Nodes: []Node{
			node("start", "start", startNode{Inputs: []InputField{
				{Name: "name", Type: "text", Required: true}, {Name: "n", Type: "number"}}}),
			node("tpl", "template", templateNode{Template: "Hi, {{ who | upper }}!{% if start.n > 100 %} Wow, {{start.n}}.{% endif %}", Inputs: []NamedValue{{Name: "who", Value: "{{start.name}}"}}}),
			node("big", "if_else", ifNode{Cases: []Case{{ID: "yes", Conditions: []Condition{{Left: "{{start.n}}", Op: "gt", Right: "10"}}}}}),
			node("double", "code", codeNode{Code: "function main({n}) { return {v: n * 2} }", Inputs: []NamedValue{{Name: "n", Value: "{{start.n}}"}}}),
			node("small", "variables", variablesNode{Vars: []NamedValue{{Name: "v", Value: "small"}}}),
			node("pick", "merge", mergeNode{Sources: []string{"{{double.v}}", "{{small.v}}"}}),
			node("end", "end", endNode{Outputs: []NamedValue{{Name: "greeting", Value: "{{tpl.text}}"}, {Name: "value", Value: "{{pick.value}}"}}}),
		},
		Edges: []Edge{
			edge("start", "", "tpl"), edge("tpl", "", "big"),
			edge("big", "yes", "double"), edge("big", "else", "small"),
			edge("double", "", "pick"), edge("small", "", "pick"), edge("pick", "", "end"),
		},
	}
	id := create(t, s, "flow", g)

	for _, c := range []struct {
		n    float64
		want any
		skip string
	}{{42, float64(84), "small"}, {3, "small", "double"}, {142, float64(284), "small"}} {
		var ev events
		res, err := s.Run(ctx, "o1", "vw", id, RunInput{Inputs: map[string]any{"name": "ann", "n": c.n}}, nil, ev.add)
		if err != nil {
			t.Fatal(err)
		}
		greeting := "Hi, ANN!"
		if c.n > 100 {
			greeting += " Wow, 142."
		}
		if res.Status != "succeeded" || res.Outputs["greeting"] != greeting || res.Outputs["value"] != c.want {
			t.Fatalf("n=%v: %+v", c.n, res)
		}
		if st := ev.status(c.skip); len(st) != 1 || st[0] != "skipped" {
			t.Fatalf("n=%v: %s events %v", c.n, c.skip, st)
		}
		trace, err := s.RunTrace(ctx, "o1", "vw", id, res.RunID)
		if err != nil {
			t.Fatal(err)
		}
		if len(trace.Nodes) != 7 || trace.Status != "succeeded" || trace.Outputs["greeting"] != greeting {
			t.Fatalf("trace: %d nodes, %+v", len(trace.Nodes), trace.RunSummary)
		}
	}
	var n int
	db.R.QueryRow(`SELECT COUNT(*) FROM flow_runs WHERE flow_id = ?`, id).Scan(&n)
	if n != 3 {
		t.Fatalf("%d runs saved", n)
	}

	// Inputs are checked against the Start form.
	_, err := s.Run(ctx, "o1", "vw", id, RunInput{Inputs: map[string]any{"n": 1}}, nil, nil)
	var ve *identity.ValidationError
	if !errors.As(err, &ve) || ve.Field != "inputs.name" {
		t.Fatalf("missing input: %v", err)
	}
	_, err = s.Run(ctx, "o1", "vw", id, RunInput{Inputs: map[string]any{"name": "a", "n": "many"}}, nil, nil)
	if !errors.As(err, &ve) || ve.Reason != "not_a_number" {
		t.Fatalf("bad number: %v", err)
	}
}

func TestLoop(t *testing.T) {
	s, f, _ := setup(t)
	ctx := context.Background()
	g := &Graph{
		Nodes: []Node{
			node("start", "start", startNode{Inputs: []InputField{{Name: "count", Type: "number"}}}),
			node("make", "code", codeNode{Code: "function main({n}) { return {items: Array.from({length: n}, (_, i) => i + 1)} }",
				Inputs: []NamedValue{{Name: "n", Value: "{{start.count}}"}}}),
			node("each", "loop", loopNode{Items: "{{make.items}}", Output: "{{sq.v}}", Parallel: true, Concurrency: 4}),
			node("sq", "code", codeNode{Code: "function main({x}) { return {v: x * x} }", Inputs: []NamedValue{{Name: "x", Value: "{{each.item}}"}}}),
			node("ask", "llm", llmNode{CredentialID: "c", Model: "m", Prompt: "#{{each.index}}", Output: "text"}),
			node("sum", "code", codeNode{Code: "function main({a}) { return {total: a.reduce((s, x) => s + x, 0)} }",
				Inputs: []NamedValue{{Name: "a", Value: "{{each.output}}"}}}),
			node("end", "end", endNode{Outputs: []NamedValue{{Name: "total", Value: "{{sum.total}}"}, {Name: "count", Value: "{{each.count}}"}}}),
		},
		Edges: []Edge{edge("start", "", "make"), edge("make", "", "each"), edge("each", "", "sum"), edge("sum", "", "end"), edge("sq", "", "ask")},
	}
	g.Nodes[3].Parent, g.Nodes[4].Parent = "each", "each"
	id := create(t, s, "flow", g)
	res, err := s.Run(ctx, "o1", "vw", id, RunInput{Inputs: map[string]any{"count": 100}}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	// 1² + … + 100² = 338350
	if res.Status != "succeeded" || res.Outputs["total"] != float64(338350) || res.Outputs["count"] != float64(100) {
		t.Fatalf("%+v", res)
	}
	if f.calls.Load() != 100 || res.Usage.InputTokens != 1000 || res.Cost == nil || *res.Cost != 0.003 {
		t.Fatalf("calls %d usage %+v cost %v", f.calls.Load(), res.Usage, res.Cost)
	}
	if res.Steps != 5+200 {
		t.Fatalf("steps %d", res.Steps)
	}

	// The step limit stops a run that grows too big.
	res, err = s.Run(ctx, "o1", "vw", id, RunInput{Inputs: map[string]any{"count": 100}, Limits: Limits{MaxSteps: 50}}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != "failed" || res.ErrorCode != "step_limit" {
		t.Fatalf("step limit: %+v", res)
	}
	// Too many items fail the loop node.
	res, _ = s.Run(ctx, "o1", "vw", id, RunInput{Inputs: map[string]any{"count": 1001}}, nil, nil)
	if res.Status != "failed" || res.ErrorNode != "each" {
		t.Fatalf("too many items: %+v", res)
	}
}

func TestErrorPolicies(t *testing.T) {
	s, _, _ := setup(t)
	ctx := context.Background()
	var hits atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := hits.Add(1)
		if r.URL.Path == "/flaky" && n%3 != 0 {
			w.WriteHeader(503)
			return
		}
		if r.URL.Path == "/down" {
			w.WriteHeader(500)
			fmt.Fprint(w, "boom")
			return
		}
		fmt.Fprintf(w, `{"path": %q, "q": %q}`, r.URL.Path, r.URL.Query().Get("q"))
	}))
	defer srv.Close()

	g := &Graph{
		Nodes: []Node{
			node("start", "start", startNode{}),
			node("flaky", "http", httpNode{Method: "GET", URL: srv.URL + "/flaky", Query: []NamedValue{{Name: "q", Value: "x y"}}}),
			node("down", "http", httpNode{Method: "GET", URL: srv.URL + "/down"}),
			node("fallback", "variables", variablesNode{Vars: []NamedValue{{Name: "why", Value: "{{down.error_code}}"}}}),
			node("dflt", "tool", toolNode{Connector: "c", Tool: "broken"}),
			node("end", "end", endNode{Outputs: []NamedValue{
				{Name: "q", Value: "{{flaky.json.q}}"}, {Name: "why", Value: "{{fallback.why}}"}, {Name: "tool", Value: "{{dflt.text}}"}}}),
		},
		Edges: []Edge{edge("start", "", "flaky"), edge("flaky", "", "down"), edge("down", "error", "fallback"),
			edge("fallback", "", "dflt"), edge("dflt", "", "end")},
	}
	g.Nodes[1].Retry = &Retry{Max: 3, IntervalMS: 100}
	g.Nodes[2].OnError = &ErrorPolicy{Strategy: "branch"}
	g.Nodes[4].OnError = &ErrorPolicy{Strategy: "default", DefaultOutputs: map[string]any{"text": "n/a"}}
	id := create(t, s, "flow", g)
	var ev events
	res, err := s.Run(ctx, "o1", "vw", id, RunInput{}, nil, ev.add)
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != "succeeded" || res.Outputs["q"] != "x y" || res.Outputs["why"] != "http_status" || res.Outputs["tool"] != "n/a" {
		t.Fatalf("%+v", res)
	}
	if st := strings.Join(ev.status("flaky"), ","); st != "running,retrying,running,retrying,running,succeeded" {
		t.Fatalf("flaky: %s", st)
	}

	// An error edge needs the branch policy.
	g.Nodes[2].OnError = nil
	raw, _ := json.Marshal(g)
	f, _ := s.Get(ctx, "o1", "ed", id)
	saved, err := s.Save(ctx, "o1", "ed", id, SaveInput{Graph: raw, Revision: f.Revision})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(codes(saved.Issues), "@down") {
		t.Fatalf("issues %+v", saved.Issues)
	}
	var ie *InvalidError
	if _, err := s.Run(ctx, "o1", "vw", id, RunInput{}, nil, nil); !errors.As(err, &ie) {
		t.Fatalf("run broken: %v", err)
	}
}

func TestChatFlow(t *testing.T) {
	s, f, _ := setup(t)
	ctx := context.Background()
	g := &Graph{
		Nodes: []Node{
			node("start", "start", startNode{}),
			node("kb", "knowledge", knowledgeNode{Libraries: []string{"l1"}, Query: "{{sys.query}}"}),
			node("llm", "llm", llmNode{CredentialID: "c", Model: "m", System: "Use: {{kb.text}}", Prompt: "{{sys.query}}", Memory: true, Output: "text"}),
			node("answer", "answer", answerNode{Text: "» {{llm.text}} «"}),
		},
		Edges: []Edge{edge("start", "", "kb"), edge("kb", "", "llm"), edge("llm", "", "answer")},
	}
	id := create(t, s, "chat", g)
	var ev events
	var conv string
	res, err := s.Run(ctx, "o1", "vw", id, RunInput{Query: "first question"}, func(_, c string) error { conv = c; return nil }, ev.add)
	if err != nil {
		t.Fatal(err)
	}
	if res.Answer != "» reply: first question «" || ev.answer.String() != res.Answer || conv == "" || res.ConversationID != conv {
		t.Fatalf("answer %q events %q conv %q", res.Answer, ev.answer.String(), conv)
	}
	// Streamed: more than one answer event.
	n := 0
	for _, e := range ev.list {
		if e.Type == "answer" {
			n++
		}
	}
	if n < 3 {
		t.Fatalf("answer came in %d pieces", n)
	}
	if !strings.Contains(f.lastReq.System, "found first question") {
		t.Fatalf("system %q", f.lastReq.System)
	}
	// The second turn sees the first.
	if _, err := s.Run(ctx, "o1", "vw", id, RunInput{Query: "second", ConversationID: conv}, nil, nil); err != nil {
		t.Fatal(err)
	}
	if len(f.lastReq.Messages) != 3 || f.lastReq.Messages[1].Content != res.Answer {
		t.Fatalf("memory: %+v", f.lastReq.Messages)
	}
	// Someone else's conversation is not found.
	if _, err := s.Run(ctx, "o1", "ed", id, RunInput{Query: "x", ConversationID: conv}, nil, nil); !errors.Is(err, identity.ErrNotFound) {
		t.Fatalf("other's conversation: %v", err)
	}
	convs, _ := s.Conversations(ctx, "o1", "vw", id)
	if len(convs) != 1 || convs[0].Title != "first question" {
		t.Fatalf("conversations %+v", convs)
	}
	runs, _ := s.Runs(ctx, "o1", "vw", id, conv, 0)
	if len(runs) != 2 || runs[0].Query != "first question" {
		t.Fatalf("runs %+v", runs)
	}
	if _, err := s.Run(ctx, "o1", "vw", id, RunInput{}, nil, nil); err == nil {
		t.Fatal("a chat run needs a query")
	}
}

func TestStructuredAndClassifier(t *testing.T) {
	s, f, _ := setup(t)
	ctx := context.Background()
	f.generate = func(req llm.Request) (string, error) {
		last := req.Messages[len(req.Messages)-1].Content
		switch {
		case strings.Contains(req.System, "category"):
			return `{"class_id": "refund"}`, nil
		case strings.HasPrefix(last, "That was not right"):
			return "```json\n{\"amount\": \"12.5\", \"urgent\": \"yes\"}\n```", nil
		}
		return "sure, here: {\"amount\": 12.5}", nil // urgent missing → retry
	}
	g := &Graph{
		Nodes: []Node{
			node("start", "start", startNode{Inputs: []InputField{{Name: "text", Type: "paragraph"}}}),
			node("route", "classifier", classifierNode{CredentialID: "c", Model: "m", Input: "{{start.text}}",
				Classes: []Class{{ID: "refund", Name: "Refund"}, {ID: "other", Name: "Other"}}}),
			node("get", "extractor", extractorNode{CredentialID: "c", Model: "m", Input: "{{start.text}}",
				Fields: []Field{{Name: "amount", Type: "number", Required: true}, {Name: "urgent", Type: "boolean", Required: true}}}),
			node("no", "end", endNode{Outputs: []NamedValue{{Name: "r", Value: "other"}}}),
			node("end", "end", endNode{Outputs: []NamedValue{{Name: "amount", Value: "{{get.amount}}"}, {Name: "urgent", Value: "{{get.urgent}}"},
				{Name: "class", Value: "{{route.class}}"}}}),
		},
		Edges: []Edge{edge("start", "", "route"), edge("route", "refund", "get"), edge("route", "other", "no"), edge("get", "", "end")},
	}
	id := create(t, s, "flow", g)
	res, err := s.Run(ctx, "o1", "vw", id, RunInput{Inputs: map[string]any{"text": "give back 12.50 now"}}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != "succeeded" || res.Outputs["amount"] != 12.5 || res.Outputs["urgent"] != true || res.Outputs["class"] != "Refund" {
		t.Fatalf("%+v", res)
	}
	if _, ok := res.Outputs["r"]; ok {
		t.Fatal("the other branch ran")
	}
}

func TestDraftsAndVersions(t *testing.T) {
	s, _, _ := setup(t)
	ctx := context.Background()
	f, err := s.Create(ctx, "o1", "ed", CreateInput{Name: "Flow", Kind: "flow"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Create(ctx, "o1", "vw", CreateInput{Name: "x", Kind: "flow"}); !errors.Is(err, identity.ErrForbidden) {
		t.Fatalf("viewer create: %v", err)
	}
	if len(f.Issues) != 0 || !f.Changed || f.Live != nil {
		t.Fatalf("starter: %+v", f)
	}
	if _, err := s.RunAsApp(ctx, "o1", f.ID, "api", "api:u", RunInput{}, nil, nil); !errors.Is(err, ErrNotPublished) {
		t.Fatalf("unpublished: %v", err)
	}
	pub, err := s.Publish(ctx, "o1", "ed", f.ID, "first")
	if err != nil {
		t.Fatal(err)
	}
	if pub.Live == nil || pub.Live.Number != 1 || pub.Changed {
		t.Fatalf("published: %+v", pub)
	}
	// Moving a node is not a change worth publishing.
	g := *pub.Graph
	g.Nodes[1].Position.X += 50
	raw, _ := json.Marshal(g)
	saved, err := s.Save(ctx, "o1", "ed", f.ID, SaveInput{Graph: raw, Revision: pub.Revision})
	if err != nil {
		t.Fatal(err)
	}
	if saved.Changed {
		t.Fatal("a moved node counts as a change")
	}
	// A stale revision conflicts.
	_, err = s.Save(ctx, "o1", "ed", f.ID, SaveInput{Graph: raw, Revision: pub.Revision})
	var ce *ConflictError
	if !errors.As(err, &ce) || ce.Revision != saved.Revision {
		t.Fatalf("conflict: %v", err)
	}
	// Change the end node; the live version still runs the old one.
	g.Nodes[1].Data = json.RawMessage(`{"outputs":[{"name":"result","value":"draft {{start.text}}"}]}`)
	raw, _ = json.Marshal(g)
	if _, err := s.Save(ctx, "o1", "ed", f.ID, SaveInput{Graph: raw, Revision: saved.Revision}); err != nil {
		t.Fatal(err)
	}
	live, err := s.RunAsApp(ctx, "o1", f.ID, "api", "api:u", RunInput{Inputs: map[string]any{"text": "hi"}}, nil, nil)
	if err != nil || live.Outputs["result"] != "hi" {
		t.Fatalf("live: %+v %v", live, err)
	}
	draft, err := s.Run(ctx, "o1", "vw", f.ID, RunInput{Inputs: map[string]any{"text": "hi"}}, nil, nil)
	if err != nil || draft.Outputs["result"] != "draft hi" {
		t.Fatalf("draft: %+v %v", draft, err)
	}
	// A broken draft cannot be published.
	g.Edges = nil
	g.Nodes[1].Data = json.RawMessage(`{"outputs":[{"name":"result","value":"{{nowhere.x}}"}]}`)
	raw, _ = json.Marshal(g)
	cur, _ := s.Get(ctx, "o1", "vw", f.ID)
	if _, err := s.Save(ctx, "o1", "ed", f.ID, SaveInput{Graph: raw, Revision: cur.Revision}); err != nil {
		t.Fatal(err)
	}
	var ie *InvalidError
	if _, err := s.Publish(ctx, "o1", "ed", f.ID, ""); !errors.As(err, &ie) {
		t.Fatalf("publish broken: %v", err)
	}
	vs, _ := s.Versions(ctx, "o1", "vw", f.ID)
	if len(vs) != 1 {
		t.Fatalf("versions %+v", vs)
	}
	restored, err := s.Restore(ctx, "o1", "ed", f.ID, vs[0].ID)
	if err != nil || restored.Changed || len(restored.Issues) != 0 {
		t.Fatalf("restore: %+v %v", restored, err)
	}
	list, _ := s.List(ctx, "o1", "vw")
	if len(list) != 1 || list[0].Nodes != 2 {
		t.Fatalf("list %+v", list)
	}
	if err := s.Delete(ctx, "o1", "ed", f.ID); err != nil {
		t.Fatal(err)
	}
}

func TestStop(t *testing.T) {
	s, f, _ := setup(t)
	ctx := context.Background()
	release := make(chan struct{})
	f.generate = func(llm.Request) (string, error) {
		<-release
		return "late", nil
	}
	f.honorCtx = true
	g := &Graph{
		Nodes: []Node{
			node("start", "start", startNode{}),
			node("llm", "llm", llmNode{CredentialID: "c", Model: "m", Prompt: "hi", Output: "text"}),
			node("end", "end", endNode{Outputs: []NamedValue{{Name: "t", Value: "{{llm.text}}"}}}),
		},
		Edges: []Edge{edge("start", "", "llm"), edge("llm", "", "end")},
	}
	id := create(t, s, "flow", g)
	started := make(chan string, 1)
	done := make(chan *RunResult, 1)
	go func() {
		res, _ := s.Run(ctx, "o1", "vw", id, RunInput{}, func(run, _ string) error { started <- run; return nil }, nil)
		done <- res
	}()
	run := <-started
	time.Sleep(50 * time.Millisecond)
	if err := stopOf(s, "o1", "vw", run); err != nil {
		t.Fatal(err)
	}
	close(release)
	res := <-done
	if res.Status != "stopped" {
		t.Fatalf("%+v", res)
	}
}

func TestInterruptedOnStart(t *testing.T) {
	s, _, db := setup(t)
	id := create(t, s, "flow", starter(CreateInput{Kind: "flow"}))
	db.W.Exec(`INSERT INTO flow_runs(id, flow_id, orbit_id, source, status, query, inputs_json, created_at) VALUES ('r1', ?, 'o1', 'console', 'running', '', '{}', 0)`, id)
	New(db, roles{}, nil, Options{})
	var st string
	db.R.QueryRow(`SELECT status FROM flow_runs WHERE id = 'r1'`).Scan(&st)
	if st != "interrupted" {
		t.Fatalf("status %q", st)
	}
}

// NaN and infinities are not numbers: JSON cannot carry them, so a run
// holding one could not be saved.
func TestNumberInputNotFinite(t *testing.T) {
	s, _, _ := setup(t)
	g := &Graph{
		Nodes: []Node{
			node("start", "start", startNode{Inputs: []InputField{{Name: "n", Type: "number"}}}),
			node("end", "end", endNode{Outputs: []NamedValue{{Name: "n", Value: "{{start.n}}"}}}),
		},
		Edges: []Edge{edge("start", "", "end")},
	}
	id := create(t, s, "flow", g)
	for _, v := range []string{"NaN", "nan", "Inf", "-Inf", "+Infinity", "infinity"} {
		_, err := s.Run(context.Background(), "o1", "vw", id, RunInput{Inputs: map[string]any{"n": v}}, nil, nil)
		var ve *identity.ValidationError
		if !errors.As(err, &ve) || ve.Reason != "not_a_number" {
			t.Fatalf("%q: %v", v, err)
		}
	}
	if _, ok := toNumber(json.Number("NaN")); ok {
		t.Fatal("json.Number NaN")
	}
	res, err := s.Run(context.Background(), "o1", "vw", id, RunInput{Inputs: map[string]any{"n": "1,5"}}, nil, nil)
	if err != nil || res.Outputs["n"] != 1.5 {
		t.Fatalf("%+v %v", res, err)
	}
}

// slowRun starts a run whose model step blocks until release is closed. It
// returns the run's ID once the step is running.
func slowRun(t *testing.T, s *Service, f *fakeServices, db *store.DB) (runID string, release chan struct{}, done chan *RunResult) {
	t.Helper()
	release, done = make(chan struct{}), make(chan *RunResult, 1)
	entered := make(chan struct{}, 1)
	f.generate = func(llm.Request) (string, error) { entered <- struct{}{}; <-release; return "ok", nil }
	id := create(t, s, "flow", &Graph{
		Nodes: []Node{
			node("start", "start", startNode{}),
			node("llm", "llm", llmNode{CredentialID: "c", Model: "m", Prompt: "hi", Output: "text"}),
			node("end", "end", endNode{Outputs: []NamedValue{{Name: "t", Value: "{{llm.text}}"}}}),
		},
		Edges: []Edge{edge("start", "", "llm"), edge("llm", "", "end")},
	})
	go func() {
		res, _ := s.Run(context.Background(), "o1", "vw", id, RunInput{}, nil, nil)
		done <- res
	}()
	<-entered
	if err := db.R.QueryRow(`SELECT id FROM flow_runs WHERE flow_id = ?`, id).Scan(&runID); err != nil {
		t.Fatal(err)
	}
	return runID, release, done
}

// Several processes share the database: one that starts, or sweeps, does
// not interrupt a run another one is running.
func TestRunLeaseOtherProcess(t *testing.T) {
	s1, f, db := setup(t)
	runID, release, done := slowRun(t, s1, f, db)
	s2 := New(db, roles{"vw": identity.RoleViewer}, f, Options{})
	s2.TickWaits(context.Background())
	if st := runStatus(t, db, runID); st != "running" {
		t.Fatalf("a live run of another process is %s", st)
	}
	close(release)
	if res := <-done; res.Status != "succeeded" || runStatus(t, db, runID) != "succeeded" {
		t.Fatalf("result %+v, stored %s", res, runStatus(t, db, runID))
	}
}

// A run whose lease ran out (its process is gone) is interrupted by the
// wait loop of another process; if the run turns out to be alive after all,
// its end does not overwrite that.
func TestRunLeaseExpired(t *testing.T) {
	clock := &fakeClock{t: time.Now()}
	s1, f, db := setupWith(t, Options{Now: clock.Now})
	runID, release, done := slowRun(t, s1, f, db)

	clock2 := &fakeClock{t: clock.Now()}
	s2 := New(db, roles{"vw": identity.RoleViewer}, f, Options{Now: clock2.Now})
	var gone ends
	s2.OnFinish(gone.add)
	s2.TickWaits(context.Background())
	if st := runStatus(t, db, runID); st != "running" {
		t.Fatalf("status %s before the lease ran out", st)
	}
	clock2.Add(3 * time.Minute)
	s2.TickWaits(context.Background())
	if st := runStatus(t, db, runID); st != "interrupted" {
		t.Fatalf("status %s after the lease ran out", st)
	}
	if last := gone.last(t); last.Status != "interrupted" || last.RunID != runID {
		t.Fatalf("run end %+v", last)
	}
	close(release)
	<-done
	if st := runStatus(t, db, runID); st != "interrupted" {
		t.Fatalf("the late end overwrote interrupted with %s", st)
	}
}

// At start a process interrupts runs whose lease ran out, or that have none
// (left by a version without leases), and leaves the others to their owners.
func TestRunLeaseOnStart(t *testing.T) {
	s, _, db := setup(t)
	id := create(t, s, "flow", starter(CreateInput{Kind: "flow"}))
	now := time.Now().UnixMilli()
	for run, lease := range map[string]any{"old": now - 1000, "none": nil, "live": now + 60_000} {
		if _, err := db.W.Exec(`INSERT INTO flow_runs(id, flow_id, orbit_id, source, status, query, inputs_json, created_at, lease_until)
			VALUES (?, ?, 'o1', 'console', 'running', '', '{}', 0, ?)`, run, id, lease); err != nil {
			t.Fatal(err)
		}
	}
	New(db, roles{}, nil, Options{})
	for run, want := range map[string]string{"old": "interrupted", "none": "interrupted", "live": "running"} {
		if st := runStatus(t, db, run); st != want {
			t.Errorf("%s: %s, want %s", run, st, want)
		}
	}
}

// stopOf stops a run through the flow it belongs to.
func stopOf(s *Service, orbitID, actor, runID string) error {
	var flowID string
	s.db.R.QueryRow(`SELECT flow_id FROM flow_runs WHERE id = ?`, runID).Scan(&flowID)
	return s.Stop(context.Background(), orbitID, actor, flowID, runID)
}

// A viewer stops only their own runs; an editor stops any run of the orbit;
// the flow in the path must be the run's flow.
func TestStopPermissions(t *testing.T) {
	s, f, db := setup(t)
	f.honorCtx = true
	runID, release, done := slowRun(t, s, f, db) // started by "vw"
	var flowID string
	db.R.QueryRow(`SELECT flow_id FROM flow_runs WHERE id = ?`, runID).Scan(&flowID)
	ctx := context.Background()

	other := create(t, s, "flow", starter(CreateInput{Kind: "flow"}))
	if err := s.Stop(ctx, "o1", "ed", other, runID); !errors.Is(err, identity.ErrNotFound) {
		t.Fatalf("stop through another flow: %v", err)
	}
	if st := runStatus(t, db, runID); st != "running" {
		t.Fatalf("status %s", st)
	}
	db.W.Exec(`INSERT INTO accounts(id, email, password_hash, name, created_at) VALUES ('vw2', 'vw2@x.test', 'h', 'n', 0)`)
	s.roles.(roles)["vw2"] = identity.RoleViewer
	if err := s.Stop(ctx, "o1", "vw2", flowID, runID); !errors.Is(err, identity.ErrForbidden) {
		t.Fatalf("a viewer stopped another's run: %v", err)
	}
	if st := runStatus(t, db, runID); st != "running" {
		t.Fatalf("status %s", st)
	}
	if err := s.Stop(ctx, "o1", "ed", flowID, runID); err != nil {
		t.Fatalf("editor: %v", err)
	}
	close(release)
	<-done
}

func TestStopOwnRunAsViewer(t *testing.T) {
	s, f, db := setup(t)
	f.honorCtx = true
	runID, release, done := slowRun(t, s, f, db)
	if err := stopOf(s, "o1", "vw", runID); err != nil {
		t.Fatalf("viewer stopping own run: %v", err)
	}
	close(release)
	<-done
}

func TestToolOpenAPIStatusLine(t *testing.T) {
	s, _, _ := setup(t)
	g := &Graph{
		Nodes: []Node{
			node("start", "start", startNode{}),
			node("tl", "tool", toolNode{Connector: "c", Tool: "openapi"}),
			node("end", "end", endNode{Outputs: []NamedValue{
				{Name: "temp", Value: "{{tl.json.temp}}"}, {Name: "status", Value: "{{tl.status}}"}}}),
		},
		Edges: []Edge{edge("start", "", "tl"), edge("tl", "", "end")},
	}
	id := create(t, s, "flow", g)
	res, err := s.Run(context.Background(), "o1", "vw", id, RunInput{}, nil, func(Event) {})
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != "succeeded" || fmt.Sprint(res.Outputs["temp"]) != "21" || fmt.Sprint(res.Outputs["status"]) != "200" {
		t.Fatalf("%+v", res)
	}
}

func TestSaveNullGraph(t *testing.T) {
	s, _, _ := setup(t)
	ctx := context.Background()
	g := &Graph{Nodes: []Node{node("start", "start", startNode{})}, Edges: []Edge{}}
	id := create(t, s, "flow", g)
	f, _ := s.Get(ctx, "o1", "ed", id)
	bb, _ := json.Marshal(f.Graph)
	before := string(bb)
	f, err := s.Save(ctx, "o1", "ed", id, SaveInput{Graph: json.RawMessage("null"), Revision: f.Revision})
	if err != nil {
		t.Fatal(err)
	}
	if ab, _ := json.Marshal(f.Graph); string(ab) != before {
		t.Fatalf("null graph changed the draft: %s", ab)
	}
	_, err = s.Save(ctx, "o1", "ed", id, SaveInput{Graph: json.RawMessage(`{"nodes":null,"edges":null}`), Revision: f.Revision})
	var ve *identity.ValidationError
	if !errors.As(err, &ve) {
		t.Fatalf("want validation error, got %v", err)
	}
	f, _ = s.Get(ctx, "o1", "ed", id)
	if ab, _ := json.Marshal(f.Graph); string(ab) != before {
		t.Fatalf("draft changed: %s", ab)
	}
}

func TestRefsFiltersAndIndexes(t *testing.T) {
	start := node("start", "start", startNode{Inputs: []InputField{{Name: "t", Type: "text"}, {Name: "l", Type: "text"}}})
	mk := func(tpl string) Graph {
		return Graph{Nodes: []Node{start, node("a", "template", templateNode{Template: tpl})},
			Edges: []Edge{edge("start", "", "a")}}
	}
	warns := func(tpl string) int {
		g := mk(tpl)
		n := 0
		for _, i := range Check(&g, "flow") {
			if i.Code == "unknown_ref" {
				n++
			}
		}
		return n
	}
	for _, tpl := range []string{`{{ start.t|upper }}`, `{{ start.t | upper }}`, `{{ start.l[0] }}`, `{{ start.l["k"].x }}`, `{{start.t|join(", ")}}`} {
		if n := warns(tpl); n != 0 {
			t.Errorf("%s: %d false warnings", tpl, n)
		}
	}
	if n := warns(`{{ start.nope|upper }}`); n != 1 {
		t.Errorf("a real unknown output should still warn, got %d", n)
	}
	if r := Refs(`{{ start.l[0].name | upper }}`); len(r) != 1 || r[0].String() != "start.l.name" {
		t.Errorf("refs %v", r)
	}
}

func TestPublishUnchangedKeepsVersion(t *testing.T) {
	s, _, _ := setup(t)
	ctx := context.Background()
	g := &Graph{Nodes: []Node{node("start", "start", startNode{}), node("end", "end", endNode{})},
		Edges: []Edge{edge("start", "", "end")}}
	id := create(t, s, "flow", g)
	first, err := s.Publish(ctx, "o1", "ed", id, "")
	if err != nil {
		t.Fatal(err)
	}
	second, err := s.Publish(ctx, "o1", "ed", id, "again")
	if err != nil {
		t.Fatal(err)
	}
	if second.Changed || second.Live.ID != first.Live.ID || second.Live.Number != first.Live.Number {
		t.Fatalf("live %+v then %+v", first.Live, second.Live)
	}
	vs, _ := s.Versions(ctx, "o1", "ed", id)
	if len(vs) != 1 {
		t.Fatalf("%d versions, want 1", len(vs))
	}
}

func TestCheckRetryRange(t *testing.T) {
	mk := func(r Retry) Graph {
		a := node("a", "variables", variablesNode{Vars: []NamedValue{{Name: "v", Value: "1"}}})
		a.Retry = &r
		return Graph{Nodes: []Node{node("start", "start", startNode{}), a}, Edges: []Edge{edge("start", "", "a")}}
	}
	for _, c := range []struct {
		r    Retry
		want string
	}{
		{Retry{Max: 3, IntervalMS: 500}, ""},
		{Retry{Max: 0, IntervalMS: 0}, ""},
		{Retry{Max: 9, IntervalMS: 5}, "bad_range@a,bad_range@a"},
		{Retry{Max: 2, IntervalMS: 70000}, "bad_range@a"},
	} {
		// A warning, not an error: graphs saved before the check still run
		// (the engine clamps the values).
		g := mk(c.r)
		if got := codes(Check(&g, "flow")); got != "" {
			t.Errorf("%+v: errors %q, want none", c.r, got)
		}
		if got := warnCodes(Check(&g, "flow")); got != c.want {
			t.Errorf("%+v: %q, want %q", c.r, got, c.want)
		}
	}
	g := mk(Retry{Max: 9, IntervalMS: 5})
	var fields []string
	for _, i := range Check(&g, "flow") {
		if i.Code == "bad_range" {
			fields = append(fields, i.Field)
		}
	}
	if strings.Join(fields, ",") != "retry.max,retry.interval_ms" {
		t.Errorf("fields %v", fields)
	}
}

// warnCodes lists the bad_range warnings.
func warnCodes(issues []Issue) string {
	var out []string
	for _, i := range issues {
		if i.Severity == "warning" && i.Code == "bad_range" {
			out = append(out, i.Code+"@"+i.Node)
		}
	}
	return strings.Join(out, ",")
}

func TestSaveRequiresNodesKey(t *testing.T) {
	s, _, _ := setup(t)
	ctx := context.Background()
	g := &Graph{Nodes: []Node{node("start", "start", startNode{})}, Edges: []Edge{}}
	id := create(t, s, "flow", g)
	f, _ := s.Get(ctx, "o1", "ed", id)
	_, err := s.Save(ctx, "o1", "ed", id, SaveInput{Graph: json.RawMessage(`{"edges":[]}`), Revision: f.Revision})
	var ve *identity.ValidationError
	if !errors.As(err, &ve) || ve.Field != "graph.nodes" {
		t.Fatalf("want graph.nodes validation error, got %v", err)
	}
	if f2, _ := s.Get(ctx, "o1", "ed", id); f2.Nodes != 1 || f2.Revision != f.Revision {
		t.Fatalf("draft changed: %d nodes, revision %d", f2.Nodes, f2.Revision)
	}
	if _, err := s.Save(ctx, "o1", "ed", id, SaveInput{Graph: json.RawMessage(`{"nodes":[],"edges":[]}`), Revision: f.Revision}); err != nil {
		t.Fatalf("empty nodes list must be allowed: %v", err)
	}
}

func TestPublishLayoutOnlyChange(t *testing.T) {
	s, _, _ := setup(t)
	ctx := context.Background()
	g := &Graph{Nodes: []Node{node("start", "start", startNode{}), node("end", "end", endNode{})},
		Edges: []Edge{edge("start", "", "end")}}
	id := create(t, s, "flow", g)
	first, err := s.Publish(ctx, "o1", "ed", id, "")
	if err != nil {
		t.Fatal(err)
	}
	g.Nodes[1].Position = Point{500, 300}
	raw, _ := json.Marshal(g)
	f, err := s.Save(ctx, "o1", "ed", id, SaveInput{Graph: raw, Revision: first.Revision})
	if err != nil {
		t.Fatal(err)
	}
	if f.Changed {
		t.Fatal("a move is not a run change")
	}
	second, err := s.Publish(ctx, "o1", "ed", id, "moved")
	if err != nil {
		t.Fatal(err)
	}
	if second.Live.Number != first.Live.Number+1 {
		t.Fatalf("moved nodes must publish: %+v then %+v", first.Live, second.Live)
	}
	third, err := s.Publish(ctx, "o1", "ed", id, "again")
	if err != nil {
		t.Fatal(err)
	}
	if third.Live.ID != second.Live.ID {
		t.Fatalf("identical draft published: %+v", third.Live)
	}
}

func TestRefsDottedBracketKeys(t *testing.T) {
	cases := map[string]string{
		`{{ n.m["a.b"] }}`:           "n.m",
		`{{ n.m['a.b'].c }}`:         "n.m.c",
		`{{ n.m["a b.c"] | upper }}`: "n.m",
		`{{ n.m[0].c }}`:             "n.m.c",
		`{{ n.m[k.x] }}`:             "n.m",
	}
	for tpl, want := range cases {
		r := Refs(tpl)
		if len(r) != 1 || r[0].String() != want {
			t.Errorf("%s: got %v, want %s", tpl, r, want)
		}
	}
	start := node("start", "start", startNode{Inputs: []InputField{{Name: "m", Type: "text"}}})
	g := Graph{Nodes: []Node{start, node("a", "template", templateNode{Template: `{{ start.m["a.b"] }}`})}, Edges: []Edge{edge("start", "", "a")}}
	for _, i := range Check(&g, "flow") {
		if i.Code == "unknown_ref" {
			t.Errorf("false unknown_ref: %+v", i)
		}
	}
}

// A loop result that reads an output its inner step does not have used to
// pass the check and then silently fill the result with nulls.
func TestLoopOutputUnknownRef(t *testing.T) {
	start := node("start", "start", startNode{Inputs: []InputField{{Name: "l", Type: "json"}}})
	mk := func(out string) Graph {
		inner := node("inner", "template", templateNode{Template: "{{ lp.item }}"})
		inner.Parent = "lp"
		return Graph{Nodes: []Node{start, node("lp", "loop", loopNode{Items: "{{start.l}}", Output: out}), inner},
			Edges: []Edge{edge("start", "", "lp")}}
	}
	unknown := func(out string) int {
		g := mk(out)
		n := 0
		for _, i := range Check(&g, "flow") {
			if i.Code == "unknown_ref" && i.Node == "lp" {
				n++
			}
		}
		return n
	}
	if n := unknown("{{inner.text}}"); n != 0 {
		t.Errorf("a real output warned: %d", n)
	}
	if n := unknown("{{inner.label}}"); n != 1 {
		t.Errorf("a misspelt output should warn once, got %d", n)
	}
}

// An empty list or object given for a JSON field is a value, not a missing
// field: it does not turn into the default and it satisfies "required".
func TestStartEmptyJSONIsAValue(t *testing.T) {
	s := &startNode{Inputs: []InputField{
		{Name: "items", Type: "json", Default: "[1,2]"},
		{Name: "need", Type: "json", Required: true},
		{Name: "word", Type: "text", Default: "dflt"},
	}}
	out, err := s.cleanInputs(map[string]any{"items": []any{}, "need": map[string]any{}, "word": ""})
	if err != nil {
		t.Fatal(err)
	}
	if l, ok := out["items"].([]any); !ok || len(l) != 0 {
		t.Errorf("empty list replaced by the default: %#v", out["items"])
	}
	if m, ok := out["need"].(map[string]any); !ok || len(m) != 0 {
		t.Errorf("empty object not kept: %#v", out["need"])
	}
	if out["word"] != "dflt" {
		t.Errorf("an empty text should still take the default, got %#v", out["word"])
	}
	out, err = s.cleanInputs(map[string]any{"need": []any{}})
	if err != nil {
		t.Fatal(err)
	}
	if l, ok := out["items"].([]any); !ok || len(l) != 2 {
		t.Errorf("a missing field should take the default, got %#v", out["items"])
	}
	if _, err := s.cleanInputs(map[string]any{}); err == nil {
		t.Error("a missing required JSON field should be refused")
	}
}

func TestStopRunningFlowFromAnotherInstance(t *testing.T) {
	owner, model, db := setup(t)
	other := New(db, roles{"ed": identity.RoleEditor}, model, Options{})
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	entered, release := make(chan struct{}, 1), make(chan struct{})
	defer close(release)
	model.generate = func(llm.Request) (string, error) {
		entered <- struct{}{}
		<-release
		return "completed", nil
	}
	model.honorCtx = true
	graph := &Graph{
		Nodes: []Node{
			node("start", "start", startNode{}),
			node("llm", "llm", llmNode{CredentialID: "c", Model: "m", Prompt: "hi", Output: "text"}),
			node("end", "end", endNode{Outputs: []NamedValue{{Name: "text", Value: "{{llm.text}}"}}}),
		},
		Edges: []Edge{edge("start", "", "llm"), edge("llm", "", "end")},
	}
	id := create(t, owner, "flow", graph)
	started, done := make(chan string, 1), make(chan *RunResult, 1)
	go func() {
		result, _ := owner.Run(ctx, "o1", "ed", id, RunInput{}, func(run, _ string) error { started <- run; return nil }, nil)
		done <- result
	}()
	var run string
	select {
	case run = <-started:
	case <-ctx.Done():
		t.Fatal("run did not start")
	}
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal("model was not called")
	}
	if err := other.Stop(ctx, "o1", "ed", id, run); err != nil {
		t.Fatal(err)
	}
	select {
	case result := <-done:
		if result == nil || result.Status != "stopped" || runStatus(t, db, run) != "stopped" {
			t.Fatalf("run did not stop: %+v", result)
		}
	case <-ctx.Done():
		t.Fatal("run did not stop")
	}
}
