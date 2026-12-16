package flow

import (
	"context"
	"errors"
	"strings"
	"testing"

	"mercury/internal/identity"
)

func fragment() ([]Node, []Edge) {
	nodes := []Node{
		node("greet", "llm", map[string]any{"prompt": "Hi {{start.name}}, {{sys.query}} {{ ext.text }} {{ext.text.more}}"}),
		node("fmt", "template", map[string]any{"template": "{{greet.text}} / {{other.value}}"}),
	}
	return nodes, []Edge{edge("greet", "", "fmt")}
}

func TestFragmentInputsAndOutputs(t *testing.T) {
	nodes, edges := fragment()
	in := FragmentInputs(nodes)
	var refs []string
	for _, i := range in {
		refs = append(refs, i.Ref)
	}
	// start.name, ext.text, other.value: once each; sys and the fragment's own nodes are not inputs.
	if got := strings.Join(refs, ","); got != "start.name,ext.text,other.value" {
		t.Fatalf("inputs = %s", got)
	}
	out := FragmentOutputs(nodes, edges)
	if len(out) != 1 || out[0].Node != "fmt" || len(out[0].Outputs) == 0 {
		t.Fatalf("outputs = %+v", out)
	}
}

func TestCheckFragment(t *testing.T) {
	nodes, edges := fragment()
	if issues := CheckFragment(&Graph{Nodes: nodes, Edges: edges}); len(issues) != 0 {
		t.Fatalf("a good fragment has issues: %+v", issues)
	}
	cases := map[string]*Graph{
		"start_in_snippet": {Nodes: []Node{node("s", "start", map[string]any{})}},
		"unknown_type":     {Nodes: []Node{node("a", "nope", map[string]any{})}},
		"bad_edge":         {Nodes: nodes, Edges: []Edge{edge("greet", "", "outside")}},
		"cycle":            {Nodes: nodes, Edges: []Edge{edge("greet", "", "fmt"), edge("fmt", "", "greet")}},
		"bad_parent":       {Nodes: []Node{{ID: "a", Type: "variables", Parent: "gone", Data: []byte(`{}`)}}},
		"not_ancestor":     {Nodes: nodes}, // fmt reads greet but nothing connects them
	}
	for code, g := range cases {
		found := false
		for _, i := range CheckFragment(g) {
			found = found || i.Code == code
		}
		if !found {
			t.Errorf("want %s, got %+v", code, CheckFragment(g))
		}
	}
}

func TestPrepareSnippetLimits(t *testing.T) {
	var nodes []Node
	for i := 0; i < maxNodes+1; i++ {
		nodes = append(nodes, node("n"+strings.Repeat("a", 1)+string(rune('a'+i%26))+strings.Repeat("b", i/26), "variables", map[string]any{}))
	}
	_, err := PrepareSnippet(SnippetCreate{Name: "big", Nodes: nodes})
	var ie *InvalidError
	if !errors.As(err, &ie) {
		t.Fatalf("too many nodes: %v", err)
	}
	if _, err := PrepareSnippet(SnippetCreate{Name: " ", Nodes: nodes[:1]}); err == nil {
		t.Fatal("empty name accepted")
	}
	if _, err := PrepareSnippet(SnippetCreate{Name: "x"}); err == nil {
		t.Fatal("empty fragment accepted")
	}
}

func TestSnippetService(t *testing.T) {
	s, _, _ := setup(t)
	ctx := context.Background()
	nodes, edges := fragment()
	if _, err := s.CreateSnippet(ctx, "o1", "vw", SnippetCreate{Name: "x", Nodes: nodes, Edges: edges}); !errors.Is(err, identity.ErrForbidden) {
		t.Fatalf("a viewer created a snippet: %v", err)
	}
	sn, err := s.CreateSnippet(ctx, "o1", "ed", SnippetCreate{Name: " Greeting ", Nodes: nodes, Edges: edges,
		Inputs: []SnippetInput{{Ref: "ext.text", Label: "The text"}, {Ref: "nope.x", Label: "ignored"}}})
	if err != nil {
		t.Fatal(err)
	}
	if sn.Name != "Greeting" || len(sn.Inputs) != 3 || sn.Inputs[1].Label != "The text" {
		t.Fatalf("snippet = %+v", sn)
	}
	list, err := s.Snippets(ctx, "o1", "vw")
	if err != nil || len(list) != 1 || len(list[0].Nodes) != 2 {
		t.Fatalf("list: %v %+v", err, list)
	}
	name := "Renamed"
	if _, err := s.UpdateSnippet(ctx, "o1", "vw", sn.ID, SnippetPatch{Name: &name}); !errors.Is(err, identity.ErrForbidden) {
		t.Fatalf("viewer update: %v", err)
	}
	up, err := s.UpdateSnippet(ctx, "o1", "ed", sn.ID, SnippetPatch{Name: &name})
	if err != nil || up.Name != "Renamed" {
		t.Fatalf("update: %v %+v", err, up)
	}
	cp, err := s.DuplicateSnippet(ctx, "o1", "ed", sn.ID)
	if err != nil || cp.ID == sn.ID || cp.Name != "Renamed (copy)" || len(cp.Nodes) != 2 {
		t.Fatalf("duplicate: %v %+v", err, cp)
	}
	if _, err := s.Snippet(ctx, "o2", "ed", sn.ID); err == nil {
		t.Fatal("another orbit reads the snippet")
	}
	if err := s.DeleteSnippet(ctx, "o1", "ed", sn.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteSnippet(ctx, "o1", "ed", sn.ID); !errors.Is(err, identity.ErrNotFound) {
		t.Fatalf("second delete: %v", err)
	}
}
