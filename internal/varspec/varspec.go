// Package varspec describes the fields a person fills in before an app runs:
// an assistant's {{placeholders}} and the inputs a template asks for. One
// description (name, label, type, required, default, options) is checked in
// one place, so every entry point answers the same way.
package varspec

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Field types.
const (
	TypeText      = "text"
	TypeParagraph = "paragraph"
	TypeSelect    = "select"
	TypeNumber    = "number"
)

// Limits.
const (
	MaxValue   = 2000
	MaxOptions = 50
	MaxLabel   = 80
)

// Spec is one field. A field with no declaration is optional text.
type Spec struct {
	Name     string   `json:"name" yaml:"name"`
	Label    string   `json:"label,omitempty" yaml:"label,omitempty"`
	Type     string   `json:"type,omitempty" yaml:"type,omitempty"` // text (default), paragraph, select, number
	Required bool     `json:"required,omitempty" yaml:"required,omitempty"`
	Default  string   `json:"default,omitempty" yaml:"default,omitempty"`
	Options  []string `json:"options,omitempty" yaml:"options,omitempty"`
}

// Kind returns the type, text when none is set.
func (s Spec) Kind() string {
	if s.Type == "" {
		return TypeText
	}
	return s.Type
}

// Error is a value that is missing or does not fit its field. Code is
// missing_variable or invalid_variable; Field is the variable's name.
type Error struct {
	Code   string
	Field  string
	Reason string
}

func (e *Error) Error() string { return e.Code + ": " + e.Field + " " + e.Reason }

func missing(name string) error {
	return &Error{Code: "missing_variable", Field: name, Reason: "is required"}
}
func invalid(name, why string) error {
	return &Error{Code: "invalid_variable", Field: name, Reason: why}
}

// Normalize checks the declarations of a config and returns them cleaned.
// keep lists the names that exist (the prompt's placeholders): a declaration
// of anything else is dropped. The result is in the order of keep, with only
// the names that have a non-trivial declaration.
func Normalize(defs []Spec, keep []string) ([]Spec, error) {
	byName := map[string]Spec{}
	for _, d := range defs {
		d.Name = strings.TrimSpace(d.Name)
		if _, dup := byName[d.Name]; dup {
			return nil, invalid(d.Name, "is declared twice")
		}
		byName[d.Name] = d
	}
	out := []Spec{}
	for _, name := range keep {
		d, ok := byName[name]
		if !ok {
			continue
		}
		d, err := cleanOne(d)
		if err != nil {
			return nil, err
		}
		if d.Label == "" && d.Type == "" && !d.Required && d.Default == "" && len(d.Options) == 0 {
			continue
		}
		out = append(out, d)
	}
	return out, nil
}

var nameRe = regexp.MustCompile(`^[\pL_][\pL\pN_]{0,39}$`)

// Clean checks a list of fields that stands on its own (what a template asks
// for) and returns it cleaned, in the same order. At most 10 fields.
func Clean(defs []Spec) ([]Spec, error) {
	if len(defs) > 10 {
		return nil, invalid("", "at most 10 fields")
	}
	seen := map[string]bool{}
	out := make([]Spec, 0, len(defs))
	for _, d := range defs {
		d.Name = strings.TrimSpace(d.Name)
		if !nameRe.MatchString(d.Name) {
			return nil, invalid(d.Name, "is not a valid name")
		}
		if seen[d.Name] {
			return nil, invalid(d.Name, "is declared twice")
		}
		seen[d.Name] = true
		d, err := cleanOne(d)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, nil
}

func cleanOne(d Spec) (Spec, error) {
	name := d.Name
	d.Label = strings.TrimSpace(d.Label)
	d.Type = strings.TrimSpace(d.Type)
	if utf8.RuneCountInString(d.Label) > MaxLabel {
		return d, invalid(name, "has a label over 80 characters")
	}
	switch d.Kind() {
	case TypeText, TypeParagraph, TypeNumber, TypeSelect:
	default:
		return d, invalid(name, "has an unknown type")
	}
	if utf8.RuneCountInString(d.Default) > MaxValue {
		return d, invalid(name, "has a default that is too long")
	}
	if d.Kind() == TypeSelect {
		opts := make([]string, 0, len(d.Options))
		seen := map[string]bool{}
		for _, o := range d.Options {
			o = strings.TrimSpace(o)
			if o == "" || seen[o] {
				continue
			}
			if utf8.RuneCountInString(o) > 200 {
				return d, invalid(name, "has an option that is too long")
			}
			seen[o] = true
			opts = append(opts, o)
		}
		if len(opts) == 0 || len(opts) > MaxOptions {
			return d, invalid(name, "needs 1 to 50 options")
		}
		d.Options = opts
	} else {
		d.Options = nil
	}
	if d.Default != "" {
		if err := check(d, d.Default); err != nil {
			return d, invalid(name, "has a default that does not fit the field")
		}
	}
	return d, nil
}

// check reports whether a non-empty value fits the field.
func check(d Spec, v string) error {
	if utf8.RuneCountInString(v) > MaxValue {
		return invalid(d.Name, "is too long (2000 characters at most)")
	}
	switch d.Kind() {
	case TypeNumber:
		if f, err := strconv.ParseFloat(v, 64); err != nil || f != f {
			return invalid(d.Name, "must be a number")
		}
	case TypeSelect:
		for _, o := range d.Options {
			if o == v {
				return nil
			}
		}
		return invalid(d.Name, "must be one of the options")
	}
	return nil
}

// Merge returns a spec for every name, in order: the declaration when there
// is one, else an optional text field.
func Merge(names []string, defs []Spec) []Spec {
	by := make(map[string]Spec, len(defs))
	for _, d := range defs {
		by[d.Name] = d
	}
	out := make([]Spec, 0, len(names))
	for _, n := range names {
		d, ok := by[n]
		if !ok {
			d = Spec{Name: n}
		}
		out = append(out, d)
	}
	return out
}

// Resolve turns what a person sent into the values to use: a blank value
// takes the default; a field still blank and required is an error, a filled
// one that does not fit its type is an error. Every spec has an entry in the
// result. A name that is not a spec is ignored.
func Resolve(specs []Spec, in map[string]string) (map[string]string, error) {
	out := make(map[string]string, len(specs))
	for _, d := range specs {
		v := strings.TrimSpace(in[d.Name])
		if v == "" {
			v = d.Default
		}
		if v == "" {
			if d.Required {
				return nil, missing(d.Name)
			}
			out[d.Name] = ""
			continue
		}
		if err := check(d, v); err != nil {
			return nil, err
		}
		out[d.Name] = v
	}
	return out, nil
}

// Describe is a short text for logs and tool descriptions.
func (s Spec) Describe() string {
	t := s.Kind()
	if s.Required {
		t += ", required"
	}
	return fmt.Sprintf("%s (%s)", s.Name, t)
}
