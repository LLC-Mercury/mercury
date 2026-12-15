package connector

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"mercury/internal/identity"
)

// FlowRunner gives flow connectors the orbit's flows. The connector package
// cannot import the flow package (flows call connectors), so the server
// wires an adapter in. Form and Run report a flow that does not exist in the
// orbit as identity.ErrNotFound.
type FlowRunner interface {
	// Form describes the flow and, when published, its live version.
	Form(ctx context.Context, orbitID, flowID string) (*FlowForm, error)
	// Run runs the live version within the flow's own limits and returns
	// its outputs. caller names who runs it in the flow's run log.
	Run(ctx context.Context, orbitID, flowID, caller string, inputs map[string]any) (map[string]any, error)
}

// FlowForm is what a flow offers as a tool.
type FlowForm struct {
	Name        string
	Description string
	Kind        string // flow or chat
	Published   bool
	Inputs      []FlowInput
	Outputs     []string
	// HasHuman tells that the flow waits for a person in some step.
	HasHuman bool
}

// FlowInput is a field of a flow's start form.
type FlowInput struct {
	Name      string
	Label     string
	Type      string // text, paragraph, number, select, checkbox, json
	Required  bool
	Options   []string
	MaxLength int
}

// MaxFlowDepth is how many flow tools may run inside one another: a flow
// whose agent calls a flow tool whose flow calls a flow tool, and so on.
const MaxFlowDepth = 3

type flowDepthKey struct{}

// flowDepth tells how many flow tools are running around ctx.
func flowDepth(ctx context.Context) int {
	d, _ := ctx.Value(flowDepthKey{}).(int)
	return d
}

// flowForm reads a flow and checks that it can be a tool.
func (s *Service) flowForm(ctx context.Context, orbitID, flowID string) (*FlowForm, error) {
	if s.flows == nil {
		return nil, &Failure{Code: "flows_unavailable", Detail: "flows are not available on this server"}
	}
	form, err := s.flows.Form(ctx, orbitID, flowID)
	if err != nil {
		return nil, err
	}
	switch {
	case form.Kind != "flow":
		return nil, &Failure{Code: "flow_kind", Detail: "a chat flow cannot be a tool; choose a flow with inputs and a result"}
	case !form.Published:
		return nil, &Failure{Code: "flow_not_published", Detail: "publish the flow first: a tool runs its published version"}
	case form.HasHuman:
		return nil, &Failure{Code: "flow_waits_for_person", Detail: "the flow waits for a person in one of its steps; a tool must answer right away"}
	}
	return form, nil
}

// checkFlow builds a flow connector's tool when it is created or refreshed,
// and names the connector after the flow if people left the name empty.
func (s *Service) checkFlow(ctx context.Context, c *Connector) ([]Tool, error) {
	form, err := s.flowForm(ctx, c.orbitID, c.Config.FlowID)
	if errors.Is(err, identity.ErrNotFound) {
		return nil, &Failure{Code: "flow_not_found", Detail: "there is no such flow in this orbit"}
	}
	if err != nil {
		return nil, err
	}
	if c.Name == "" {
		c.Name = clipRunes(strings.TrimSpace(form.Name), 80)
	}
	return []Tool{flowTool(form)}, nil
}

// Preview shows the connector and tool a flow would give, without saving
// anything, so people see the tool's name and arguments before connecting.
func (s *Service) Preview(ctx context.Context, orbitID, actor string, in Input) (*Connector, error) {
	if err := s.require(ctx, orbitID, actor, identity.RoleAdmin); err != nil {
		return nil, err
	}
	if in.Kind != KindFlow {
		return nil, validation("kind", "invalid", "only flow connectors have a preview")
	}
	c := &Connector{orbitID: orbitID, Kind: KindFlow}
	if err := s.apply(c, in, true); err != nil {
		return nil, err
	}
	if err := s.check(ctx, c); err != nil {
		return nil, err
	}
	return c, nil
}

// syncFlow brings a flow connector's tool in line with the flow's live
// version, so a republished flow needs no refresh. The tool keeps the name
// it got when the connector was checked: flow steps and assistants refer to
// tools by name. When the flow cannot run, the tool stays listed and fails
// with the reason, and the connector shows it as its error.
func (s *Service) syncFlow(ctx context.Context, c *Connector) {
	form, err := s.flowForm(ctx, c.orbitID, c.Config.FlowID)
	if errors.Is(err, identity.ErrNotFound) {
		err = &Failure{Code: "flow_deleted", Detail: "the flow was deleted"}
	}
	if err != nil {
		c.flowErr = err
		c.Error = Describe(err)
		if len(c.Tools) == 0 {
			c.Tools = []Tool{{Name: "run_flow", Description: "Runs a flow.", Schema: json.RawMessage(`{"type":"object","properties":{}}`)}}
		}
		return
	}
	t := flowTool(form)
	if len(c.Tools) > 0 {
		t.Name, t.Off = c.Tools[0].Name, c.Tools[0].Off
	}
	c.Tools, c.Error, c.flowErr = []Tool{t}, "", nil
}

// runFlow runs the connector's flow with the model's arguments as inputs.
func (s *Service) runFlow(ctx context.Context, c *Connector, args json.RawMessage) (Output, error) {
	if c.flowErr != nil {
		return Output{}, c.flowErr
	}
	if s.flows == nil {
		return Output{}, &Failure{Code: "flows_unavailable", Detail: "flows are not available on this server"}
	}
	depth := flowDepth(ctx)
	if depth >= MaxFlowDepth {
		return Output{}, &Failure{Code: "flow_depth", Detail: fmt.Sprintf(
			"flows call each other more than %d levels deep; the call was refused to avoid an endless loop", MaxFlowDepth)}
	}
	inputs := map[string]any{}
	if len(args) > 0 {
		if err := json.Unmarshal(args, &inputs); err != nil {
			return Output{}, &Failure{Code: "bad_arguments", Detail: "arguments must be a JSON object"}
		}
		if inputs == nil {
			inputs = map[string]any{}
		}
	}
	out, err := s.flows.Run(context.WithValue(ctx, flowDepthKey{}, depth+1), c.orbitID, c.Config.FlowID, "agent:"+c.ID, inputs)
	if errors.Is(err, identity.ErrNotFound) {
		return Output{}, &Failure{Code: "flow_deleted", Detail: "the flow was deleted"}
	}
	if err != nil {
		return Output{}, err
	}
	if out == nil {
		out = map[string]any{}
	}
	b, err := json.Marshal(out)
	if err != nil {
		return Output{}, err
	}
	return Output{Text: string(b)}, nil
}

// flowTool describes a flow as a tool: its start inputs become the
// arguments, and the result is the flow's outputs as JSON.
func flowTool(f *FlowForm) Tool {
	desc := strings.TrimSpace(f.Description)
	if desc == "" {
		desc = fmt.Sprintf("Runs the flow «%s» and returns its result.", strings.TrimSpace(f.Name))
	}
	if len(f.Outputs) > 0 {
		desc += " Returns a JSON object with: " + strings.Join(f.Outputs, ", ") + "."
	}
	// Properties keep the order of the form, which models and people read.
	var props strings.Builder
	required := []string{}
	for i, in := range f.Inputs {
		p := map[string]any{}
		switch in.Type {
		case "number":
			p["type"] = "number"
		case "checkbox":
			p["type"] = "boolean"
		case "select":
			p["type"] = "string"
			p["enum"] = in.Options
		case "json":
			p["type"] = []string{"object", "array"}
		default: // text, paragraph
			p["type"] = "string"
			if in.MaxLength > 0 {
				p["maxLength"] = in.MaxLength
			}
		}
		if label := strings.TrimSpace(in.Label); label != "" && label != in.Name {
			p["description"] = label
		}
		if i > 0 {
			props.WriteByte(',')
		}
		name, _ := json.Marshal(in.Name)
		prop, _ := json.Marshal(p)
		props.Write(name)
		props.WriteByte(':')
		props.Write(prop)
		if in.Required {
			required = append(required, in.Name)
		}
	}
	raw := `{"type":"object","properties":{` + props.String() + `}`
	if len(required) > 0 {
		req, _ := json.Marshal(required)
		raw += `,"required":` + string(req)
	}
	raw += `}`
	return Tool{Name: flowToolName(f.Name), Title: strings.TrimSpace(f.Name), Description: desc, Schema: json.RawMessage(raw)}
}

// flowToolName turns a flow's name into a tool name, spelling Cyrillic in
// Latin letters so that «Перевод текста» becomes perevod_teksta.
func flowToolName(name string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(name) {
		if l, ok := translit[r]; ok {
			b.WriteString(l)
		} else {
			b.WriteRune(r)
		}
	}
	s := strings.Trim(unsafeName.ReplaceAllString(b.String(), "_"), "_")
	if s == "" {
		return "run_flow"
	}
	return toolName(s)
}

var translit = map[rune]string{
	'а': "a", 'б': "b", 'в': "v", 'г': "g", 'д': "d", 'е': "e", 'ё': "e", 'ж': "zh", 'з': "z", 'и': "i",
	'й': "y", 'к': "k", 'л': "l", 'м': "m", 'н': "n", 'о': "o", 'п': "p", 'р': "r", 'с': "s", 'т': "t",
	'у': "u", 'ф': "f", 'х': "kh", 'ц': "ts", 'ч': "ch", 'ш': "sh", 'щ': "shch", 'ъ': "", 'ы': "y", 'ь': "",
	'э': "e", 'ю': "yu", 'я': "ya", 'і': "i", 'ї': "yi", 'є': "ye", 'ґ': "g", 'ў': "u", 'қ': "q", 'ғ': "g",
	'ҳ': "h", 'ң': "ng", 'ү': "u", 'ұ': "u", 'ә': "a", 'ө': "o", 'һ': "h",
}

func clipRunes(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n])
}
