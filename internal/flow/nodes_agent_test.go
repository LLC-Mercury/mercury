package flow

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// agentFake adds saved agents to the fake services.
type agentFake struct {
	*fakeServices
	last AgentAppCall
	err  error
}

func (a *agentFake) RunAgentApp(_ context.Context, c AgentAppCall) (*AgentResult, error) {
	a.last = c
	if a.err != nil {
		return nil, a.err
	}
	return &AgentResult{Text: "agent " + c.AgentID + " says: " + c.Input,
		Steps: []any{map[string]any{"kind": "tool", "tool": "load_skill"}, map[string]any{"kind": "thought"}}}, nil
}

func agentFlow(t *testing.T, s *Service) string {
	return create(t, s, "flow", &Graph{
		Nodes: []Node{
			node("start", "start", startNode{Inputs: []InputField{{Name: "q", Type: "paragraph"}}}),
			node("bot", "agent_app", agentAppNode{AgentID: "agent-7", Input: "Question: {{start.q}}"}),
			node("end", "end", endNode{Outputs: []NamedValue{{Name: "answer", Value: "{{bot.text}}"}, {Name: "steps", Value: "{{bot.step_count}}"}}}),
		},
		Edges: []Edge{edge("start", "", "bot"), edge("bot", "", "end")},
	})
}

func TestAgentAppNode(t *testing.T) {
	s, f, _ := setup(t)
	ctx := context.Background()
	af := &agentFake{fakeServices: f}
	s.svc = af
	id := agentFlow(t, s)
	res, err := s.Run(ctx, "o1", "vw", id, RunInput{Inputs: map[string]any{"q": "why?"}}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != "succeeded" || res.Outputs["answer"] != "agent agent-7 says: Question: why?" {
		t.Fatalf("%+v", res)
	}
	if res.Outputs["steps"] != "2" && res.Outputs["steps"] != float64(2) {
		t.Errorf("steps: %#v", res.Outputs["steps"])
	}
	if af.last.AgentID != "agent-7" || af.last.OrbitID != "o1" || af.last.FlowID != id {
		t.Errorf("call: %+v", af.last)
	}
}

func TestAgentAppNodeErrors(t *testing.T) {
	s, f, _ := setup(t)
	ctx := context.Background()
	// A server without saved agents fails the node with a clear code.
	id := agentFlow(t, s)
	res, err := s.Run(ctx, "o1", "vw", id, RunInput{Inputs: map[string]any{"q": "x"}}, nil, nil)
	if err == nil && res.Status == "succeeded" {
		t.Fatal("ran without agent support")
	}
	if res != nil && res.Status != "failed" {
		t.Errorf("status %q", res.Status)
	}
	// The agent's own failure reaches the flow.
	s.svc = &agentFake{fakeServices: f, err: errors.New("agent exploded")}
	res, err = s.Run(ctx, "o1", "vw", id, RunInput{Inputs: map[string]any{"q": "x"}}, nil, nil)
	if err == nil && (res == nil || res.Status != "failed") {
		t.Fatalf("%+v %v", res, err)
	}
	if !strings.Contains(strings.ToLower(runErrText(res, err)), "agent exploded") {
		t.Errorf("error lost: %q", runErrText(res, err))
	}
}

func runErrText(res *RunResult, err error) string {
	if err != nil {
		return err.Error()
	}
	if res != nil {
		return res.Error
	}
	return ""
}

func TestAgentAppNodeCheck(t *testing.T) {
	start := node("start", "start", startNode{Inputs: []InputField{{Name: "q", Type: "text"}}})
	end := node("end", "end", endNode{Outputs: []NamedValue{{Name: "r", Value: "{{bot.text}}"}}})
	for name, data := range map[string]agentAppNode{
		"no agent": {Input: "{{start.q}}"},
		"no input": {AgentID: "a"},
	} {
		g := Graph{Nodes: []Node{start, node("bot", "agent_app", data), end}, Edges: []Edge{edge("start", "", "bot"), edge("bot", "", "end")}}
		if got := codes(Check(&g, "flow")); !strings.Contains(got, "required@bot") {
			t.Errorf("%s: %q", name, got)
		}
	}
	g := Graph{Nodes: []Node{start, node("bot", "agent_app", agentAppNode{AgentID: "a", Input: "{{start.q}}"}), end}, Edges: []Edge{edge("start", "", "bot"), edge("bot", "", "end")}}
	if got := codes(Check(&g, "flow")); got != "" {
		t.Errorf("valid graph: %q", got)
	}
	found := false
	for _, ty := range Types() {
		found = found || ty == "agent_app"
	}
	if !found {
		t.Error("agent_app is not listed in Types")
	}
}
