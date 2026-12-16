package studio

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"mercury/internal/identity"
	"mercury/internal/llm"
)

// Generation is one model call made by a flow.
type Generation struct {
	Text   string
	Usage  llm.Usage
	Cost   int64
	Priced bool
}

// Generate calls a model for a flow node. It obeys the orbit's local-only
// mode and monthly limit, and charges the spend to appID under source.
func (s *Service) Generate(ctx context.Context, orbitID, appID, source, credID string, req llm.Request,
	onDelta func(string) error) (*Generation, error) {
	if credID == "" || req.Model == "" {
		return nil, ErrNotConfigured
	}
	if err := s.checkBudget(ctx, orbitID); err != nil {
		return nil, err
	}
	p, err := s.provider(ctx, orbitID, credID)
	if err != nil {
		if errors.Is(err, identity.ErrNotFound) {
			return nil, ErrNotConfigured
		}
		return nil, err
	}
	s.Active.Add(1)
	defer s.Active.Add(-1)
	var text strings.Builder
	usage, err := p.Stream(ctx, req, func(d string) error {
		text.WriteString(d)
		if onDelta != nil {
			return onDelta(d)
		}
		return nil
	})
	query := ""
	if n := len(req.Messages); n > 0 {
		query = req.Messages[n-1].Content
	}
	g := &Generation{Text: text.String(), Usage: fillUsage(usage, text.String(), req.System, query, nil)}
	s.charge(ctx, orbitID, appID, source, credID, req.Model, g)
	return g, classify(err)
}

// charge records a flow's model call in the orbit's spend.
func (s *Service) charge(ctx context.Context, orbitID, appID, source, credID, model string, g *Generation) {
	if g.Usage.InputTokens == 0 && g.Usage.OutputTokens == 0 {
		return
	}
	saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	g.Cost, g.Priced = s.costOf(saveCtx, credID, model, g.Usage)
	_ = s.db.TxCommitted(saveCtx, func(tx *sql.Tx) error {
		return recordUsage(saveCtx, tx, orbitID, month(s.now()), appID, source, g.Usage, g.Cost, g.Priced)
	})
}

// AgentRequest runs an agent for a flow node.
type AgentRequest struct {
	OrbitID, AppID, Source string
	CredentialID, Model    string
	System, Prompt         string
	Tools                  []ToolRef
	MaxSteps               int
	Params                 llm.Params
}

// AgentOutcome is the agent's answer, the steps it took and what it cost.
type AgentOutcome struct {
	Text  string
	Steps []Step
	Generation
}

// RunAgent answers a prompt with tools, like an agent assistant does.
func (s *Service) RunAgent(ctx context.Context, in AgentRequest) (*AgentOutcome, error) {
	if in.CredentialID == "" || in.Model == "" {
		return nil, ErrNotConfigured
	}
	if err := s.checkBudget(ctx, in.OrbitID); err != nil {
		return nil, err
	}
	p, err := s.provider(ctx, in.OrbitID, in.CredentialID)
	if err != nil {
		if errors.Is(err, identity.ErrNotFound) {
			return nil, ErrNotConfigured
		}
		return nil, err
	}
	rt := runtime{orbitID: in.OrbitID, assistantID: in.AppID, config: Config{Agent: Agent{Tools: in.Tools, MaxSteps: in.MaxSteps}}}
	tools, err := s.agentTools(ctx, rt, nil)
	if err != nil {
		return nil, err
	}
	var kind llm.Kind
	if c, err := s.credential(ctx, in.OrbitID, in.CredentialID); err == nil {
		kind = c.Kind
	}
	s.Active.Add(1)
	defer s.Active.Add(-1)
	req := llm.Request{Model: in.Model, System: in.System, Messages: []llm.Message{{Role: "user", Content: in.Prompt}}, Params: in.Params}
	var run *agentRun
	if len(tools) == 0 {
		g, err := s.Generate(ctx, in.OrbitID, in.AppID, in.Source, in.CredentialID, req, nil)
		if g == nil {
			return nil, err
		}
		return &AgentOutcome{Text: g.Text, Generation: *g}, err
	}
	run, err = s.agent(ctx, rt, p, kind, req, tools, func(string) error { return nil }, nil)
	out := &AgentOutcome{Text: run.answer, Steps: run.steps, Generation: Generation{Usage: run.usage}}
	s.charge(ctx, in.OrbitID, in.AppID, in.Source, in.CredentialID, in.Model, &out.Generation)
	return out, classify(err)
}

// Search finds passages in an orbit's libraries.
func (s *Service) Search(ctx context.Context, orbitID string, o RetrieveOptions) ([]Citation, error) {
	if s.retriever == nil {
		return nil, errors.New("knowledge search is not available")
	}
	return s.retriever(ctx, orbitID, o)
}

// ValidAgentTools checks tool references like an assistant's agent settings.
func (s *Service) ValidAgentTools(ctx context.Context, orbitID string, refs []ToolRef) error {
	a := Agent{Tools: refs}
	return s.validateAgent(ctx, orbitID, &a)
}

// AgentAppRequest runs a saved agent for a flow node.
type AgentAppRequest struct {
	OrbitID, AgentID, Source string
	Input                    string
}

// RunAgentApp answers an input with a saved agent: its published version when
// it has one, else its draft. The spend is charged to the agent, so its
// Monitoring page shows what flows cost.
func (s *Service) RunAgentApp(ctx context.Context, in AgentAppRequest) (*AgentOutcome, error) {
	var rt runtime
	if r, _, _, err := s.live(ctx, "a.id = ?", in.AgentID); err == nil && r.orbitID == in.OrbitID {
		rt = *r
	} else {
		a, err := s.assistant(ctx, in.OrbitID, in.AgentID)
		if err != nil {
			return nil, err
		}
		rt = runtime{orbitID: a.OrbitID, assistantID: a.ID, config: a.Config, specs: a.VariableSpecs}
	}
	cfg := rt.config
	if cfg.CredentialID == "" || cfg.Model == "" {
		return nil, ErrNotConfigured
	}
	if err := s.checkBudget(ctx, in.OrbitID); err != nil {
		return nil, err
	}
	p, err := s.provider(ctx, in.OrbitID, cfg.CredentialID)
	if err != nil {
		if errors.Is(err, identity.ErrNotFound) {
			return nil, ErrNotConfigured
		}
		return nil, err
	}
	if err := s.loadExtras(ctx, &rt); err != nil {
		return nil, err
	}
	var kb *knowledgeTool
	var extra string
	if cfg.Knowledge.AsTool && len(cfg.Knowledge.Libraries) > 0 {
		kb = &knowledgeTool{s: s, orbitID: in.OrbitID, k: cfg.Knowledge}
		extra = kb.note()
	} else {
		extra, _ = s.knowledge(ctx, in.OrbitID, cfg.Knowledge, in.Input, nil)
	}
	// Placeholders in the prompt stay empty: a flow gives the agent only its input.
	system := render(cfg.Prompt, nil) + extra + rt.extraNote()
	req := llm.Request{Model: cfg.Model, System: system, Messages: []llm.Message{{Role: "user", Content: in.Input}}, Params: cfg.Params}
	s.Active.Add(1)
	defer s.Active.Add(-1)
	var tools []AgentTool
	if cfg.agentic() {
		if tools, err = s.agentTools(ctx, rt, kb); err != nil {
			return nil, err
		}
	}
	if len(tools) == 0 {
		g, err := s.Generate(ctx, in.OrbitID, in.AgentID, in.Source, cfg.CredentialID, req, nil)
		if g == nil {
			return nil, err
		}
		return &AgentOutcome{Text: g.Text, Generation: *g}, err
	}
	var kind llm.Kind
	if c, err := s.credential(ctx, in.OrbitID, cfg.CredentialID); err == nil {
		kind = c.Kind
	}
	run, err := s.agent(ctx, rt, p, kind, req, tools, func(string) error { return nil }, nil)
	out := &AgentOutcome{Text: run.answer, Steps: run.steps, Generation: Generation{Usage: run.usage}}
	s.charge(ctx, in.OrbitID, in.AgentID, in.Source, cfg.CredentialID, cfg.Model, &out.Generation)
	return out, classify(err)
}
