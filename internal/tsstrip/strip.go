// Package tsstrip turns the common subset of TypeScript into JavaScript by
// blanking out the type syntax. It does not check types and does not rewrite
// anything: every removed character becomes a space (line breaks stay), so
// line numbers, and nearly all column numbers, of the JavaScript that runs
// match the TypeScript the person wrote.
//
// Supported: type annotations on variables, parameters (optional ?, this),
// return types and class properties; interface and type declarations (also
// exported); `as` and `satisfies` casts including `as const`; type arguments
// and type parameters of functions, methods, arrows, classes and calls; the
// non-null assertion `x!`; definite assignment `let x!: T`; implements
// clauses; accessibility modifiers (public, private, protected, readonly,
// override) on class members; `import type` and `export type`.
//
// Refused with a clear message, because they need more than removing text:
// enum, namespace and module, declare, abstract classes, decorators,
// parameter properties (constructor(private x)), function overload
// signatures, angle-bracket assertions (<T>x), index signatures in classes,
// and import and export of modules.
package tsstrip

import (
	"fmt"
)

// Error is a problem with the TypeScript text; Line and Col start at 1.
type Error struct {
	Line, Col int
	Msg       string
}

func (e *Error) Error() string { return fmt.Sprintf("line %d: %s", e.Line, e.Msg) }

// MaxSource bounds the text Strip accepts.
const MaxSource = 1 << 20

// Strip returns src with its type syntax replaced by spaces.
func Strip(src string) (string, error) {
	if len(src) > MaxSource {
		return "", &Error{Line: 1, Col: 1, Msg: "the code is too long"}
	}
	lx := &lexer{src: []byte(src)}
	if err := lx.lex(); err != nil {
		return "", err
	}
	m, _ := match(lx.toks)
	if m == nil {
		// Unbalanced brackets: nothing sensible to strip; the engine reports the syntax error.
		return src, nil
	}
	s := &stripper{lx: lx, toks: lx.toks, match: m, removed: make([]bool, len(lx.toks)),
		paramsAt: map[int]int{}, classBody: map[int]bool{}, headerClose: map[int]bool{}, handled: map[int]bool{}}
	s.run()
	if s.err != nil {
		return "", s.err
	}
	out := []byte(src)
	for i, t := range s.toks {
		if s.removed[i] {
			for j := t.start; j < t.end; j++ {
				if out[j] != '\n' && out[j] != '\r' {
					out[j] = ' '
				}
			}
		}
	}
	return string(out), nil
}

type stripper struct {
	lx      *lexer
	toks    []token
	match   []int
	removed []bool
	err     *Error

	paramsAt    map[int]int // "(" index -> 1 definitely a parameter list, 2 maybe (after type arguments)
	classBody   map[int]bool
	headerClose map[int]bool // ")" of if/while/for/switch/with/catch headers
	handled     map[int]bool // class members already looked at

	// walking state
	depth   int
	ternary []int  // pending "?" per bracket depth
	kinds   []byte // 'c' for a class body, 'b' for other brackets
	decls   []int  // bracket depths of variable declarations still open
}

func (s *stripper) refuse(i int, msg string) {
	if s.err == nil {
		line, col := s.lx.position(s.toks[i].start)
		s.err = &Error{Line: line, Col: col, Msg: msg}
	}
}

func (s *stripper) fail(i int, msg string) { s.refuse(i, msg) }

func (s *stripper) remove(a, b int) {
	for i := a; i < b && i < len(s.toks); i++ {
		s.removed[i] = true
	}
}

func (s *stripper) at(i int) *token {
	if i < 0 {
		return &token{kind: kEOF}
	}
	if i >= len(s.toks) {
		return &s.toks[len(s.toks)-1]
	}
	return &s.toks[i]
}

// prevKept is the index of the nearest earlier token that is still in the output.
func (s *stripper) prevKept(i int) int {
	for j := i - 1; j >= 0; j-- {
		if !s.removed[j] {
			return j
		}
	}
	return -1
}

var notExprEnd = map[string]bool{
	"return": true, "typeof": true, "instanceof": true, "in": true, "of": true, "new": true, "delete": true, "void": true,
	"throw": true, "case": true, "do": true, "else": true, "yield": true, "await": true, "extends": true, "default": true,
	"var": true, "let": true, "const": true, "if": true, "for": true, "while": true, "switch": true, "with": true,
	"function": true, "class": true, "import": true, "export": true, "catch": true, "try": true, "finally": true,
	"break": true, "continue": true,
}

var statementKeywords = map[string]bool{
	"if": true, "for": true, "while": true, "switch": true, "with": true, "catch": true, "function": true, "return": true,
	"typeof": true, "new": true, "delete": true, "void": true, "throw": true, "await": true, "yield": true, "in": true, "of": true,
	"instanceof": true, "case": true, "else": true, "do": true, "class": true, "super": false,
}

// endsExpr reports whether tok can be the last token of an expression.
func (s *stripper) endsExpr(i int, braceToo bool) bool {
	if i < 0 {
		return false
	}
	t := &s.toks[i]
	switch t.kind {
	case kIdent:
		return !notExprEnd[t.text]
	case kNum, kStr, kRegex, kTmplFull, kTmplTail:
		return true
	case kPunct:
		switch t.text {
		case ")":
			return !s.headerClose[i]
		case "]":
			return true
		case "}":
			return braceToo
		}
	}
	return false
}

func (s *stripper) run() {
	for i := 0; i < len(s.toks) && s.err == nil; i++ {
		if s.removed[i] {
			continue
		}
		t := &s.toks[i]
		if t.kind == kEOF {
			break
		}
		s.noteNewline(i)
		switch t.kind {
		case kIdent:
			i = s.ident(i)
		case kPunct:
			i = s.punct(i)
		case kTmplHead:
			s.open(i, 'b')
		case kTmplMid:
			s.close()
			s.open(i, 'b')
		case kTmplTail:
			s.close()
		}
	}
}

func (s *stripper) open(i int, kind byte) {
	s.depth++
	s.ternary = append(s.ternary[:min(len(s.ternary), s.depth-1)], 0)
	for len(s.kinds) < s.depth {
		s.kinds = append(s.kinds, 'b')
	}
	s.kinds[s.depth-1] = kind
}

func (s *stripper) close() {
	if s.depth > 0 {
		s.depth--
	}
	for len(s.decls) > 0 && s.decls[len(s.decls)-1] > s.depth {
		s.decls = s.decls[:len(s.decls)-1]
	}
}

func (s *stripper) pending() int {
	if s.depth < len(s.ternary) {
		return s.ternary[s.depth]
	}
	return 0
}

func (s *stripper) setPending(d int) {
	for len(s.ternary) <= s.depth {
		s.ternary = append(s.ternary, 0)
	}
	s.ternary[s.depth] = max(d, 0)
}

func (s *stripper) inClass() bool {
	return s.depth > 0 && s.depth <= len(s.kinds) && s.kinds[s.depth-1] == 'c'
}

// noteNewline ends a variable declaration list that a line break finished.
func (s *stripper) noteNewline(i int) {
	if len(s.decls) == 0 || s.decls[len(s.decls)-1] != s.depth || !s.toks[i].nlBefore {
		return
	}
	p := s.prevKept(i)
	t := &s.toks[i]
	if s.endsExpr(p, false) && (t.kind == kIdent || t.kind == kNum || t.kind == kStr) {
		s.decls = s.decls[:len(s.decls)-1]
	}
}

func (s *stripper) ident(i int) int {
	t := &s.toks[i]
	p := s.prevKept(i)
	afterDot := p >= 0 && (s.toks[p].is(".") || s.toks[p].is("?."))
	if afterDot {
		return i
	}
	n1, n2 := s.at(i+1), s.at(i+2)
	if s.inClass() && !s.handled[i] && s.memberStart(i) {
		if j := s.member(i); s.err != nil {
			return i
		} else if j > i {
			s.handled[j] = true
		}
		if s.removed[i] {
			return i
		}
	}
	switch t.text {
	case "interface":
		if n1.kind == kIdent && (n2.is("{") || n2.is("<") || n2.id("extends")) && !n1.nlBefore {
			j := i + 2
			for j < len(s.toks) && !s.toks[j].is("{") {
				if s.toks[j].is("<") {
					if e := s.skipAngle(j); e > 0 {
						j = e
						continue
					}
				}
				j++
			}
			if j < len(s.toks) && s.match[j] > 0 {
				s.remove(i, s.match[j]+1)
				return s.match[j]
			}
		}
	case "type":
		if n1.kind == kIdent && !n1.nlBefore && (n2.is("=") || n2.is("<")) {
			j := i + 2
			if n2.is("<") {
				if j = s.skipAngle(i + 2); j < 0 || !s.at(j).is("=") {
					s.fail(i, "cannot read this type declaration")
					return i
				}
			}
			e := s.skipType(j + 1)
			if e < 0 {
				s.fail(i, "cannot read this type declaration")
				return i
			}
			if s.at(e).is(";") {
				e++
			}
			s.remove(i, e)
			return e - 1
		}
	case "enum":
		if n1.kind == kIdent && n2.is("{") {
			s.refuse(i, "enum is not supported in TypeScript code steps: use a plain object with `as const` instead")
		}
	case "namespace", "module":
		if n1.kind == kIdent && !n1.nlBefore && (n2.is("{") || n2.is(".")) {
			s.refuse(i, t.text+" is not supported in TypeScript code steps")
		}
	case "declare":
		if n1.kind == kIdent && !n1.nlBefore {
			s.refuse(i, "declare is not supported in TypeScript code steps: remove the declaration")
		}
	case "abstract":
		if n1.id("class") {
			s.refuse(i, "abstract classes are not supported in TypeScript code steps")
		}
	case "import":
		if !n1.is(":") && !n1.is(",") && !n1.is("}") {
			return s.importStmt(i)
		}
	case "export":
		if !n1.is(":") && !n1.is(",") && !n1.is("}") && !n1.is("=") {
			return s.exportStmt(i)
		}
	case "class":
		s.class(i)
	case "function":
		s.function(i)
	case "let", "const", "var":
		if t.text == "const" && n1.id("enum") {
			s.refuse(i, "enum is not supported in TypeScript code steps: use a plain object with `as const` instead")
			return i
		}
		if n1.kind == kIdent || n1.is("{") || n1.is("[") {
			s.decl(i + 1)
			s.decls = append(s.decls, s.depth)
		}
	case "as", "satisfies":
		if p >= 0 && s.endsExpr(p, true) && !t.nlBefore && s.startsType(i+1) {
			e := s.skipType(i + 1)
			if e < 0 {
				s.fail(i, "cannot read the type after `"+t.text+"`")
				return i
			}
			s.remove(i, e)
			return e - 1
		}
	}
	return i
}

func (s *stripper) startsType(i int) bool {
	t := s.at(i)
	switch t.kind {
	case kIdent, kStr, kNum, kTmplFull, kTmplHead:
		return true
	case kPunct:
		return t.text == "(" || t.text == "{" || t.text == "[" || t.text == "-" || t.text == "<"
	}
	return false
}

func (s *stripper) punct(i int) int {
	t := &s.toks[i]
	switch t.text {
	case "(":
		p := s.prevKept(i)
		if p >= 0 && s.toks[p].kind == kIdent {
			switch s.toks[p].text {
			case "if", "while", "for", "switch", "with", "catch":
				if m := s.match[i]; m > 0 {
					s.headerClose[m] = true
				}
			}
		}
		s.params(i)
		s.open(i, 'b')
	case "[":
		if s.inClass() && s.memberStart(i) && s.at(i+1).kind == kIdent && s.at(i+2).is(":") {
			s.refuse(i, "index signatures in classes are not supported in TypeScript code steps")
		}
		s.open(i, 'b')
	case "{":
		if s.classBody[i] {
			s.open(i, 'c')
		} else {
			s.open(i, 'b')
		}
	case ")", "]", "}":
		s.close()
	case "?":
		s.setPending(s.pending() + 1)
	case ":":
		s.setPending(s.pending() - 1)
	case ";":
		if n := len(s.decls); n > 0 && s.decls[n-1] == s.depth {
			s.decls = s.decls[:n-1]
		}
	case ",":
		if n := len(s.decls); n > 0 && s.decls[n-1] == s.depth {
			s.decl(i + 1)
		}
	case "!":
		p := s.prevKept(i)
		if p >= 0 && s.endsExpr(p, false) && !s.at(i+1).is("=") {
			s.remove(i, i+1)
		}
	case "<":
		return s.angle(i)
	}
	return i
}

// angle handles "<" that opens type arguments or type parameters.
func (s *stripper) angle(i int) int {
	p := s.prevKept(i)
	if p >= 0 && s.toks[p].kind == kIdent && !notExprEnd[s.toks[p].text] {
		// f<T>(x), new Map<K, V>(), method<T>(x): type arguments before a call or parameter list.
		if e := s.skipAngleChecked(i); e > 0 && (s.at(e).is("(") || s.at(e).kind == kTmplFull || s.at(e).kind == kTmplHead) {
			s.remove(i, e)
			if s.at(e).is("(") {
				if _, ok := s.paramsAt[e]; !ok {
					s.paramsAt[e] = 2
				}
			}
			return e - 1
		}
		return i
	}
	// <T>(x: T) => x : a generic arrow function at the start of an expression
	if n1, n2 := s.at(i+1), s.at(i+2); n1.kind == kIdent && (n2.is(",") || n2.is(">") || n2.id("extends") || n2.is("=")) {
		if e := s.skipAngleChecked(i); e > 0 && s.at(e).is("(") {
			s.remove(i, e)
			s.paramsAt[e] = 2
			return e - 1
		}
	}
	return i
}

// importStmt removes `import type ...`, refuses real imports.
func (s *stripper) importStmt(i int) int {
	n1 := s.at(i + 1)
	if n1.id("type") && !s.at(i+2).is("=") && !s.at(i+2).is(",") && !s.at(i+2).id("from") {
		for j := i + 2; j < len(s.toks) && j < i+4000; j++ {
			if s.toks[j].kind == kStr {
				e := j + 1
				if s.at(e).is(";") {
					e++
				}
				s.remove(i, e)
				return e - 1
			}
			if s.toks[j].is("{") && s.match[j] > 0 {
				j = s.match[j]
			}
		}
	}
	s.refuse(i, "import is not supported in the Code step: the code runs alone, without modules (`import type` is fine)")
	return i
}

func (s *stripper) exportStmt(i int) int {
	n1, n2 := s.at(i+1), s.at(i+2)
	switch {
	case n1.id("interface"):
		s.remove(i, i+1)
	case n1.id("type") && n2.is("{"):
		e := s.match[i+2] + 1
		if s.at(e).id("from") && s.at(e+1).kind == kStr {
			e += 2
		}
		if s.at(e).is(";") {
			e++
		}
		s.remove(i, e)
		return e - 1
	case n1.id("type") && n2.kind == kIdent:
		s.remove(i, i+1)
	default:
		s.refuse(i, "export is not supported in the Code step: define function main(input) and return an object")
	}
	return i
}

// function strips the type parameters of `function name<T>(`.
func (s *stripper) function(i int) {
	j := i + 1
	if s.at(j).is("*") {
		j++
	}
	if s.at(j).kind == kIdent && !s.at(j).is("(") {
		j++
	}
	if s.at(j).is("<") {
		e := s.skipAngle(j)
		if e < 0 {
			s.fail(j, "cannot read the type parameters")
			return
		}
		s.remove(j, e)
		j = e
	}
	if s.at(j).is("(") {
		s.paramsAt[j] = 1
	}
}

// class strips type parameters, type arguments of the base class and the implements clause.
func (s *stripper) class(i int) {
	j := i + 1
	if s.at(j).kind == kIdent && !s.at(j).id("extends") && !s.at(j).id("implements") {
		j++
	}
	if s.at(j).is("<") {
		e := s.skipAngle(j)
		if e < 0 {
			s.fail(j, "cannot read the type parameters")
			return
		}
		s.remove(j, e)
		j = e
	}
	if s.at(j).id("extends") {
		j++
		for j < len(s.toks) && !s.toks[j].is("{") && !s.toks[j].id("implements") && s.toks[j].kind != kEOF {
			switch {
			case s.toks[j].is("<"):
				e := s.skipAngle(j)
				if e < 0 {
					s.fail(j, "cannot read the type arguments")
					return
				}
				s.remove(j, e)
				j = e
				continue
			case s.toks[j].is("(") && s.match[j] > 0:
				j = s.match[j]
			}
			j++
		}
	}
	if s.at(j).id("implements") {
		e := j
		for e < len(s.toks) && !s.toks[e].is("{") && s.toks[e].kind != kEOF {
			e++
		}
		s.remove(j, e)
		j = e
	}
	if s.at(j).is("{") {
		s.classBody[j] = true
	}
}

// memberStart reports whether token i begins a member of the class body being walked.
func (s *stripper) memberStart(i int) bool {
	p := s.prevKept(i)
	if p < 0 {
		return false
	}
	pt := &s.toks[p]
	switch {
	case pt.is("{") && s.classBody[p]:
		return true
	case pt.is(";") || pt.is("}"):
		return true
	case pt.is("@"):
		return false
	}
	return s.toks[i].nlBefore && s.endsExpr(p, false)
}

var memberModifiers = map[string]bool{"public": true, "private": true, "protected": true, "readonly": true, "override": true}

// member strips modifiers and annotations of one class member that starts at
// i and returns the index of its name token.
func (s *stripper) member(i int) int {
	j := i
	for {
		t := s.at(j)
		if t.kind != kIdent {
			break
		}
		nx := s.at(j + 1)
		named := nx.kind == kIdent || nx.kind == kStr || nx.kind == kNum || nx.is("[") || nx.is("*") || nx.is("{")
		if !named || nx.nlBefore && !memberModifiers[t.text] {
			break
		}
		switch {
		case memberModifiers[t.text]:
			s.remove(j, j+1)
		case t.text == "abstract" || t.text == "declare" || t.text == "accessor":
			s.refuse(j, t.text+" class members are not supported in TypeScript code steps")
			return j
		case t.text == "static" || t.text == "async" || t.text == "get" || t.text == "set":
		default:
			named = false
		}
		if !named {
			break
		}
		j++
	}
	t := s.at(j)
	switch {
	case t.is("@"):
		s.refuse(j, "decorators are not supported in TypeScript code steps")
		return j
	case t.is("["):
		m := s.match[j]
		if m > 0 && s.at(j+1).kind == kIdent && s.at(j+2).is(":") && s.at(m+1).is(":") {
			s.refuse(j, "index signatures in classes are not supported in TypeScript code steps")
			return j
		}
		j = m
	case t.kind == kIdent || t.kind == kStr || t.kind == kNum:
	default:
		return i
	}
	// after the name: ? or ! markers and a type
	k := j + 1
	if (s.at(k).is("?") || s.at(k).is("!")) && (s.at(k+1).is(":") || s.at(k+1).is("=") || s.at(k+1).is(";") || s.at(k+1).is("(") || s.at(k+1).nlBefore) {
		s.remove(k, k+1)
		k++
	}
	if s.at(k).is(":") {
		e := s.skipType(k + 1)
		if e < 0 {
			s.fail(k, "cannot read this type")
			return j
		}
		s.remove(k, e)
	}
	return j
}

// decl strips the annotation of the variable declarator that starts at i.
func (s *stripper) decl(i int) {
	j := i
	t := s.at(j)
	switch {
	case t.kind == kIdent && !notExprEnd[t.text]:
		j++
	case t.is("{") || t.is("["):
		if m := s.match[j]; m > 0 {
			j = m + 1
		} else {
			return
		}
	default:
		return
	}
	if s.at(j).is("!") && s.at(j+1).is(":") {
		s.remove(j, j+1)
		j++
	}
	if s.at(j).is(":") {
		e := s.skipType(j + 1)
		if e < 0 {
			s.fail(j, "cannot read this type")
			return
		}
		s.remove(j, e)
	}
}

// params looks at a "(" and, when it opens a parameter list, strips the
// annotations in it and the return type after it.
func (s *stripper) params(i int) {
	m := s.match[i]
	if m < 0 {
		return
	}
	next := s.at(m + 1)
	p := s.prevKept(i)
	kindOf := s.paramsAt[i]
	retEnd := -1
	if next.is(":") && (kindOf == 1 || s.pending() == 0) && !(p >= 0 && s.toks[p].id("case")) {
		retEnd = s.skipType(m + 2)
	}
	endsBody := retEnd > 0 && (s.at(retEnd).is("=>") || s.at(retEnd).is("{"))
	isParams := false
	switch {
	case kindOf == 1, next.is("=>"), p >= 0 && s.toks[p].id("catch"):
		isParams = true
	case next.is("{") && p >= 0 && s.toks[p].kind == kIdent && !statementKeywords[s.toks[p].text]:
		isParams = true // a method: name(...) {
	case next.is(":"):
		isParams = endsBody // an arrow function or a method with a return type
	}
	if !isParams {
		if retEnd > 0 && s.at(retEnd).is(";") && s.inClass() && p >= 0 && s.toks[p].kind == kIdent {
			s.refuse(i, "method signatures without a body are not supported in TypeScript code steps")
		}
		return
	}
	if retEnd > 0 && (endsBody || kindOf == 1) {
		if !endsBody {
			s.refuse(i, "function overloads and signatures without a body are not supported in TypeScript code steps")
			return
		}
		s.remove(m+1, retEnd)
	} else if next.is(":") && kindOf == 1 {
		s.fail(m+1, "cannot read this return type")
		return
	}
	s.paramList(i, m)
}

var paramModifiers = map[string]bool{"public": true, "private": true, "protected": true, "readonly": true, "override": true}

func (s *stripper) paramList(open, close int) {
	k := open + 1
	for k < close && s.err == nil {
		t := s.at(k)
		// parameter properties
		if t.kind == kIdent && paramModifiers[t.text] && (s.at(k+1).kind == kIdent || s.at(k+1).is("{") || s.at(k+1).is("[")) {
			s.refuse(k, "parameter properties (a modifier on a constructor parameter) are not supported in TypeScript code steps: assign the field in the constructor")
			return
		}
		if t.id("this") && s.at(k+1).is(":") {
			e := s.skipType(k + 2)
			if e < 0 {
				s.fail(k, "cannot read this type")
				return
			}
			if s.at(e).is(",") {
				e++
			}
			s.remove(k, e)
			k = e
			continue
		}
		if t.is("...") {
			k++
			t = s.at(k)
		}
		switch {
		case t.kind == kIdent:
			k++
		case t.is("{") || t.is("["):
			if s.match[k] < 0 {
				return
			}
			k = s.match[k] + 1
		default:
			return
		}
		if s.at(k).is("?") && (s.at(k+1).is(":") || s.at(k+1).is(",") || k+1 == close || s.at(k+1).is("=")) {
			s.remove(k, k+1)
			k++
		}
		if s.at(k).is(":") {
			e := s.skipType(k + 1)
			if e < 0 || e > close {
				s.fail(k, "cannot read this type")
				return
			}
			s.remove(k, e)
			k = e
		}
		// default value, then the comma
		for k < close && !s.at(k).is(",") {
			switch {
			case s.toks[k].kind == kTmplHead || s.toks[k].is("(") || s.toks[k].is("[") || s.toks[k].is("{"):
				if s.match[k] < 0 {
					return
				}
				k = s.templateEnd(k)
			}
			k++
		}
		k++ // the comma
	}
}

// templateEnd returns the index of the token that closes the group opened at i.
func (s *stripper) templateEnd(i int) int {
	if s.toks[i].kind != kTmplHead {
		return s.match[i]
	}
	j := i
	for {
		m := s.match[j]
		if m < 0 {
			return j
		}
		if s.toks[m].kind == kTmplMid {
			j = m
			continue
		}
		return m
	}
}
