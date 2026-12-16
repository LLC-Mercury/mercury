package flow

import (
	"context"
	"errors"
	"testing"

	"mercury/internal/identity"
	"mercury/internal/llm"
)

func stepGraph() *Graph {
	g := &Graph{
		Nodes: []Node{
			node("start", "start", startNode{Inputs: []InputField{{Name: "text", Type: "text"}}}),
			node("ask", "llm", llmNode{CredentialID: "c", Model: "m", Prompt: "say {{start.text}}", Output: "text"}),
			node("each", "loop", loopNode{Items: "[1,2]", Output: "{{sq.v}}"}),
			node("sq", "code", codeNode{Code: "function main({x}) { return {v: x * x} }", Inputs: []NamedValue{{Name: "x", Value: "{{each.item}}"}}}),
			node("end", "end", endNode{Outputs: []NamedValue{{Name: "t", Value: "{{ask.text}}"}, {Name: "n", Value: "{{each.output}}"}}}),
		},
		Edges: []Edge{edge("start", "", "ask"), edge("ask", "", "each"), edge("each", "", "end")},
	}
	g.Nodes[3].Parent = "each"
	return g
}

func TestRunStep(t *testing.T) {
	s, f, _ := setup(t)
	ctx := context.Background()
	id := create(t, s, "flow", stepGraph())

	res, err := s.RunStep(ctx, "o1", "ed", id, "ask", StepInput{Values: map[string]map[string]any{"start": {"text": "hello"}}})
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != "succeeded" || res.Outputs["text"] != "reply: say hello" || res.TokensIn != 10 || res.Cost == nil {
		t.Fatalf("%+v", res)
	}
	if f.calls.Load() != 1 {
		t.Fatalf("calls %d", f.calls.Load())
	}

	// A step inside a loop reads the loop's item from the values.
	res, err = s.RunStep(ctx, "o1", "ed", id, "sq", StepInput{Values: map[string]map[string]any{"each": {"item": 7, "index": 0}}})
	if err != nil || res.Status != "succeeded" || res.Outputs["v"] != float64(49) {
		t.Fatalf("%+v %v", res, err)
	}
}

func TestRunStepRules(t *testing.T) {
	s, f, _ := setup(t)
	ctx := context.Background()
	id := create(t, s, "flow", stepGraph())

	for _, n := range []string{"start", "end", "each"} {
		_, err := s.RunStep(ctx, "o1", "ed", id, n, StepInput{})
		var sr *StepRefusedError
		if !errors.As(err, &sr) || sr.ErrorCode() != "step_not_runnable" {
			t.Fatalf("%s: %v", n, err)
		}
	}
	if _, err := s.RunStep(ctx, "o1", "ed", id, "nope", StepInput{}); !errors.Is(err, identity.ErrNotFound) {
		t.Fatalf("missing node: %v", err)
	}
	if _, err := s.RunStep(ctx, "o1", "vw", id, "ask", StepInput{}); !errors.Is(err, identity.ErrForbidden) {
		t.Fatalf("viewer: %v", err)
	}
	if f.calls.Load() != 0 {
		t.Fatal("a refused step called the model")
	}
}

func TestRunStepError(t *testing.T) {
	s, f, _ := setup(t)
	ctx := context.Background()
	g := stepGraph()
	g.Nodes[1].OnError = &ErrorPolicy{Strategy: "default"}
	g.Nodes[1].Retry = &Retry{Max: 3, IntervalMS: 100}
	id := create(t, s, "flow", g)
	f.generate = func(llm.Request) (string, error) { return "", errors.New("boom") }
	res, err := s.RunStep(ctx, "o1", "ed", id, "ask", StepInput{})
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != "failed" || res.Error != "boom" || f.calls.Load() != 1 {
		t.Fatalf("%+v calls %d", res, f.calls.Load())
	}
}

func TestVersionGraph(t *testing.T) {
	s, _, _ := setup(t)
	ctx := context.Background()
	id := create(t, s, "flow", stepGraph())
	fl, err := s.Publish(ctx, "o1", "ed", id, "first")
	if err != nil {
		t.Fatal(err)
	}
	v, err := s.Version(ctx, "o1", "vw", id, fl.Live.ID)
	if err != nil || v.Number != 1 || len(v.Graph.Nodes) != 5 {
		t.Fatalf("%+v %v", v, err)
	}
	if _, err := s.Version(ctx, "o1", "vw", id, "missing"); !errors.Is(err, identity.ErrNotFound) {
		t.Fatalf("missing: %v", err)
	}
}
