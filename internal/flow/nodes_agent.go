package flow

import (
	"context"
	"encoding/json"
)

// AgentAppCall runs a saved agent (one made in the Agents section).
type AgentAppCall struct {
	OrbitID, FlowID, Source string
	AgentID                 string
	Input                   string
}

// AgentAppRunner is the optional part of Services that runs saved agents. It
// is a separate interface so a Services without agents still works; the
// node then fails with agents_unavailable.
type AgentAppRunner interface {
	RunAgentApp(ctx context.Context, c AgentAppCall) (*AgentResult, error)
}

// agentAppNode runs a saved agent with an input and returns its answer. The
// agent brings its own model, instructions, skills, files, tools and
// knowledge; the node adds only the input.
type agentAppNode struct {
	AgentID string `json:"agent_id"`
	Input   string `json:"input"`
}

func (a *agentAppNode) check(c *checker, n *cnode, cg *compiled) {
	c.required(n.ID, "agent_id", a.AgentID)
	c.required(n.ID, "input", a.Input)
	checkRefs(c, n, cg, "input", a.Input)
}

func (a *agentAppNode) outputs(*cnode) []Output {
	return []Output{{"text", "string"}, {"steps", "array"}, {"step_count", "number"}}
}
func (a *agentAppNode) handles() []string { return plainHandle }

func (a *agentAppNode) run(ctx context.Context, x *exec) (*result, error) {
	input := x.render(a.Input)
	res := &result{inputs: map[string]any{"agent_id": a.AgentID, "input": clip(input, 16000)}}
	runner, ok := x.r.svc.(AgentAppRunner)
	if !ok {
		return res, &codedError{"agents_unavailable", "saved agents are not available on this server"}
	}
	out, err := runner.RunAgentApp(ctx, AgentAppCall{
		OrbitID: x.r.orbitID, FlowID: x.r.flowID, Source: x.r.source, AgentID: a.AgentID, Input: input,
	})
	if out != nil {
		res.usage, res.cost, res.priced = out.Usage, out.Cost, out.Priced
	}
	if err != nil {
		return res, err
	}
	steps := out.Steps
	if steps == nil {
		steps = []any{}
	}
	var stepsVal any = []any{}
	if b, err := json.Marshal(steps); err == nil {
		stepsVal, _ = parseJSONValue(string(b))
	}
	res.outputs = map[string]any{"text": out.Text, "steps": stepsVal, "step_count": float64(len(steps))}
	return res, nil
}
