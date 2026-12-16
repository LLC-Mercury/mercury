package tsstrip

import (
	"sort"
	"strings"
	"unicode/utf8"
)

type kind uint8

const (
	kIdent kind = iota
	kNum
	kStr
	kRegex
	kPunct
	kTmplFull // `text`
	kTmplHead // `text${
	kTmplMid  // }text${
	kTmplTail // }text`
	kEOF
)

type token struct {
	kind     kind
	text     string
	start    int
	end      int
	nlBefore bool // a line break lies between the previous token and this one
}

func (t *token) is(p string) bool { return t.kind == kPunct && t.text == p }
func (t *token) id(s string) bool { return t.kind == kIdent && t.text == s }

// lexer turns source text into tokens. It knows just enough JavaScript to
// tell strings, templates, comments and regular expressions from code.
type lexer struct {
	src      []byte
	pos      int
	toks     []token
	braces   []byte // '{' or '$' (a template substitution)
	lineBase []int
}

var puncts3 = []string{"...", "===", "!==", "**=", "&&=", "||=", "??="}
var puncts2 = []string{"=>", "==", "!=", "&&", "||", "??", "?.", "++", "--", "+=", "-=", "*=", "/=", "%=", "&=", "|=", "^=", "**", "<="}

// Note: "<" and ">" are always single tokens so that nested generic types
// (Array<Array<number>>) close one level at a time.

func isIdentStart(c byte) bool {
	return c == '$' || c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= 0x80 || c == '#'
}

func isIdentPart(c byte) bool { return isIdentStart(c) || c >= '0' && c <= '9' }

// regexAllowed says whether a "/" after prev starts a regular expression.
func regexAllowed(prev *token) bool {
	if prev == nil {
		return true
	}
	switch prev.kind {
	case kNum, kStr, kRegex, kTmplFull, kTmplTail:
		return false
	case kIdent:
		return keywordBeforeExpr[prev.text]
	case kPunct:
		switch prev.text {
		case ")", "]", "++", "--":
			return false
		}
	}
	return true
}

var keywordBeforeExpr = map[string]bool{
	"return": true, "typeof": true, "instanceof": true, "in": true, "of": true, "new": true, "delete": true, "void": true,
	"throw": true, "case": true, "do": true, "else": true, "yield": true, "await": true,
}

func (lx *lexer) lex() *Error {
	lx.lineBase = []int{0}
	for i, c := range lx.src {
		if c == '\n' {
			lx.lineBase = append(lx.lineBase, i+1)
		}
	}
	for {
		nl, err := lx.skipSpace()
		if err != nil {
			return err
		}
		if lx.pos >= len(lx.src) {
			lx.toks = append(lx.toks, token{kind: kEOF, start: len(lx.src), end: len(lx.src), nlBefore: nl})
			return nil
		}
		start := lx.pos
		c := lx.src[lx.pos]
		var prev *token
		if n := len(lx.toks); n > 0 {
			prev = &lx.toks[n-1]
		}
		t := token{start: start, nlBefore: nl}
		switch {
		case isIdentStart(c):
			for lx.pos < len(lx.src) && isIdentPart(lx.src[lx.pos]) {
				lx.pos++
			}
			t.kind = kIdent
		case c >= '0' && c <= '9' || c == '.' && lx.pos+1 < len(lx.src) && lx.src[lx.pos+1] >= '0' && lx.src[lx.pos+1] <= '9':
			lx.scanNumber()
			t.kind = kNum
		case c == '"' || c == '\'':
			if err := lx.scanString(c); err != nil {
				return err
			}
			t.kind = kStr
		case c == '`':
			lx.pos++
			t.kind = lx.scanTemplate(true)
			if t.kind == kEOF {
				return lx.errAt(start, "unterminated template string")
			}
		case c == '/' && regexAllowed(prev):
			if lx.scanRegex() {
				t.kind = kRegex
			} else {
				lx.pos++
				t.kind = kPunct
			}
		case c == '{':
			lx.braces = append(lx.braces, '{')
			lx.pos++
			t.kind = kPunct
		case c == '}':
			if n := len(lx.braces); n > 0 && lx.braces[n-1] == '$' {
				lx.braces = lx.braces[:n-1]
				lx.pos++
				t.kind = lx.scanTemplate(false)
				if t.kind == kEOF {
					return lx.errAt(start, "unterminated template string")
				}
			} else {
				if n > 0 {
					lx.braces = lx.braces[:n-1]
				}
				lx.pos++
				t.kind = kPunct
			}
		default:
			lx.scanPunct()
			t.kind = kPunct
		}
		t.end = lx.pos
		t.text = string(lx.src[t.start:t.end])
		lx.toks = append(lx.toks, t)
	}
}

func (lx *lexer) errAt(off int, msg string) *Error {
	line, col := lx.position(off)
	return &Error{Line: line, Col: col, Msg: msg}
}

func (lx *lexer) position(off int) (line, col int) {
	i := sort.Search(len(lx.lineBase), func(i int) bool { return lx.lineBase[i] > off }) - 1
	if i < 0 {
		i = 0
	}
	return i + 1, utf8.RuneCount(lx.src[lx.lineBase[i]:off]) + 1
}

// skipSpace skips blanks and comments and reports whether a line break was among them.
func (lx *lexer) skipSpace() (bool, *Error) {
	nl := false
	for lx.pos < len(lx.src) {
		c := lx.src[lx.pos]
		switch {
		case c == '\n':
			nl = true
			lx.pos++
		case c == ' ' || c == '\t' || c == '\r' || c == '\v' || c == '\f':
			lx.pos++
		case c == '/' && lx.pos+1 < len(lx.src) && lx.src[lx.pos+1] == '/':
			for lx.pos < len(lx.src) && lx.src[lx.pos] != '\n' {
				lx.pos++
			}
		case c == '/' && lx.pos+1 < len(lx.src) && lx.src[lx.pos+1] == '*':
			start := lx.pos
			end := strings.Index(string(lx.src[lx.pos+2:]), "*/")
			if end < 0 {
				return nl, lx.errAt(start, "unterminated comment")
			}
			if strings.Contains(string(lx.src[lx.pos:lx.pos+2+end]), "\n") {
				nl = true
			}
			lx.pos += end + 4
		case c == 0xC2 && lx.pos+1 < len(lx.src) && lx.src[lx.pos+1] == 0xA0: // no-break space
			lx.pos += 2
		case c == 0xE2 && lx.pos+2 < len(lx.src) && lx.src[lx.pos+1] == 0x80 && (lx.src[lx.pos+2] == 0xA8 || lx.src[lx.pos+2] == 0xA9):
			nl = true // U+2028 and U+2029 end a line in JavaScript
			lx.pos += 3
		default:
			return nl, nil
		}
	}
	return nl, nil
}

func (lx *lexer) scanNumber() {
	for lx.pos < len(lx.src) {
		c := lx.src[lx.pos]
		switch {
		case c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c == '_':
			if (c == 'e' || c == 'E') && lx.pos+1 < len(lx.src) && (lx.src[lx.pos+1] == '+' || lx.src[lx.pos+1] == '-') && !hexStart(lx.src, lx.pos) {
				lx.pos++
			}
			lx.pos++
		case c == '.':
			lx.pos++
		default:
			return
		}
	}
}

// hexStart reports whether the number being scanned at pos began with 0x (where e is a digit).
func hexStart(src []byte, pos int) bool {
	i := pos
	for i > 0 && (src[i-1] >= '0' && src[i-1] <= '9' || src[i-1] >= 'a' && src[i-1] <= 'z' || src[i-1] >= 'A' && src[i-1] <= 'Z' || src[i-1] == '_') {
		i--
	}
	return i+1 < len(src) && src[i] == '0' && (src[i+1] == 'x' || src[i+1] == 'X')
}

func (lx *lexer) scanString(q byte) *Error {
	start := lx.pos
	lx.pos++
	for lx.pos < len(lx.src) {
		switch lx.src[lx.pos] {
		case '\\':
			lx.pos += 2
			continue
		case q:
			lx.pos++
			return nil
		case '\n':
			return lx.errAt(start, "unterminated string")
		}
		lx.pos++
	}
	return lx.errAt(start, "unterminated string")
}

// scanTemplate reads template text from lx.pos, after a backtick (first) or a
// closing brace of a substitution.
func (lx *lexer) scanTemplate(first bool) kind {
	for lx.pos < len(lx.src) {
		switch c := lx.src[lx.pos]; {
		case c == '\\':
			lx.pos += 2
			continue
		case c == '`':
			lx.pos++
			if first {
				return kTmplFull
			}
			return kTmplTail
		case c == '$' && lx.pos+1 < len(lx.src) && lx.src[lx.pos+1] == '{':
			lx.pos += 2
			lx.braces = append(lx.braces, '$')
			if first {
				return kTmplHead
			}
			return kTmplMid
		}
		lx.pos++
	}
	return kEOF
}

func (lx *lexer) scanRegex() bool {
	i := lx.pos + 1
	inClass := false
	for i < len(lx.src) {
		switch c := lx.src[i]; {
		case c == '\n':
			return false
		case c == '\\':
			i++
		case c == '[':
			inClass = true
		case c == ']':
			inClass = false
		case c == '/' && !inClass:
			i++
			for i < len(lx.src) && isIdentPart(lx.src[i]) {
				i++
			}
			lx.pos = i
			return true
		}
		i++
	}
	return false
}

func (lx *lexer) scanPunct() {
	rest := lx.src[lx.pos:]
	for _, p := range puncts3 {
		if len(rest) >= 3 && string(rest[:3]) == p {
			lx.pos += 3
			return
		}
	}
	for _, p := range puncts2 {
		if len(rest) >= 2 && string(rest[:2]) == p {
			// "?." followed by a digit is a conditional and a number: a?.5:1
			if p == "?." && len(rest) >= 3 && rest[2] >= '0' && rest[2] <= '9' {
				break
			}
			lx.pos += 2
			return
		}
	}
	_, w := utf8.DecodeRune(rest)
	lx.pos += w
}

// match pairs every opening bracket with its closing one; -1 for the rest.
func match(toks []token) ([]int, *Error) {
	m := make([]int, len(toks))
	for i := range m {
		m[i] = -1
	}
	var stack []int
	for i, t := range toks {
		switch {
		case t.is("(") || t.is("[") || t.is("{") || t.kind == kTmplHead:
			stack = append(stack, i)
		case t.is(")") || t.is("]") || t.is("}") || t.kind == kTmplTail || t.kind == kTmplMid:
			if len(stack) == 0 {
				return nil, nil // unbalanced: the JavaScript engine will report it
			}
			o := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			m[o], m[i] = i, o
			if t.kind == kTmplMid {
				stack = append(stack, i) // closes one piece, opens the next
			}
		}
	}
	if len(stack) > 0 {
		return nil, nil
	}
	return m, nil
}
