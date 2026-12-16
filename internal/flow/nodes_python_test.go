package flow

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

var fakePython struct {
	sync.Mutex
	fn func(code string, in map[string]any, timeout time.Duration) (map[string]any, string, error)
}

func (f *fakeServices) Python(_ context.Context, code string, in map[string]any, timeout time.Duration) (map[string]any, string, error) {
	fakePython.Lock()
	fn := fakePython.fn
	fakePython.Unlock()
	return fn(code, in, timeout)
}

type pyErr struct{ code, msg string }

func (e *pyErr) Error() string     { return e.msg }
func (e *pyErr) ErrorCode() string { return e.code }

func pythonFlow(t *testing.T, s *Service, pn pythonNode) string {
	t.Helper()
	g := &Graph{
		Nodes: []Node{
			node("start", "start", startNode{Inputs: []InputField{{Name: "n", Type: "number"}}}),
			node("py", "python", pn),
			node("end", "end", endNode{Outputs: []NamedValue{{Name: "v", Value: "{{py.v}}"}}}),
		},
		Edges: []Edge{edge("start", "", "py"), edge("py", "", "end")},
	}
	return create(t, s, "flow", g)
}

func withPython(t *testing.T, on bool, fn func(string, map[string]any, time.Duration) (map[string]any, string, error)) {
	t.Helper()
	was := PythonAvailable()
	SetPythonAvailable(on)
	fakePython.Lock()
	fakePython.fn = fn
	fakePython.Unlock()
	t.Cleanup(func() { SetPythonAvailable(was) })
}

func TestPythonStepRuns(t *testing.T) {
	var gotCode string
	var gotIn map[string]any
	var gotTimeout time.Duration
	withPython(t, true, func(code string, in map[string]any, timeout time.Duration) (map[string]any, string, error) {
		gotCode, gotIn, gotTimeout = code, in, timeout
		return map[string]any{"v": in["n"].(float64) * 2}, "printed\n", nil
	})
	s, _, _ := setup(t)
	ctx := context.Background()
	id := pythonFlow(t, s, pythonNode{Code: "def main(inputs):\n    return {'v': inputs['n'] * 2}\n",
		Inputs: []NamedValue{{Name: "n", Value: "{{start.n}}"}}, Outputs: []Output{{Name: "v", Type: "number"}}, TimeoutMS: 2500})
	res, err := s.Run(ctx, "o1", "ed", id, RunInput{Inputs: map[string]any{"n": 21}}, nil, nil)
	if err != nil || res.Status != "succeeded" || res.Outputs["v"] != float64(42) {
		t.Fatalf("%+v %v", res, err)
	}
	if !strings.Contains(gotCode, "def main") || gotIn["n"] != float64(21) || gotTimeout != 2500*time.Millisecond {
		t.Fatalf("%q %v %v", gotCode, gotIn, gotTimeout)
	}
	tr, _ := s.RunTrace(ctx, "o1", "ed", id, res.RunID)
	for _, n := range tr.Nodes {
		if n.NodeID == "py" && (n.Logs != "printed\n" || n.Inputs["n"] != float64(21)) {
			t.Fatalf("trace: %+v", n)
		}
	}
}

func TestPythonStepErrorsKeepTheirCodes(t *testing.T) {
	for _, code := range []string{"python_error", "python_timeout", "python_unavailable"} {
		t.Run(code, func(t *testing.T) {
			withPython(t, true, func(string, map[string]any, time.Duration) (map[string]any, string, error) {
				return nil, "log", &pyErr{code, "it failed"}
			})
			s, _, _ := setup(t)
			id := pythonFlow(t, s, pythonNode{Code: "def main(inputs): ...", Outputs: []Output{{Name: "v", Type: "any"}}})
			res, err := s.Run(context.Background(), "o1", "ed", id, RunInput{}, nil, nil)
			if err != nil || res.Status != "failed" || res.ErrorCode != code || res.ErrorNode != "py" {
				t.Fatalf("%+v %v", res, err)
			}
		})
	}
}

func TestPythonStepMissingOutput(t *testing.T) {
	withPython(t, true, func(string, map[string]any, time.Duration) (map[string]any, string, error) {
		return map[string]any{"other": 1}, "", nil
	})
	s, _, _ := setup(t)
	id := pythonFlow(t, s, pythonNode{Code: "def main(inputs): ...", Outputs: []Output{{Name: "v", Type: "any"}}})
	res, _ := s.Run(context.Background(), "o1", "ed", id, RunInput{}, nil, nil)
	if res.Status != "failed" || res.ErrorCode != "python_error" || !strings.Contains(res.Error, `"v"`) {
		t.Fatalf("%+v", res)
	}
}

func TestPythonStepNeedsPython(t *testing.T) {
	withPython(t, false, nil)
	s, _, _ := setup(t)
	pn := pythonNode{Code: "def main(inputs):\n    return {}\n"}
	g := &Graph{
		Nodes: []Node{node("start", "start", startNode{}), node("py", "python", pn), node("end", "end", endNode{})},
		Edges: []Edge{edge("start", "", "py"), edge("py", "", "end")},
	}
	issues := Check(g, "flow")
	if got := codes(issues); !strings.Contains(got, "python_unavailable@py") {
		t.Fatalf("issues %q", got)
	}
	for _, i := range issues {
		if i.Code == "python_unavailable" && !strings.Contains(i.Message, "installs it in the console") || strings.Contains(i.Message, "sidecar") {
			t.Fatalf("message %q", i.Message)
		}
	}
	// Publishing is refused, and the flow cannot be run.
	id := create(t, s, "flow", g)
	if _, err := s.Publish(context.Background(), "o1", "ed", id, ""); err == nil {
		t.Fatal("published a flow whose Python step cannot run")
	}
	_, err := s.Run(context.Background(), "o1", "ed", id, RunInput{}, nil, nil)
	var ie *InvalidError
	if !errors.As(err, &ie) {
		t.Fatalf("run: %v", err)
	}
	// Once Python is ready the same graph is fine.
	SetPythonAvailable(true)
	if got := codes(Check(g, "flow")); got != "" {
		t.Fatalf("issues %q", got)
	}
}
