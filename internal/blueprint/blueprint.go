// Package blueprint turns an assistant or a flow into a portable file and
// back. A blueprint carries settings, never secrets: provider keys,
// libraries and connectors are named, not included, and on import are
// matched to what the receiving orbit has.
package blueprint

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"go.yaml.in/yaml/v3"
)

// Format is the version written in every blueprint.
const Format = "blueprint/1"

// Blueprint is the file.
type Blueprint struct {
	Format      string `yaml:"mercury" json:"mercury"`
	Kind        string `yaml:"kind" json:"kind"` // assistant | flow | chat_flow
	Name        string `yaml:"name" json:"name"`
	Description string `yaml:"description,omitempty" json:"description,omitempty"`
	// Tags are the names of the app's tags; on import they are matched to the
	// receiving orbit's tags by name, and made when missing.
	Tags []string `yaml:"tags,omitempty" json:"tags,omitempty"`
	// Needs are what the app uses from its orbit.
	Needs Needs `yaml:"needs,omitempty" json:"needs,omitempty"`
	// Config is an assistant's settings; Graph is a flow's steps.
	Config any `yaml:"config,omitempty" json:"config,omitempty"`
	Graph  any `yaml:"graph,omitempty" json:"graph,omitempty"`
	Site   any `yaml:"site,omitempty" json:"site,omitempty"`
}

// Needs lists the things an app refers to.
type Needs struct {
	Providers  []Ref `yaml:"providers,omitempty" json:"providers,omitempty"`
	Libraries  []Ref `yaml:"libraries,omitempty" json:"libraries,omitempty"`
	Connectors []Ref `yaml:"connectors,omitempty" json:"connectors,omitempty"`
	// Skills are an agent's skills, matched by name.
	Skills []Ref `yaml:"skills,omitempty" json:"skills,omitempty"`
	// Files are the names of the files attached to an agent. The files
	// themselves never travel in a blueprint (they may be large or private);
	// on import each one is reported so the person can attach it again.
	Files []Ref `yaml:"files,omitempty" json:"files,omitempty"`
}

// Ref names one thing the app needs: Ref is how the blueprint refers to it.
type Ref struct {
	Ref  string `yaml:"ref" json:"ref"`
	Kind string `yaml:"kind,omitempty" json:"kind,omitempty"`
	Name string `yaml:"name" json:"name"`
}

// Item is something an orbit has: a provider key, a library, a connector.
type Item struct {
	ID, Kind, Name string
}

// Orbit is what an orbit has, for exporting and importing.
type Orbit struct {
	Providers, Libraries, Connectors, Skills []Item
	// AppFiles names the files attached to the app being exported (an agent's
	// files); an export lists them under needs.files and does not include them.
	AppFiles []string
}

const (
	provider  = "provider"
	library   = "library"
	connector = "connector"
	skill     = "skill"
)

// field says what an id-holding key refers to.
func field(key string) string {
	switch key {
	case "credential_id", "fallback_credential_id":
		return provider
	case "libraries":
		return library
	case "skills":
		return skill
	case "connector":
		return connector
	}
	return ""
}

// rewrite replaces every reference in v, a decoded JSON value, with
// fn(what, id); an empty result removes the reference from lists.
func rewrite(v any, fn func(what, id string) string) any {
	switch x := v.(type) {
	case map[string]any:
		for k, val := range x {
			what := field(k)
			switch {
			case what == library || what == skill:
				if list, ok := val.([]any); ok {
					out := []any{}
					for _, item := range list {
						if id, ok := item.(string); ok {
							if id = fn(what, id); id != "" {
								out = append(out, id)
							}
						}
					}
					x[k] = out
					continue
				}
			case what != "":
				if id, ok := val.(string); ok {
					if id != "" {
						x[k] = fn(what, id)
					}
					continue
				}
			}
			x[k] = rewrite(val, fn)
		}
		// A tool picked from a connector that the orbit lacks goes away.
		if c, ok := x["connector"]; ok && c == "" {
			if _, isTool := x["tools"]; isTool {
				return nil
			}
		}
		return x
	case []any:
		out := x[:0]
		for _, item := range x {
			if item = rewrite(item, fn); item != nil {
				out = append(out, item)
			}
		}
		return out
	}
	return v
}

// Export writes the blueprint of an app. raw is the assistant's config or
// the flow's graph as JSON; site the page settings, or nil.
func Export(kind, name, description string, raw json.RawMessage, site any, o Orbit) ([]byte, error) {
	return ExportTagged(kind, name, description, nil, raw, site, o)
}

// ExportTagged is Export with the names of the app's tags.
func ExportTagged(kind, name, description string, tags []string, raw json.RawMessage, site any, o Orbit) ([]byte, error) {
	var body any
	if err := json.Unmarshal(raw, &body); err != nil {
		return nil, err
	}
	if site != nil {
		// The page settings keep their JSON names (follow_ups, read_aloud).
		js, err := json.Marshal(site)
		if err != nil {
			return nil, err
		}
		site = nil
		if err := json.Unmarshal(js, &site); err != nil {
			return nil, err
		}
	}
	b := &Blueprint{Format: Format, Kind: kind, Name: name, Description: description, Tags: tags, Site: site}
	index := map[string]map[string]Item{provider: byID(o.Providers), library: byID(o.Libraries), connector: byID(o.Connectors), skill: byID(o.Skills)}
	refs := map[string]string{}
	toRef := func(what, id string) string {
		key := what + ":" + id
		if r, ok := refs[key]; ok {
			return r
		}
		item, ok := index[what][id]
		if !ok {
			return "" // points at something deleted
		}
		list := map[string]*[]Ref{provider: &b.Needs.Providers, library: &b.Needs.Libraries, connector: &b.Needs.Connectors, skill: &b.Needs.Skills}[what]
		r := fmt.Sprintf("%s-%d", what, len(*list)+1)
		*list = append(*list, Ref{Ref: r, Kind: item.Kind, Name: item.Name})
		refs[key] = r
		return r
	}
	body = rewrite(body, toRef)
	// The page's speech models name providers too.
	b.Site = rewrite(b.Site, toRef)
	// Nothing secret leaves with the file, whatever the settings held.
	body, b.Site = Scrub(body), Scrub(b.Site)
	for i, name := range o.AppFiles {
		b.Needs.Files = append(b.Needs.Files, Ref{Ref: fmt.Sprintf("file-%d", i+1), Name: name})
	}
	if kind == "assistant" {
		b.Config = body
	} else {
		b.Graph = body
	}
	var out strings.Builder
	out.WriteString("# Mercury blueprint. Keys and documents are not included: on import,\n")
	out.WriteString("# providers, libraries and connectors are matched by kind and name.\n")
	enc := yaml.NewEncoder(&out)
	enc.SetIndent(2)
	if err := enc.Encode(b); err != nil {
		return nil, err
	}
	return []byte(out.String()), nil
}

func byID(items []Item) map[string]Item {
	m := make(map[string]Item, len(items))
	for _, it := range items {
		m[it.ID] = it
	}
	return m
}

// Warning is something the import could not match.
type Warning struct {
	What string `json:"what"` // provider | library | connector | skill | file
	Name string `json:"name"`
	Kind string `json:"kind,omitempty"`
	// MatchedName is set when another item of the same kind was used instead.
	MatchedName string `json:"matched_name,omitempty"`
	// What "site" is about the page settings: Name "voice" means the speech
	// models were left out, "settings" that they could not be saved (Message
	// says why).
	Message string `json:"message,omitempty"`
}

// ErrFormat means the file is not a Mercury blueprint.
var ErrFormat = errors.New("not a Mercury blueprint")

// Parsed is a blueprint ready to create an app from.
type Parsed struct {
	Kind, Name, Description string
	// Tags are the tag names the file carried.
	Tags []string
	// Body is the assistant's config or the flow's graph with references
	// pointing at this orbit's items.
	Body     json.RawMessage
	Site     json.RawMessage
	Warnings []Warning
}

// Import reads a blueprint (YAML or JSON) and matches its needs to o.
func Import(data []byte, o Orbit) (*Parsed, error) {
	var b Blueprint
	if err := yaml.Unmarshal(data, &b); err != nil {
		return nil, ErrFormat
	}
	if b.Format != Format {
		return nil, ErrFormat
	}
	switch b.Kind {
	case "assistant":
		if b.Config == nil {
			return nil, ErrFormat
		}
	case "flow", "chat_flow":
		if b.Graph == nil {
			return nil, ErrFormat
		}
	default:
		return nil, ErrFormat
	}
	p := &Parsed{Kind: b.Kind, Name: strings.TrimSpace(b.Name), Description: b.Description, Tags: b.Tags}
	match := map[string]string{}
	pick := func(what string, refs []Ref, have []Item) {
		for _, r := range refs {
			var exact, sameKind *Item
			for i := range have {
				it := &have[i]
				if r.Kind != "" && it.Kind != r.Kind && what != library {
					continue
				}
				if strings.EqualFold(it.Name, r.Name) {
					exact = it
					break
				}
				if sameKind == nil && what == provider {
					sameKind = it
				}
			}
			switch {
			case exact != nil:
				match[what+":"+r.Ref] = exact.ID
			case sameKind != nil:
				match[what+":"+r.Ref] = sameKind.ID
				p.Warnings = append(p.Warnings, Warning{What: what, Name: r.Name, Kind: r.Kind, MatchedName: sameKind.Name})
			default:
				p.Warnings = append(p.Warnings, Warning{What: what, Name: r.Name, Kind: r.Kind})
			}
		}
	}
	pick(provider, b.Needs.Providers, o.Providers)
	pick(library, b.Needs.Libraries, o.Libraries)
	pick(connector, b.Needs.Connectors, o.Connectors)
	pick(skill, b.Needs.Skills, o.Skills)
	// Files never travel: each one is a note to attach it again.
	for _, f := range b.Needs.Files {
		p.Warnings = append(p.Warnings, Warning{What: "file", Name: f.Name})
	}
	body := b.Config
	if body == nil {
		body = b.Graph
	}
	body = rewrite(jsonable(body), func(what, ref string) string { return match[what+":"+ref] })
	var err error
	if p.Body, err = json.Marshal(body); err != nil {
		return nil, ErrFormat
	}
	if b.Site != nil {
		site := rewrite(jsonable(b.Site), func(what, ref string) string { return match[what+":"+ref] })
		dropped := false
		if m, ok := site.(map[string]any); ok {
			// A speech model whose provider is missing is dropped alone; the
			// rest of the page settings stay. The missing provider is already
			// among the warnings.
			if voice, ok := m["voice"].(map[string]any); ok {
				for _, k := range []string{"tts", "stt"} {
					if a, ok := voice[k].(map[string]any); ok {
						if id, _ := a["credential_id"].(string); id == "" {
							voice[k] = nil
							dropped = true
						}
					}
				}
			}
		}
		if dropped {
			p.Warnings = append(p.Warnings, Warning{What: "site", Name: "voice"})
		}
		p.Site, _ = json.Marshal(site)
	}
	return p, nil
}

// jsonable turns YAML's map[any]any, if any slipped in, into JSON shapes.
func jsonable(v any) any {
	switch x := v.(type) {
	case map[string]any:
		for k, val := range x {
			x[k] = jsonable(val)
		}
		return x
	case map[any]any:
		m := make(map[string]any, len(x))
		for k, val := range x {
			m[fmt.Sprint(k)] = jsonable(val)
		}
		return m
	case []any:
		for i := range x {
			x[i] = jsonable(x[i])
		}
	}
	return v
}
