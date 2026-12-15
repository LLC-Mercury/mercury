package connector

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"

	"mercury/internal/identity"
)

// fakeFlows is a FlowRunner over flows kept in memory, keyed by orbit and ID.
type fakeFlows struct {
	mu    sync.Mutex
	forms map[string]*FlowForm
	run   func(ctx context.Context, orbitID, flowID, caller string, inputs map[string]any) (map[string]any, error)
}

func (f *fakeFlows) Form(_ context.Context, orbitID, flowID string) (*FlowForm, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	form, ok := f.forms[orbitID+"/"+flowID]
	if !ok {
		return nil, identity.ErrNotFound
	}
	cp := *form
	return &cp, nil
}

func (f *fakeFlows) Run(ctx context.Context, orbitID, flowID, caller string, inputs map[string]any) (map[string]any, error) {
	if _, err := f.Form(ctx, orbitID, flowID); err != nil {
		return nil, err
	}
	return f.run(ctx, orbitID, flowID, caller, inputs)
}

func (f *fakeFlows) set(key string, form *FlowForm) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if form == nil {
		delete(f.forms, key)
		return
	}
	f.forms[key] = form
}

func setupFlows(t *testing.T) (*Service, *fakeFlows) {
	t.Helper()
	s, _ := setup(t, false)
	ff := &fakeFlows{forms: map[string]*FlowForm{}}
	s.flows = ff
	return s, ff
}

func allInputs() []FlowInput {
	return []FlowInput{
		{Name: "title", Label: "Title", Type: "text", Required: true, MaxLength: 120},
		{Name: "body", Label: "Body", Type: "paragraph"},
		{Name: "count", Label: "How many", Type: "number", Required: true},
		{Name: "urgent", Label: "urgent", Type: "checkbox"},
		{Name: "tone", Label: "Tone", Type: "select", Options: []string{"formal", "friendly"}},
		{Name: "extra", Label: "Extra data", Type: "json"},
	}
}

func flowFailure(t *testing.T, err error, code string) {
	t.Helper()
	var f *Failure
	if !errors.As(err, &f) || f.Code != code {
		t.Fatalf("want failure %s, got %v", code, err)
	}
}

func TestFlowToolSchema(t *testing.T) {
	s, ff := setupFlows(t)
	ctx := context.Background()
	ff.set("o1/f1", &FlowForm{Name: "Перевод текста", Kind: "flow", Published: true, Inputs: allInputs(), Outputs: []string{"text", "lang"}})
	c, err := s.Create(ctx, "o1", "admin", Input{Kind: KindFlow, Config: Config{FlowID: "f1"}})
	if err != nil {
		t.Fatal(err)
	}
	if c.Name != "Перевод текста" || c.Config.FlowID != "f1" || c.Config.Auth != "none" || len(c.Tools) != 1 {
		t.Fatalf("connector: %+v", c)
	}
	tool := c.Tools[0]
	if tool.Name != "perevod_teksta" || tool.Title != "Перевод текста" || tool.ReadOnly {
		t.Fatalf("tool: %+v", tool)
	}
	if !strings.HasPrefix(tool.Description, "Runs the flow «Перевод текста»") || !strings.Contains(tool.Description, "text, lang") {
		t.Fatalf("description: %q", tool.Description)
	}
	var schema struct {
		Type       string                    `json:"type"`
		Properties map[string]map[string]any `json:"properties"`
		Required   []string                  `json:"required"`
	}
	if err := json.Unmarshal(tool.Schema, &schema); err != nil {
		t.Fatal(err)
	}
	if schema.Type != "object" || !reflect.DeepEqual(schema.Required, []string{"title", "count"}) {
		t.Fatalf("schema: %s", tool.Schema)
	}
	want := map[string]map[string]any{
		"title":  {"type": "string", "maxLength": 120.0, "description": "Title"},
		"body":   {"type": "string", "description": "Body"},
		"count":  {"type": "number", "description": "How many"},
		"urgent": {"type": "boolean"},
		"tone":   {"type": "string", "enum": []any{"formal", "friendly"}, "description": "Tone"},
		"extra":  {"type": []any{"object", "array"}, "description": "Extra data"},
	}
	if !reflect.DeepEqual(schema.Properties, want) {
		t.Fatalf("properties:\n got %v\nwant %v", schema.Properties, want)
	}
	if order := strings.Index(string(tool.Schema), `"title"`) < strings.Index(string(tool.Schema), `"extra"`); !order {
		t.Fatalf("properties must keep the form's order: %s", tool.Schema)
	}

	// A flow with a description, a Latin name and no inputs.
	ff.set("o1/f2", &FlowForm{Name: "CRM: new lead!", Description: "Adds a lead to the CRM.", Kind: "flow", Published: true})
	c2, err := s.Create(ctx, "o1", "admin", Input{Kind: KindFlow, Name: "Leads", FlowID: "f2"})
	if err != nil {
		t.Fatal(err)
	}
	if c2.Name != "Leads" || c2.Tools[0].Name != "crm_new_lead" || c2.Tools[0].Description != "Adds a lead to the CRM." ||
		string(c2.Tools[0].Schema) != `{"type":"object","properties":{}}` {
		t.Fatalf("second tool: %+v %s", c2.Tools[0], c2.Tools[0].Schema)
	}
	for in, want := range map[string]string{"???": "run_flow", "Отчёт за день": "otchet_za_den", "Шаг 2": "shag_2"} {
		if got := flowToolName(in); got != want {
			t.Errorf("flowToolName(%q) = %q, want %q", in, got, want)
		}
	}
	// Preview gives the same without saving.
	p, err := s.Preview(ctx, "o1", "admin", Input{Kind: KindFlow, Config: Config{FlowID: "f1"}})
	if err != nil || p.Tools[0].Name != "perevod_teksta" || p.ID != "" {
		t.Fatalf("preview: %+v %v", p, err)
	}
	if _, err := s.Preview(ctx, "o1", "viewer", Input{Kind: KindFlow, Config: Config{FlowID: "f1"}}); !errors.Is(err, identity.ErrForbidden) {
		t.Fatalf("viewer preview: %v", err)
	}
}

func TestFlowToolRejects(t *testing.T) {
	s, ff := setupFlows(t)
	ctx := context.Background()
	ff.set("o1/draft", &FlowForm{Name: "Draft", Kind: "flow"})
	ff.set("o1/chat", &FlowForm{Name: "Chat", Kind: "chat", Published: true})
	ff.set("o2/other", &FlowForm{Name: "Other", Kind: "flow", Published: true})
	ff.set("o1/human", &FlowForm{Name: "Approval", Kind: "flow", Published: true, HasHuman: true})
	create := func(id string) error {
		_, err := s.Create(ctx, "o1", "admin", Input{Kind: KindFlow, Config: Config{FlowID: id}})
		return err
	}
	flowFailure(t, create("draft"), "flow_not_published")
	flowFailure(t, create("chat"), "flow_kind")
	flowFailure(t, create("human"), "flow_waits_for_person")
	flowFailure(t, create("other"), "flow_not_found")
	flowFailure(t, create("missing"), "flow_not_found")
	var ve *identity.ValidationError
	if err := create(""); !errors.As(err, &ve) || ve.Field != "flow_id" {
		t.Fatalf("no flow: %v", err)
	}
	if _, err := s.Create(ctx, "o1", "editor", Input{Kind: KindFlow, Config: Config{FlowID: "draft"}}); !errors.Is(err, identity.ErrForbidden) {
		t.Fatalf("editor: %v", err)
	}
	// Without flows wired in, flow connectors are unavailable.
	s.flows = nil
	flowFailure(t, create("chat"), "flows_unavailable")
}

func TestFlowToolRun(t *testing.T) {
	s, ff := setupFlows(t)
	ctx := context.Background()
	ff.set("o1/f1", &FlowForm{Name: "Greeter", Kind: "flow", Published: true,
		Inputs: []FlowInput{{Name: "name", Type: "text", Required: true}}})
	var gotCaller string
	var gotInputs map[string]any
	ff.run = func(_ context.Context, orbitID, flowID, caller string, inputs map[string]any) (map[string]any, error) {
		gotCaller, gotInputs = caller, inputs
		if inputs["name"] == "boom" {
			return nil, &Failure{Code: "flow_failed", Detail: "the template step failed"}
		}
		return map[string]any{"greeting": "Hi, " + inputs["name"].(string) + "!", "n": 2}, nil
	}
	c, err := s.Create(ctx, "o1", "admin", Input{Kind: KindFlow, Config: Config{FlowID: "f1"}})
	if err != nil {
		t.Fatal(err)
	}
	tools, err := s.Bind(ctx, "o1", []Ref{{Connector: c.ID}})
	if err != nil || len(tools) != 1 || tools[0].Name != "greeter" || tools[0].ConnectorName != "Greeter" {
		t.Fatalf("bind: %v %+v", err, tools)
	}
	out, err := tools[0].Run(ctx, json.RawMessage(`{"name":"Ann"}`))
	if err != nil || out.IsError || out.Text != `{"greeting":"Hi, Ann!","n":2}` {
		t.Fatalf("run: %+v %v", out, err)
	}
	if gotCaller != "agent:"+c.ID || gotInputs["name"] != "Ann" {
		t.Fatalf("caller %q inputs %v", gotCaller, gotInputs)
	}
	// A failed run is a tool failure the model can read.
	_, err = tools[0].Run(ctx, json.RawMessage(`{"name":"boom"}`))
	flowFailure(t, err, "flow_failed")
	res, err := s.Try(ctx, "o1", "editor", c.ID, "greeter", json.RawMessage(`{"name":"boom"}`))
	if err != nil || !res.IsError || !strings.Contains(res.Text, "the template step failed") {
		t.Fatalf("try: %+v %v", res, err)
	}
	_, err = tools[0].Run(ctx, json.RawMessage(`[1]`))
	flowFailure(t, err, "bad_arguments")

	// A republished flow changes the tool at once; its name stays until a refresh.
	ff.set("o1/f1", &FlowForm{Name: "Welcome", Description: "Greets people.", Kind: "flow", Published: true,
		Inputs: []FlowInput{{Name: "name", Type: "text", Required: true}, {Name: "lang", Type: "select", Options: []string{"ru", "en"}}}})
	tools, _ = s.Bind(ctx, "o1", []Ref{{Connector: c.ID, Tools: []string{"greeter"}}})
	if len(tools) != 1 || tools[0].Name != "greeter" || tools[0].Description != "Greets people." || !strings.Contains(string(tools[0].Parameters), `"lang"`) {
		t.Fatalf("after republishing: %+v", tools)
	}
	list, _ := s.List(ctx, "o1", "viewer")
	if got := list[1].Tools[0]; got.Description != "Greets people." || got.Name != "greeter" {
		t.Fatalf("list after republishing: %+v", got)
	}
	// Turning the tool off survives a refresh that renames it.
	if _, err := s.Update(ctx, "o1", "admin", c.ID, Input{Name: c.Name, Config: c.Config, Off: []string{"greeter"}}); err != nil {
		t.Fatal(err)
	}
	r, err := s.Refresh(ctx, "o1", "admin", c.ID)
	if err != nil || r.Tools[0].Name != "welcome" || !r.Tools[0].Off {
		t.Fatalf("refresh: %+v %v", r, err)
	}
	if tools, _ := s.Bind(ctx, "o1", []Ref{{Connector: c.ID}}); len(tools) != 0 {
		t.Fatalf("a tool that is off was bound: %+v", tools)
	}
}

func TestFlowToolDeletedFlow(t *testing.T) {
	s, ff := setupFlows(t)
	ctx := context.Background()
	ff.set("o1/f1", &FlowForm{Name: "Report", Kind: "flow", Published: true})
	ff.run = func(context.Context, string, string, string, map[string]any) (map[string]any, error) {
		return map[string]any{}, nil
	}
	c, err := s.Create(ctx, "o1", "admin", Input{Kind: KindFlow, Config: Config{FlowID: "f1"}})
	if err != nil {
		t.Fatal(err)
	}
	ff.set("o1/f1", nil)
	tools, err := s.Bind(ctx, "o1", []Ref{{Connector: c.ID}})
	if err != nil || len(tools) != 1 {
		t.Fatalf("bind: %v %d", err, len(tools))
	}
	_, err = tools[0].Run(ctx, json.RawMessage(`{}`))
	flowFailure(t, err, "flow_deleted")
	if Describe(err) != "flow_deleted: the flow was deleted" {
		t.Fatalf("describe: %q", Describe(err))
	}
	got, err := s.Get(ctx, "o1", "viewer", c.ID)
	if err != nil || got.Error != "flow_deleted: the flow was deleted" {
		t.Fatalf("get: %+v %v", got, err)
	}
	if _, err := s.Refresh(ctx, "o1", "admin", c.ID); err == nil {
		t.Fatal("refresh of a deleted flow must fail")
	}
	// The flow was deleted between binding and running.
	ff.set("o1/f1", &FlowForm{Name: "Report", Kind: "flow", Published: true})
	tools, _ = s.Bind(ctx, "o1", []Ref{{Connector: c.ID}})
	ff.set("o1/f1", nil)
	_, err = tools[0].Run(ctx, json.RawMessage(`{}`))
	flowFailure(t, err, "flow_deleted")
}

func TestFlowToolDepth(t *testing.T) {
	s, ff := setupFlows(t)
	ctx := context.Background()
	ff.set("o1/f1", &FlowForm{Name: "Loop", Kind: "flow", Published: true})
	c, err := s.Create(ctx, "o1", "admin", Input{Kind: KindFlow, Config: Config{FlowID: "f1"}})
	if err != nil {
		t.Fatal(err)
	}
	// The flow's agent calls the same flow tool again, forever.
	runs := 0
	ff.run = func(ctx context.Context, orbitID, _, _ string, _ map[string]any) (map[string]any, error) {
		runs++
		tools, err := s.Bind(ctx, orbitID, []Ref{{Connector: c.ID}})
		if err != nil {
			return nil, err
		}
		out, err := tools[0].Run(ctx, json.RawMessage(`{}`))
		if err != nil {
			return nil, err
		}
		return map[string]any{"inner": out.Text}, nil
	}
	tools, _ := s.Bind(ctx, "o1", []Ref{{Connector: c.ID}})
	_, err = tools[0].Run(ctx, json.RawMessage(`{}`))
	flowFailure(t, err, "flow_depth")
	if runs != MaxFlowDepth {
		t.Fatalf("runs = %d, want %d", runs, MaxFlowDepth)
	}
	// Three levels are fine.
	runs = 0
	ff.run = func(ctx context.Context, orbitID, _, _ string, _ map[string]any) (map[string]any, error) {
		runs++
		if flowDepth(ctx) == MaxFlowDepth {
			return map[string]any{"depth": flowDepth(ctx)}, nil
		}
		tools, _ := s.Bind(ctx, orbitID, []Ref{{Connector: c.ID}})
		out, err := tools[0].Run(ctx, json.RawMessage(`{}`))
		if err != nil {
			return nil, err
		}
		return map[string]any{"inner": json.RawMessage(out.Text)}, nil
	}
	out, err := tools[0].Run(ctx, json.RawMessage(`{}`))
	if err != nil || out.Text != `{"inner":{"inner":{"depth":3}}}` || runs != 3 {
		t.Fatalf("three levels: %q %v runs=%d", out.Text, err, runs)
	}
}
