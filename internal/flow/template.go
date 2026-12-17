package flow

// A small Jinja-like template language for the Template node. It is our own
// subset on purpose: it can only walk the data it was given (no range(), no
// string repetition), so a template cannot keep the server busy. Output and
// loop iterations are capped.
//
//   {{ name }}  {{ user.city | upper }}  {{ items | join(", ") }}
//   {% if score > 0.5 and tags %}…{% elif … %}…{% else %}…{% endif %}
//   {% for item in items %}{{ loop.index }}. {{ item.title }}{% endfor %}
//   {# comment #}   {%- trims whitespace before, -%} after

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	maxTemplateOutput = 1 << 20
	maxTemplateLoops  = 100_000
	maxTemplateDepth  = 32
)

var errTemplateTooLarge = errors.New("the template produced more than 1 MB of text")

// TemplateError points at the problem in a template.
type TemplateError struct {
	Line    int
	Message string
}

func (e *TemplateError) Error() string { return fmt.Sprintf("line %d: %s", e.Line, e.Message) }

type tnode interface{}

type tText struct{ s string }
type tOut struct{ e texpr }
type tIf struct {
	conds  []texpr
	bodies [][]tnode
	els    []tnode
}
type tFor struct {
	name  string
	iter  texpr
	body  []tnode
	empty []tnode
}

// Template is a parsed template.
type Template struct{ nodes []tnode }

// ParseTemplate parses src.
func ParseTemplate(src string) (*Template, error) {
	toks, err := splitTemplate(src)
	if err != nil {
		return nil, err
	}
	p := &tparser{toks: toks}
	nodes, end, err := p.block(0)
	if err != nil {
		return nil, err
	}
	if end != nil {
		return nil, &TemplateError{end.line, "unexpected {% " + end.word + " %}"}
	}
	return &Template{nodes: nodes}, nil
}

// Render runs the template with vars.
func (t *Template) Render(vars map[string]any) (string, error) {
	return t.RenderWith(vars, nil)
}

// RenderWith runs the template with vars; a name that is not a var is looked
// up with outer (a flow template reads step outputs as {{step.field}}).
func (t *Template) RenderWith(vars map[string]any, outer func(name string) (any, bool)) (string, error) {
	r := &trender{scopes: []map[string]any{vars}, outer: outer}
	if err := r.nodes(t.nodes); err != nil {
		return "", err
	}
	return r.out.String(), nil
}

// ---- splitting into text, outputs and tags ----

type ttok struct {
	kind byte // 't' text, 'o' output, 'b' block tag
	s    string
	line int
	word string // first word of a block tag
}

func splitTemplate(src string) ([]ttok, error) {
	var toks []ttok
	line := 1
	trimNext := false
	for len(src) > 0 {
		i := strings.Index(src, "{")
		for i >= 0 && i+1 < len(src) && !strings.ContainsRune("{%#", rune(src[i+1])) {
			j := strings.Index(src[i+1:], "{")
			if j < 0 {
				i = -1
				break
			}
			i += 1 + j
		}
		if i < 0 || i+1 >= len(src) {
			toks = appendText(toks, src, line, trimNext, false)
			break
		}
		open := src[i+1]
		closeTag := map[byte]string{'{': "}}", '%': "%}", '#': "#}"}[open]
		trimBefore := i+2 < len(src) && src[i+2] == '-'
		toks = appendText(toks, src[:i], line, trimNext, trimBefore)
		line += strings.Count(src[:i], "\n")
		rest := src[i+2:]
		j := strings.Index(rest, closeTag)
		if j < 0 {
			return nil, &TemplateError{line, "missing " + closeTag}
		}
		inner := rest[:j]
		trimNext = strings.HasSuffix(inner, "-")
		inner = strings.TrimSuffix(strings.TrimPrefix(inner, "-"), "-")
		switch open {
		case '{':
			toks = append(toks, ttok{kind: 'o', s: strings.TrimSpace(inner), line: line})
		case '%':
			s := strings.TrimSpace(inner)
			word := s
			if k := strings.IndexFunc(s, unicode.IsSpace); k >= 0 {
				word = s[:k]
			}
			toks = append(toks, ttok{kind: 'b', s: s, line: line, word: word})
		}
		line += strings.Count(rest[:j+len(closeTag)], "\n")
		src = rest[j+len(closeTag):]
	}
	return toks, nil
}

func appendText(toks []ttok, s string, line int, trimLeft, trimRight bool) []ttok {
	if trimLeft {
		s = strings.TrimLeftFunc(s, unicode.IsSpace)
	}
	if trimRight {
		s = strings.TrimRightFunc(s, unicode.IsSpace)
	}
	if s == "" {
		return toks
	}
	return append(toks, ttok{kind: 't', s: s, line: line})
}

// ---- block structure ----

type tparser struct {
	toks []ttok
	pos  int
}

// block parses until a closing tag it does not own and returns that tag.
func (p *tparser) block(depth int) ([]tnode, *ttok, error) {
	if depth > maxTemplateDepth {
		return nil, nil, &TemplateError{p.line(), "blocks are nested too deep"}
	}
	var out []tnode
	for p.pos < len(p.toks) {
		t := p.toks[p.pos]
		p.pos++
		switch t.kind {
		case 't':
			out = append(out, tText{t.s})
		case 'o':
			e, err := parseExpr(t.s, t.line)
			if err != nil {
				return nil, nil, err
			}
			out = append(out, tOut{e})
		case 'b':
			switch t.word {
			case "if":
				n, err := p.ifBlock(t, depth)
				if err != nil {
					return nil, nil, err
				}
				out = append(out, n)
			case "for":
				n, err := p.forBlock(t, depth)
				if err != nil {
					return nil, nil, err
				}
				out = append(out, n)
			case "elif", "else", "endif", "endfor":
				tt := t
				return out, &tt, nil
			default:
				return nil, nil, &TemplateError{t.line, "unknown tag {% " + t.word + " %}"}
			}
		}
	}
	return out, nil, nil
}

func (p *tparser) line() int {
	if p.pos > 0 && p.pos <= len(p.toks) {
		return p.toks[p.pos-1].line
	}
	return 1
}

func (p *tparser) ifBlock(t ttok, depth int) (tnode, error) {
	n := &tIf{}
	cond := strings.TrimSpace(strings.TrimPrefix(t.s, "if"))
	for {
		e, err := parseExpr(cond, t.line)
		if err != nil {
			return nil, err
		}
		body, end, err := p.block(depth + 1)
		if err != nil {
			return nil, err
		}
		n.conds = append(n.conds, e)
		n.bodies = append(n.bodies, body)
		if end == nil {
			return nil, &TemplateError{t.line, "{% if %} has no {% endif %}"}
		}
		switch end.word {
		case "elif":
			cond, t = strings.TrimSpace(strings.TrimPrefix(end.s, "elif")), *end
			continue
		case "else":
			els, end2, err := p.block(depth + 1)
			if err != nil {
				return nil, err
			}
			if end2 == nil || end2.word != "endif" {
				return nil, &TemplateError{end.line, "{% else %} has no {% endif %}"}
			}
			n.els = els
			return n, nil
		case "endif":
			return n, nil
		default:
			return nil, &TemplateError{end.line, "unexpected {% " + end.word + " %} inside {% if %}"}
		}
	}
}

func (p *tparser) forBlock(t ttok, depth int) (tnode, error) {
	rest := strings.TrimSpace(strings.TrimPrefix(t.s, "for"))
	name, iter, ok := strings.Cut(rest, " in ")
	name = strings.TrimSpace(name)
	if !ok || !isIdent(name) {
		return nil, &TemplateError{t.line, "write {% for item in list %}"}
	}
	e, err := parseExpr(iter, t.line)
	if err != nil {
		return nil, err
	}
	body, end, err := p.block(depth + 1)
	if err != nil {
		return nil, err
	}
	n := &tFor{name: name, iter: e, body: body}
	if end != nil && end.word == "else" {
		n.empty, end, err = p.block(depth + 1)
		if err != nil {
			return nil, err
		}
	}
	if end == nil || end.word != "endfor" {
		return nil, &TemplateError{t.line, "{% for %} has no {% endfor %}"}
	}
	return n, nil
}

func isIdent(s string) bool {
	if s == "" {
		return false
	}
	for i, r := range s {
		if r != '_' && !unicode.IsLetter(r) && (i == 0 || !unicode.IsDigit(r)) {
			return false
		}
	}
	return true
}

// ---- expressions ----

type texpr interface{}

type eLit struct{ v any }
type eList struct{ items []texpr }
type ePath struct {
	name  string
	steps []texpr // each step is a key (eLit string/number) or an expression
}
type eNot struct{ x texpr }
type eBin struct {
	op   string
	l, r texpr
}
type eFilter struct {
	x    texpr
	name string
	args []texpr
}

type xtok struct {
	kind byte // 'i' ident, 'n' number, 's' string, 'p' punct/operator
	s    string
	num  float64
}

func lexExpr(s string, line int) ([]xtok, error) {
	var out []xtok
	for i := 0; i < len(s); {
		c := s[i]
		switch {
		case c == ' ' || c == '\t' || c == '\n' || c == '\r':
			i++
		case c == '"' || c == '\'':
			j := i + 1
			var b strings.Builder
			for j < len(s) && s[j] != c {
				if s[j] == '\\' && j+1 < len(s) {
					j++
					switch s[j] {
					case 'n':
						b.WriteByte('\n')
					case 't':
						b.WriteByte('\t')
					default:
						b.WriteByte(s[j])
					}
				} else {
					b.WriteByte(s[j])
				}
				j++
			}
			if j >= len(s) {
				return nil, &TemplateError{line, "a string is not closed"}
			}
			out = append(out, xtok{kind: 's', s: b.String()})
			i = j + 1
		case c >= '0' && c <= '9':
			j := i
			for j < len(s) && (s[j] >= '0' && s[j] <= '9' || s[j] == '.' && j+1 < len(s) && s[j+1] >= '0' && s[j+1] <= '9') {
				j++
			}
			f, err := strconv.ParseFloat(s[i:j], 64)
			if err != nil {
				return nil, &TemplateError{line, "bad number " + s[i:j]}
			}
			out = append(out, xtok{kind: 'n', s: s[i:j], num: f})
			i = j
		case c == '_' || c >= 0x80 || unicode.IsLetter(rune(c)):
			j := i
			for j < len(s) {
				r, size := utf8.DecodeRuneInString(s[j:])
				if r != '_' && !unicode.IsLetter(r) && !unicode.IsDigit(r) {
					break
				}
				j += size
			}
			if j == i {
				return nil, &TemplateError{line, "unexpected character"}
			}
			out = append(out, xtok{kind: 'i', s: s[i:j]})
			i = j
		default:
			two := ""
			if i+1 < len(s) {
				two = s[i : i+2]
			}
			if two == "==" || two == "!=" || two == ">=" || two == "<=" {
				out = append(out, xtok{kind: 'p', s: two})
				i += 2
				continue
			}
			if strings.ContainsRune("<>|.()[],+-~*/%", rune(c)) {
				out = append(out, xtok{kind: 'p', s: string(c)})
				i++
				continue
			}
			return nil, &TemplateError{line, fmt.Sprintf("unexpected %q", c)}
		}
	}
	return out, nil
}

type xparser struct {
	toks []xtok
	pos  int
	line int
}

func parseExpr(s string, line int) (texpr, error) {
	if strings.TrimSpace(s) == "" {
		return nil, &TemplateError{line, "empty expression"}
	}
	toks, err := lexExpr(s, line)
	if err != nil {
		return nil, err
	}
	p := &xparser{toks: toks, line: line}
	e, err := p.or()
	if err != nil {
		return nil, err
	}
	if p.pos < len(p.toks) {
		return nil, p.fail("unexpected " + p.toks[p.pos].s)
	}
	return e, nil
}

func (p *xparser) fail(msg string) error { return &TemplateError{p.line, msg} }

func (p *xparser) peek(s string) bool {
	return p.pos < len(p.toks) && (p.toks[p.pos].kind == 'p' || p.toks[p.pos].kind == 'i') && p.toks[p.pos].s == s
}

func (p *xparser) eat(s string) bool {
	if p.peek(s) {
		p.pos++
		return true
	}
	return false
}

func (p *xparser) or() (texpr, error) {
	l, err := p.and()
	for err == nil && p.eat("or") {
		var r texpr
		if r, err = p.and(); err == nil {
			l = eBin{"or", l, r}
		}
	}
	return l, err
}

func (p *xparser) and() (texpr, error) {
	l, err := p.not()
	for err == nil && p.eat("and") {
		var r texpr
		if r, err = p.not(); err == nil {
			l = eBin{"and", l, r}
		}
	}
	return l, err
}

func (p *xparser) not() (texpr, error) {
	if p.eat("not") {
		x, err := p.not()
		return eNot{x}, err
	}
	return p.cmp()
}

func (p *xparser) cmp() (texpr, error) {
	l, err := p.add()
	if err != nil {
		return nil, err
	}
	for _, op := range []string{"==", "!=", ">=", "<=", ">", "<", "in"} {
		if p.eat(op) {
			r, err := p.add()
			return eBin{op, l, r}, err
		}
	}
	if p.peek("not") && p.pos+1 < len(p.toks) && p.toks[p.pos+1].s == "in" {
		p.pos += 2
		r, err := p.add()
		return eNot{eBin{"in", l, r}}, err
	}
	return l, nil
}

func (p *xparser) add() (texpr, error) {
	l, err := p.mul()
	for err == nil {
		op := ""
		switch {
		case p.eat("+"):
			op = "+"
		case p.eat("-"):
			op = "-"
		case p.eat("~"):
			op = "~"
		default:
			return l, nil
		}
		var r texpr
		if r, err = p.mul(); err == nil {
			l = eBin{op, l, r}
		}
	}
	return l, err
}

func (p *xparser) mul() (texpr, error) {
	l, err := p.filtered()
	for err == nil {
		op := ""
		switch {
		case p.eat("*"):
			op = "*"
		case p.eat("/"):
			op = "/"
		case p.eat("%"):
			op = "%"
		default:
			return l, nil
		}
		var r texpr
		if r, err = p.filtered(); err == nil {
			l = eBin{op, l, r}
		}
	}
	return l, err
}

func (p *xparser) filtered() (texpr, error) {
	x, err := p.primary()
	for err == nil && p.eat("|") {
		if p.pos >= len(p.toks) || p.toks[p.pos].kind != 'i' {
			return nil, p.fail("expected a filter name after |")
		}
		f := eFilter{x: x, name: p.toks[p.pos].s}
		p.pos++
		if _, ok := filters[f.name]; !ok {
			return nil, p.fail("unknown filter " + f.name)
		}
		if p.eat("(") {
			for !p.eat(")") {
				a, err := p.or()
				if err != nil {
					return nil, err
				}
				f.args = append(f.args, a)
				if !p.eat(",") && !p.peek(")") {
					return nil, p.fail("expected , or )")
				}
			}
		}
		x = f
	}
	return x, err
}

func (p *xparser) primary() (texpr, error) {
	if p.pos >= len(p.toks) {
		return nil, p.fail("unexpected end of expression")
	}
	t := p.toks[p.pos]
	p.pos++
	switch t.kind {
	case 'n':
		return eLit{t.num}, nil
	case 's':
		return eLit{t.s}, nil
	case 'p':
		if t.s == "(" {
			e, err := p.or()
			if err != nil {
				return nil, err
			}
			if !p.eat(")") {
				return nil, p.fail("missing )")
			}
			return e, nil
		}
		if t.s == "-" {
			x, err := p.primary()
			return eBin{"-", eLit{0.0}, x}, err
		}
		if t.s == "[" {
			var l eList
			for !p.eat("]") {
				if len(l.items) > 0 && !p.eat(",") {
					return nil, p.fail("expected , or ]")
				}
				if p.eat("]") {
					break
				}
				x, err := p.or()
				if err != nil {
					return nil, err
				}
				l.items = append(l.items, x)
			}
			return l, nil
		}
		return nil, p.fail("unexpected " + t.s)
	}
	switch t.s {
	case "true", "True":
		return eLit{true}, nil
	case "false", "False":
		return eLit{false}, nil
	case "none", "None", "null":
		return eLit{nil}, nil
	}
	path := ePath{name: t.s}
	for {
		switch {
		case p.eat("."):
			if p.pos >= len(p.toks) || (p.toks[p.pos].kind != 'i' && p.toks[p.pos].kind != 'n') {
				return nil, p.fail("expected a name after .")
			}
			path.steps = append(path.steps, eLit{p.toks[p.pos].s})
			p.pos++
		case p.eat("["):
			e, err := p.or()
			if err != nil {
				return nil, err
			}
			if !p.eat("]") {
				return nil, p.fail("missing ]")
			}
			path.steps = append(path.steps, e)
		default:
			return path, nil
		}
	}
}

// ---- rendering ----

type trender struct {
	out    strings.Builder
	scopes []map[string]any
	outer  func(string) (any, bool)
	loops  int
}

func (r *trender) lookup(name string) any {
	for i := len(r.scopes) - 1; i >= 0; i-- {
		if v, ok := r.scopes[i][name]; ok {
			return v
		}
	}
	if r.outer != nil {
		if v, ok := r.outer(name); ok {
			return v
		}
	}
	return nil
}

func (r *trender) write(s string) error {
	if r.out.Len()+len(s) > maxTemplateOutput {
		return errTemplateTooLarge
	}
	r.out.WriteString(s)
	return nil
}

func (r *trender) nodes(ns []tnode) error {
	for _, n := range ns {
		switch n := n.(type) {
		case tText:
			if err := r.write(n.s); err != nil {
				return err
			}
		case tOut:
			v, err := r.eval(n.e)
			if err != nil {
				return err
			}
			if err := r.write(toText(v)); err != nil {
				return err
			}
		case *tIf:
			done := false
			for i, c := range n.conds {
				v, err := r.eval(c)
				if err != nil {
					return err
				}
				if truthy(v) {
					if err := r.nodes(n.bodies[i]); err != nil {
						return err
					}
					done = true
					break
				}
			}
			if !done {
				if err := r.nodes(n.els); err != nil {
					return err
				}
			}
		case *tFor:
			v, err := r.eval(n.iter)
			if err != nil {
				return err
			}
			items := iterable(v)
			if len(items) == 0 {
				if err := r.nodes(n.empty); err != nil {
					return err
				}
				continue
			}
			for i, it := range items {
				r.loops++
				if r.loops > maxTemplateLoops {
					return errors.New("the template loops more than 100 000 times")
				}
				r.scopes = append(r.scopes, map[string]any{n.name: it, "loop": map[string]any{
					"index": float64(i + 1), "index0": float64(i), "first": i == 0, "last": i == len(items)-1, "length": float64(len(items)),
				}})
				err := r.nodes(n.body)
				r.scopes = r.scopes[:len(r.scopes)-1]
				if err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func iterable(v any) []any {
	switch v := v.(type) {
	case []any:
		return v
	case map[string]any:
		keys := make([]string, 0, len(v))
		for k := range v {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		out := make([]any, len(keys))
		for i, k := range keys {
			out[i] = map[string]any{"key": k, "value": v[k]}
		}
		return out
	case string:
		if v == "" {
			return nil
		}
		out := []any{}
		for _, r := range v {
			out = append(out, string(r))
		}
		return out
	}
	return nil
}

func (r *trender) eval(e texpr) (any, error) {
	switch e := e.(type) {
	case eLit:
		return e.v, nil
	case eList:
		out := make([]any, 0, len(e.items))
		for _, x := range e.items {
			v, err := r.eval(x)
			if err != nil {
				return nil, err
			}
			out = append(out, v)
		}
		return out, nil
	case ePath:
		v := r.lookup(e.name)
		for _, st := range e.steps {
			key, err := r.eval(st)
			if err != nil {
				return nil, err
			}
			v = dig(v, toText(key))
		}
		return v, nil
	case eNot:
		v, err := r.eval(e.x)
		return !truthy(v), err
	case eBin:
		l, err := r.eval(e.l)
		if err != nil {
			return nil, err
		}
		switch e.op {
		case "and":
			if !truthy(l) {
				return l, nil
			}
			return r.eval(e.r)
		case "or":
			if truthy(l) {
				return l, nil
			}
			return r.eval(e.r)
		}
		rv, err := r.eval(e.r)
		if err != nil {
			return nil, err
		}
		return binary(e.op, l, rv)
	case eFilter:
		v, err := r.eval(e.x)
		if err != nil {
			return nil, err
		}
		args := make([]any, len(e.args))
		for i, a := range e.args {
			if args[i], err = r.eval(a); err != nil {
				return nil, err
			}
		}
		return filters[e.name](v, args)
	}
	return nil, nil
}

func binary(op string, l, r any) (any, error) {
	switch op {
	case "==":
		return looseEqual(l, r), nil
	case "!=":
		return !looseEqual(l, r), nil
	case "in":
		return contains(r, l), nil
	case "~":
		return toText(l) + toText(r), nil
	case "+":
		if ln, ok := toNumber(l); ok {
			if rn, ok := toNumber(r); ok {
				return ln + rn, nil
			}
		}
		if la, ok := l.([]any); ok {
			if ra, ok := r.([]any); ok {
				return append(append([]any{}, la...), ra...), nil
			}
		}
		return toText(l) + toText(r), nil
	case "-", "*", "/", "%":
		ln, ok1 := toNumber(l)
		rn, ok2 := toNumber(r)
		if !ok1 || !ok2 {
			return nil, errors.New(op + " works only with numbers")
		}
		switch op {
		case "-":
			return ln - rn, nil
		case "*":
			return ln * rn, nil
		}
		if rn == 0 {
			return nil, errors.New("division by zero")
		}
		if op == "/" {
			return ln / rn, nil
		}
		return math.Mod(ln, rn), nil
	}
	c, ok := compare(l, r)
	if !ok {
		return false, nil
	}
	switch op {
	case ">":
		return c > 0, nil
	case "<":
		return c < 0, nil
	case ">=":
		return c >= 0, nil
	case "<=":
		return c <= 0, nil
	}
	return nil, fmt.Errorf("unknown operator %s", op)
}

// ---- filters ----

type filterFunc func(v any, args []any) (any, error)

var filters map[string]filterFunc

func argText(args []any, i int, def string) string {
	if i < len(args) {
		return toText(args[i])
	}
	return def
}

func argNum(args []any, i int, def float64) float64 {
	if i < len(args) {
		if n, ok := toNumber(args[i]); ok {
			return n
		}
	}
	return def
}

func init() {
	filters = map[string]filterFunc{
		"upper": func(v any, _ []any) (any, error) { return strings.ToUpper(toText(v)), nil },
		"lower": func(v any, _ []any) (any, error) { return strings.ToLower(toText(v)), nil },
		"title": func(v any, _ []any) (any, error) {
			words := strings.Fields(toText(v))
			for i, w := range words {
				r, n := utf8.DecodeRuneInString(w)
				words[i] = string(unicode.ToUpper(r)) + strings.ToLower(w[n:])
			}
			return strings.Join(words, " "), nil
		},
		"capitalize": func(v any, _ []any) (any, error) {
			s := toText(v)
			r, n := utf8.DecodeRuneInString(s)
			if n == 0 {
				return s, nil
			}
			return string(unicode.ToUpper(r)) + s[n:], nil
		},
		"trim":   func(v any, _ []any) (any, error) { return strings.TrimSpace(toText(v)), nil },
		"length": func(v any, _ []any) (any, error) { return float64(length(v)), nil },
		"count":  func(v any, _ []any) (any, error) { return float64(length(v)), nil },
		"default": func(v any, args []any) (any, error) {
			if isEmpty(v) && len(args) > 0 {
				return args[0], nil
			}
			return v, nil
		},
		"join": func(v any, args []any) (any, error) {
			items := iterable(v)
			parts := make([]string, len(items))
			for i, it := range items {
				parts[i] = toText(it)
			}
			return strings.Join(parts, argText(args, 0, "")), nil
		},
		"first": func(v any, _ []any) (any, error) {
			if items := iterable(v); len(items) > 0 {
				return items[0], nil
			}
			return nil, nil
		},
		"last": func(v any, _ []any) (any, error) {
			if items := iterable(v); len(items) > 0 {
				return items[len(items)-1], nil
			}
			return nil, nil
		},
		"round": func(v any, args []any) (any, error) {
			n, _ := toNumber(v)
			p := math.Pow(10, math.Max(0, math.Min(10, argNum(args, 0, 0))))
			return math.Round(n*p) / p, nil
		},
		"int": func(v any, _ []any) (any, error) {
			n, _ := toNumber(v)
			return math.Trunc(n), nil
		},
		"float": func(v any, _ []any) (any, error) {
			n, _ := toNumber(v)
			return n, nil
		},
		"abs": func(v any, _ []any) (any, error) {
			n, _ := toNumber(v)
			return math.Abs(n), nil
		},
		"string": func(v any, _ []any) (any, error) { return toText(v), nil },
		"json": func(v any, _ []any) (any, error) {
			b, err := json.Marshal(v)
			return string(b), err
		},
		"truncate": func(v any, args []any) (any, error) {
			s := toText(v)
			n := int(argNum(args, 0, 255))
			if n < 1 || utf8.RuneCountInString(s) <= n {
				return s, nil
			}
			return string([]rune(s)[:n]) + "…", nil
		},
		"replace": func(v any, args []any) (any, error) {
			if len(args) < 2 {
				return nil, errors.New("replace needs two arguments")
			}
			s, from, to := toText(v), toText(args[0]), toText(args[1])
			// Sized before it is built: replacing "" with a big text would
			// allocate gigabytes before write could refuse it.
			if n := strings.Count(s, from); n > 0 && len(to) > len(from) &&
				len(s)+n*(len(to)-len(from)) > maxTemplateOutput {
				return nil, errTemplateTooLarge
			}
			return strings.ReplaceAll(s, from, to), nil
		},
		"split": func(v any, args []any) (any, error) {
			sep := argText(args, 0, "")
			var parts []string
			if sep == "" {
				parts = strings.Fields(toText(v))
			} else {
				parts = strings.Split(toText(v), sep)
			}
			out := make([]any, len(parts))
			for i, p := range parts {
				out[i] = p
			}
			return out, nil
		},
		"sort": func(v any, _ []any) (any, error) {
			items := append([]any{}, iterable(v)...)
			sort.SliceStable(items, func(i, j int) bool {
				c, ok := compare(items[i], items[j])
				return ok && c < 0
			})
			return items, nil
		},
		"reverse": func(v any, _ []any) (any, error) {
			if s, ok := v.(string); ok {
				r := []rune(s)
				for i, j := 0, len(r)-1; i < j; i, j = i+1, j-1 {
					r[i], r[j] = r[j], r[i]
				}
				return string(r), nil
			}
			items := iterable(v)
			out := make([]any, len(items))
			for i, it := range items {
				out[len(items)-1-i] = it
			}
			return out, nil
		},
		"unique": func(v any, _ []any) (any, error) {
			seen := map[string]bool{}
			out := []any{}
			for _, it := range iterable(v) {
				k := toText(it)
				if !seen[k] {
					seen[k] = true
					out = append(out, it)
				}
			}
			return out, nil
		},
		"sum": func(v any, _ []any) (any, error) {
			total := 0.0
			for _, it := range iterable(v) {
				n, _ := toNumber(it)
				total += n
			}
			return total, nil
		},
		"keys": func(v any, _ []any) (any, error) {
			out := []any{}
			for _, it := range iterable(v) {
				if m, ok := it.(map[string]any); ok {
					out = append(out, m["key"])
				}
			}
			return out, nil
		},
		"wordcount": func(v any, _ []any) (any, error) { return float64(len(strings.Fields(toText(v)))), nil },
	}
}
