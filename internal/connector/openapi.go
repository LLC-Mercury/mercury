package connector

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"
)

const (
	maxSpec      = 5 << 20
	maxOps       = 200
	maxSchema    = 32 << 10 // bytes of JSON Schema per tool
	schemaDepth  = 8
	descriptionN = 1000
)

type apiParam struct {
	Name     string `json:"name"`
	In       string `json:"in"` // path, query, header
	Required bool   `json:"required,omitempty"`
}

type apiDoc struct {
	root    map[string]any
	servers []string
	tools   []Tool
}

func (s *Service) fetchSpec(ctx context.Context, raw string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, raw, nil)
	if err != nil {
		return "", fail("bad_spec", "bad address")
	}
	req.Header.Set("Accept", "application/json, application/yaml, text/yaml, */*")
	resp, err := s.client.Do(req)
	if err != nil {
		return "", reachFailure(err)
	}
	defer func() { _ = resp.Body.Close() }()
	var b bytes.Buffer
	n, _ := b.ReadFrom(http.MaxBytesReader(nil, resp.Body, maxSpec+1))
	if resp.StatusCode != http.StatusOK {
		return "", httpFailure(resp.StatusCode, b.Bytes())
	}
	if n > maxSpec {
		return "", fail("bad_spec", "the document is larger than 5 MB")
	}
	return b.String(), nil
}

// parseOpenAPI reads an OpenAPI 3 document (JSON or YAML) and turns each
// operation into a tool whose parameters are one JSON Schema object.
func parseOpenAPI(b []byte) (*apiDoc, error) {
	var root map[string]any
	t := bytes.TrimSpace(b)
	var err error
	if len(t) > 0 && t[0] == '{' {
		err = json.Unmarshal(t, &root)
	} else {
		err = yaml.Unmarshal(t, &root)
	}
	if err != nil || root == nil {
		return nil, fail("bad_spec", "the document is not valid JSON or YAML")
	}
	root, _ = stringKeys(root).(map[string]any)
	if _, ok := root["swagger"]; ok {
		return nil, fail("bad_spec", "Swagger 2.0 is not supported: convert the document to OpenAPI 3 (for example with converter.swagger.io)")
	}
	if v, _ := root["openapi"].(string); !strings.HasPrefix(v, "3.") {
		return nil, fail("bad_spec", "this is not an OpenAPI 3 document: the openapi field is missing")
	}
	d := &apiDoc{root: root}
	d.servers = serverURLs(root["servers"])

	paths, _ := root["paths"].(map[string]any)
	keys := make([]string, 0, len(paths))
	for k := range paths {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	used := map[string]bool{}
	for _, path := range keys {
		item, _ := d.deref(paths[path], 0, nil).(map[string]any)
		if item == nil {
			continue
		}
		shared := item["parameters"]
		var pathServer string
		if s := serverURLs(item["servers"]); len(s) > 0 {
			pathServer = s[0]
		}
		for _, method := range []string{"get", "post", "put", "patch", "delete"} {
			op, _ := item[method].(map[string]any)
			if op == nil {
				continue
			}
			if len(d.tools) >= maxOps {
				break
			}
			tool, ok := d.operation(method, path, op, shared)
			if !ok {
				continue
			}
			if s := serverURLs(op["servers"]); len(s) > 0 {
				tool.Server = s[0]
			} else if pathServer != "" {
				tool.Server = pathServer
			}
			base := tool.Name
			for i := 2; used[tool.Name]; i++ {
				tool.Name = toolName(base + "_" + strconv.Itoa(i))
			}
			used[tool.Name] = true
			d.tools = append(d.tools, tool)
		}
	}
	if len(d.tools) == 0 {
		return nil, fail("bad_spec", "the document describes no operations")
	}
	return d, nil
}

// serverURLs reads a servers list, filling in variable defaults.
func serverURLs(v any) []string {
	list, _ := v.([]any)
	var out []string
	for _, s := range list {
		m, _ := s.(map[string]any)
		u, _ := m["url"].(string)
		if u == "" {
			continue
		}
		vars, _ := m["variables"].(map[string]any)
		for name, def := range vars {
			dm, _ := def.(map[string]any)
			val := fmt.Sprint(dm["default"])
			u = strings.ReplaceAll(u, "{"+name+"}", val)
		}
		out = append(out, strings.TrimRight(u, "/"))
	}
	return out
}

// baseURL picks where calls go: the address people entered, else the
// document's first server, resolved against where the document came from.
func (d *apiDoc) baseURL(cfg Config) (string, error) {
	if cfg.URL != "" {
		return strings.TrimRight(cfg.URL, "/"), nil
	}
	if len(d.servers) == 0 {
		return "", fail("no_server", "the document names no server: enter the API address")
	}
	u, err := url.Parse(d.servers[0])
	if err == nil && u.IsAbs() {
		return d.servers[0], nil
	}
	if cfg.SpecURL != "" {
		if base, err := url.Parse(cfg.SpecURL); err == nil && u != nil {
			return strings.TrimRight(base.ResolveReference(u).String(), "/"), nil
		}
	}
	return "", fail("no_server", "the document's server address %q is relative: enter the API address", d.servers[0])
}

func (d *apiDoc) operation(method, path string, op map[string]any, shared any) (Tool, bool) {
	props := map[string]any{}
	var required []string
	var params []apiParam
	seen := map[string]int{}
	for _, list := range []any{shared, op["parameters"]} {
		items, _ := list.([]any)
		for _, it := range items {
			p, _ := d.deref(it, 0, nil).(map[string]any)
			name, _ := p["name"].(string)
			in, _ := p["in"].(string)
			if name == "" || (in != "path" && in != "query" && in != "header") {
				continue
			}
			if strings.EqualFold(name, "authorization") && in == "header" {
				continue // the connector's own auth covers it
			}
			req, _ := p["required"].(bool)
			if in == "path" {
				req = true
			}
			schema, _ := p["schema"].(map[string]any)
			if schema == nil {
				schema = firstContentSchema(p["content"])
			}
			if schema == nil {
				schema = map[string]any{"type": "string"}
			}
			schema = copyMap(schema)
			if desc, _ := p["description"].(string); desc != "" {
				schema["description"] = short(desc, 300)
			}
			ap := apiParam{Name: name, In: in, Required: req}
			if i, ok := seen[in+":"+name]; ok {
				params[i] = ap // operation level overrides path level
			} else {
				seen[in+":"+name] = len(params)
				params = append(params, ap)
			}
			props[name] = schema
		}
	}
	for _, p := range params {
		if p.Required {
			required = append(required, p.Name)
		}
	}
	bodyType := ""
	if rb, _ := d.deref(op["requestBody"], 0, nil).(map[string]any); rb != nil {
		content, _ := rb["content"].(map[string]any)
		for _, mt := range sortedKeys(content) {
			if mt == "application/json" || strings.HasSuffix(mt, "+json") || mt == "application/x-www-form-urlencoded" {
				if bodyType == "" || mt == "application/json" {
					bodyType = mt
				}
			}
		}
		rbRequired, _ := rb["required"].(bool)
		if bodyType == "" {
			if rbRequired {
				return Tool{}, false // file uploads and other bodies agents cannot build
			}
		} else {
			mtObj, _ := content[bodyType].(map[string]any)
			schema, _ := mtObj["schema"].(map[string]any)
			if schema == nil {
				schema = map[string]any{"type": "object"}
			}
			schema = copyMap(schema)
			if desc, _ := rb["description"].(string); desc != "" {
				schema["description"] = short(desc, 300)
			}
			props["body"] = schema
			if rbRequired {
				required = append(required, "body")
			}
		}
	}
	obj := map[string]any{"type": "object", "properties": props}
	if len(required) > 0 {
		obj["required"] = required
	}
	resolved := d.deref(obj, 0, nil)
	schemaJSON, _ := json.Marshal(resolved)
	if len(schemaJSON) > maxSchema {
		schemaJSON, _ = json.Marshal(d.derefDepth(obj, 3))
	}

	summary, _ := op["summary"].(string)
	desc, _ := op["description"].(string)
	opID, _ := op["operationId"].(string)
	text := strings.ToUpper(method) + " " + path
	if summary != "" {
		text += ". " + summary
	}
	if desc != "" && desc != summary {
		text += ". " + desc
	}
	name := opID
	if name == "" {
		name = method + "_" + strings.NewReplacer("{", "", "}", "", "/", "_", ".", "_").Replace(path)
	}
	title := summary
	if title == "" {
		title = opID
	}
	return Tool{
		Name:        toolName(name),
		Title:       short(title, 120),
		Description: short(text, descriptionN),
		Schema:      schemaJSON,
		ReadOnly:    method == "get",
		Method:      strings.ToUpper(method),
		Path:        path,
		Params:      params,
		Body:        bodyType,
	}, true
}

// stringKeys turns YAML maps with non-string keys (response codes such as
// 200) into string-keyed maps, so every part of the document marshals to JSON.
func stringKeys(v any) any {
	switch x := v.(type) {
	case map[string]any:
		for k, val := range x {
			x[k] = stringKeys(val)
		}
		return x
	case map[any]any:
		out := make(map[string]any, len(x))
		for k, val := range x {
			out[fmt.Sprint(k)] = stringKeys(val)
		}
		return out
	case []any:
		for i, val := range x {
			x[i] = stringKeys(val)
		}
		return x
	}
	return v
}

func firstContentSchema(v any) map[string]any {
	content, _ := v.(map[string]any)
	for _, k := range sortedKeys(content) {
		mt, _ := content[k].(map[string]any)
		if s, _ := mt["schema"].(map[string]any); s != nil {
			return s
		}
	}
	return nil
}

func sortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func copyMap(m map[string]any) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

func short(s string, n int) string {
	s = strings.TrimSpace(s)
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n-1]) + "…"
}

// Keys that only document a schema; models do not need them and some
// providers reject unknown ones.
var dropKeys = map[string]bool{"example": true, "examples": true, "xml": true, "externalDocs": true, "discriminator": true, "deprecated": true}

func (d *apiDoc) derefDepth(v any, max int) any { return d.walk(v, 0, nil, max) }

// deref inlines local $refs, cutting cycles and very deep nesting.
func (d *apiDoc) deref(v any, depth int, stack []string) any {
	return d.walk(v, depth, stack, schemaDepth)
}

func (d *apiDoc) walk(v any, depth int, stack []string, max int) any {
	switch x := v.(type) {
	case map[string]any:
		if ref, ok := x["$ref"].(string); ok {
			for _, s := range stack {
				if s == ref {
					return map[string]any{"type": "object", "description": "(nested " + refName(ref) + ")"}
				}
			}
			target := d.pointer(ref)
			if target == nil {
				return map[string]any{"type": "object"}
			}
			return d.walk(target, depth, append(stack, ref), max)
		}
		if depth > max {
			out := map[string]any{"type": "object"}
			if t, ok := x["type"]; ok {
				out["type"] = t
			}
			return out
		}
		out := make(map[string]any, len(x))
		for k, val := range x {
			if dropKeys[k] || strings.HasPrefix(k, "x-") {
				continue
			}
			out[k] = d.walk(val, depth+1, stack, max)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, val := range x {
			out[i] = d.walk(val, depth+1, stack, max)
		}
		return out
	}
	return v
}

func refName(ref string) string {
	if i := strings.LastIndex(ref, "/"); i >= 0 {
		return ref[i+1:]
	}
	return ref
}

// pointer follows a local JSON pointer such as #/components/schemas/Pet.
func (d *apiDoc) pointer(ref string) any {
	if !strings.HasPrefix(ref, "#/") {
		return nil // documents split across files are not followed
	}
	var cur any = d.root
	for _, part := range strings.Split(ref[2:], "/") {
		part = strings.NewReplacer("~1", "/", "~0", "~").Replace(part)
		if p, err := url.PathUnescape(part); err == nil {
			part = p
		}
		switch c := cur.(type) {
		case map[string]any:
			cur = c[part]
		case []any:
			i, err := strconv.Atoi(part)
			if err != nil || i < 0 || i >= len(c) {
				return nil
			}
			cur = c[i]
		default:
			return nil
		}
	}
	return cur
}

// callOperation sends one API call built from the model's arguments.
func (s *Service) callOperation(ctx context.Context, c *Connector, t Tool, raw json.RawMessage) (Output, error) {
	var args map[string]json.RawMessage
	if err := json.Unmarshal(raw, &args); err != nil {
		return Output{Text: "arguments must be a JSON object", IsError: true}, nil
	}
	server, path := t.Server, t.Path
	base := c.Config.URL
	if base == "" {
		base = server
	}
	if base == "" || !strings.Contains(base, "://") {
		doc, err := parseOpenAPI([]byte(c.spec))
		if err != nil {
			return Output{}, err
		}
		cfg := c.Config
		if server != "" {
			doc.servers = append([]string{server}, doc.servers...)
		}
		if base, err = doc.baseURL(cfg); err != nil {
			return Output{}, err
		}
	}
	query := url.Values{}
	headers := map[string]string{}
	for _, p := range t.Params {
		v, ok := args[p.Name]
		if !ok || string(v) == "null" {
			if p.Required {
				return Output{Text: "missing argument " + p.Name, IsError: true}, nil
			}
			continue
		}
		switch p.In {
		case "path":
			path = strings.ReplaceAll(path, "{"+p.Name+"}", url.PathEscape(scalar(v)))
		case "query":
			var list []json.RawMessage
			if json.Unmarshal(v, &list) == nil {
				for _, item := range list {
					query.Add(p.Name, scalar(item))
				}
			} else {
				query.Set(p.Name, scalar(v))
			}
		case "header":
			headers[p.Name] = scalar(v)
		}
	}
	target := strings.TrimRight(base, "/") + path
	if enc := query.Encode(); enc != "" {
		if strings.Contains(target, "?") {
			target += "&" + enc
		} else {
			target += "?" + enc
		}
	}
	var body []byte
	if b, ok := args["body"]; ok && t.Body != "" && string(b) != "null" {
		if t.Body == "application/x-www-form-urlencoded" {
			var m map[string]json.RawMessage
			if err := json.Unmarshal(b, &m); err != nil {
				return Output{Text: "body must be an object of form fields", IsError: true}, nil
			}
			form := url.Values{}
			for k, v := range m {
				form.Set(k, scalar(v))
			}
			body = []byte(form.Encode())
		} else {
			body = b
		}
	}
	var req *http.Request
	var err error
	if body != nil {
		req, err = http.NewRequestWithContext(ctx, t.Method, target, bytes.NewReader(body))
	} else {
		req, err = http.NewRequestWithContext(ctx, t.Method, target, nil)
	}
	if err != nil {
		return Output{Text: "could not build the request: " + err.Error(), IsError: true}, nil
	}
	if body != nil {
		req.Header.Set("Content-Type", t.Body)
	}
	req.Header.Set("Accept", "application/json, */*;q=0.5")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	c.authorize(req)
	status, _, respBody, err := s.doFor(c, req)
	if err != nil {
		return Output{}, err
	}
	text := strings.TrimSpace(string(respBody))
	if text == "" {
		text = http.StatusText(status)
	}
	return Output{Text: fmt.Sprintf("HTTP %d\n%s", status, text), IsError: status >= 400}, nil
}

// scalar turns a JSON value into the text that goes into a URL or header.
func scalar(v json.RawMessage) string {
	var s string
	if json.Unmarshal(v, &s) == nil {
		return s
	}
	return strings.TrimSpace(string(v))
}
