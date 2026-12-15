package flow

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"mercury/internal/library/meta"
)

func TestKnowledgeFilterRefs(t *testing.T) {
	s, f, _ := setup(t)
	ctx := context.Background()
	filter := &meta.Filter{All: []meta.Cond{
		{Key: "dept", Op: "eq", Value: "{{start.dept}}"},
		{Key: "year", Op: "gte", Value: "{{start.year}}"},
		{Key: "tag", Op: "in", Value: "{{start.tags}}"},
		{Key: "lang", Op: "in", Value: []any{"ru", "{{start.lang}}"}},
		{Key: "archived", Op: "not_exists"},
	}}
	g := &Graph{
		Nodes: []Node{
			node("start", "start", startNode{Inputs: []InputField{
				{Name: "q", Type: "text"}, {Name: "dept", Type: "text"}, {Name: "year", Type: "number"},
				{Name: "tags", Type: "text"}, {Name: "lang", Type: "text"}}}),
			node("kb", "knowledge", knowledgeNode{Libraries: []string{"l1"}, Query: "{{start.q}}", Filter: filter}),
			node("end", "end", endNode{Outputs: []NamedValue{{Name: "text", Value: "{{kb.text}}"}}}),
		},
		Edges: []Edge{edge("start", "", "kb"), edge("kb", "", "end")},
	}
	if issues := codes(Check(g, "flow")); issues != "" {
		t.Fatalf("issues %s", issues)
	}
	id := create(t, s, "flow", g)
	var ev events
	res, err := s.Run(ctx, "o1", "vw", id, RunInput{Inputs: map[string]any{
		"q": "отпуск", "dept": "sales", "year": 2024, "tags": "hr, policy", "lang": "en"}}, nil, ev.add)
	if err != nil || res.Status != "succeeded" {
		t.Fatalf("run %+v %v", res, err)
	}
	got := f.lastSearch
	if got.Query != "отпуск" || got.Filter == nil || len(got.Filter.All) != 5 {
		t.Fatalf("search %+v", got)
	}
	want := `[{"key":"dept","op":"eq","value":"sales"},{"key":"year","op":"gte","value":2024},{"key":"tag","op":"in","value":["hr","policy"]},{"key":"lang","op":"in","value":["ru","en"]},{"key":"archived","op":"not_exists"}]`
	if b, _ := json.Marshal(got.Filter.All); string(b) != want {
		t.Fatalf("filter %s", b)
	}
	traced := false
	for _, e := range ev.list {
		if e.Node != nil && e.Node.NodeID == "kb" && e.Node.Inputs["filter"] != nil {
			traced = true
		}
	}
	if !traced {
		t.Fatal("the filled-in filter is not in the trace")
	}

	// Blank optional values drop their conditions.
	if _, err := s.Run(ctx, "o1", "vw", id, RunInput{Inputs: map[string]any{"q": "отпуск", "dept": "sales"}}, nil, nil); err != nil {
		t.Fatal(err)
	}
	if b, _ := json.Marshal(f.lastSearch.Filter); string(b) != `{"all":[{"key":"dept","op":"eq","value":"sales"},{"key":"lang","op":"in","value":["ru"]},{"key":"archived","op":"not_exists"}]}` {
		t.Fatalf("blank values: %s", b)
	}

	// Without a filter the search has none.
	g.Nodes[1] = node("kb", "knowledge", knowledgeNode{Libraries: []string{"l1"}, Query: "{{start.q}}"})
	id = create(t, s, "flow", g)
	if _, err := s.Run(ctx, "o1", "vw", id, RunInput{Inputs: map[string]any{"q": "x"}}, nil, nil); err != nil || f.lastSearch.Filter != nil {
		t.Fatalf("no filter: %+v %v", f.lastSearch, err)
	}
}

func TestKnowledgeFilterCheck(t *testing.T) {
	start := node("start", "start", startNode{Inputs: []InputField{{Name: "q", Type: "text"}}})
	for _, tc := range []struct {
		filter *meta.Filter
		want   string
		field  string
	}{
		{&meta.Filter{All: []meta.Cond{{Key: "Dept", Op: "eq", Value: "x"}}}, "bad_filter", "filter.all.0.key"},
		{&meta.Filter{Any: []meta.Cond{{Key: "dept", Op: "like", Value: "x"}}}, "bad_filter", "filter.any.0.op"},
		{&meta.Filter{All: []meta.Cond{{Key: "dept", Op: "eq", Value: "{{nope.x}}"}}}, "missing_ref", "filter.all.0.value"},
		{&meta.Filter{All: []meta.Cond{{Key: "dept", Op: "in", Value: []any{"a", "{{nope.x}}"}}}}, "missing_ref", "filter.all.0.value"},
		{&meta.Filter{All: []meta.Cond{{Key: "year", Op: "gt", Value: "{{start.q}}"}}}, "", ""},
	} {
		g := &Graph{Nodes: []Node{start, node("kb", "knowledge", knowledgeNode{Libraries: []string{"l1"}, Query: "{{start.q}}", Filter: tc.filter})},
			Edges: []Edge{edge("start", "", "kb")}}
		issues := Check(g, "flow")
		if tc.want == "" {
			if c := codes(issues); c != "" {
				t.Fatalf("%+v: %s", tc.filter, c)
			}
			continue
		}
		found := false
		for _, i := range issues {
			found = found || (i.Code == tc.want && i.Field == tc.field && i.Node == "kb")
		}
		if !found {
			t.Fatalf("%+v: want %s on %s, got %+v", tc.filter, tc.want, tc.field, issues)
		}
	}
}

func TestKnowledgeFilterBadValueFailsStep(t *testing.T) {
	s, _, _ := setup(t)
	ctx := context.Background()
	g := &Graph{
		Nodes: []Node{
			node("start", "start", startNode{Inputs: []InputField{{Name: "flag", Type: "checkbox"}}}),
			node("kb", "knowledge", knowledgeNode{Libraries: []string{"l1"}, Query: "x",
				Filter: &meta.Filter{All: []meta.Cond{{Key: "year", Op: "gt", Value: "{{start.flag}}"}}}}),
		},
		Edges: []Edge{edge("start", "", "kb")},
	}
	id := create(t, s, "flow", g)
	res, _ := s.Run(ctx, "o1", "vw", id, RunInput{Inputs: map[string]any{"flag": true}}, nil, nil)
	if res == nil || res.Status != "failed" || res.ErrorNode != "kb" || !strings.Contains(res.Error, "filter is not valid") {
		t.Fatalf("run %+v", res)
	}
}
