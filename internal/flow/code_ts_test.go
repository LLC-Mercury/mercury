package flow

import (
	"context"
	"strings"
	"testing"
)

func tsGraph(code, lang string) *Graph {
	return &Graph{
		Nodes: []Node{
			node("start", "start", startNode{Inputs: []InputField{{Name: "n", Type: "number"}}}),
			node("c", "code", codeNode{Code: code, Language: lang, Inputs: []NamedValue{{Name: "n", Value: "{{start.n}}"}},
				Outputs: []Output{{Name: "v", Type: "number"}}}),
			node("end", "end", endNode{Outputs: []NamedValue{{Name: "value", Value: "{{c.v}}"}}}),
		},
		Edges: []Edge{edge("start", "", "c"), edge("c", "", "end")},
	}
}

const tsCode = `interface In { n: number }
function main(input: In): { v: number } {
  const k: number = input.n as number;
  return { v: k * 2 };
}`

func TestCodeStepTypeScript(t *testing.T) {
	s, _, _ := setup(t)
	ctx := context.Background()
	id := create(t, s, "flow", tsGraph(tsCode, "typescript"))
	res, err := s.Run(ctx, "o1", "vw", id, RunInput{Inputs: map[string]any{"n": 21}}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != "succeeded" || res.Outputs["value"] != float64(42) {
		t.Fatalf("%+v", res)
	}
	// The same text as JavaScript is a syntax error: the language switch matters.
	id = create(t, s, "flow", tsGraph(tsCode, ""))
	res, err = s.Run(ctx, "o1", "vw", id, RunInput{Inputs: map[string]any{"n": 21}}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.Status == "succeeded" {
		t.Fatal("TypeScript ran as JavaScript")
	}
}

func TestCodeStepTypeScriptRefusalIsAValidationError(t *testing.T) {
	g := tsGraph("enum E { A }\nfunction main() { return { v: 1 } }", "typescript")
	found := false
	for _, is := range Check(g, "flow") {
		if is.Code == "bad_typescript" && strings.Contains(is.Message, "enum") && strings.Contains(is.Message, "line 1") {
			found = true
		}
	}
	if !found {
		t.Fatalf("issues: %+v", Check(g, "flow"))
	}
	if issues := Check(tsGraph(tsCode, "typescript"), "flow"); hasErrors(issues) {
		t.Fatalf("valid TypeScript refused: %+v", issues)
	}
	if !hasErrors(Check(tsGraph(tsCode, "cobol"), "flow")) {
		t.Fatal("unknown language accepted")
	}
}

func hasErrors(issues []Issue) bool {
	for _, is := range issues {
		if is.Severity == "error" {
			return true
		}
	}
	return false
}
