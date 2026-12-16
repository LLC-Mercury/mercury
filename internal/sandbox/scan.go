package sandbox

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// rawImport is the conservative fallback: the exact import token followed by
// "(" or "." once comments are dropped.
var rawImport = regexp.MustCompile(`(^|[^\pL\pN_$.])import\s*[(.]`)
var lineComment = regexp.MustCompile(`//[^\n]*`)
var blockComment = regexp.MustCompile(`(?s)/\*.*?\*/`)

// usesImport reports whether the code can reach a module: an import(...)
// call, import.meta or a static import. The word inside a string, a comment,
// a template text or a property name is fine.
func usesImport(code string) bool {
	s := &scanner{src: code}
	if s.code(false) {
		return true
	}
	if s.unsure {
		stripped := blockComment.ReplaceAllString(code, " ")
		stripped = lineComment.ReplaceAllString(stripped, "")
		return rawImport.MatchString(stripped)
	}
	return false
}

type scanner struct {
	src    string
	i      int
	prev   string // last significant token: "" (none), "id:<word>", "num", or a punctuator
	unsure bool   // a "/" after ")" or "}" could not be classified
}

var regexAfterWord = map[string]bool{
	"return": true, "typeof": true, "instanceof": true, "in": true, "of": true, "new": true,
	"delete": true, "void": true, "throw": true, "case": true, "do": true, "else": true,
	"yield": true, "await": true,
}

func isIdentStart(r rune) bool {
	return r == '_' || r == '$' || unicode.IsLetter(r)
}

func isIdentPart(r rune) bool {
	return isIdentStart(r) || unicode.IsDigit(r)
}

// code scans code; with inTemplate it returns at the "}" that closes a ${.
// It reports true when import access was found.
func (s *scanner) code(inTemplate bool) bool {
	depth := 0
	for s.i < len(s.src) {
		c := s.src[s.i]
		switch {
		case c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f' || c == '\v':
			s.i++
		case c == '/' && s.peek(1) == '/':
			s.skipLine()
		case c == '/' && s.peek(1) == '*':
			s.skipBlock()
		case c == '\'' || c == '"':
			s.skipString(c)
			s.prev = "num"
		case c == '`':
			s.i++
			if s.template() {
				return true
			}
			s.prev = "num"
		case c == '/':
			if s.regexAllowed() {
				s.skipRegex()
				s.prev = "num"
			} else {
				if s.prev == ")" || s.prev == "}" {
					s.unsure = true
				}
				s.i++
				s.prev = "/"
			}
		case c == '{':
			depth++
			s.i++
			s.prev = "{"
		case c == '}':
			if inTemplate && depth == 0 {
				s.i++
				return false
			}
			depth--
			s.i++
			s.prev = "}"
		default:
			r, size := utf8.DecodeRuneInString(s.src[s.i:])
			if isIdentStart(r) || r == '\\' {
				start := s.i
				for s.i < len(s.src) {
					r, size := utf8.DecodeRuneInString(s.src[s.i:])
					if !isIdentPart(r) && r != '\\' {
						break
					}
					s.i += size
				}
				word := s.src[start:s.i]
				if word == "import" && s.prev != "." && s.importUse() {
					return true
				}
				s.prev = "id:" + word
				continue
			}
			if unicode.IsDigit(r) {
				for s.i < len(s.src) {
					r, size := utf8.DecodeRuneInString(s.src[s.i:])
					if !isIdentPart(r) && r != '.' {
						break
					}
					s.i += size
				}
				s.prev = "num"
				continue
			}
			s.i += size
			s.prev = string(r)
		}
	}
	return false
}

// importUse looks at what follows an import token.
func (s *scanner) importUse() bool {
	j := s.i
	for j < len(s.src) {
		switch {
		case strings.IndexByte(" \t\r\n\f\v", s.src[j]) >= 0:
			j++
		case strings.HasPrefix(s.src[j:], "//"):
			for j < len(s.src) && s.src[j] != '\n' {
				j++
			}
		case strings.HasPrefix(s.src[j:], "/*"):
			end := strings.Index(s.src[j+2:], "*/")
			if end < 0 {
				return false
			}
			j += end + 4
		default:
			next, _ := utf8.DecodeRuneInString(s.src[j:])
			switch next {
			case '(', '.', '*', '{', '\'', '"', '`':
				return true
			}
			return isIdentStart(next) || next == '\\'
		}
	}
	return false
}

func (s *scanner) peek(n int) byte {
	if s.i+n < len(s.src) {
		return s.src[s.i+n]
	}
	return 0
}

func (s *scanner) skipLine() {
	for s.i < len(s.src) && s.src[s.i] != '\n' {
		s.i++
	}
}

func (s *scanner) skipBlock() {
	end := strings.Index(s.src[s.i+2:], "*/")
	if end < 0 {
		s.i = len(s.src)
		return
	}
	s.i += end + 4
}

func (s *scanner) skipString(q byte) {
	s.i++
	for s.i < len(s.src) {
		switch s.src[s.i] {
		case '\\':
			s.i += 2
			continue
		case q:
			s.i++
			return
		case '\n':
			return
		}
		s.i++
	}
}

// template scans template text after the opening backtick.
func (s *scanner) template() bool {
	for s.i < len(s.src) {
		switch {
		case s.src[s.i] == '\\':
			s.i += 2
		case s.src[s.i] == '`':
			s.i++
			return false
		case s.src[s.i] == '$' && s.peek(1) == '{':
			s.i += 2
			saved := s.prev
			s.prev = ""
			if s.code(true) {
				return true
			}
			s.prev = saved
		default:
			s.i++
		}
	}
	return false
}

func (s *scanner) regexAllowed() bool {
	switch {
	case s.prev == "":
		return true
	case s.prev == "num", s.prev == ")", s.prev == "]", s.prev == "}":
		return false
	case strings.HasPrefix(s.prev, "id:"):
		return regexAfterWord[s.prev[3:]]
	}
	return true
}

func (s *scanner) skipRegex() {
	s.i++
	inClass := false
	for s.i < len(s.src) {
		switch s.src[s.i] {
		case '\\':
			s.i += 2
			continue
		case '[':
			inClass = true
		case ']':
			inClass = false
		case '\n':
			return
		case '/':
			if !inClass {
				s.i++
				for s.i < len(s.src) {
					r, size := utf8.DecodeRuneInString(s.src[s.i:])
					if !isIdentPart(r) {
						return
					}
					s.i += size
				}
				return
			}
		}
		s.i++
	}
}
