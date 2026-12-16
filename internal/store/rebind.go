package store

import (
	"strconv"
	"strings"
	"sync"
)

// rawMarker at the start of a statement turns the translation off: the
// PostgreSQL migrations are written in PostgreSQL already.
const rawMarker = "/*mercury:raw*/"

var rebindCache sync.Map // string -> string

// Rebind turns a statement written for SQLite into one PostgreSQL accepts:
//
//	?, ?N                   -> $1, $N
//	LIKE                    -> ILIKE (SQLite's LIKE ignores case)
//	IFNULL(                 -> COALESCE(
//	instr(                  -> strpos(
//	json_extract(, json_each(, json_tree(, json_type(, json_valid(
//	                        -> the mercury_* functions of the PostgreSQL schema
//	INSERT OR IGNORE INTO … -> INSERT INTO … ON CONFLICT DO NOTHING
//
// String literals, quoted names and comments are left alone. Everything else
// is written once, in SQL both databases understand; a query that cannot be
// is branched on the dialect where it is built.
func Rebind(q string) string {
	if v, ok := rebindCache.Load(q); ok {
		return v.(string)
	}
	out := rebind(q)
	rebindCache.Store(q, out)
	return out
}

func isIdentStart(c byte) bool {
	return c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}

func isIdentPart(c byte) bool { return isIdentStart(c) || c >= '0' && c <= '9' }

var funcMap = map[string]string{
	"ifnull":       "COALESCE",
	"instr":        "strpos",
	"json_extract": "mercury_json_extract",
	"json_each":    "mercury_json_each",
	"json_tree":    "mercury_json_tree",
	"json_type":    "mercury_json_type",
	"json_valid":   "mercury_json_valid",
}

func rebind(q string) string {
	if strings.HasPrefix(q, rawMarker) {
		return q[len(rawMarker):]
	}
	var b strings.Builder
	b.Grow(len(q) + 16)
	n := 0 // last implicit placeholder
	orIgnore := false
	for i := 0; i < len(q); {
		c := q[i]
		switch {
		case c == '\'' || c == '"':
			j := i + 1
			for j < len(q) {
				if q[j] == c {
					if j+1 < len(q) && q[j+1] == c {
						j += 2
						continue
					}
					break
				}
				j++
			}
			j = min(j+1, len(q))
			b.WriteString(q[i:j])
			i = j
		case c == '-' && i+1 < len(q) && q[i+1] == '-':
			j := strings.IndexByte(q[i:], '\n')
			if j < 0 {
				j = len(q) - i
			}
			b.WriteString(q[i : i+j])
			i += j
		case c == '/' && i+1 < len(q) && q[i+1] == '*':
			j := strings.Index(q[i+2:], "*/")
			if j < 0 {
				j = len(q) - i - 2
			} else {
				j += 2
			}
			j = min(i+2+j, len(q))
			b.WriteString(q[i:j])
			i = j
		case c == '?':
			j := i + 1
			for j < len(q) && q[j] >= '0' && q[j] <= '9' {
				j++
			}
			if j > i+1 {
				b.WriteString("$" + q[i+1:j])
			} else {
				n++
				b.WriteString("$" + strconv.Itoa(n))
			}
			i = j
		case isIdentStart(c):
			j := i + 1
			for j < len(q) && isIdentPart(q[j]) {
				j++
			}
			w := q[i:j]
			lw := strings.ToLower(w)
			k := j
			for k < len(q) && (q[k] == ' ' || q[k] == '\t' || q[k] == '\n' || q[k] == '\r') {
				k++
			}
			switch {
			case lw == "when" && whenParam(q, k) > 0:
				// CASE WHEN ? THEN: a Go bool arrives as 0/1, SQLite reads that as
				// true and PostgreSQL needs a comparison.
				j2 := whenParam(q, k)
				b.WriteString(w + " ")
				b.WriteString(paramText(q[k:j2], &n))
				b.WriteString(" <> 0 ")
				i = j2
				continue
			case lw == "like":
				b.WriteString("ILIKE")
			case k < len(q) && q[k] == '(' && funcMap[lw] != "":
				b.WriteString(funcMap[lw])
			case lw == "or" && !orIgnore && insertOrIgnore(q, i):
				// "INSERT OR IGNORE INTO": drop "OR IGNORE"
				orIgnore = true
				j = k
				for j < len(q) && isIdentPart(q[j]) {
					j++
				}
				i = j
				continue
			default:
				b.WriteString(w)
			}
			i = j
		default:
			b.WriteByte(c)
			i++
		}
	}
	s := b.String()
	if orIgnore {
		s = strings.TrimRight(s, " \t\r\n;") + " ON CONFLICT DO NOTHING"
	}
	return s
}

// insertOrIgnore reports whether the word at q[i:] is the OR of "INSERT OR IGNORE".
func insertOrIgnore(q string, i int) bool {
	head := strings.ToLower(strings.TrimRight(q[:i], " \t\r\n"))
	if !strings.HasSuffix(head, "insert") {
		return false
	}
	rest := strings.ToLower(strings.TrimLeft(q[i+2:], " \t\r\n"))
	return strings.HasPrefix(rest, "ignore")
}

// whenParam returns the index just after the "?" or "?N" at q[k:] when it
// is followed by THEN (the form "WHEN ? THEN"), else 0.
func whenParam(q string, k int) int {
	if k >= len(q) || q[k] != '?' {
		return 0
	}
	j := k + 1
	for j < len(q) && q[j] >= '0' && q[j] <= '9' {
		j++
	}
	m := j
	for m < len(q) && (q[m] == ' ' || q[m] == '\t' || q[m] == '\n' || q[m] == '\r') {
		m++
	}
	if m+4 <= len(q) && strings.EqualFold(q[m:m+4], "then") && (m+4 == len(q) || !isIdentPart(q[m+4])) {
		return j
	}
	return 0
}

// paramText is the PostgreSQL form of the placeholder p ("?" or "?N").
func paramText(p string, n *int) string {
	if len(p) > 1 {
		return "$" + p[1:]
	}
	*n++
	return "$" + strconv.Itoa(*n)
}
