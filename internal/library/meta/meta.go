// Package meta defines document metadata and the search filters over it.
// It has no dependencies on the rest of Mercury so assistants, flows and the
// library share one definition.
package meta

import (
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"mercury/internal/identity"
)

// Limits on a document's metadata.
const (
	MaxKeys       = 30
	MaxStringLen  = 500
	MaxConditions = 20
	MaxInValues   = 50
)

var keyRe = regexp.MustCompile(`^[a-z][a-z0-9_]{0,39}$`)

// Built-in keys every document has. They can be filtered on but are not stored.
const (
	KeyDocumentName = "document_name"
	KeyUploadedAt   = "uploaded_at" // unix seconds
	KeyDocumentID   = "document_id"
)

// Builtin lists the built-in keys.
var Builtin = []string{KeyDocumentName, KeyUploadedAt, KeyDocumentID}

// Reserved keys are written by sources (a crawled page's address and title)
// and by indexing (ocr, ocr_model: the text came from a vision model).
// People may filter on them but do not edit them.
var Reserved = []string{"source", "url", "title", "ocr", "ocr_model"}

// ValidKey reports whether k may name a metadata value.
func ValidKey(k string) bool { return keyRe.MatchString(k) }

// IsBuiltin reports whether k is one of the built-in keys.
func IsBuiltin(k string) bool {
	return k == KeyDocumentName || k == KeyUploadedAt || k == KeyDocumentID
}

// IsReserved reports whether k is kept for sources.
func IsReserved(k string) bool {
	return k == "source" || k == "url" || k == "title" || k == "ocr" || k == "ocr_model"
}

func invalid(field, reason, msg string) error {
	return &identity.ValidationError{Field: field, Reason: reason, Message: msg}
}

// Check validates metadata people set. Values are strings, numbers or
// booleans. Built-in keys cannot be stored; reserved keys are left to the caller.
func Check(m map[string]any) error {
	if len(m) > MaxKeys {
		return invalid("metadata", "too_many", fmt.Sprintf("a document can have up to %d metadata keys", MaxKeys))
	}
	for k, v := range m {
		f := "metadata." + k
		switch {
		case !ValidKey(k):
			return invalid("metadata", "bad_key", fmt.Sprintf("%q is not a valid key: use lowercase latin letters, digits and _, starting with a letter, up to 40 characters", k))
		case IsBuiltin(k):
			return invalid(f, "builtin", k+" is built in and cannot be set")
		}
		switch x := v.(type) {
		case string:
			if utf8.RuneCountInString(x) > MaxStringLen {
				return invalid(f, "too_long", fmt.Sprintf("values are at most %d characters", MaxStringLen))
			}
		case float64:
			if math.IsNaN(x) || math.IsInf(x, 0) {
				return invalid(f, "invalid", "not a number")
			}
		case bool:
		default:
			return invalid(f, "invalid", "a value is text, a number or true/false")
		}
	}
	return nil
}

// Parse reads stored metadata; anything unreadable is treated as empty.
func Parse(raw string) map[string]any {
	m := map[string]any{}
	if raw != "" {
		_ = json.Unmarshal([]byte(raw), &m)
	}
	return m
}

// --- filters ---

// Ops are the comparisons a condition may use.
var Ops = []string{"eq", "ne", "in", "not_in", "contains", "gt", "gte", "lt", "lte", "exists", "not_exists"}

// Unary reports whether op takes no value.
func Unary(op string) bool { return op == "exists" || op == "not_exists" }

// ListOp reports whether op takes a list of values.
func ListOp(op string) bool { return op == "in" || op == "not_in" }

func knownOp(op string) bool {
	for _, o := range Ops {
		if o == op {
			return true
		}
	}
	return false
}

// Cond is one comparison of a metadata value.
type Cond struct {
	Key   string `json:"key"`
	Op    string `json:"op"`
	Value any    `json:"value,omitempty"`
}

// Filter keeps documents whose metadata passes all conditions (All) or at
// least one (Any). Only one of the two is set.
type Filter struct {
	All []Cond `json:"all,omitempty"`
	Any []Cond `json:"any,omitempty"`
}

// Empty reports whether f keeps every document.
func (f *Filter) Empty() bool { return f == nil || (len(f.All) == 0 && len(f.Any) == 0) }

// Conds returns the conditions and whether all must pass.
func (f *Filter) Conds() ([]Cond, bool) {
	if f == nil {
		return nil, true
	}
	if len(f.Any) > 0 {
		return f.Any, false
	}
	return f.All, true
}

// Field names a condition's part in validation errors: filter.all.0.value.
func (f *Filter) Field(i int, part string) string {
	group := "all"
	if f != nil && len(f.Any) > 0 {
		group = "any"
	}
	return fmt.Sprintf("filter.%s.%d.%s", group, i, part)
}

// Validate checks a filter that is ready to run.
func (f *Filter) Validate() error { return f.validate(false) }

// ValidateTemplate checks a filter whose values may still hold {{references}}
// (a flow step's settings): any value may be text, to be filled in at run time.
func (f *Filter) ValidateTemplate() error { return f.validate(true) }

func (f *Filter) validate(template bool) error {
	if f == nil {
		return nil
	}
	if len(f.All) > 0 && len(f.Any) > 0 {
		return invalid("filter", "invalid", "use either all or any conditions, not both")
	}
	conds, _ := f.Conds()
	if len(conds) > MaxConditions {
		return invalid("filter", "too_many", fmt.Sprintf("a filter has up to %d conditions", MaxConditions))
	}
	for i := range conds {
		c := &conds[i]
		c.Key = strings.TrimSpace(c.Key)
		if !ValidKey(c.Key) {
			return invalid(f.Field(i, "key"), "bad_key", "choose a metadata key")
		}
		if !knownOp(c.Op) {
			return invalid(f.Field(i, "op"), "invalid", "unknown comparison "+c.Op)
		}
		if Unary(c.Op) {
			c.Value = nil
			continue
		}
		if err := checkValue(c, template); err != nil {
			field := f.Field(i, "value")
			return invalid(field, "invalid", err.Error())
		}
	}
	return nil
}

func checkValue(c *Cond, template bool) error {
	if s, ok := c.Value.(string); ok && template && strings.Contains(s, "{{") {
		return nil // filled in when the step runs
	}
	if ListOp(c.Op) {
		list, ok := c.Value.([]any)
		if !ok {
			if s, isText := c.Value.(string); isText && template && strings.TrimSpace(s) != "" {
				return nil // a comma-separated list
			}
			return fmt.Errorf("give a list of values")
		}
		if len(list) == 0 || len(list) > MaxInValues {
			return fmt.Errorf("give 1 to %d values", MaxInValues)
		}
		for _, v := range list {
			if err := scalar(v); err != nil {
				return err
			}
		}
		return nil
	}
	if err := scalar(c.Value); err != nil {
		return err
	}
	v := Coerce(c.Value)
	switch c.Op {
	case "contains":
		if v.Text == "" {
			return fmt.Errorf("give the text to look for")
		}
	case "gt", "gte", "lt", "lte":
		if _, isBool := c.Value.(bool); isBool {
			return fmt.Errorf("compare a number or text, not true/false")
		}
	}
	return nil
}

func scalar(v any) error {
	switch x := v.(type) {
	case string:
		if utf8.RuneCountInString(x) > MaxStringLen {
			return fmt.Errorf("values are at most %d characters", MaxStringLen)
		}
		return nil
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) {
			return fmt.Errorf("not a number")
		}
		return nil
	case int:
		return nil
	case bool:
		return nil
	case nil:
		return fmt.Errorf("give a value")
	}
	return fmt.Errorf("a value is text, a number or true/false")
}

// Value is a filter value in the forms it can be compared as. Text from a
// form or a flow ("2024", "true") also matches stored numbers and booleans.
type Value struct {
	Text    string
	Num     float64
	HasNum  bool
	Bool    bool
	HasBool bool
}

// Coerce reads a scalar filter value.
func Coerce(v any) Value {
	switch x := v.(type) {
	case bool:
		return Value{Text: strconv.FormatBool(x), Bool: x, HasBool: true}
	case float64:
		return Value{Text: strconv.FormatFloat(x, 'f', -1, 64), Num: x, HasNum: true}
	case int:
		return Value{Text: strconv.Itoa(x), Num: float64(x), HasNum: true}
	case string:
		out := Value{Text: x}
		t := strings.TrimSpace(x)
		if n, err := strconv.ParseFloat(strings.ReplaceAll(t, ",", "."), 64); err == nil && t != "" && !math.IsNaN(n) && !math.IsInf(n, 0) {
			out.Num, out.HasNum = n, true
		}
		switch strings.ToLower(t) {
		case "true":
			out.Bool, out.HasBool = true, true
		case "false":
			out.HasBool = true
		}
		return out
	}
	return Value{Text: fmt.Sprint(v)}
}

// SplitList turns a list typed as text into values: a JSON array, or items
// separated by commas.
func SplitList(s string) []any {
	s = strings.TrimSpace(s)
	if strings.HasPrefix(s, "[") {
		var list []any
		if json.Unmarshal([]byte(s), &list) == nil {
			return list
		}
	}
	var out []any
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}
