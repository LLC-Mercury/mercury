package blueprint

// The template gallery: blueprints with a card (title, category, what they
// need) that ship inside the binary or come from a remote catalog. A template
// file is a blueprint plus a top-level `gallery:` section; everything else is
// exactly what Export writes, so a template is imported by the same code.
//
// Two conveniences keep the files short and readable:
//   - any value written as {ru: ..., en: ...} (both keys, nothing else) is
//     replaced by the text of the language the template is used in;
//   - a flow graph may leave out node positions and edge ids; Render lays the
//     nodes out left to right.

import (
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"

	"mercury/internal/varspec"
)

//go:embed templates/*.yaml
var builtinFS embed.FS

// Size caps of a template file.
const (
	MaxTemplateBytes = 512 << 10
	MaxIndexBytes    = 1 << 20
)

// Categories of the gallery.
var Categories = []string{"support", "sales", "hr", "documents", "content", "automation", "data"}

// Needs a template can list in its card.
var needKinds = map[string]bool{"chat_model": true, "embedding_model": true, "knowledge_base": true, "connector": true}

// Text is a string in two languages; Russian is the fallback of English.
type Text struct {
	RU string `yaml:"ru" json:"ru"`
	EN string `yaml:"en" json:"en"`
}

// For returns the text in lang ("ru" or "en").
func (t Text) For(lang string) string {
	if lang == "en" && strings.TrimSpace(t.EN) != "" {
		return t.EN
	}
	if strings.TrimSpace(t.RU) != "" {
		return t.RU
	}
	return t.EN
}

// Both fills the missing language from the other one, for the card.
func (t Text) Both() Text {
	if strings.TrimSpace(t.EN) == "" {
		t.EN = t.RU
	}
	if strings.TrimSpace(t.RU) == "" {
		t.RU = t.EN
	}
	return t
}

// Tag is a card's label in two languages. A file may write a tag as plain text
// (kept for the language it is written in) or as {ru: ..., en: ...}.
type Tag Text

// UnmarshalYAML reads a plain string or a ru/en pair.
func (t *Tag) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind == yaml.ScalarNode {
		var s string
		if err := n.Decode(&s); err != nil {
			return err
		}
		*t = Tag{RU: s}
		if !hasCyrillic(s) {
			t.EN = s // a Latin label (csv, faq) reads the same in both
		}
		return nil
	}
	var x Text
	if err := n.Decode(&x); err != nil {
		return err
	}
	*t = Tag(x)
	return nil
}

func hasCyrillic(s string) bool {
	for _, r := range s {
		if r >= 0x400 && r <= 0x52F {
			return true
		}
	}
	return false
}

// For returns the tag in lang, or "" when it has none in that language:
// the card then leaves it out instead of showing another language.
func (t Tag) For(lang string) string {
	if lang == "en" {
		return strings.TrimSpace(t.EN)
	}
	if s := strings.TrimSpace(t.RU); s != "" {
		return s
	}
	return strings.TrimSpace(t.EN)
}

// Setup is something the person must still do after the template is used and
// that no import can do for them (a trigger, a recipient, a document).
type Setup struct {
	Code string `yaml:"code" json:"code"`
	Text Text   `yaml:"text" json:"text"`
}

// LibrarySpec describes the knowledge base a template can create for itself.
type LibrarySpec struct {
	Name Text `yaml:"name" json:"name"`
	// Mode is plain, parent_child or qa.
	Mode string `yaml:"mode" json:"mode"`
}

// Gallery is the card of a template.
type Gallery struct {
	ID          string       `yaml:"id" json:"id"`
	Category    string       `yaml:"category" json:"category"`
	Title       Text         `yaml:"title" json:"title"`
	Description Text         `yaml:"description" json:"description"`
	Tags        []Tag        `yaml:"tags,omitempty" json:"tags"`
	Needs       []string     `yaml:"needs,omitempty" json:"needs"`
	Setup       []Setup      `yaml:"setup,omitempty" json:"setup,omitempty"`
	Library     *LibrarySpec `yaml:"library,omitempty" json:"library,omitempty"`
	// Inputs are asked for when the template is used. Each value replaces
	// [[name]] wherever it is written in the template's text.
	Inputs []varspec.Spec `yaml:"inputs,omitempty" json:"inputs,omitempty"`
}

// Author is who published a template of the catalog.
type Author struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// Template is a parsed template file.
type Template struct {
	Gallery
	// Kind is assistant, flow or chat_flow.
	Kind string `json:"kind"`
	// AppKind is what kind of assistant an assistant template makes: "agent",
	// "completion" (a text generator) or empty for an ordinary assistant.
	AppKind string `json:"app_kind,omitempty"`
	// Source is builtin, remote or user.
	Source string `json:"source"`
	// Scope is builtin, remote, orbit (published in one orbit) or instance
	// (published for every orbit of the server).
	Scope string `json:"scope"`
	// The rest is set for the templates people publish.
	Icon      string     `json:"icon,omitempty"`
	Version   int        `json:"version,omitempty"`
	Author    *Author    `json:"author,omitempty"`
	CreatedAt *time.Time `json:"created_at,omitempty"`
	UpdatedAt *time.Time `json:"updated_at,omitempty"`
	// Mine is set by the server: the signed-in person published it.
	Mine bool `json:"mine,omitempty"`
	// CanDelete is set by the server: the signed-in person may delete it.
	CanDelete bool `json:"can_delete,omitempty"`

	// OrbitID and AuthorID are who the template belongs to; not sent to clients.
	OrbitID  string `json:"-"`
	AuthorID string `json:"-"`

	doc map[string]any // the file without the gallery section
}

// Wants reports whether the card lists a need.
func (t *Template) Wants(need string) bool {
	for _, n := range t.Needs {
		if n == need {
			return true
		}
	}
	return false
}

var idRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,47}$`)

// ErrTemplate wraps a template that is not valid.
var ErrTemplate = errors.New("invalid template")

func bad(format string, a ...any) error {
	return fmt.Errorf("%w: %s", ErrTemplate, fmt.Sprintf(format, a...))
}

// ParseTemplate reads and checks a template file. It does not look at the
// graph's steps: the caller (which knows the flow checker) does.
func ParseTemplate(data []byte, source string) (*Template, error) {
	if len(data) > MaxTemplateBytes {
		return nil, bad("a template is at most 512 KB")
	}
	var doc map[string]any
	if err := yaml.Unmarshal(data, &doc); err != nil || doc == nil {
		return nil, bad("not YAML")
	}
	doc = jsonable(doc).(map[string]any)
	t := &Template{Source: source, Scope: source}
	rawGallery, ok := doc["gallery"]
	if !ok {
		return nil, bad("no gallery section")
	}
	gb, err := yaml.Marshal(rawGallery)
	if err != nil || yaml.Unmarshal(gb, &t.Gallery) != nil {
		return nil, bad("the gallery section is broken")
	}
	delete(doc, "gallery")
	t.doc = doc
	t.Kind, _ = doc["kind"].(string)
	t.AppKind = appKindOf(doc)
	g := &t.Gallery
	switch {
	case !idRe.MatchString(g.ID):
		return nil, bad("the id is lowercase letters, digits and dashes")
	case !contains(Categories, g.Category):
		return nil, bad("unknown category %q", g.Category)
	case strings.TrimSpace(g.Title.RU+g.Title.EN) == "" || utf8.RuneCountInString(g.Title.RU) > 80 || utf8.RuneCountInString(g.Title.EN) > 80:
		return nil, bad("the title is required, up to 80 characters")
	case strings.TrimSpace(g.Description.RU+g.Description.EN) == "" || utf8.RuneCountInString(g.Description.RU) > 400 || utf8.RuneCountInString(g.Description.EN) > 400:
		return nil, bad("the description is required, up to 400 characters")
	case len(g.Tags) > 8 || len(g.Needs) > 6 || len(g.Setup) > 8:
		return nil, bad("too many tags, needs or setup notes")
	}
	g.Title, g.Description = g.Title.Both(), g.Description.Both()
	if g.Tags == nil {
		g.Tags = []Tag{}
	}
	for i := range g.Tags {
		// A tag with no Russian side reads the same in the Russian page.
		if strings.TrimSpace(g.Tags[i].RU) == "" {
			g.Tags[i].RU = g.Tags[i].EN
		}
	}
	if g.Needs == nil {
		g.Needs = []string{}
	}
	for _, n := range g.Needs {
		if !needKinds[n] {
			return nil, bad("unknown need %q", n)
		}
	}
	for i := range g.Setup {
		g.Setup[i].Text = g.Setup[i].Text.Both()
		if g.Setup[i].Code == "" || strings.TrimSpace(g.Setup[i].Text.RU) == "" {
			return nil, bad("a setup note needs a code and a text")
		}
	}
	if g.Library != nil {
		switch g.Library.Mode {
		case "", "plain", "parent_child", "qa":
		default:
			return nil, bad("unknown library mode %q", g.Library.Mode)
		}
		g.Library.Name = g.Library.Name.Both()
		if strings.TrimSpace(g.Library.Name.RU) == "" {
			return nil, bad("the library needs a name")
		}
	}
	switch t.Kind {
	case "assistant", "flow", "chat_flow":
	default:
		return nil, bad("kind is assistant, flow or chat_flow")
	}
	if g.Inputs != nil {
		in, err := varspec.Clean(g.Inputs)
		if err != nil {
			return nil, bad("the inputs: %v", err)
		}
		g.Inputs = in
	}
	// The blueprint itself must import.
	text, err := t.Render("ru")
	if err != nil {
		return nil, bad("%v", err)
	}
	if _, err := Import(text, Orbit{}); err != nil {
		return nil, bad("the blueprint does not import")
	}
	return t, nil
}

// appKindOf reads the kind of assistant a blueprint document makes.
func appKindOf(doc map[string]any) string {
	cfg, _ := doc["config"].(map[string]any)
	k, _ := cfg["kind"].(string)
	return k
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// Render writes the template as a plain blueprint in lang, ready for Import.
func (t *Template) Render(lang string) ([]byte, error) { return t.RenderWith(lang, nil) }

// RenderWith is Render with the template's inputs put in: [[name]] becomes
// the value for name.
func (t *Template) RenderWith(lang string, values map[string]string) ([]byte, error) {
	doc, err := clone(t.doc)
	if err != nil {
		return nil, err
	}
	doc = pickLang(doc, lang).(map[string]any)
	if len(values) > 0 {
		doc = fill(doc, values).(map[string]any)
	}
	if g, ok := doc["graph"].(map[string]any); ok {
		layout(g)
	}
	return yaml.Marshal(doc)
}

// clone copies a decoded YAML document.
func clone(doc map[string]any) (map[string]any, error) {
	b, err := yaml.Marshal(doc)
	if err != nil {
		return nil, err
	}
	var out map[string]any
	if err := yaml.Unmarshal(b, &out); err != nil {
		return nil, err
	}
	return jsonable(out).(map[string]any), nil
}

// fill replaces [[name]] in every string of v.
func fill(v any, values map[string]string) any {
	switch x := v.(type) {
	case map[string]any:
		for k, val := range x {
			x[k] = fill(val, values)
		}
	case []any:
		for i := range x {
			x[i] = fill(x[i], values)
		}
	case string:
		if strings.Contains(x, "[[") {
			for name, val := range values {
				x = strings.ReplaceAll(x, "[["+name+"]]", val)
			}
		}
		return x
	}
	return v
}

// pickLang replaces {ru, en} pairs with the text for lang.
func pickLang(v any, lang string) any {
	switch x := v.(type) {
	case map[string]any:
		if len(x) == 2 {
			ru, ok1 := x["ru"].(string)
			en, ok2 := x["en"].(string)
			if ok1 && ok2 {
				return Text{RU: ru, EN: en}.For(lang)
			}
		}
		for k, val := range x {
			x[k] = pickLang(val, lang)
		}
		return x
	case []any:
		for i := range x {
			x[i] = pickLang(x[i], lang)
		}
	}
	return v
}

// ---- layout ----

const (
	nodeW   = 248.0
	loopPad = 28.0
)

// layout gives nodes without a position a place, left to right by their
// longest path from the start, and edges without an id one. It follows the
// console's own "arrange" command.
func layout(g map[string]any) {
	nodes, _ := g["nodes"].([]any)
	edges, _ := g["edges"].([]any)
	type n struct {
		m      map[string]any
		id     string
		parent string
		typ    string
		w, h   float64
	}
	var list []*n
	for _, raw := range nodes {
		m, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		id, _ := m["id"].(string)
		parent, _ := m["parent"].(string)
		typ, _ := m["type"].(string)
		if _, ok := m["data"]; !ok {
			m["data"] = map[string]any{}
		}
		list = append(list, &n{m: m, id: id, parent: parent, typ: typ, w: nodeW})
	}
	for i, raw := range edges {
		if m, ok := raw.(map[string]any); ok {
			if id, _ := m["id"].(string); id == "" {
				m["id"] = fmt.Sprintf("e%d", i+1)
			}
		}
	}
	handles := func(x *n) int {
		data, _ := x.m["data"].(map[string]any)
		switch x.typ {
		case "if_else":
			c, _ := data["cases"].([]any)
			return len(c) + 1
		case "classifier":
			c, _ := data["classes"].([]any)
			return len(c)
		}
		return 1
	}
	var scope func(parent string, ox, oy float64) (w, h float64)
	scope = func(parent string, ox, oy float64) (float64, float64) {
		var members []*n
		for _, x := range list {
			if x.parent == parent {
				members = append(members, x)
			}
		}
		if len(members) == 0 {
			return 0, 0
		}
		for _, m := range members {
			m.h = 96 + float64(max(0, handles(m)-1))*22
			if m.typ == "loop" {
				iw, ih := scope(m.id, loopPad, loopPad+36)
				m.w, m.h = max(iw+loopPad*2, 320), max(ih+loopPad*2+36, 200)
				m.m["size"] = map[string]any{"w": m.w, "h": m.h}
			}
		}
		in := map[string]bool{}
		for _, m := range members {
			in[m.id] = true
		}
		layer := map[string]int{}
		indeg := map[string]int{}
		var inner [][2]string
		for _, raw := range edges {
			e, _ := raw.(map[string]any)
			s, _ := e["source"].(string)
			t, _ := e["target"].(string)
			if in[s] && in[t] {
				inner = append(inner, [2]string{s, t})
				indeg[t]++
			}
		}
		var queue []string
		for _, m := range members {
			if indeg[m.id] == 0 {
				queue = append(queue, m.id)
			}
		}
		for len(queue) > 0 {
			id := queue[0]
			queue = queue[1:]
			for _, e := range inner {
				if e[0] == id {
					layer[e[1]] = max(layer[e[1]], layer[id]+1)
					if indeg[e[1]]--; indeg[e[1]] == 0 {
						queue = append(queue, e[1])
					}
				}
			}
		}
		var cols [][]*n
		for _, m := range members {
			l := layer[m.id]
			for len(cols) <= l {
				cols = append(cols, nil)
			}
			cols[l] = append(cols[l], m)
		}
		x, maxH := ox, 0.0
		for _, col := range cols {
			y, colW := oy, nodeW
			for _, m := range col {
				m.m["position"] = map[string]any{"x": x, "y": y}
				colW = max(colW, m.w)
				y += m.h + 40
			}
			maxH = max(maxH, y-oy-40)
			x += colW + 72
		}
		return x - ox - 72, maxH
	}
	scope("", 0, 0)
	for _, x := range list {
		if _, ok := x.m["position"]; !ok {
			x.m["position"] = map[string]any{"x": 0, "y": 0}
		}
	}
}

// ---- preview ----

// Step is one step of a flow in a preview.
type Step struct {
	ID    string `json:"id"`
	Type  string `json:"type"`
	Title string `json:"title"`
	// Parent is the loop a step sits in.
	Parent string `json:"parent,omitempty"`
}

// Field is a question a flow asks when it starts.
type Field struct {
	Name     string `json:"name"`
	Label    string `json:"label"`
	Type     string `json:"type"`
	Required bool   `json:"required"`
}

// Preview is what the gallery shows before a template is used.
type Preview struct {
	Steps  []Step  `json:"steps,omitempty"`
	Inputs []Field `json:"inputs,omitempty"`
	// Settings are an assistant's main options.
	Settings map[string]any `json:"settings,omitempty"`
}

// Preview describes the template's body in lang.
func (t *Template) Preview(lang string) (*Preview, error) {
	doc, err := clone(t.doc)
	if err != nil {
		return nil, err
	}
	doc = pickLang(doc, lang).(map[string]any)
	p := &Preview{}
	if cfg, ok := doc["config"].(map[string]any); ok {
		s := map[string]any{}
		for _, k := range []string{"prompt", "greeting", "history_tokens"} {
			if v, ok := cfg[k]; ok {
				s[k] = v
			}
		}
		// What kind of assistant it is, and what only that kind has.
		if k, _ := cfg["kind"].(string); k != "" {
			s["kind"] = k
		}
		if c, ok := cfg["completion"].(map[string]any); ok {
			if mv, _ := c["main_variable"].(string); mv != "" {
				s["main_variable"] = mv
			}
		}
		if vars, ok := cfg["variables"].([]any); ok {
			var names []string
			for _, v := range vars {
				if m, ok := v.(map[string]any); ok {
					if n, _ := m["name"].(string); n != "" {
						names = append(names, n)
					}
				}
			}
			if len(names) > 0 {
				s["fields"] = names
			}
		}
		if k, ok := cfg["knowledge"].(map[string]any); ok {
			s["strict"] = k["strict"] == true
			s["top_k"] = k["top_k"]
		}
		if a, ok := cfg["agent"].(map[string]any); ok {
			if st, _ := a["strategy"].(string); st != "" {
				s["strategy"] = st
			}
			if sk, ok := a["skills"].([]any); ok && len(sk) > 0 {
				s["skills"] = len(sk)
			}
			var tools []string
			if refs, ok := a["tools"].([]any); ok {
				for _, r := range refs {
					if m, ok := r.(map[string]any); ok {
						if names, ok := m["tools"].([]any); ok {
							for _, n := range names {
								tools = append(tools, fmt.Sprint(n))
							}
						}
					}
				}
			}
			if len(tools) > 0 {
				s["tools"] = tools
			}
		}
		if site, ok := doc["site"].(map[string]any); ok {
			s["starters"] = site["starters"]
		}
		p.Settings = s
		return p, nil
	}
	g, _ := doc["graph"].(map[string]any)
	nodes, _ := g["nodes"].([]any)
	for _, raw := range nodes {
		m, _ := raw.(map[string]any)
		id, _ := m["id"].(string)
		typ, _ := m["type"].(string)
		title, _ := m["title"].(string)
		parent, _ := m["parent"].(string)
		p.Steps = append(p.Steps, Step{ID: id, Type: typ, Title: title, Parent: parent})
		if typ == "start" {
			data, _ := m["data"].(map[string]any)
			ins, _ := data["inputs"].([]any)
			for _, in := range ins {
				f, _ := in.(map[string]any)
				name, _ := f["name"].(string)
				label, _ := f["label"].(string)
				ft, _ := f["type"].(string)
				p.Inputs = append(p.Inputs, Field{Name: name, Label: label, Type: ft, Required: f["required"] == true})
			}
		}
	}
	return p, nil
}

// ---- built-in templates ----

// Builtin returns the templates shipped in the binary, in file order. A file
// that does not parse is reported, not skipped silently: tests fail on it.
func Builtin() ([]*Template, error) {
	files, err := fs.Glob(builtinFS, "templates/*.yaml")
	if err != nil {
		return nil, err
	}
	sort.Strings(files)
	var out []*Template
	seen := map[string]bool{}
	for _, f := range files {
		data, err := builtinFS.ReadFile(f)
		if err != nil {
			return nil, err
		}
		t, err := ParseTemplate(data, "builtin")
		if err != nil {
			return nil, fmt.Errorf("%s: %w", f, err)
		}
		if seen[t.ID] {
			return nil, fmt.Errorf("%s: id %s is used twice", f, t.ID)
		}
		seen[t.ID] = true
		out = append(out, t)
	}
	return out, nil
}

// ---- filling a body in ----

// FillModels sets the model of every step and of the assistant itself: a
// settings object that has a credential_id gets the given credential and
// model. A blank credential leaves the body as it is.
func FillModels(body json.RawMessage, credentialID, model string) (json.RawMessage, error) {
	if credentialID == "" {
		return body, nil
	}
	var v any
	if err := json.Unmarshal(body, &v); err != nil {
		return nil, err
	}
	var walk func(v any)
	walk = func(v any) {
		switch x := v.(type) {
		case map[string]any:
			if _, ok := x["credential_id"]; ok {
				x["credential_id"] = credentialID
				x["model"] = model
			}
			for _, val := range x {
				walk(val)
			}
		case []any:
			for _, val := range x {
				walk(val)
			}
		}
	}
	walk(v)
	return json.Marshal(v)
}

// BindLibraries puts library ids into every empty libraries list.
func BindLibraries(body json.RawMessage, ids []string) (json.RawMessage, error) {
	var v any
	if err := json.Unmarshal(body, &v); err != nil {
		return nil, err
	}
	var walk func(v any)
	walk = func(v any) {
		switch x := v.(type) {
		case map[string]any:
			if list, ok := x["libraries"].([]any); ok && len(list) == 0 {
				bound := make([]any, len(ids))
				for i, id := range ids {
					bound[i] = id
				}
				x["libraries"] = bound
			}
			for _, val := range x {
				walk(val)
			}
		case []any:
			for _, val := range x {
				walk(val)
			}
		}
	}
	walk(v)
	return json.Marshal(v)
}

// File writes the template as a template file: the blueprint plus its
// gallery section, in the language-neutral form (ru/en pairs stay pairs). It
// reads back with ParseTemplate; this is what a person shares to publish a
// template outside the server.
func (t *Template) File() ([]byte, error) {
	doc, err := clone(t.doc)
	if err != nil {
		return nil, err
	}
	doc["gallery"] = t.Gallery
	return yaml.Marshal(doc)
}
