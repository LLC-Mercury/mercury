package flow

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

// The data steps register themselves here rather than in the literal in
// nodes.go, so the map there keeps its alignment.
func init() {
	kinds["doc_extract"] = func() spec { return &docExtractNode{} }
	kinds["list_op"] = func() spec { return &listOpNode{} }
}

// ---- List operations ----

// ListOp is one step of a list_op node. Which fields matter depends on Kind:
//
//	filter: Field, Op (an if_else comparison), Value
//	sort:   Field, Order (asc | desc)
//	unique: Field
//	slice:  Offset, Limit (nil: to the end)
//	pluck:  Field (required)
//
// Field is a dotted path inside the item ("user.name", "tags.0"); empty means
// the item itself.
type ListOp struct {
	Kind   string `json:"kind"`
	Field  string `json:"field,omitempty"`
	Op     string `json:"op,omitempty"`
	Value  string `json:"value,omitempty"`
	Order  string `json:"order,omitempty"`
	Offset int    `json:"offset,omitempty"`
	Limit  *int   `json:"limit,omitempty"`
}

type listOpNode struct {
	Items string   `json:"items"`
	Ops   []ListOp `json:"ops"`
}

const maxListOps = 10

func (l *listOpNode) check(c *checker, n *cnode, cg *compiled) {
	c.required(n.ID, "items", l.Items)
	checkRefs(c, n, cg, "items", l.Items)
	if len(l.Ops) > maxListOps {
		c.err("too_many", n.ID, "ops", fmt.Sprintf("at most %d operations", maxListOps))
	}
	for i, op := range l.Ops {
		f := fmt.Sprintf("ops.%d", i)
		if strings.Contains(op.Field, "{{") || strings.TrimSpace(op.Field) != op.Field {
			c.err("bad_field", n.ID, f+".field", "a field is a plain path like user.name, without {{ }}")
		}
		switch op.Kind {
		case "filter":
			if !unaryOps[op.Op] && !binaryOps[op.Op] {
				c.err("bad_op", n.ID, f+".op", "unknown comparison "+op.Op)
			}
			checkRefs(c, n, cg, f+".value", op.Value)
		case "sort":
			if op.Order != "" && op.Order != "asc" && op.Order != "desc" {
				c.err("bad_op", n.ID, f+".order", "the order is asc or desc")
			}
		case "unique":
		case "slice":
			if op.Offset < 0 {
				c.err("bad_range", n.ID, f+".offset", "the offset cannot be negative")
			}
			if op.Limit != nil && *op.Limit < 0 {
				c.err("bad_range", n.ID, f+".limit", "the limit cannot be negative")
			}
		case "pluck":
			c.required(n.ID, f+".field", op.Field)
		default:
			c.err("bad_op", n.ID, f+".kind", "unknown operation "+op.Kind)
		}
	}
}

func (l *listOpNode) outputs(*cnode) []Output {
	return []Output{{"result", "array"}, {"count", "number"}, {"first", "any"}, {"last", "any"}}
}
func (l *listOpNode) handles() []string { return plainHandle }

func (l *listOpNode) run(_ context.Context, x *exec) (*result, error) {
	raw := x.value(l.Items)
	if s, ok := raw.(string); ok {
		if v, ok := parseJSONValue(s); ok {
			raw = v
		}
	}
	items, ok := raw.([]any)
	if !ok {
		what := typeName(raw)
		if raw == nil {
			what = "nothing"
		}
		return nil, fmt.Errorf("the list operations need an array, got %s", what)
	}
	inputs := map[string]any{"count": float64(len(items))}
	// Work on a copy: the array belongs to the step that produced it.
	list := append([]any(nil), items...)
	for i, op := range l.Ops {
		switch op.Kind {
		case "filter":
			var want any
			if !unaryOps[op.Op] {
				want = x.value(op.Value)
				inputs[fmt.Sprintf("ops.%d.value", i)] = clip(want, 2000)
			}
			kept := list[:0:0]
			for _, it := range list {
				if evalCondition(pick(it, op.Field), op.Op, want) {
					kept = append(kept, it)
				}
			}
			list = kept
		case "sort":
			desc := op.Order == "desc"
			sort.SliceStable(list, func(a, b int) bool {
				return sortLess(pick(list[a], op.Field), pick(list[b], op.Field), desc)
			})
		case "unique":
			seen := map[string]bool{}
			kept := list[:0:0]
			for _, it := range list {
				k := uniqueKey(pick(it, op.Field))
				if !seen[k] {
					seen[k] = true
					kept = append(kept, it)
				}
			}
			list = kept
		case "slice":
			from := min(max(op.Offset, 0), len(list))
			to := len(list)
			if op.Limit != nil {
				to = min(from+max(*op.Limit, 0), len(list))
			}
			list = list[from:to]
		case "pluck":
			out := make([]any, len(list))
			for j, it := range list {
				out[j] = pick(it, op.Field)
			}
			list = out
		default:
			return &result{inputs: inputs}, fmt.Errorf("unknown operation %q", op.Kind)
		}
	}
	out := map[string]any{"result": list, "count": float64(len(list)), "first": nil, "last": nil}
	if len(list) > 0 {
		out["first"], out["last"] = list[0], list[len(list)-1]
	}
	return &result{inputs: inputs, outputs: out}, nil
}

// pick reads a dotted path inside a value; an empty path is the value itself.
func pick(v any, path string) any {
	if path == "" {
		return v
	}
	for _, k := range strings.Split(path, ".") {
		v = dig(v, k)
	}
	return v
}

// sortLess orders numbers as numbers and the rest as text, ignoring case.
// Missing values go last in both directions.
func sortLess(a, b any, desc bool) bool {
	if isEmpty(a) || isEmpty(b) {
		return !isEmpty(a) && isEmpty(b)
	}
	c := sortCompare(a, b)
	if desc {
		return c > 0
	}
	return c < 0
}

func sortCompare(a, b any) int {
	an, ok1 := toNumber(a)
	bn, ok2 := toNumber(b)
	switch {
	case ok1 && ok2:
		switch {
		case an < bn:
			return -1
		case an > bn:
			return 1
		}
		return 0
	case ok1:
		return -1 // numbers before text
	case ok2:
		return 1
	}
	as, bs := toText(a), toText(b)
	if c := strings.Compare(strings.ToLower(as), strings.ToLower(bs)); c != 0 {
		return c
	}
	return strings.Compare(as, bs)
}

// uniqueKey tells values apart by type and content: 1 and "1" differ.
func uniqueKey(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprint(v)
	}
	return string(b)
}
