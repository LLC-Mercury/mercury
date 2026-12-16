// Package marketplace is the catalog of things an orbit can install in one
// click: WASM plugins, MCP servers, OpenAPI connectors, templates and bundles
// of these. The catalog is a versioned JSON index. One index ships in the
// binary; an operator may add more (MERCURY_MARKETPLACE_INDEXES), fetched
// through the egress client. The format is described in docs/marketplace.md.
package marketplace

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"unicode/utf8"

	"mercury/internal/blueprint"
)

// IndexVersion is the only format version this server reads.
const IndexVersion = 1

// Kinds of entries.
const (
	KindPlugin   = "plugin"
	KindMCP      = "mcp"
	KindOpenAPI  = "openapi"
	KindTemplate = "template"
	KindBundle   = "bundle"
)

// Kinds lists every kind, in the order the UI offers them.
var Kinds = []string{KindPlugin, KindMCP, KindOpenAPI, KindTemplate, KindBundle}

// Limits of an index.
const (
	MaxIndexBytes = 1 << 20
	MaxEntries    = 500
	// MaxPluginBytes mirrors the connector's cap on a .wasm file.
	MaxPluginBytes = 20 << 20
	maxBundleItems = 20
)

// ErrIndex wraps an index that cannot be used as a whole.
var ErrIndex = errors.New("invalid marketplace index")

// Text is a string in two languages. In JSON it is written either as a plain
// string (the same in both languages) or as {"ru": ..., "en": ...}.
type Text struct {
	RU string `json:"ru"`
	EN string `json:"en"`
}

// UnmarshalJSON reads a plain string or a ru/en pair.
func (t *Text) UnmarshalJSON(b []byte) error {
	b = bytes.TrimSpace(b)
	if len(b) > 0 && b[0] == '"' {
		var s string
		if err := json.Unmarshal(b, &s); err != nil {
			return err
		}
		*t = Text{RU: s, EN: s}
		return nil
	}
	var raw map[string]string
	if err := json.Unmarshal(b, &raw); err != nil {
		return err
	}
	*t = Text{RU: raw["ru"], EN: raw["en"]}
	return nil
}

func (t Text) both() Text { return Text(blueprint.Text(t).Both()) }

// For returns the text in lang.
func (t Text) For(lang string) string { return blueprint.Text(t).For(lang) }

// ToolHint is a tool a plugin offers, as the card shows it before install.
// The manifest inside the module is what counts once it is installed.
type ToolHint struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
}

// ConfigHint is a setting a plugin or a local MCP server asks for.
type ConfigHint struct {
	Key      string `json:"key"`
	Label    string `json:"label,omitempty"`
	Secret   bool   `json:"secret,omitempty"`
	Required bool   `json:"required,omitempty"`
}

// Source says where the thing comes from and how it is installed. Which
// fields are used depends on the entry's kind:
//
//	plugin    url (or file in the built-in index), sha256, size; hints: tools, hosts, config
//	template  url, sha256 (or template: the id of a template this server already has)
//	mcp       url (+ auth) for a remote server, or transport "stdio" with command, args, env
//	openapi   spec_url, optional url (the API's base address), auth
//	bundle    items: ids of other entries of the catalog
type Source struct {
	URL    string `json:"url,omitempty"`
	File   string `json:"file,omitempty"` // built-in index only: a file inside the binary
	SHA256 string `json:"sha256,omitempty"`
	Size   int64  `json:"size,omitempty"`

	Template string `json:"template,omitempty"`

	Transport string   `json:"transport,omitempty"` // mcp: http (default) or stdio
	Auth      string   `json:"auth,omitempty"`      // none, bearer, basic, header, query, oauth
	AuthName  string   `json:"auth_name,omitempty"`
	SpecURL   string   `json:"spec_url,omitempty"`
	Command   string   `json:"command,omitempty"`
	Args      []string `json:"args,omitempty"`
	Env       []string `json:"env,omitempty"` // names of the variables the person fills in

	Items []string `json:"items,omitempty"`

	Tools  []ToolHint   `json:"tools,omitempty"`
	Hosts  []string     `json:"hosts,omitempty"`
	Config []ConfigHint `json:"config,omitempty"`
	// Needs is what a template wants from the orbit (chat_model, knowledge_base, ...).
	Needs []string `json:"needs,omitempty"`
}

// Entry is one thing of the catalog.
type Entry struct {
	ID          string   `json:"id"`
	Kind        string   `json:"kind"`
	Name        Text     `json:"name"`
	Description Text     `json:"description"`
	Author      string   `json:"author"`
	Version     string   `json:"version"`
	Tags        []string `json:"tags"`
	Icon        string   `json:"icon,omitempty"`
	Source      Source   `json:"source"`
}

// Index is a catalog file.
type Index struct {
	Version int     `json:"version"`
	Name    string  `json:"name,omitempty"`
	Entries []Entry `json:"entries"`
}

var (
	idRe      = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,47}$`)
	versionRe = regexp.MustCompile(`^[0-9A-Za-z][0-9A-Za-z._+-]{0,39}$`)
	shaRe     = regexp.MustCompile(`^[0-9a-f]{64}$`)
	envRe     = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,63}$`)
	keyRe     = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]{0,63}$`)
	authKinds = map[string]bool{"": true, "none": true, "bearer": true, "basic": true, "header": true, "query": true, "oauth": true}
)

// Rejected is an entry that was left out of an index, and why.
type Rejected struct {
	ID     string `json:"id"`
	Reason string `json:"reason"`
}

// ParseIndex reads an index. base is the address the index came from: relative
// addresses inside it are resolved against it (nil for the built-in index,
// where files are named by file). builtin allows file and template sources.
//
// A broken index (not JSON, wrong version, too large) is an error. A broken
// entry is left out and reported, so one bad entry does not hide the rest.
func ParseIndex(data []byte, base *url.URL, builtin bool) (*Index, []Rejected, error) {
	if len(data) > MaxIndexBytes {
		return nil, nil, fmt.Errorf("%w: larger than 1 MB", ErrIndex)
	}
	var raw struct {
		Version int               `json:"version"`
		Name    string            `json:"name"`
		Entries []json.RawMessage `json:"entries"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, nil, fmt.Errorf("%w: not valid JSON", ErrIndex)
	}
	if raw.Version != IndexVersion {
		return nil, nil, fmt.Errorf("%w: version %d is not supported (expected %d)", ErrIndex, raw.Version, IndexVersion)
	}
	if len(raw.Entries) > MaxEntries {
		return nil, nil, fmt.Errorf("%w: more than %d entries", ErrIndex, MaxEntries)
	}
	idx := &Index{Version: IndexVersion, Name: strings.TrimSpace(raw.Name), Entries: []Entry{}}
	if utf8.RuneCountInString(idx.Name) > 80 {
		idx.Name = string([]rune(idx.Name)[:80])
	}
	var rejected []Rejected
	seen := map[string]bool{}
	for _, r := range raw.Entries {
		var e Entry
		dec := json.NewDecoder(bytes.NewReader(r))
		if err := dec.Decode(&e); err != nil {
			var probe struct {
				ID string `json:"id"`
			}
			_ = json.Unmarshal(r, &probe)
			rejected = append(rejected, Rejected{ID: probe.ID, Reason: "not a valid entry"})
			continue
		}
		if err := e.normalize(base, builtin); err != nil {
			rejected = append(rejected, Rejected{ID: e.ID, Reason: err.Error()})
			continue
		}
		if seen[e.ID] {
			rejected = append(rejected, Rejected{ID: e.ID, Reason: "the id is used twice"})
			continue
		}
		seen[e.ID] = true
		idx.Entries = append(idx.Entries, e)
	}
	return idx, rejected, nil
}

func bad(format string, a ...any) error { return fmt.Errorf(format, a...) }

// normalize checks an entry and fills in what can be derived.
func (e *Entry) normalize(base *url.URL, builtin bool) error {
	if !idRe.MatchString(e.ID) {
		return bad("the id is lowercase letters, digits and dashes (up to 48)")
	}
	known := false
	for _, k := range Kinds {
		known = known || k == e.Kind
	}
	if !known {
		return bad("unknown kind %q", e.Kind)
	}
	e.Name, e.Description = e.Name.both(), e.Description.both()
	if strings.TrimSpace(e.Name.RU) == "" || utf8.RuneCountInString(e.Name.RU) > 80 || utf8.RuneCountInString(e.Name.EN) > 80 {
		return bad("the name is required, up to 80 characters")
	}
	if strings.TrimSpace(e.Description.RU) == "" || utf8.RuneCountInString(e.Description.RU) > 400 || utf8.RuneCountInString(e.Description.EN) > 400 {
		return bad("the description is required, up to 400 characters")
	}
	e.Author = strings.TrimSpace(e.Author)
	if e.Author == "" || utf8.RuneCountInString(e.Author) > 80 {
		return bad("the author is required, up to 80 characters")
	}
	if !versionRe.MatchString(e.Version) {
		return bad("the version is required (for example 1.2.0)")
	}
	if utf8.RuneCountInString(e.Icon) > 8 {
		return bad("the icon is one emoji")
	}
	if len(e.Tags) > 12 {
		return bad("at most 12 tags")
	}
	tags := make([]string, 0, len(e.Tags))
	for _, t := range e.Tags {
		t = strings.ToLower(strings.TrimSpace(t))
		if t == "" {
			continue
		}
		if !isWord(t) {
			return bad("a tag is up to 40 characters without markup")
		}
		tags = append(tags, t)
	}
	e.Tags = dedupe(tags)
	return e.Source.normalize(e.Kind, base, builtin)
}

// isWord accepts tags in any script (for example Cyrillic).
func isWord(t string) bool {
	if utf8.RuneCountInString(t) > 40 {
		return false
	}
	for _, r := range t {
		if r < 0x20 || strings.ContainsRune(`<>"'\/`, r) {
			return false
		}
	}
	return true
}

func dedupe(list []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(list))
	for _, s := range list {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

// resolve turns a (possibly relative) address into an absolute http(s) one.
func resolve(base *url.URL, raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" || len(raw) > 2048 {
		return "", bad("an address is required")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", bad("the address is not valid")
	}
	if base != nil {
		u = base.ResolveReference(u)
	}
	if (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", bad("use an http or https address")
	}
	if u.User != nil {
		return "", bad("an address may not carry a login or password")
	}
	return u.String(), nil
}

func (s *Source) normalize(kind string, base *url.URL, builtin bool) error {
	var err error
	s.SHA256 = strings.ToLower(strings.TrimSpace(s.SHA256))
	if s.SHA256 != "" && !shaRe.MatchString(s.SHA256) {
		return bad("sha256 is 64 hexadecimal characters")
	}
	if s.Size < 0 {
		return bad("size cannot be negative")
	}
	if len(s.Tools) > 32 || len(s.Hosts) > 32 || len(s.Config) > 16 || len(s.Needs) > 6 {
		return bad("too many tool, host, setting or need hints")
	}
	for _, c := range s.Config {
		if !keyRe.MatchString(c.Key) {
			return bad("a setting key is letters, digits and _")
		}
	}
	if !authKinds[s.Auth] {
		return bad("auth is none, bearer, basic, header, query or oauth")
	}
	if (s.Auth == "header" || s.Auth == "query") && (strings.TrimSpace(s.AuthName) == "" || len(s.AuthName) > 100) {
		return bad("auth_name is required for header and query")
	}
	switch kind {
	case KindPlugin:
		switch {
		case s.File != "":
			if !builtin {
				return bad("file is for the index inside the binary")
			}
		default:
			if s.URL, err = resolve(base, s.URL); err != nil {
				return err
			}
		}
		if s.SHA256 == "" {
			return bad("sha256 of the plugin file is required")
		}
		if s.Size > MaxPluginBytes {
			return bad("a plugin is at most 20 MB")
		}
	case KindTemplate:
		if s.Template != "" {
			if !builtin {
				return bad("template is for the index inside the binary")
			}
			return nil
		}
		if s.URL, err = resolve(base, s.URL); err != nil {
			return err
		}
		if s.SHA256 == "" {
			return bad("sha256 of the template file is required")
		}
		if s.Size > blueprint.MaxTemplateBytes {
			return bad("a template is at most 512 KB")
		}
	case KindMCP:
		switch s.Transport {
		case "", "http":
			s.Transport = "http"
			if s.URL, err = resolve(base, s.URL); err != nil {
				return err
			}
		case "stdio":
			if strings.TrimSpace(s.Command) == "" || len(s.Command) > 100 || strings.ContainsAny(s.Command, " \t\r\n") {
				return bad("command is one program name")
			}
			if len(s.Args) > 16 || len(s.Env) > 16 {
				return bad("too many arguments or variables")
			}
			for _, a := range s.Args {
				if len(a) > 300 || strings.ContainsRune(a, 0) {
					return bad("an argument is too long")
				}
			}
			for _, n := range s.Env {
				if !envRe.MatchString(n) {
					return bad("a variable name is letters, digits and _")
				}
			}
			s.Auth = "none"
		default:
			return bad("transport is http or stdio")
		}
	case KindOpenAPI:
		if s.SpecURL, err = resolve(base, s.SpecURL); err != nil {
			return err
		}
		if s.URL != "" {
			if s.URL, err = resolve(base, s.URL); err != nil {
				return err
			}
		}
	case KindBundle:
		if len(s.Items) == 0 || len(s.Items) > maxBundleItems {
			return bad("a bundle lists 1 to %d entries", maxBundleItems)
		}
		for _, id := range s.Items {
			if !idRe.MatchString(id) {
				return bad("a bundle item is an entry id")
			}
		}
		s.Items = dedupe(s.Items)
	}
	return nil
}
