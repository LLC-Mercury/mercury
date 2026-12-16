package studio

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"mercury/internal/identity"
	"mercury/internal/llm"
)

// An agent is an assistant with Config.Kind "agent": it keeps the assistant's
// storage, versions, access points, conversations, logs and spend, and adds a
// profile, a strategy, skills and files. See skills.go, agentfiles.go, strategy.go.

// AgentInput starts a new agent.
type AgentInput struct {
	Name        string `json:"name"`
	Role        string `json:"role"`
	Description string `json:"description"`
	Icon        string `json:"icon"`
}

func (s *Service) validateProfile(c *Config) error {
	switch c.Kind {
	case "":
		if c.Profile != nil {
			return validation("profile", "invalid", "only agents have a profile")
		}
		return nil
	case KindAgent, KindCompletion:
	default:
		return validation("kind", "invalid", "unknown kind")
	}
	if c.Profile == nil {
		c.Profile = &Profile{}
	}
	var err error
	if c.Profile.Role, err = cleanText("role", c.Profile.Role, 0, 120); err != nil {
		return err
	}
	if c.Profile.Description, err = cleanText("description", c.Profile.Description, 0, 1000); err != nil {
		return err
	}
	if c.Profile.Icon, err = cleanText("icon", c.Profile.Icon, 0, 16); err != nil {
		return err
	}
	return nil
}

// CreateAgent makes an agent from a blank, on the orbit's default model.
func (s *Service) CreateAgent(ctx context.Context, orbitID, actor string, in AgentInput) (*Assistant, error) {
	p := Profile{Role: in.Role, Description: in.Description, Icon: in.Icon}
	cfg := Config{Kind: KindAgent, Profile: &p}
	if err := s.validateProfile(&cfg); err != nil {
		return nil, err
	}
	return s.createAssistant(ctx, orbitID, actor, in.Name, func(c *Config) {
		c.Kind, c.Profile = KindAgent, cfg.Profile
	})
}

// ListAgents returns the orbit's agents, most recently changed first.
func (s *Service) ListAgents(ctx context.Context, orbitID, actor string) ([]Assistant, error) {
	all, err := s.ListAssistants(ctx, orbitID, actor)
	if err != nil {
		return nil, err
	}
	return FilterKind(all, KindAgent), nil
}

// FilterKind keeps the assistants of one kind: "agent", "completion" (a text
// generator), or "assistant" for the ordinary chat ones.
func FilterKind(list []Assistant, kind string) []Assistant {
	if kind == "assistant" {
		kind = ""
	}
	out := make([]Assistant, 0, len(list))
	for _, a := range list {
		if a.Config.Kind == kind {
			out = append(out, a)
		}
	}
	return out
}

// loadExtras reads what an agent carries into a turn: its skills and files.
func (s *Service) loadExtras(ctx context.Context, rt *runtime) error {
	if len(rt.config.Agent.Skills) > 0 {
		sk, err := s.skillsFor(ctx, rt.orbitID, rt.config.Agent.Skills)
		if err != nil {
			return err
		}
		rt.skills = sk
	}
	if rt.config.Kind == KindAgent && rt.assistantID != "" {
		files, err := s.agentFileTexts(ctx, rt.assistantID)
		if err != nil {
			return err
		}
		rt.files = files
	}
	return nil
}

// extraNote is what skills and files add to the system prompt.
func (rt runtime) extraNote() string {
	return skillNote(rt.skills) + filesNote(rt.files)
}

// ---- Build: describe the agent in chat, the model proposes its setup ----

// BuildMessage is one turn of the Build chat.
type BuildMessage struct {
	Role    string `json:"role"` // user | assistant
	Content string `json:"content"`
}

// BuildOption is something the agent may be given: a connection, a knowledge base.
type BuildOption struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Description string   `json:"description,omitempty"`
	Tools       []string `json:"tools,omitempty"`
}

// BuildInput is one Build request. Connectors and Libraries are what the
// console already knows about the orbit; the answer is checked against them.
type BuildInput struct {
	Messages   []BuildMessage `json:"messages"`
	Connectors []BuildOption  `json:"connectors"`
	Libraries  []BuildOption  `json:"libraries"`
}

// Proposal is the setup the model suggests. An empty string or a nil list
// means "leave as it is"; an empty list clears.
type Proposal struct {
	Name        string    `json:"name,omitempty"`
	Role        string    `json:"role,omitempty"`
	Description string    `json:"description,omitempty"`
	Icon        string    `json:"icon,omitempty"`
	Prompt      string    `json:"prompt,omitempty"`
	Greeting    string    `json:"greeting,omitempty"`
	Strategy    string    `json:"strategy,omitempty"`
	MaxSteps    int       `json:"max_steps,omitempty"`
	Skills      *[]string `json:"skills,omitempty"`
	Connectors  *[]string `json:"connectors,omitempty"`
	Libraries   *[]string `json:"libraries,omitempty"`
}

// BuildResult is the model's answer: a short message and, when it has enough
// to go on, a proposal.
type BuildResult struct {
	Reply    string    `json:"reply"`
	Proposal *Proposal `json:"proposal,omitempty"`
	Usage    llm.Usage `json:"usage"`
	Cost     *float64  `json:"cost"`
}

const (
	maxBuildTurns = 24
	maxBuildText  = 4000
)

// BuildAgent asks the agent's own model to propose a setup from the chat. It
// changes nothing: the console shows the proposal as a diff and applies it
// through the ordinary update.
func (s *Service) BuildAgent(ctx context.Context, orbitID, actor, assistantID string, in BuildInput) (*BuildResult, error) {
	if _, err := s.require(ctx, orbitID, actor, identity.RoleEditor); err != nil {
		return nil, err
	}
	a, err := s.assistant(ctx, orbitID, assistantID)
	if err != nil {
		return nil, err
	}
	if a.Config.CredentialID == "" || a.Config.Model == "" {
		return nil, ErrNotConfigured
	}
	var msgs []llm.Message
	for _, m := range in.Messages {
		role := "user"
		if m.Role == "assistant" {
			role = "assistant"
		}
		c := strings.TrimSpace(truncateRunes(m.Content, maxBuildText))
		if c != "" {
			msgs = append(msgs, llm.Message{Role: role, Content: c})
		}
	}
	if len(msgs) > maxBuildTurns {
		msgs = msgs[len(msgs)-maxBuildTurns:]
	}
	if len(msgs) == 0 || msgs[len(msgs)-1].Role != "user" {
		return nil, validation("messages", "required", "describe the agent first")
	}
	skills, err := s.ListSkills(ctx, orbitID, actor)
	if err != nil {
		return nil, err
	}
	known := proposalScope{strategies: map[string]bool{}, skills: map[string]bool{}, connectors: map[string]bool{}, libraries: map[string]bool{}}
	for _, si := range Strategies() {
		known.strategies[si.ID] = true
	}
	for _, sk := range skills {
		known.skills[sk.ID] = true
	}
	for _, c := range in.Connectors {
		known.connectors[c.ID] = true
	}
	for _, l := range in.Libraries {
		known.libraries[l.ID] = true
	}
	req := llm.Request{
		Model:    a.Config.Model,
		System:   buildSystem(a, skills, in),
		Messages: msgs,
		Params:   llm.Params{Temperature: ptr(0.3)},
	}
	var total Generation
	var res *BuildResult
	var parseErr error
	for attempt := 0; attempt < 2; attempt++ {
		g, err := s.Generate(ctx, orbitID, assistantID, "console", a.Config.CredentialID, req, nil)
		if g != nil {
			total.Usage = addUsage(total.Usage, g.Usage)
			total.Cost += g.Cost
			total.Priced = g.Priced
		}
		if err != nil {
			return nil, err
		}
		if res, parseErr = parseBuild(g.Text, known); parseErr == nil {
			break
		}
		req.Messages = append(req.Messages, llm.Message{Role: "assistant", Content: g.Text},
			llm.Message{Role: "user", Content: "That was not valid: " + parseErr.Error() + ". Reply again with only the JSON object."})
	}
	if parseErr != nil {
		return nil, &identity.ValidationError{Field: "model", Reason: "bad_output", Message: "the model did not answer in the expected format; try again or use a stronger model"}
	}
	res.Usage = total.Usage
	if total.Priced {
		c := dollars(total.Cost)
		res.Cost = &c
	}
	return res, nil
}

func buildSystem(a *Assistant, skills []Skill, in BuildInput) string {
	var b strings.Builder
	b.WriteString("You help a person set up an AI agent. They describe what the agent should do; you propose its configuration.\n")
	b.WriteString("Write the agent's instructions (field \"prompt\") as a system prompt addressed to the agent: its role, goals, how to work, what to avoid, the tone and the answer format. " +
		"Be concrete and brief. Do not invent facts, tools or documents the lists below do not contain.\n")
	b.WriteString("Reply in the language the person writes in. If the request is too vague to configure anything, ask one short clarifying question in \"reply\" and set \"proposal\" to null.\n\n")
	b.WriteString("Answer with only one JSON object, no code fences:\n")
	b.WriteString(`{"reply": "a short message to the person: what you set up and why", "proposal": {` +
		`"name": "short name", "role": "one-line role", "description": "one or two sentences for the agent list", "icon": "one emoji", ` +
		`"prompt": "the agent's instructions", "greeting": "first message shown to users (optional)", ` +
		`"strategy": "function_calling or react", "max_steps": 6, ` +
		`"skills": ["skill id"], "connectors": ["connection id"], "libraries": ["knowledge base id"]}}` + "\n")
	b.WriteString("Include in \"proposal\" only the fields you want to change; leave out the rest. For skills, connectors and libraries use only ids from the lists below; an empty list removes all.\n")
	b.WriteString("Use strategy react only for models without native tool calling.\n\n")
	fmt.Fprintf(&b, "Strategies: ")
	for i, si := range Strategies() {
		if i > 0 {
			b.WriteString(", ")
		}
		b.WriteString(si.ID)
	}
	b.WriteString("\n\nCurrent setup:\n")
	cfgView := map[string]any{
		"name": a.Name, "prompt": a.Config.Prompt, "greeting": a.Config.Greeting, "strategy": a.Config.Agent.Strategy,
		"max_steps": a.Config.Agent.MaxSteps, "skills": a.Config.Agent.Skills, "libraries": a.Config.Knowledge.Libraries,
		"connectors": connectorIDs(a.Config.Agent.Tools),
	}
	if p := a.Config.Profile; p != nil {
		cfgView["role"], cfgView["description"], cfgView["icon"] = p.Role, p.Description, p.Icon
	}
	cj, _ := json.Marshal(cfgView)
	b.Write(cj)
	b.WriteString("\n\nAvailable skills (id: name, description):\n")
	for _, sk := range skills {
		fmt.Fprintf(&b, "- %s: %s, %s\n", sk.ID, sk.Name, truncateRunes(sk.Description, 200))
	}
	if len(skills) == 0 {
		b.WriteString("(none)\n")
	}
	b.WriteString("\nAvailable connections with tools (id: name, tools):\n")
	for _, c := range in.Connectors {
		fmt.Fprintf(&b, "- %s: %s, %s\n", c.ID, truncateRunes(c.Name, 80), truncateRunes(strings.Join(c.Tools, ", "), 300))
	}
	if len(in.Connectors) == 0 {
		b.WriteString("(none)\n")
	}
	b.WriteString("\nAvailable knowledge bases (id: name):\n")
	for _, l := range in.Libraries {
		fmt.Fprintf(&b, "- %s: %s\n", l.ID, truncateRunes(l.Name, 80))
	}
	if len(in.Libraries) == 0 {
		b.WriteString("(none)\n")
	}
	return b.String()
}

func connectorIDs(refs []ToolRef) []string {
	out := make([]string, 0, len(refs))
	for _, r := range refs {
		out = append(out, r.Connector)
	}
	return out
}

type proposalScope struct{ strategies, skills, connectors, libraries map[string]bool }

// parseBuild reads the model's JSON and drops anything outside what exists.
func parseBuild(text string, known proposalScope) (*BuildResult, error) {
	t := strings.TrimSpace(text)
	t = strings.TrimPrefix(t, "```json")
	t = strings.TrimPrefix(t, "```")
	t = strings.TrimSuffix(t, "```")
	if i, j := strings.Index(t, "{"), strings.LastIndex(t, "}"); i >= 0 && j > i {
		t = t[i : j+1]
	}
	var raw struct {
		Reply    string          `json:"reply"`
		Proposal json.RawMessage `json:"proposal"`
	}
	if err := json.Unmarshal([]byte(t), &raw); err != nil {
		return nil, fmt.Errorf("it is not a JSON object")
	}
	res := &BuildResult{Reply: strings.TrimSpace(raw.Reply)}
	if len(raw.Proposal) > 0 && string(raw.Proposal) != "null" {
		var p Proposal
		if err := json.Unmarshal(raw.Proposal, &p); err != nil {
			return nil, fmt.Errorf("\"proposal\" must be an object with the documented fields")
		}
		p.Name = truncateRunes(strings.TrimSpace(p.Name), 80)
		p.Role = truncateRunes(strings.TrimSpace(p.Role), 120)
		p.Description = truncateRunes(strings.TrimSpace(p.Description), 1000)
		p.Icon = truncateRunes(strings.TrimSpace(p.Icon), 16)
		p.Prompt = truncateRunes(strings.TrimSpace(p.Prompt), 20000)
		p.Greeting = truncateRunes(strings.TrimSpace(p.Greeting), 2000)
		if p.Strategy != "" && !known.strategies[p.Strategy] {
			p.Strategy = ""
		}
		if p.MaxSteps < 0 || p.MaxSteps > maxAgentSteps {
			p.MaxSteps = 0
		}
		p.Skills = within(p.Skills, known.skills)
		p.Connectors = within(p.Connectors, known.connectors)
		p.Libraries = within(p.Libraries, known.libraries)
		res.Proposal = &p
	}
	if res.Reply == "" && res.Proposal == nil {
		return nil, fmt.Errorf("both \"reply\" and \"proposal\" are empty")
	}
	if res.Reply == "" {
		res.Reply = "…"
	}
	return res, nil
}

func within(l *[]string, ok map[string]bool) *[]string {
	if l == nil {
		return nil
	}
	out := []string{}
	seen := map[string]bool{}
	for _, id := range *l {
		if ok[id] && !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	return &out
}
