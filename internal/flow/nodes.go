package flow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"mercury/internal/tsstrip"
)

// kinds maps a node type to a constructor of its settings.
var kinds = map[string]func() spec{
	"start":      func() spec { return &startNode{} },
	"end":        func() spec { return &endNode{} },
	"answer":     func() spec { return &answerNode{} },
	"llm":        func() spec { return &llmNode{} },
	"knowledge":  func() spec { return &knowledgeNode{} },
	"if_else":    func() spec { return &ifNode{} },
	"code":       func() spec { return &codeNode{} },
	"python":     func() spec { return &pythonNode{} },
	"template":   func() spec { return &templateNode{} },
	"http":       func() spec { return &httpNode{} },
	"variables":  func() spec { return &variablesNode{} },
	"merge":      func() spec { return &mergeNode{} },
	"classifier": func() spec { return &classifierNode{} },
	"extractor":  func() spec { return &extractorNode{} },
	"loop":       func() spec { return &loopNode{} },
	"tool":       func() spec { return &toolNode{} },
	"agent":      func() spec { return &agentNode{} },
	"agent_app":  func() spec { return &agentAppNode{} },
	"human":      func() spec { return &humanNode{} },
}

// Types lists the node types, for the canvas palette.
func Types() []string {
	out := make([]string, 0, len(kinds))
	for k := range kinds {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

var plainHandle = []string{""}

// NamedValue is a name with a text value that may hold references.
type NamedValue struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

var fieldNameRe = nodeIDRe

func checkNamed(c *checker, n *cnode, cg *compiled, field string, list []NamedValue, needValue bool) {
	seen := map[string]bool{}
	for i, v := range list {
		f := fmt.Sprintf("%s.%d", field, i)
		switch {
		case !fieldNameRe.MatchString(v.Name):
			c.err("bad_name", n.ID, f, "a name is letters, digits and _, starting with a letter")
		case seen[v.Name]:
			c.err("duplicate_name", n.ID, f, "two entries have the same name")
		}
		seen[v.Name] = true
		if needValue {
			c.required(n.ID, f+".value", v.Value)
		}
		checkRefs(c, n, cg, f+".value", v.Value)
	}
}

func namedOutputs(list []NamedValue) []Output {
	out := make([]Output, 0, len(list))
	for _, v := range list {
		out = append(out, Output{Name: v.Name, Type: "any"})
	}
	return out
}

// ---- Start ----

// InputField is a field of the Start form.
type InputField struct {
	Name      string   `json:"name"`
	Label     string   `json:"label"`
	Type      string   `json:"type"` // text, paragraph, number, select, checkbox, json
	Required  bool     `json:"required"`
	Options   []string `json:"options,omitempty"`
	MaxLength int      `json:"max_length,omitempty"`
	// Default fills a field the caller leaves out (any type but checkbox).
	Default string `json:"default,omitempty"`
}

type startNode struct {
	Inputs []InputField `json:"inputs"`
}

func (s *startNode) check(c *checker, n *cnode, _ *compiled) {
	if n.Parent != "" {
		return
	}
	seen := map[string]bool{}
	if len(s.Inputs) > 40 {
		c.err("too_many", n.ID, "inputs", "at most 40 fields")
	}
	for i, f := range s.Inputs {
		field := fmt.Sprintf("inputs.%d", i)
		if !fieldNameRe.MatchString(f.Name) {
			c.err("bad_name", n.ID, field, "a field name is letters, digits and _, starting with a letter")
		}
		if seen[f.Name] {
			c.err("duplicate_name", n.ID, field, "two fields have the same name")
		}
		seen[f.Name] = true
		switch f.Type {
		case "text", "paragraph", "number", "checkbox", "json":
		case "select":
			if len(f.Options) == 0 {
				c.err("required", n.ID, field+".options", "a choice field needs options")
			}
		default:
			c.err("bad_type", n.ID, field+".type", "unknown field type "+f.Type)
		}
	}
}

func (s *startNode) outputs(*cnode) []Output {
	out := make([]Output, 0, len(s.Inputs))
	for _, f := range s.Inputs {
		t := map[string]string{"number": "number", "checkbox": "boolean", "json": "any"}[f.Type]
		if t == "" {
			t = "string"
		}
		out = append(out, Output{Name: f.Name, Type: t})
	}
	return out
}

func (s *startNode) handles() []string { return plainHandle }

func (s *startNode) run(_ context.Context, x *exec) (*result, error) {
	out, _ := x.sc.get(x.n.ID) // the service put the checked inputs there
	return &result{outputs: out}, nil
}

// InputError is a Start form value that does not fit its field.
type InputError struct {
	Field  string
	Reason string
}

func (e *InputError) Error() string { return e.Field + ": " + e.Reason }

// cleanInputs checks run inputs against the Start form and converts them.
func (s *startNode) cleanInputs(in map[string]any) (map[string]any, error) {
	out := map[string]any{}
	for _, f := range s.Inputs {
		v, present := in[f.Name]
		// An empty list or object is a real value of a JSON field: it must
		// neither fall back to the default nor count as "not filled in".
		blank := isEmpty(v)
		if f.Type == "json" && v != nil {
			switch v.(type) {
			case []any, map[string]any:
				blank = false
			}
		}
		if f.Default != "" && f.Type != "checkbox" && (!present || v == nil || blank) {
			v, present, blank = f.Default, true, false
		}
		if !present || v == nil || (f.Type != "checkbox" && blank) {
			if f.Required {
				return nil, &InputError{f.Name, "required"}
			}
			switch f.Type {
			case "checkbox":
				out[f.Name] = false
			case "number", "json":
				out[f.Name] = nil
			default:
				out[f.Name] = ""
			}
			continue
		}
		switch f.Type {
		case "number":
			n, ok := toNumber(v)
			if !ok {
				return nil, &InputError{f.Name, "not_a_number"}
			}
			out[f.Name] = n
		case "checkbox":
			out[f.Name] = truthy(v)
		case "json":
			if s, ok := v.(string); ok {
				p, ok := parseJSONValue(s)
				if !ok {
					return nil, &InputError{f.Name, "not_json"}
				}
				v = p
			}
			out[f.Name] = normalize(v)
		case "select":
			t := toText(v)
			found := false
			for _, o := range f.Options {
				if o == t {
					found = true
				}
			}
			if !found {
				return nil, &InputError{f.Name, "not_an_option"}
			}
			out[f.Name] = t
		default:
			t := toText(v)
			max := f.MaxLength
			if max <= 0 {
				max = 20000
				if f.Type == "text" {
					max = 2000
				}
			}
			if utf8.RuneCountInString(t) > max {
				return nil, &InputError{f.Name, "too_long"}
			}
			out[f.Name] = t
		}
	}
	return out, nil
}

// ---- End ----

type endNode struct {
	Outputs []NamedValue `json:"outputs"`
}

func (e *endNode) check(c *checker, n *cnode, cg *compiled) {
	checkNamed(c, n, cg, "outputs", e.Outputs, false)
}
func (e *endNode) outputs(*cnode) []Output { return namedOutputs(e.Outputs) }
func (e *endNode) handles() []string       { return nil }

func (e *endNode) run(_ context.Context, x *exec) (*result, error) {
	out := map[string]any{}
	for _, o := range e.Outputs {
		out[o.Name] = x.value(o.Value)
	}
	x.r.mu.Lock()
	if x.r.outputs == nil {
		x.r.outputs = map[string]any{}
	}
	for k, v := range out {
		x.r.outputs[k] = v
	}
	x.r.mu.Unlock()
	return &result{outputs: out}, nil
}

// ---- Answer ----

type answerNode struct {
	Text string `json:"text"`
}

func (a *answerNode) check(c *checker, n *cnode, cg *compiled) {
	c.required(n.ID, "text", a.Text)
	checkRefs(c, n, cg, "text", a.Text)
}
func (a *answerNode) outputs(*cnode) []Output { return []Output{{"text", "string"}} }
func (a *answerNode) handles() []string       { return plainHandle }

func (a *answerNode) run(_ context.Context, x *exec) (*result, error) {
	text := x.render(a.Text)
	x.r.mu.Lock()
	streamed := x.r.streamed[x.n.ID]
	x.r.mu.Unlock()
	if streamed {
		// The model's part and the text before it are already out.
		plan := x.r.g.stream[x.n.in[0].Source]
		x.r.addAnswer(x.render(plan.suffix))
	} else {
		x.r.addAnswer(text)
	}
	return &result{outputs: map[string]any{"text": text}}, nil
}

// ---- If / Else ----

// Condition compares a value with another.
type Condition struct {
	Left  string `json:"left"`
	Op    string `json:"op"`
	Right string `json:"right"`
}

// Case is a group of conditions joined by "and" or "or".
type Case struct {
	ID         string      `json:"id"`
	Logic      string      `json:"logic"` // and | or
	Conditions []Condition `json:"conditions"`
}

type ifNode struct {
	Cases []Case `json:"cases"`
}

var unaryOps = map[string]bool{"empty": true, "not_empty": true, "is_true": true, "is_false": true}
var binaryOps = map[string]bool{"equals": true, "not_equals": true, "contains": true, "not_contains": true,
	"starts_with": true, "ends_with": true, "gt": true, "gte": true, "lt": true, "lte": true}

func (f *ifNode) check(c *checker, n *cnode, cg *compiled) {
	if len(f.Cases) == 0 {
		c.err("required", n.ID, "cases", "add a condition")
	}
	seen := map[string]bool{"else": true, "": true, "error": true}
	for i, cs := range f.Cases {
		field := fmt.Sprintf("cases.%d", i)
		if seen[cs.ID] || !fieldNameRe.MatchString(cs.ID) {
			c.err("bad_name", n.ID, field, "each case needs its own id")
		}
		seen[cs.ID] = true
		if len(cs.Conditions) == 0 {
			c.err("required", n.ID, field, "the case has no conditions")
		}
		for j, cond := range cs.Conditions {
			cf := fmt.Sprintf("%s.conditions.%d", field, j)
			c.required(n.ID, cf+".left", cond.Left)
			if !unaryOps[cond.Op] && !binaryOps[cond.Op] {
				c.err("bad_op", n.ID, cf+".op", "unknown comparison "+cond.Op)
			}
			checkRefs(c, n, cg, cf+".left", cond.Left)
			checkRefs(c, n, cg, cf+".right", cond.Right)
		}
	}
}

func (f *ifNode) outputs(*cnode) []Output { return []Output{{"case", "string"}} }

func (f *ifNode) handles() []string {
	h := make([]string, 0, len(f.Cases)+1)
	for _, c := range f.Cases {
		h = append(h, c.ID)
	}
	return append(h, "else")
}

func (f *ifNode) run(_ context.Context, x *exec) (*result, error) {
	inputs := map[string]any{}
	for _, cs := range f.Cases {
		match := cs.Logic != "or"
		for i, cond := range cs.Conditions {
			l := x.value(cond.Left)
			var r any
			if !unaryOps[cond.Op] {
				r = x.value(cond.Right)
			}
			inputs[fmt.Sprintf("%s.%d", cs.ID, i)] = map[string]any{"left": clip(l, 2000), "op": cond.Op, "right": clip(r, 2000)}
			ok := evalCondition(l, cond.Op, r)
			if cs.Logic == "or" {
				if ok {
					match = true
					break
				}
			} else if !ok {
				match = false
				break
			}
		}
		if match {
			return &result{outputs: map[string]any{"case": cs.ID}, handle: cs.ID, inputs: inputs}, nil
		}
	}
	return &result{outputs: map[string]any{"case": "else"}, handle: "else", inputs: inputs}, nil
}

func evalCondition(l any, op string, r any) bool {
	switch op {
	case "empty":
		return isEmpty(l)
	case "not_empty":
		return !isEmpty(l)
	case "is_true":
		return truthy(l)
	case "is_false":
		return !truthy(l)
	case "equals":
		return looseEqual(l, r)
	case "not_equals":
		return !looseEqual(l, r)
	case "contains":
		return contains(l, r)
	case "not_contains":
		return !contains(l, r)
	case "starts_with":
		return strings.HasPrefix(strings.ToLower(toText(l)), strings.ToLower(toText(r)))
	case "ends_with":
		return strings.HasSuffix(strings.ToLower(toText(l)), strings.ToLower(toText(r)))
	}
	ln, ok1 := toNumber(l)
	rn, ok2 := toNumber(r)
	if !ok1 || !ok2 {
		return false
	}
	switch op {
	case "gt":
		return ln > rn
	case "gte":
		return ln >= rn
	case "lt":
		return ln < rn
	case "lte":
		return ln <= rn
	}
	return false
}

// ---- Code ----

type codeNode struct {
	Code string `json:"code"`
	// Language is javascript (the default) or typescript: the types are
	// blanked out before the code runs (see internal/tsstrip).
	Language  string       `json:"language,omitempty"`
	Inputs    []NamedValue `json:"inputs"`
	Outputs   []Output     `json:"outputs"`
	TimeoutMS int          `json:"timeout_ms"`
}

func (k *codeNode) check(c *checker, n *cnode, cg *compiled) {
	c.required(n.ID, "code", k.Code)
	if k.Language != "" && k.Language != "javascript" && k.Language != "typescript" {
		c.err("bad_language", n.ID, "language", "the language is javascript or typescript")
	} else if _, err := k.source(); err != nil {
		c.err("bad_typescript", n.ID, "code", err.Error())
	}
	if !strings.Contains(k.Code, "main") {
		c.warn("no_main", n.ID, "code", "the code must define function main(input)")
	}
	checkNamed(c, n, cg, "inputs", k.Inputs, false)
	for i, o := range k.Outputs {
		if !fieldNameRe.MatchString(o.Name) {
			c.err("bad_name", n.ID, fmt.Sprintf("outputs.%d", i), "an output name is letters, digits and _")
		}
	}
}

// source is the JavaScript to run: TypeScript loses its types, with line
// numbers kept.
func (k *codeNode) source() (string, error) {
	if k.Language != "typescript" {
		return k.Code, nil
	}
	return tsstrip.Strip(k.Code)
}

func (k *codeNode) outputs(*cnode) []Output {
	if len(k.Outputs) == 0 {
		return nil
	}
	return k.Outputs
}
func (k *codeNode) handles() []string { return plainHandle }

func (k *codeNode) run(ctx context.Context, x *exec) (*result, error) {
	input := map[string]any{}
	for _, v := range k.Inputs {
		input[v.Name] = x.value(v.Value)
	}
	code, err := k.source()
	if err != nil {
		return &result{inputs: input}, &codedError{"code_syntax", err.Error()}
	}
	out, logs, err := x.r.svc.Code(ctx, code, input, time.Duration(k.TimeoutMS)*time.Millisecond)
	res := &result{inputs: input, logs: logs}
	if err != nil {
		return res, err
	}
	for _, o := range k.Outputs {
		if _, ok := out[o.Name]; !ok {
			return res, fmt.Errorf("main did not return %q", o.Name)
		}
	}
	res.outputs = out
	return res, nil
}

// ---- Template ----

type templateNode struct {
	Template string       `json:"template"`
	Inputs   []NamedValue `json:"inputs"`
}

func (t *templateNode) check(c *checker, n *cnode, cg *compiled) {
	c.required(n.ID, "template", t.Template)
	if _, err := ParseTemplate(t.Template); err != nil {
		c.err("bad_template", n.ID, "template", err.Error())
	}
	checkNamed(c, n, cg, "inputs", t.Inputs, true)
	// Steps named straight in the text ({{step.field}}) are checked like refs;
	// input names and loop variables shadow them.
	own := map[string]bool{}
	for _, v := range t.Inputs {
		own[v.Name] = true
	}
	var refs []string
	for _, r := range Refs(t.Template) {
		if !own[r.Node] && (cg.nodes[r.Node] != nil || r.Node == "sys" || r.Node == "env") {
			refs = append(refs, "{{"+r.String()+"}}")
		}
	}
	checkRefs(c, n, cg, "template", strings.Join(refs, " "))
}
func (t *templateNode) outputs(*cnode) []Output { return []Output{{"text", "string"}} }
func (t *templateNode) handles() []string       { return plainHandle }

func (t *templateNode) run(_ context.Context, x *exec) (*result, error) {
	tpl, err := ParseTemplate(t.Template)
	if err != nil {
		return nil, err
	}
	vars := map[string]any{}
	for _, v := range t.Inputs {
		vars[v.Name] = x.value(v.Value)
	}
	text, err := tpl.RenderWith(vars, func(name string) (any, bool) {
		out, ok := x.sc.get(name)
		return out, ok
	})
	res := &result{inputs: vars}
	if err != nil {
		return res, err
	}
	res.outputs = map[string]any{"text": text}
	return res, nil
}

// ---- Variables ----

type variablesNode struct {
	Vars []NamedValue `json:"vars"`
}

func (v *variablesNode) check(c *checker, n *cnode, cg *compiled) {
	if len(v.Vars) == 0 {
		c.err("required", n.ID, "vars", "add a value")
	}
	checkNamed(c, n, cg, "vars", v.Vars, false)
}
func (v *variablesNode) outputs(*cnode) []Output { return namedOutputs(v.Vars) }
func (v *variablesNode) handles() []string       { return plainHandle }

func (v *variablesNode) run(_ context.Context, x *exec) (*result, error) {
	out := map[string]any{}
	for _, nv := range v.Vars {
		out[nv.Name] = x.value(nv.Value)
	}
	return &result{outputs: out}, nil
}

// ---- Merge ----

type mergeNode struct {
	Sources []string `json:"sources"`
}

func (m *mergeNode) check(c *checker, n *cnode, cg *compiled) {
	if len(m.Sources) < 1 {
		c.err("required", n.ID, "sources", "add the values to merge")
	}
	for i, s := range m.Sources {
		checkRefs(c, n, cg, fmt.Sprintf("sources.%d", i), s)
	}
}
func (m *mergeNode) outputs(*cnode) []Output { return []Output{{"value", "any"}} }
func (m *mergeNode) handles() []string       { return plainHandle }

func (m *mergeNode) run(_ context.Context, x *exec) (*result, error) {
	for _, s := range m.Sources {
		// A source from a branch that did not run has no value.
		refs := Refs(s)
		ran := len(refs) > 0
		for _, r := range refs {
			if _, ok := x.sc.get(r.Node); !ok && r.Node != "sys" && r.Node != "env" {
				ran = false
			}
		}
		if !ran && len(refs) > 0 {
			continue
		}
		if v := x.value(s); !isEmpty(v) {
			return &result{outputs: map[string]any{"value": v}}, nil
		}
	}
	return &result{outputs: map[string]any{"value": nil}}, nil
}

// ---- HTTP ----

// HTTPDoer sends a request; the egress client in production.
type HTTPDoer interface {
	Do(*http.Request) (*http.Response, error)
}

type httpNode struct {
	Method       string       `json:"method"`
	URL          string       `json:"url"`
	Headers      []NamedValue `json:"headers"`
	Query        []NamedValue `json:"query"`
	BodyType     string       `json:"body_type"` // none, json, form, text
	Body         string       `json:"body"`
	Form         []NamedValue `json:"form"`
	TimeoutS     int          `json:"timeout_s"`
	FailOnStatus *bool        `json:"fail_on_status,omitempty"`
}

const maxHTTPBody = 2 << 20

func (h *httpNode) check(c *checker, n *cnode, cg *compiled) {
	switch strings.ToUpper(h.Method) {
	case "GET", "POST", "PUT", "PATCH", "DELETE", "HEAD":
	default:
		c.err("bad_method", n.ID, "method", "unknown HTTP method")
	}
	c.required(n.ID, "url", h.URL)
	checkRefs(c, n, cg, "url", h.URL)
	for i, v := range h.Headers {
		checkRefs(c, n, cg, fmt.Sprintf("headers.%d.value", i), v.Value)
	}
	for i, v := range h.Query {
		checkRefs(c, n, cg, fmt.Sprintf("query.%d.value", i), v.Value)
	}
	for i, v := range h.Form {
		checkRefs(c, n, cg, fmt.Sprintf("form.%d.value", i), v.Value)
	}
	checkRefs(c, n, cg, "body", h.Body)
}

func (h *httpNode) outputs(*cnode) []Output {
	return []Output{{"status", "number"}, {"body", "string"}, {"json", "any"}, {"headers", "object"}}
}
func (h *httpNode) handles() []string { return plainHandle }

// staticHost reports whether the URL's scheme and host are written in the
// node, not taken from run values. Only such URLs may reach private networks
// (when the server allows that), so a visitor cannot aim a flow at them.
func staticHost(raw string) bool {
	rest := raw
	if i := strings.Index(rest, "://"); i >= 0 {
		rest = rest[i+3:]
	} else {
		return false
	}
	if i := strings.IndexAny(rest, "/?#"); i >= 0 {
		rest = rest[:i]
	}
	return !strings.Contains(raw[:strings.Index(raw, "://")], "{{") && !strings.Contains(rest, "{{")
}

func (h *httpNode) run(ctx context.Context, x *exec) (*result, error) {
	method := strings.ToUpper(h.Method)
	raw := strings.TrimSpace(x.render(h.URL))
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("the address %q is not an http(s) URL", raw)
	}
	q := u.Query()
	for _, p := range h.Query {
		q.Add(p.Name, x.render(p.Value))
	}
	u.RawQuery = q.Encode()
	inputs := map[string]any{"method": method, "url": u.String()}

	var body io.Reader
	ctype := ""
	switch h.BodyType {
	case "json":
		text := x.render(h.Body)
		if v := x.value(h.Body); v != nil {
			if _, isStr := v.(string); !isStr {
				b, _ := json.Marshal(v)
				text = string(b)
			}
		}
		if !json.Valid([]byte(text)) {
			return &result{inputs: inputs}, errors.New("the body is not valid JSON")
		}
		body, ctype = strings.NewReader(text), "application/json"
		inputs["body"] = clip(text, 4000)
	case "form":
		f := url.Values{}
		for _, p := range h.Form {
			f.Add(p.Name, x.render(p.Value))
		}
		body, ctype = strings.NewReader(f.Encode()), "application/x-www-form-urlencoded"
		inputs["body"] = clip(f.Encode(), 4000)
	case "text":
		text := x.render(h.Body)
		body, ctype = strings.NewReader(text), "text/plain; charset=utf-8"
		inputs["body"] = clip(text, 4000)
	}
	timeout := time.Duration(clampInt(h.TimeoutS, 1, 120)) * time.Second
	if h.TimeoutS == 0 {
		timeout = 30 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, u.String(), body)
	if err != nil {
		return &result{inputs: inputs}, err
	}
	if ctype != "" {
		req.Header.Set("Content-Type", ctype)
	}
	req.Header.Set("User-Agent", "Mercury-Flow/1")
	for _, p := range h.Headers {
		if p.Name != "" {
			req.Header.Set(p.Name, x.render(p.Value))
		}
	}
	resp, err := x.r.svc.HTTP(staticHost(h.URL)).Do(req)
	if err != nil {
		return &result{inputs: inputs}, httpFailure(err)
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxHTTPBody+1))
	if err != nil {
		return &result{inputs: inputs}, err
	}
	if len(data) > maxHTTPBody {
		return &result{inputs: inputs}, errors.New("the response is larger than 2 MB")
	}
	headers := map[string]any{}
	for k, v := range resp.Header {
		headers[strings.ToLower(k)] = strings.Join(v, ", ")
	}
	text := strings.ToValidUTF8(string(data), "�")
	out := map[string]any{"status": float64(resp.StatusCode), "body": text, "headers": headers, "json": nil}
	if v, ok := parseJSONValue(text); ok {
		out["json"] = v
	}
	res := &result{inputs: inputs, outputs: out}
	if (h.FailOnStatus == nil || *h.FailOnStatus) && resp.StatusCode >= 400 {
		return res, &codedError{"http_status", fmt.Sprintf("HTTP %d: %s", resp.StatusCode, firstChars(text, 300))}
	}
	return res, nil
}

type codedError struct{ code, msg string }

func (e *codedError) Error() string     { return e.msg }
func (e *codedError) ErrorCode() string { return e.code }

func httpFailure(err error) error {
	msg := err.Error()
	if strings.Contains(msg, "private network") || strings.Contains(msg, "blocked") {
		return &codedError{"egress_blocked", "the address is in a private network"}
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return &codedError{"timeout", "the server did not answer in time"}
	}
	return &codedError{"unreachable", "could not reach the server: " + firstChars(msg, 200)}
}

func firstChars(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n]) + "…"
}

// ---- Loop ----

type loopNode struct {
	Items       string `json:"items"`
	Output      string `json:"output"`
	Parallel    bool   `json:"parallel"`
	Concurrency int    `json:"concurrency"`
	OnItemError string `json:"on_item_error"` // fail | skip
}

const maxLoopItems = 1000

func (l *loopNode) check(c *checker, n *cnode, cg *compiled) {
	c.required(n.ID, "items", l.Items)
	checkRefs(c, n, cg, "items", l.Items)
	inner := 0
	for _, m := range cg.order {
		if m.Parent == n.ID {
			inner++
		}
	}
	if inner == 0 {
		c.err("empty_loop", n.ID, "", "put the steps to repeat inside the loop")
	}
	// The output is read inside the iteration: check it like an inner node would.
	for _, r := range Refs(l.Output) {
		m := cg.nodes[r.Node]
		if m == nil || (m.Parent != n.ID && r.Node != n.ID) {
			c.issues = append(c.issues, Issue{Severity: "error", Code: "loop_output", Node: n.ID, Field: "output", Ref: r.String(),
				Message: "the loop result must come from a node inside the loop"})
			continue
		}
		// A typo in the output name would make every item null without a word.
		if m.Parent == n.ID {
			if outs := m.spec.outputs(m); outs != nil && !hasOutput(outs, r.Path[0]) && !errorOutput(m, r.Path[0]) {
				c.issues = append(c.issues, Issue{Severity: "warning", Code: "unknown_ref", Node: n.ID, Field: "output", Ref: r.String(),
					Message: "the node has no output " + r.Path[0]})
			}
		}
	}
}

func (l *loopNode) outputs(*cnode) []Output {
	return []Output{{"output", "array"}, {"count", "number"}}
}
func (l *loopNode) handles() []string { return plainHandle }

func (l *loopNode) run(ctx context.Context, x *exec) (*result, error) {
	raw := x.value(l.Items)
	if s, ok := raw.(string); ok {
		if v, ok := parseJSONValue(s); ok {
			raw = v
		}
	}
	items, ok := raw.([]any)
	if !ok {
		if raw == nil {
			items = []any{}
		} else {
			return nil, fmt.Errorf("the loop needs an array, got %s", typeName(raw))
		}
	}
	if len(items) > maxLoopItems {
		return nil, fmt.Errorf("the array has %d items; a loop takes at most %d", len(items), maxLoopItems)
	}
	workers := 1
	if l.Parallel {
		workers = clampInt(l.Concurrency, 1, 10)
		if l.Concurrency == 0 {
			workers = 4
		}
	}
	out := make([]any, len(items))
	var (
		mu       sync.Mutex
		firstErr error
		wg       sync.WaitGroup
	)
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	next := make(chan int)
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range next {
				idx := i
				sc := newScope(x.sc)
				sc.set(x.n.ID, map[string]any{"item": items[i], "index": float64(i)})
				err := x.r.runScope(ctx, x.n.ID, sc, &idx)
				var v any
				if err == nil && strings.TrimSpace(l.Output) != "" {
					v = sc.value(l.Output)
				}
				mu.Lock()
				if err != nil && l.OnItemError != "skip" && firstErr == nil {
					firstErr = err
					cancel()
				}
				out[i] = v
				mu.Unlock()
			}
		}()
	}
feed:
	for i := range items {
		select {
		case next <- i:
		case <-ctx.Done():
			break feed
		}
	}
	close(next)
	wg.Wait()
	inputs := map[string]any{"count": float64(len(items))}
	if firstErr != nil {
		var ne *NodeError
		if errors.As(firstErr, &ne) {
			if ne.Code == "step_limit" {
				return &result{inputs: inputs}, firstErr
			}
			// %v on purpose: the loop fails as itself, so the inner step's error code
			// (timeout, step_limit, ...) must not decide the loop's error branch.
			return &result{inputs: inputs}, fmt.Errorf("step %q failed: %v", ne.Title, ne.Err) //nolint:errorlint // see above
		}
		return &result{inputs: inputs}, firstErr
	}
	if err := ctx.Err(); err != nil {
		return &result{inputs: inputs}, err
	}
	return &result{inputs: inputs, outputs: map[string]any{"output": out, "count": float64(len(items))}}, nil
}

func typeName(v any) string {
	switch v.(type) {
	case string:
		return "text"
	case float64:
		return "a number"
	case bool:
		return "true/false"
	case map[string]any:
		return "an object"
	}
	return "something else"
}

// ---- Tool ----

type toolNode struct {
	Connector string       `json:"connector"`
	Tool      string       `json:"tool"`
	Arguments []NamedValue `json:"arguments"`
}

func (t *toolNode) check(c *checker, n *cnode, cg *compiled) {
	c.required(n.ID, "connector", t.Connector)
	c.required(n.ID, "tool", t.Tool)
	checkNamed(c, n, cg, "arguments", t.Arguments, false)
}

func (t *toolNode) outputs(*cnode) []Output {
	return []Output{{"text", "string"}, {"json", "any"}, {"status", "number"}}
}
func (t *toolNode) handles() []string { return plainHandle }

func (t *toolNode) run(ctx context.Context, x *exec) (*result, error) {
	args := map[string]any{}
	for _, a := range t.Arguments {
		v := x.value(a.Value)
		if v == nil || v == "" {
			continue
		}
		args[a.Name] = v
	}
	text, failed, err := x.r.svc.Tool(ctx, x.r.orbitID, t.Connector, t.Tool, args)
	res := &result{inputs: args}
	if err != nil {
		return res, err
	}
	if failed {
		return res, &codedError{"tool_error", firstChars(text, 2000)}
	}
	out := map[string]any{"text": text, "json": nil, "status": nil}
	body := text
	if code, rest, ok := splitHTTPStatus(text); ok {
		out["status"] = float64(code)
		body = rest
	}
	if v, ok := parseJSONValue(body); ok {
		out["json"] = v
	}
	res.outputs = out
	return res, nil
}

// splitHTTPStatus separates the "HTTP <code>" first line that OpenAPI
// connectors put before the response body.
func splitHTTPStatus(text string) (int, string, bool) {
	line, rest, _ := strings.Cut(text, "\n")
	code, ok := strings.CutPrefix(strings.TrimSpace(line), "HTTP ")
	if !ok {
		return 0, text, false
	}
	n, err := strconv.Atoi(strings.TrimSpace(code))
	if err != nil || n < 100 || n > 599 {
		return 0, text, false
	}
	return n, rest, true
}
