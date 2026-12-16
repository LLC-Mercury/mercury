package main

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"fmt"
	"mercury/internal/connector"
	"mercury/internal/flow"
	"mercury/internal/identity"
	"mercury/internal/notify"
	"mercury/internal/sandbox"
	"mercury/internal/studio"
	"sync"
)

// consoleOrigin lets a flow run remember that a signed-in person started it in
// the console. Debug plugins bind only for a context marked with
// connector.WithConsole; a run that goes on in the background (an answered
// wait, a worker process) has no request, so the flow service stores the origin
// with the run and puts the mark back. Runs of any other origin (public page,
// API, MCP, webhook, trigger) are stored with none and never get it.
func consoleOrigin() flow.Origin {
	return flow.Origin{
		Of: func(ctx context.Context) string {
			if connector.IsConsole(ctx) {
				return "console"
			}
			return ""
		},
		Restore: func(ctx context.Context, origin string) context.Context {
			if origin == "console" {
				return connector.WithConsole(ctx)
			}
			return ctx
		},
	}
}

// flowServices gives flow nodes the rest of Mercury.
type flowServices struct {
	studio     *studio.Service
	connectors *connector.Service
	box        *sandbox.Sandbox
	// py runs the "Python" step: the sidecar when one is configured, else the
	// managed runtime; nil when neither exists.
	py pythonBackend
	// private may reach private networks when the server allows it; public never does.
	private, public flow.HTTPDoer
}

func (f *flowServices) Generate(ctx context.Context, c flow.GenerateCall) (*flow.GenerateResult, error) {
	g, err := f.studio.Generate(ctx, c.OrbitID, c.FlowID, c.Source, c.CredentialID, c.Request, c.OnDelta)
	if g == nil {
		return nil, modelError(err)
	}
	return &flow.GenerateResult{Text: g.Text, Usage: g.Usage, Cost: g.Cost, Priced: g.Priced}, modelError(err)
}

func (f *flowServices) Agent(ctx context.Context, c flow.AgentCall) (*flow.AgentResult, error) {
	tools := make([]studio.ToolRef, len(c.Tools))
	for i, t := range c.Tools {
		tools[i] = studio.ToolRef{Connector: t.Connector, Tools: t.Tools}
	}
	out, err := f.studio.RunAgent(ctx, studio.AgentRequest{
		OrbitID: c.OrbitID, AppID: c.FlowID, Source: c.Source,
		CredentialID: c.CredentialID, Model: c.Model, System: c.System, Prompt: c.Prompt,
		Tools: tools, MaxSteps: c.MaxSteps, Params: c.Params,
	})
	err = modelError(err)
	if out == nil {
		return nil, err
	}
	steps := make([]any, len(out.Steps))
	for i, s := range out.Steps {
		steps[i] = s
	}
	return &flow.AgentResult{Text: out.Text, Steps: steps, Usage: out.Usage, Cost: out.Cost, Priced: out.Priced}, err
}

// RunAgentApp runs a saved agent for the agent_app node.
func (f *flowServices) RunAgentApp(ctx context.Context, c flow.AgentAppCall) (*flow.AgentResult, error) {
	out, err := f.studio.RunAgentApp(ctx, studio.AgentAppRequest{OrbitID: c.OrbitID, AgentID: c.AgentID, Source: c.Source, Input: c.Input})
	err = modelError(err)
	if out == nil {
		return nil, err
	}
	steps := make([]any, len(out.Steps))
	for i, s := range out.Steps {
		steps[i] = s
	}
	return &flow.AgentResult{Text: out.Text, Steps: steps, Usage: out.Usage, Cost: out.Cost, Priced: out.Priced}, err
}

func (f *flowServices) Search(ctx context.Context, orbitID string, c flow.SearchCall) ([]flow.Passage, error) {
	hits, err := f.studio.Search(ctx, orbitID, studio.RetrieveOptions{
		Libraries: c.Libraries, Query: c.Query, TopK: c.TopK, MinScore: c.MinScore, Filter: c.Filter})
	if err != nil {
		return nil, err
	}
	out := make([]flow.Passage, len(hits))
	for i, h := range hits {
		out[i] = flow.Passage{N: i + 1, Document: h.DocumentName, Library: h.LibraryID, Page: h.Page, Score: h.Score, Content: h.Content}
	}
	return out, nil
}

func (f *flowServices) Tool(ctx context.Context, orbitID, connectorID, tool string, args map[string]any) (string, bool, error) {
	if f.connectors == nil {
		return "", false, errors.New("connectors are not available")
	}
	bound, err := f.connectors.Bind(ctx, orbitID, []connector.Ref{{Connector: connectorID, Tools: []string{tool}}})
	if err != nil {
		return "", false, err
	}
	if len(bound) == 0 {
		return "", false, errors.New("the tool is not available: it was removed or turned off")
	}
	raw, _ := json.Marshal(args)
	res, err := bound[0].Run(ctx, raw)
	if err != nil {
		if ctx.Err() != nil {
			return "", false, ctx.Err()
		}
		return connector.Describe(err), true, nil
	}
	return res.Text, res.IsError, nil
}

func (f *flowServices) HTTP(staticHost bool) flow.HTTPDoer {
	if staticHost {
		return f.private
	}
	return f.public
}

func (f *flowServices) Code(ctx context.Context, code string, input map[string]any, timeout time.Duration) (map[string]any, string, error) {
	res, err := f.box.Run(ctx, code, input, timeout)
	if err != nil {
		var ce *sandbox.CodeError
		if errors.As(err, &ce) {
			return nil, res.Logs, &codeFailure{ce}
		}
		return nil, res.Logs, err
	}
	return res.Output, res.Logs, nil
}

// pythonBackend is what runs a Python step: *pysidecar.Client (an optional
// container-isolated service) or *pyruntime.Manager (the built-in Python).
type pythonBackend interface {
	Run(ctx context.Context, code string, inputs map[string]any, timeout time.Duration) (map[string]any, string, error)
}

// Python runs a Python step on the configured backend.
func (f *flowServices) Python(ctx context.Context, code string, input map[string]any, timeout time.Duration) (map[string]any, string, error) {
	if f.py == nil {
		return nil, "", errors.New("no Python is configured")
	}
	return f.py.Run(ctx, code, input, timeout)
}

// flowRunner lets flow connectors run the orbit's published flows.
type flowRunner struct{ flows *flow.Service }

func (r *flowRunner) Form(ctx context.Context, orbitID, flowID string) (*connector.FlowForm, error) {
	if r.flows == nil {
		return nil, errors.New("flows are not available")
	}
	info, err := r.flows.ToolInfo(ctx, orbitID, flowID)
	if err != nil {
		return nil, err
	}
	out := &connector.FlowForm{Name: info.Name, Description: info.Description, Kind: info.Kind, Published: info.Published,
		HasHuman: info.HasHuman, Outputs: info.Outputs, Inputs: make([]connector.FlowInput, len(info.Inputs))}
	for i, f := range info.Inputs {
		out.Inputs[i] = connector.FlowInput{Name: f.Name, Label: f.Label, Type: f.Type, Required: f.Required,
			Options: f.Options, MaxLength: f.MaxLength}
	}
	return out, nil
}

// Run runs the live version as an app with the source "agent", so the run
// log tells these runs apart; the flow's own limits apply.
func (r *flowRunner) Run(ctx context.Context, orbitID, flowID, caller string, inputs map[string]any) (map[string]any, error) {
	if r.flows == nil {
		return nil, errors.New("flows are not available")
	}
	res, err := r.flows.RunAsApp(ctx, orbitID, flowID, "agent", caller, flow.RunInput{Inputs: inputs}, nil, nil)
	if err != nil {
		var ve *identity.ValidationError
		var ie *flow.InvalidError
		switch {
		case errors.Is(err, flow.ErrNotPublished):
			return nil, &connector.Failure{Code: "flow_not_published", Detail: "publish the flow first: a tool runs its published version"}
		case errors.Is(err, flow.ErrBusy):
			return nil, &connector.Failure{Code: "flow_busy", Detail: err.Error()}
		case errors.As(err, &ie):
			return nil, &connector.Failure{Code: "flow_invalid", Detail: "the published version of the flow has errors"}
		case errors.As(err, &ve):
			field := strings.TrimPrefix(ve.Field, "inputs.")
			return nil, &connector.Failure{Code: "bad_arguments", Detail: "argument " + field + ": " + strings.ReplaceAll(ve.Reason, "_", " ")}
		}
		return nil, err
	}
	switch res.Status {
	case "succeeded":
		return res.Outputs, nil
	case "waiting":
		// The flow got a human step after the tool was checked. Nobody will
		// see the answer, so the run does not wait for it.
		_ = r.flows.StopAsApp(flowID, caller, res.RunID)
		return nil, &connector.Failure{Code: "flow_waits_for_person", Detail: "the flow waits for a person; a tool must answer right away"}
	case "stopped":
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, &connector.Failure{Code: "flow_stopped", Detail: "the flow run was stopped"}
	}
	detail := res.Error
	if detail == "" {
		detail = "the flow run " + res.Status
	}
	// A flow tool inside this flow failed: its words already name the cause
	// (flow_depth, flow_failed, …). Pass them on as they are rather than
	// wrapping them once more at every level.
	if code, rest, ok := strings.Cut(detail, ": "); ok && strings.HasPrefix(code, "flow_") && !strings.ContainsAny(code, " ") {
		return nil, &connector.Failure{Code: code, Detail: rest}
	}
	if res.ErrorNode != "" {
		detail += " (step " + res.ErrorNode + ")"
	}
	return nil, &connector.Failure{Code: "flow_failed", Detail: detail}
}

// codeFailure gives sandbox errors a stable code for error branches.
type codeFailure struct{ e *sandbox.CodeError }

func (c *codeFailure) Error() string     { return c.e.Error() }
func (c *codeFailure) ErrorCode() string { return "code_" + c.e.Kind }
func (c *codeFailure) Unwrap() error     { return c.e }

// coded is an error with a stable code for traces and error branches.
type coded struct {
	code, msg string
	err       error
}

func (c *coded) Error() string     { return c.msg }
func (c *coded) ErrorCode() string { return c.code }
func (c *coded) Unwrap() error     { return c.err }

// modelError turns studio errors into ones a flow trace can show.
func modelError(err error) error {
	if err == nil {
		return nil
	}
	var pf *studio.ProviderFailure
	switch {
	case errors.As(err, &pf):
		msg := pf.Detail
		if msg == "" {
			msg = pf.Code
		}
		return &coded{pf.Code, msg, err}
	case errors.Is(err, studio.ErrNotConfigured):
		return &coded{"model_not_configured", "choose a provider and a model", err}
	case errors.Is(err, studio.ErrLocalOnly):
		return &coded{"local_only", "this orbit only allows providers in the local network", err}
	case errors.Is(err, studio.ErrSpendLimit):
		return &coded{"spend_limit_reached", "the orbit has reached its monthly spend limit", err}
	case errors.Is(err, studio.ErrStepLimit):
		return &coded{"agent_step_limit", err.Error(), err}
	}
	return err
}

// flowNotifier sends «Ждать человека» notifications through the orbit's
// channels. A public flow may take the recipient from a visitor's input, so
// sends are capped per orbit: the server must not become a mail relay.
type flowNotifier struct {
	svc   *notify.Service
	mu    sync.Mutex
	sent  map[string][]time.Time
	limit int
	now   func() time.Time
}

func newFlowNotifier() *flowNotifier {
	return &flowNotifier{sent: map[string][]time.Time{}, limit: 100, now: time.Now}
}

// allow counts one send for the orbit within the last hour.
func (n *flowNotifier) allow(orbitID string) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	cut := n.now().Add(-time.Hour)
	list := n.sent[orbitID]
	for len(list) > 0 && list[0].Before(cut) {
		list = list[1:]
	}
	if len(list) >= n.limit {
		n.sent[orbitID] = list
		return false
	}
	n.sent[orbitID] = append(list, n.now())
	return true
}

func (n *flowNotifier) Notify(ctx context.Context, x flow.Notification) error {
	if n.svc == nil {
		return errors.New("notifications are not set up on this server")
	}
	if !n.allow(x.OrbitID) {
		return fmt.Errorf("more than %d notifications in an hour in this orbit; the rest are not sent", n.limit)
	}
	text := strings.TrimSpace(x.Text)
	footer := "Процесс «" + x.FlowName + "» ждёт ответа"
	if !x.ExpiresAt.IsZero() {
		footer += " до " + x.ExpiresAt.UTC().Format("02.01.2006 15:04") + " UTC"
	}
	if text != "" {
		text += "\n\n"
	}
	res := n.svc.Send(ctx, notify.Message{OrbitID: x.OrbitID, Email: x.Email, TelegramChat: x.TelegramChat,
		Subject: x.Title, Text: text + footer + ".", Link: x.Link, Button: "Ответить"})
	return errors.Join(res.Email, res.Telegram)
}
