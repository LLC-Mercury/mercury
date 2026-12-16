package studio

import (
	"context"
	"fmt"
	"strings"

	"mercury/internal/identity"
	"mercury/internal/llm"
	"mercury/internal/varspec"
)

// A text generator is an assistant with Config.Kind "completion": a prompt
// template with {{variables}}, a form made of those variables, and one answer
// per request, with no memory of earlier runs. It keeps the assistant's
// storage, versions, access points, logs, ratings and spend: every run is a
// conversation of a single message. Batch runs are in completion_batch.go.

// KindCompletion is Config.Kind of a text generator.
const KindCompletion = "completion"

// Completion is the part of a text generator's config that assistants lack.
// The form itself is Config.Variables (declarations of the prompt's placeholders).
type Completion struct {
	// MainVariable is the form field that is searched in the knowledge bases.
	// Empty means the first text or paragraph field.
	MainVariable string `json:"main_variable,omitempty"`
}

// TextGenInput starts a new text generator.
type TextGenInput struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Icon        string `json:"icon"`
}

// validateCompletion checks the text-generator part of a config and drops what
// a text generator cannot use (tools, skills, memory).
func validateCompletion(c *Config) error {
	if c.Kind != KindCompletion {
		if c.Completion != nil {
			return validation("completion", "invalid", "only text generators have these settings")
		}
		return nil
	}
	if c.Completion == nil {
		c.Completion = &Completion{}
	}
	c.Completion.MainVariable = strings.TrimSpace(c.Completion.MainVariable)
	if m := c.Completion.MainVariable; m != "" {
		found := false
		for _, v := range Variables(c.Prompt) {
			found = found || v == m
		}
		if !found {
			return validation("completion.main_variable", "invalid", "must be one of the variables of the prompt")
		}
	}
	// Single-shot: no tools or skills, no earlier turns, retrieval before the answer.
	c.Agent = Agent{}
	c.Knowledge.AsTool = false
	c.HistoryTokens = 0
	c.Greeting = ""
	return nil
}

// CreateTextGenerator makes a text generator from a blank, on the orbit's default model.
func (s *Service) CreateTextGenerator(ctx context.Context, orbitID, actor string, in TextGenInput) (*Assistant, error) {
	p := Profile{Description: in.Description, Icon: in.Icon}
	cfg := Config{Kind: KindCompletion, Profile: &p}
	if err := s.validateProfile(&cfg); err != nil {
		return nil, err
	}
	return s.createAssistant(ctx, orbitID, actor, in.Name, func(c *Config) {
		c.Kind, c.Profile, c.Completion = KindCompletion, cfg.Profile, &Completion{}
		c.HistoryTokens = 0
	})
}

// ListTextGenerators returns the orbit's text generators, most recently changed first.
func (s *Service) ListTextGenerators(ctx context.Context, orbitID, actor string) ([]Assistant, error) {
	all, err := s.ListAssistants(ctx, orbitID, actor)
	if err != nil {
		return nil, err
	}
	return FilterKind(all, KindCompletion), nil
}

// MainVariable names the form field that knowledge is searched with: the one
// the config names, else the first text or paragraph field, else the first.
func MainVariable(cfg Config, specs []varspec.Spec) string {
	if cfg.Completion != nil && cfg.Completion.MainVariable != "" {
		for _, s := range specs {
			if s.Name == cfg.Completion.MainVariable {
				return s.Name
			}
		}
	}
	for _, s := range specs {
		if k := s.Kind(); k == varspec.TypeText || k == varspec.TypeParagraph {
			return s.Name
		}
	}
	if len(specs) > 0 {
		return specs[0].Name
	}
	return ""
}

// completionQuery is what a run stores as its "question": the form values,
// one per line. Logs and exports show it.
func completionQuery(specs []varspec.Spec, inputs map[string]string) string {
	var b strings.Builder
	for _, sp := range specs {
		if v := inputs[sp.Name]; v != "" {
			fmt.Fprintf(&b, "%s: %s\n", sp.Name, v)
		}
	}
	q := strings.TrimSpace(b.String())
	if q == "" {
		return "(no input)"
	}
	return truncateRunes(q, 20000)
}

const variationNote = "\n\n---\nHere is an earlier result for this same request:\n<earlier_result>\n%s\n</earlier_result>\n" +
	"Write a different version: the same task and the same constraints, with new wording and new ideas. Do not repeat the earlier result. Reply with the new text only."

const maxVariationSource = 8000

// variationSource loads the answer of an earlier run of this owner on this
// text generator, for "more like this".
func (s *Service) variationSource(ctx context.Context, assistantID string, o owner, messageID string) (string, error) {
	cond, arg := o.filter()
	var answer string
	err := s.db.R.QueryRowContext(ctx, `SELECT m.answer FROM messages m JOIN conversations c ON c.id = m.conversation_id
		WHERE m.id = ? AND c.assistant_id = ? AND m.answer <> '' AND c.`+cond, messageID, assistantID, arg).Scan(&answer)
	if err != nil {
		return "", notFound(err)
	}
	return truncateRunes(answer, maxVariationSource), nil
}

// errNotTextGenerator answers a completion call to an app of another kind.
func errNotTextGenerator() error {
	return validation("app", "invalid", "this app is not a text generator")
}

// Complete runs one console request against the text generator's draft settings.
func (s *Service) Complete(ctx context.Context, orbitID, actor, assistantID string, in ChatInput,
	onStart func(conversationID, messageID string) error, onDelta func(string) error) (*ChatResult, error) {
	if _, err := s.require(ctx, orbitID, actor, identity.RoleViewer); err != nil {
		return nil, err
	}
	a, err := s.assistant(ctx, orbitID, assistantID)
	if err != nil {
		return nil, err
	}
	if a.Config.Kind != KindCompletion {
		return nil, errNotTextGenerator()
	}
	rt := runtime{orbitID: orbitID, assistantID: a.ID, config: a.Config, specs: a.VariableSpecs}
	return s.run(ctx, rt, owner{accountID: actor, source: "console"}, in, onStart, onDelta)
}

// AppComplete runs one end-user request against the live version.
func (s *Service) AppComplete(ctx context.Context, v Visitor, in ChatInput,
	onStart func(conversationID, messageID string) error, onDelta func(string) error) (*ChatResult, error) {
	rt, err := s.endUser(ctx, v)
	if err != nil {
		return nil, err
	}
	if rt.config.Kind != KindCompletion {
		return nil, errNotTextGenerator()
	}
	return s.run(ctx, *rt, owner{endUser: v.user, source: v.source()}, in, onStart, onDelta)
}

func (v Visitor) source() string {
	if v.code == "" {
		return "api"
	}
	return "web"
}

// completionTurn prepares what run sends to the model for a text generator:
// the system text (knowledge passages), the user message (the rendered
// template) and the form values it was made from.
type completionTurn struct {
	inputs map[string]string
	query  string // what the log shows
	user   string // the rendered template (and the variation note)
	search string // what knowledge is searched with
}

func (s *Service) completionTurn(ctx context.Context, rt runtime, o owner, in ChatInput) (*completionTurn, error) {
	inputs, err := varspec.Resolve(rt.specs, in.Inputs)
	if err != nil {
		return nil, err
	}
	t := &completionTurn{inputs: inputs, query: completionQuery(rt.specs, inputs)}
	t.user = strings.TrimSpace(render(rt.config.Prompt, inputs))
	if t.user == "" {
		return nil, validation("prompt", "required", "the text generator has no prompt yet")
	}
	t.search = inputs[MainVariable(rt.config, rt.specs)]
	if in.VariationOf != "" {
		prev, err := s.variationSource(ctx, rt.assistantID, o, in.VariationOf)
		if err != nil {
			return nil, err
		}
		t.user += fmt.Sprintf(variationNote, prev)
	}
	return t, nil
}

// variationParams makes a "more like this" request a little freer than the
// configured temperature, so the result differs.
func variationParams(p llm.Params) llm.Params {
	if p.Temperature == nil {
		p.Temperature = ptr(0.9)
	}
	return p
}
