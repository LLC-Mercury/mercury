package flow

import (
	"encoding/json"
	"math"
	"regexp"
	"strconv"
	"strings"
	"sync"
)

// Values in a flow are JSON values: string, float64, bool, nil, []any and
// map[string]any.

// refRe matches {{node.field.path}} references in text fields.
var refRe = regexp.MustCompile(`\{\{\s*([A-Za-z_][A-Za-z0-9_]*)((?:\.[^\s{}.]+)+)\s*\}\}`)

// checkRefRe finds references for validation. A bracket index may hold dots or
// spaces (m["a.b"]). Unlike refRe it also accepts a
// filter tail ({{ a.b|upper }}, {{ a.b | join(", ") }}).
var checkRefRe = regexp.MustCompile(`\{\{\s*([A-Za-z_][A-Za-z0-9_]*)((?:\.(?:[^\s{}.|\[]|\[[^\]{}]*\])+)+)\s*(?:\|[^{}]*)?\}\}`)

// bracketRe matches an index in a reference path.
var bracketRe = regexp.MustCompile(`\[[^\]]*\]`)

// Ref is one {{node.field...}} reference.
type Ref struct {
	Node string
	Path []string // at least one element: the output name, then deeper keys
}

func (r Ref) String() string { return r.Node + "." + strings.Join(r.Path, ".") }

// Refs returns the references in a text field.
func Refs(text string) []Ref {
	var out []Ref
	for _, m := range checkRefRe.FindAllStringSubmatch(text, 200) {
		var path []string
		// Indexes (l[0], m["k"], m["a.b"]) are not part of the output name.
		for _, seg := range strings.Split(bracketRe.ReplaceAllString(m[2][1:], ""), ".") {
			if seg != "" {
				path = append(path, seg)
			}
		}
		if len(path) > 0 {
			out = append(out, Ref{Node: m[1], Path: path})
		}
	}
	return out
}

// lookup finds a node's outputs; a scope is a chain from a loop iteration up
// to the run.
type scope struct {
	parent *scope
	mu     sync.RWMutex
	vals   map[string]map[string]any
}

func newScope(parent *scope) *scope {
	return &scope{parent: parent, vals: map[string]map[string]any{}}
}

func (s *scope) set(node string, out map[string]any) {
	s.mu.Lock()
	s.vals[node] = out
	s.mu.Unlock()
}

func (s *scope) get(node string) (map[string]any, bool) {
	for c := s; c != nil; c = c.parent {
		c.mu.RLock()
		v, ok := c.vals[node]
		c.mu.RUnlock()
		if ok {
			return v, true
		}
	}
	return nil, false
}

func (s *scope) resolve(r Ref) any {
	out, ok := s.get(r.Node)
	if !ok {
		return nil
	}
	var v any = out
	for _, k := range r.Path {
		v = dig(v, k)
	}
	return v
}

// render fills a text field: every reference becomes text.
func (s *scope) render(text string) string {
	if !strings.Contains(text, "{{") {
		return text
	}
	return refRe.ReplaceAllStringFunc(text, func(m string) string {
		refs := Refs(m)
		if len(refs) == 0 {
			return m
		}
		return toText(s.resolve(refs[0]))
	})
}

// value is like render, but a field that is exactly one reference keeps the
// referenced value's type: an array stays an array.
func (s *scope) value(text string) any {
	t := strings.TrimSpace(text)
	if loc := refRe.FindStringIndex(t); loc != nil && loc[0] == 0 && loc[1] == len(t) {
		return s.resolve(Refs(t)[0])
	}
	return s.render(text)
}

// dig takes key from an object, or an index from an array.
func dig(v any, key string) any {
	switch v := v.(type) {
	case map[string]any:
		return v[key]
	case []any:
		i, err := strconv.Atoi(key)
		if err != nil {
			if key == "length" {
				return float64(len(v))
			}
			return nil
		}
		if i < 0 {
			i += len(v)
		}
		if i < 0 || i >= len(v) {
			return nil
		}
		return v[i]
	case string:
		if key == "length" {
			return float64(len([]rune(v)))
		}
	}
	return nil
}

// toText turns a value into text: strings as they are, numbers without
// exponent noise, objects and arrays as JSON, nothing as "".
func toText(v any) string {
	switch v := v.(type) {
	case nil:
		return ""
	case string:
		return v
	case float64:
		return formatNumber(v)
	case int:
		return strconv.Itoa(v)
	case int64:
		return strconv.FormatInt(v, 10)
	case bool:
		if v {
			return "true"
		}
		return "false"
	case json.Number:
		return v.String()
	}
	b, err := json.Marshal(v)
	if err != nil {
		return ""
	}
	return string(b)
}

func formatNumber(f float64) string {
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return ""
	}
	if f == math.Trunc(f) && math.Abs(f) < 1e15 {
		return strconv.FormatInt(int64(f), 10)
	}
	if math.Abs(f) < 1e21 && math.Abs(f) >= 1e-6 {
		return strconv.FormatFloat(f, 'f', -1, 64)
	}
	return strconv.FormatFloat(f, 'g', -1, 64)
}

// toNumber reads a number from a number, a numeric string or a bool. NaN and
// infinities are not numbers here: JSON cannot carry them, so a run holding
// one could not be saved.
func toNumber(v any) (float64, bool) {
	f, ok := anyNumber(v)
	if !ok || math.IsNaN(f) || math.IsInf(f, 0) {
		return 0, false
	}
	return f, true
}

func anyNumber(v any) (float64, bool) {
	switch v := v.(type) {
	case float64:
		return v, true
	case int:
		return float64(v), true
	case int64:
		return float64(v), true
	case bool:
		if v {
			return 1, true
		}
		return 0, true
	case string:
		s := strings.TrimSpace(strings.ReplaceAll(v, ",", "."))
		if f, err := strconv.ParseFloat(s, 64); err == nil {
			return f, true
		}
	case json.Number:
		f, err := v.Float64()
		return f, err == nil
	}
	return 0, false
}

func truthy(v any) bool {
	switch v := v.(type) {
	case nil:
		return false
	case bool:
		return v
	case string:
		s := strings.TrimSpace(strings.ToLower(v))
		return s != "" && s != "false" && s != "0"
	case float64:
		return v != 0
	case []any:
		return len(v) > 0
	case map[string]any:
		return len(v) > 0
	}
	return true
}

func isEmpty(v any) bool {
	switch v := v.(type) {
	case nil:
		return true
	case string:
		return strings.TrimSpace(v) == ""
	case []any:
		return len(v) == 0
	case map[string]any:
		return len(v) == 0
	}
	return false
}

func length(v any) int {
	switch v := v.(type) {
	case string:
		return len([]rune(v))
	case []any:
		return len(v)
	case map[string]any:
		return len(v)
	}
	return 0
}

// looseEqual compares like a person would: "5" equals 5, "Yes" equals "yes ".
func looseEqual(a, b any) bool {
	if an, ok := a.(float64); ok {
		if bn, ok := toNumber(b); ok {
			return an == bn
		}
	}
	if bn, ok := b.(float64); ok {
		if an, ok := toNumber(a); ok {
			return an == bn
		}
	}
	if ab, ok := a.(bool); ok {
		return ab == truthy(b)
	}
	if bb, ok := b.(bool); ok {
		return bb == truthy(a)
	}
	if a == nil || b == nil {
		return isEmpty(a) && isEmpty(b)
	}
	return strings.EqualFold(strings.TrimSpace(toText(a)), strings.TrimSpace(toText(b)))
}

// compare orders numbers as numbers and anything else as text.
func compare(a, b any) (int, bool) {
	an, ok1 := toNumber(a)
	bn, ok2 := toNumber(b)
	if ok1 && ok2 {
		switch {
		case an < bn:
			return -1, true
		case an > bn:
			return 1, true
		}
		return 0, true
	}
	if a == nil || b == nil {
		return 0, false
	}
	return strings.Compare(toText(a), toText(b)), true
}

// contains looks for needle in a string (as text) or an array (as an element).
func contains(haystack, needle any) bool {
	switch h := haystack.(type) {
	case []any:
		for _, it := range h {
			if looseEqual(it, needle) {
				return true
			}
		}
		return false
	case map[string]any:
		_, ok := h[toText(needle)]
		return ok
	case nil:
		return false
	}
	return strings.Contains(strings.ToLower(toText(haystack)), strings.ToLower(toText(needle)))
}

// normalize turns decoded JSON numbers and Go maps into plain flow values.
func normalize(v any) any {
	switch v := v.(type) {
	case json.Number:
		f, _ := v.Float64()
		return f
	case map[string]any:
		for k, x := range v {
			v[k] = normalize(x)
		}
		return v
	case []any:
		for i, x := range v {
			v[i] = normalize(x)
		}
		return v
	case int:
		return float64(v)
	case int64:
		return float64(v)
	case []string:
		out := make([]any, len(v))
		for i, s := range v {
			out[i] = s
		}
		return out
	}
	return v
}

// parseJSONValue reads JSON text into a flow value.
func parseJSONValue(s string) (any, bool) {
	var v any
	dec := json.NewDecoder(strings.NewReader(s))
	if err := dec.Decode(&v); err != nil {
		return nil, false
	}
	if dec.More() {
		return nil, false
	}
	return normalize(v), true
}

// clip bounds a value kept in a trace: big values become a note with the
// start of their JSON.
func clip(v any, max int) any {
	b, err := json.Marshal(v)
	if err != nil || len(b) <= max {
		return v
	}
	return clipJSON(b, max)
}

// clipJSON is the note that stands for JSON b, which is over max bytes.
func clipJSON(b []byte, max int) map[string]any {
	s := string(b[:max])
	for len(s) > 0 && !validUTF8End(s) {
		s = s[:len(s)-1]
	}
	return map[string]any{"_truncated": true, "_size": len(b), "_preview": s}
}

func validUTF8End(s string) bool {
	return strings.ToValidUTF8(s, "") == s
}
