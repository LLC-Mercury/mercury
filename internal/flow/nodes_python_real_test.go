package flow

import (
	"context"
	"os"
	osexec "os/exec"
	"strings"
	"testing"
	"time"

	"mercury/internal/pyruntime"
)

// A flow run end to end through the Python step, with real Python from the
// managed runtime (the archive in MERCURY_TEST_PYTHON_ARCHIVE is installed
// into a temp folder) or, failing that, the interpreter in MERCURY_TEST_PYTHON.
func TestPythonStepRealRuntime(t *testing.T) {
	opts := pyruntime.Options{DataDir: t.TempDir(), Warm: 1, MemoryMB: 512}
	switch {
	case os.Getenv("MERCURY_TEST_PYTHON_ARCHIVE") != "":
		opts.Archive = os.Getenv("MERCURY_TEST_PYTHON_ARCHIVE")
	case os.Getenv("MERCURY_TEST_PYTHON") != "":
		py, err := osexec.LookPath(os.Getenv("MERCURY_TEST_PYTHON"))
		if err != nil {
			t.Fatal(err)
		}
		opts.Interpreter = py
	default:
		t.Skip("set MERCURY_TEST_PYTHON_ARCHIVE or MERCURY_TEST_PYTHON to run Python for real")
	}
	opts.OnChange = func(ready bool) { SetPythonAvailable(ready) }
	was := PythonAvailable()
	t.Cleanup(func() { SetPythonAvailable(was) })
	m, err := pyruntime.New(opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(m.Close)

	s, _, _ := setup(t)
	g := &Graph{
		Nodes: []Node{
			node("start", "start", startNode{Inputs: []InputField{{Name: "n", Type: "number"}}}),
			node("py", "python", pythonNode{
				Code:   "def main(inputs):\n    print('doubling', inputs['n'])\n    return {'v': inputs['n'] * 2, 'cwd': __import__('os').getcwd()}\n",
				Inputs: []NamedValue{{Name: "n", Value: "{{start.n}}"}}, Outputs: []Output{{Name: "v", Type: "number"}, {Name: "cwd", Type: "string"}}, TimeoutMS: 20000}),
			node("end", "end", endNode{Outputs: []NamedValue{{Name: "v", Value: "{{py.v}}"}}}),
		},
		Edges: []Edge{edge("start", "", "py"), edge("py", "", "end")},
	}
	id := create(t, s, "flow", g)

	// Not installed yet: the checker refuses the flow, the run cannot start.
	SetPythonAvailable(false)
	if _, err := s.Publish(context.Background(), "o1", "ed", id, ""); err == nil {
		t.Fatal("published a flow whose Python step cannot run")
	}
	if opts.Interpreter == "" {
		if err := m.Install(); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 1200 && !m.Ready(); i++ {
		time.Sleep(100 * time.Millisecond)
	}
	if !m.Ready() {
		t.Fatalf("not ready: %+v", m.Status())
	}
	SetPythonAvailable(true)
	fakePython.Lock()
	fakePython.fn = func(code string, in map[string]any, timeout time.Duration) (map[string]any, string, error) {
		return m.Run(context.Background(), code, in, timeout)
	}
	fakePython.Unlock()

	res, err := s.Run(context.Background(), "o1", "ed", id, RunInput{Inputs: map[string]any{"n": 21}}, nil, nil)
	if err != nil || res.Status != "succeeded" || res.Outputs["v"] != float64(42) {
		t.Fatalf("%+v %v", res, err)
	}
	tr, _ := s.RunTrace(context.Background(), "o1", "ed", id, res.RunID)
	found := false
	for _, n := range tr.Nodes {
		if n.NodeID == "py" {
			found = true
			if !strings.Contains(n.Logs, "doubling 21") {
				t.Fatalf("the printed text is not in the step log: %q", n.Logs)
			}
			if cwd, _ := n.Outputs["cwd"].(string); cwd == "" {
				t.Fatalf("cwd %q", cwd)
			}
		}
	}
	if !found {
		t.Fatal("no trace for the Python step")
	}

	// A failing step ends the run with the step's error code.
	bad := &Graph{
		Nodes: []Node{node("start", "start", startNode{}),
			node("py", "python", pythonNode{Code: "def main(inputs):\n    return {'v': 1 / 0}\n", Outputs: []Output{{Name: "v", Type: "any"}}, TimeoutMS: 20000}),
			node("end", "end", endNode{})},
		Edges: []Edge{edge("start", "", "py"), edge("py", "", "end")},
	}
	res, err = s.Run(context.Background(), "o1", "ed", create(t, s, "flow", bad), RunInput{}, nil, nil)
	if err != nil || res.Status != "failed" || res.ErrorCode != "python_error" || !strings.Contains(res.Error, "ZeroDivisionError") {
		t.Fatalf("%+v %v", res, err)
	}
	// And a timeout has its own code.
	slow := &Graph{
		Nodes: []Node{node("start", "start", startNode{}),
			node("py", "python", pythonNode{Code: "def main(inputs):\n    while True:\n        pass\n", Outputs: []Output{{Name: "v", Type: "any"}}, TimeoutMS: 500}),
			node("end", "end", endNode{})},
		Edges: []Edge{edge("start", "", "py"), edge("py", "", "end")},
	}
	res, err = s.Run(context.Background(), "o1", "ed", create(t, s, "flow", slow), RunInput{}, nil, nil)
	if err != nil || res.Status != "failed" || res.ErrorCode != "python_timeout" {
		t.Fatalf("%+v %v", res, err)
	}
}
