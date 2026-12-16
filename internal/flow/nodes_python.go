package flow

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"
	"time"
)

// PythonRunner runs the code of a "Python" step. Services may implement it
// (Mercury does with its built-in managed Python, or a sidecar when one is
// configured); without it the step fails with the code python_unavailable.
type PythonRunner interface {
	Python(ctx context.Context, code string, input map[string]any, timeout time.Duration) (map[string]any, string, error)
}

// pythonOn tells the flow checker whether Python can run: the managed
// runtime is installed and ready, or a sidecar is configured.
var pythonOn atomic.Bool

// SetPythonAvailable tells the checker whether the Python step can run. The
// server sets it at start and again whenever the managed Python becomes ready
// or stops being ready (an operator installs it in the console).
func SetPythonAvailable(on bool) { pythonOn.Store(on) }

// PythonAvailable reports what SetPythonAvailable set.
func PythonAvailable() bool { return pythonOn.Load() }

// pythonUnavailable is the error of a Python step when no Python is ready.
type pythonUnavailable struct{}

func (pythonUnavailable) Error() string {
	return "Python is not installed on this server: an operator installs it in the console (Operator, Python)"
}
func (pythonUnavailable) ErrorCode() string { return "python_unavailable" }

// ---- Python ----

type pythonNode struct {
	Code      string       `json:"code"`
	Inputs    []NamedValue `json:"inputs"`
	Outputs   []Output     `json:"outputs"`
	TimeoutMS int          `json:"timeout_ms"`
}

func (k *pythonNode) check(c *checker, n *cnode, cg *compiled) {
	if !pythonOn.Load() {
		c.err("python_unavailable", n.ID, "", "the Python step needs Python, which is not installed on this server: an operator installs it in the console (Operator, Python)")
	}
	c.required(n.ID, "code", k.Code)
	if !strings.Contains(k.Code, "def main") {
		c.warn("no_main", n.ID, "code", "the code must define def main(inputs: dict) -> dict")
	}
	checkNamed(c, n, cg, "inputs", k.Inputs, false)
	for i, o := range k.Outputs {
		if !fieldNameRe.MatchString(o.Name) {
			c.err("bad_name", n.ID, fmt.Sprintf("outputs.%d", i), "an output name is letters, digits and _")
		}
	}
}

func (k *pythonNode) outputs(*cnode) []Output {
	if len(k.Outputs) == 0 {
		return nil
	}
	return k.Outputs
}
func (k *pythonNode) handles() []string { return plainHandle }

func (k *pythonNode) run(ctx context.Context, x *exec) (*result, error) {
	input := map[string]any{}
	for _, v := range k.Inputs {
		input[v.Name] = x.value(v.Value)
	}
	res := &result{inputs: input}
	py, ok := x.r.svc.(PythonRunner)
	if !ok || !pythonOn.Load() {
		return res, pythonUnavailable{}
	}
	out, logs, err := py.Python(ctx, k.Code, input, time.Duration(k.TimeoutMS)*time.Millisecond)
	res.logs = logs
	if err != nil {
		return res, err
	}
	for _, o := range k.Outputs {
		if _, ok := out[o.Name]; !ok {
			return res, &pythonFailure{fmt.Sprintf("main did not return %q", o.Name)}
		}
	}
	res.outputs = out
	return res, nil
}

// pythonFailure is a Python result that does not fit the step's outputs.
type pythonFailure struct{ msg string }

func (p *pythonFailure) Error() string     { return p.msg }
func (p *pythonFailure) ErrorCode() string { return "python_error" }
