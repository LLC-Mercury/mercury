package connector

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"mercury/internal/egress"
	"mercury/internal/identity"
	"mercury/internal/llm"
)

// Ref selects tools for an assistant: a connector ID (or Builtin) and,
// optionally, the tool names to use; none means all tools that are on.
type Ref struct {
	Connector string   `json:"connector"`
	Tools     []string `json:"tools,omitempty"`
}

// Output is what a tool returns to the model.
type Output struct {
	Text    string `json:"text"`
	IsError bool   `json:"is_error,omitempty"`
	// Logs is what a plugin printed during the call (capped), for the trace.
	Logs string `json:"logs,omitempty"`
}

// Bound is a tool ready to run in one orbit.
type Bound struct {
	llm.Tool
	ConnectorID   string
	ConnectorName string
	Title         string
	ReadOnly      bool
	Run           func(ctx context.Context, args json.RawMessage) (Output, error)
}

const (
	maxOutput   = 16000 // characters of tool output a model sees
	maxResponse = 2 << 20
	maxTools    = 64 // per assistant; providers reject long tool lists
	toolTimeout = 2 * time.Minute
)

var unsafeName = regexp.MustCompile(`[^a-zA-Z0-9_-]+`)
var underscores = regexp.MustCompile(`_{2,}`)

// toolName makes a name every provider accepts: letters, digits, _ and -, up to 64.
func toolName(s string) string {
	s = strings.Trim(underscores.ReplaceAllString(unsafeName.ReplaceAllString(s, "_"), "_"), "_")
	if s == "" {
		s = "tool"
	}
	if len(s) > 64 {
		s = s[:64]
	}
	return s
}

// Bind loads the referenced tools for an agent. Deleted connectors and tools
// that were turned off are skipped; names are made unique across connectors.
func (s *Service) Bind(ctx context.Context, orbitID string, refs []Ref) ([]Bound, error) {
	var out []Bound
	used := map[string]bool{}
	add := func(b Bound, prefix string) {
		name := toolName(b.Name)
		if used[name] {
			name = toolName(prefix + "_" + b.Name)
			for i := 2; used[name]; i++ {
				name = toolName(prefix + "_" + b.Name + "_" + strconv.Itoa(i))
			}
		}
		used[name] = true
		b.Name = name
		out = append(out, b)
	}
	for _, ref := range refs {
		var c *Connector
		if ref.Connector == Builtin {
			bc := builtinConnector()
			c = &bc
		} else {
			var err error
			c, err = s.load(ctx, orbitID, ref.Connector)
			if errors.Is(err, identity.ErrNotFound) {
				continue
			}
			if err != nil {
				return nil, err
			}
			if err := s.open(ctx, c); err != nil {
				return nil, err
			}
			if c.Kind == KindFlow {
				s.syncFlow(ctx, c)
			}
			// A debug plugin runs for the console only, and only while its key lives.
			if c.Config.DebugKey != "" && (!isConsole(ctx) || !s.debugKeyLiveAt(ctx, c.Config.DebugKey, s.now().UnixMilli())) {
				continue
			}
		}
		for _, t := range c.Tools {
			if t.Off || (len(ref.Tools) > 0 && !contains(ref.Tools, t.Name)) {
				continue
			}
			add(s.bound(c, t), toolName(c.Name))
		}
	}
	if len(out) > maxTools {
		out = out[:maxTools]
	}
	return out, nil
}

func (s *Service) bound(c *Connector, t Tool) Bound {
	title := t.Title
	if title == "" {
		title = t.Name
	}
	return Bound{
		Tool:          llm.Tool{Name: t.Name, Description: t.Description, Parameters: t.Schema},
		ConnectorID:   c.ID,
		ConnectorName: c.Name,
		Title:         title,
		ReadOnly:      t.ReadOnly,
		Run: func(ctx context.Context, args json.RawMessage) (Output, error) {
			if c.Kind != KindFlow { // a flow run has its own time limit
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, toolTimeout)
				defer cancel()
			}
			started := time.Now()
			out, err := s.run(ctx, c, t, args)
			out.Text = clip(hideSecret(out.Text, c.secrets()), maxOutput)
			out.Logs = hideSecret(out.Logs, c.secrets())
			if c.Config.DebugKey != "" {
				s.recordDebugCall(c, t.Name, args, out, err, time.Since(started))
			}
			return out, scrubErr(err, c.secrets())
		},
	}
}

func (s *Service) run(ctx context.Context, c *Connector, t Tool, args json.RawMessage) (Output, error) {
	switch c.Kind {
	case Builtin:
		return s.runBuiltin(ctx, t.Name, args)
	case KindOpenAPI:
		return s.callOperation(ctx, c, t, args)
	case KindMCP, KindMCPStdio:
		return s.callMCP(ctx, c, t.Name, args)
	case KindWebSearch:
		return s.search(ctx, c, args)
	case KindFlow:
		return s.runFlow(ctx, c, args)
	case KindPlugin:
		return s.callPlugin(ctx, c, t.Name, args)
	}
	return Output{}, errors.New("unknown connector kind")
}

// Try runs one tool by hand, so people can see what the agent would get.
func (s *Service) Try(ctx context.Context, orbitID, actor, id, tool string, args json.RawMessage) (*Output, error) {
	if err := s.require(ctx, orbitID, actor, identity.RoleEditor); err != nil {
		return nil, err
	}
	ctx = WithConsole(ctx) // a person trying a tool in the console
	if len(args) == 0 {
		args = json.RawMessage("{}")
	}
	if !json.Valid(args) {
		return nil, validation("arguments", "invalid", "arguments must be a JSON object")
	}
	tools, err := s.Bind(ctx, orbitID, []Ref{{Connector: id, Tools: []string{tool}}})
	if err != nil {
		return nil, err
	}
	if len(tools) == 0 {
		return nil, identity.ErrNotFound
	}
	out, err := tools[0].Run(ctx, args)
	if err != nil {
		return &Output{Text: Describe(err), IsError: true}, nil
	}
	return &out, nil
}

// Describe turns a tool failure into words a model (or a person) can act on.
func Describe(err error) string {
	var f *Failure
	switch {
	case errors.As(err, &f):
		return f.Error()
	case egress.IsBlocked(err):
		return "the address is in a private network and is not allowed"
	case errors.Is(err, context.DeadlineExceeded):
		return "the tool did not answer in time"
	}
	return scrubText(err.Error(), "")
}

func clip(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	return string(r[:n]) + "\n[…output cut]"
}

// authorize puts the connector's secret where its config says.
func (c *Connector) authorize(req *http.Request) {
	switch c.Config.Auth {
	case "bearer":
		req.Header.Set("Authorization", "Bearer "+c.secret)
	case "header":
		req.Header.Set(c.Config.AuthName, c.secret)
	case "query":
		q := req.URL.Query()
		q.Set(c.Config.AuthName, c.secret)
		req.URL.RawQuery = q.Encode()
	case "basic":
		req.SetBasicAuth(c.Config.Username, c.secret)
	}
}

// do sends a request to a connector's address and reads at most maxResponse bytes of the answer.
func (s *Service) do(req *http.Request) (int, http.Header, []byte, error) {
	return send(s.client, req)
}

// doFor is do for a call that carries the connector's credentials.
func (s *Service) doFor(c *Connector, req *http.Request) (int, http.Header, []byte, error) {
	return send(s.clientFor(c), req)
}

// doPublic sends a request to an address the model chose.
func (s *Service) doPublic(req *http.Request) (int, http.Header, []byte, error) {
	return send(s.public, req)
}

func send(c *http.Client, req *http.Request) (int, http.Header, []byte, error) {
	req.Header.Set("User-Agent", "Mercury")
	resp, err := c.Do(req)
	if err != nil {
		return 0, nil, nil, scrubErr(err, "")
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse))
	return resp.StatusCode, resp.Header, body, err
}

// httpFailure classifies a non-2xx answer while checking a connector.
func httpFailure(status int, body []byte) *Failure {
	detail := strings.TrimSpace(string(body))
	if len(detail) > 300 {
		detail = detail[:300]
	}
	switch {
	case status == 401 || status == 403:
		return &Failure{Code: "auth_failed", Detail: detail}
	case status == 404:
		return &Failure{Code: "not_found", Detail: detail}
	}
	return &Failure{Code: "server_error", Detail: strconv.Itoa(status) + " " + detail}
}

// egressBlockedText says what the address may not be, and what to do about it.
const egressBlockedText = "the address is in a private network: local addresses are reachable only when the server sets MERCURY_ALLOW_PRIVATE_EGRESS, and link-local and cloud-metadata addresses are always blocked"

// reachFailure classifies a transport error while checking a connector.
func reachFailure(err error) *Failure {
	if egress.IsBlocked(err) {
		return &Failure{Code: "egress_blocked", Detail: egressBlockedText}
	}
	return &Failure{Code: "unreachable", Detail: scrubText(err.Error(), "")}
}
