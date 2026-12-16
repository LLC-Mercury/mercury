package flow

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"net/url"
	"strings"
)

// minFormLen is the shortest secret whose encoded forms are hidden as well as
// the secret itself: the forms of a shorter one would match ordinary text.
const minFormLen = 6

// secretForms lists the other ways a secret shows up in text, so that a
// secret inside a JSON document, a URL or a base64 blob is hidden too:
//
//   - escaped as the body of a JSON string (with and without the HTML escapes
//     of encoding/json, with only control characters, quotes and backslashes
//     escaped and everything else \u-escaped, and with every character
//     \u-escaped; upper and lower case hex);
//   - URL-encoded as a query value and as a path segment (upper and lower
//     case hex);
//   - base64, standard and URL alphabets, padded and not, and the middle of
//     the encoding as it reads when the secret starts 0, 1 or 2 bytes into a
//     longer base64 text.
//
// It never returns the secret itself or an empty string.
func secretForms(v string) []string {
	var out []string

	for _, escapeHTML := range []bool{true, false} {
		var b bytes.Buffer
		enc := json.NewEncoder(&b)
		enc.SetEscapeHTML(escapeHTML)
		if enc.Encode(v) == nil {
			s := strings.TrimSuffix(b.String(), "\n")
			if len(s) >= 2 {
				out = append(out, s[1:len(s)-1])
			}
		}
	}
	for _, hex := range []string{"0123456789abcdef", "0123456789ABCDEF"} {
		var plain, every strings.Builder
		for _, r := range v {
			writeU(&every, r, hex)
			switch {
			case r == '"':
				plain.WriteString(`\"`)
			case r == '\\':
				plain.WriteString(`\\`)
			case r == '\n':
				plain.WriteString(`\n`)
			case r == '\r':
				plain.WriteString(`\r`)
			case r == '\t':
				plain.WriteString(`\t`)
			case r < 0x20 || r >= 0x7f:
				writeU(&plain, r, hex)
			default:
				plain.WriteRune(r)
			}
		}
		out = append(out, plain.String(), every.String())
	}

	for _, f := range []string{url.QueryEscape(v), url.PathEscape(v)} {
		out = append(out, f, lowerPercent(f))
	}

	raw := []byte(v)
	skip := [3]int{0, 2, 3} // characters that depend on the bytes before
	for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.URLEncoding} {
		nopad := enc.WithPadding(base64.NoPadding)
		out = append(out, enc.EncodeToString(raw), nopad.EncodeToString(raw))
		for k := 0; k < 3; k++ {
			e := nopad.EncodeToString(append(make([]byte, k), raw...))[skip[k]:]
			if (k+len(raw))%3 != 0 {
				e = e[:len(e)-1] // the last character depends on the bytes after
			}
			if len(e) >= 8 {
				out = append(out, e)
			}
		}
	}

	seen := map[string]bool{v: true, "": true}
	keep := out[:0]
	for _, f := range out {
		if !seen[f] {
			seen[f] = true
			keep = append(keep, f)
		}
	}
	return keep
}

// writeU writes r as \uXXXX (a surrogate pair above the basic plane).
func writeU(w *strings.Builder, r rune, hex string) {
	put := func(c rune) {
		w.WriteString(`\u`)
		for _, sh := range []uint{12, 8, 4, 0} {
			w.WriteByte(hex[(c>>sh)&0xf])
		}
	}
	if r >= 0x10000 {
		r -= 0x10000
		put(0xd800 + (r >> 10))
		put(0xdc00 + (r & 0x3ff))
		return
	}
	put(r)
}

// lowerPercent writes the hex digits of every %XX escape in lower case.
func lowerPercent(s string) string {
	b := []byte(s)
	for i := 0; i+2 < len(b); i++ {
		if b[i] == '%' {
			for j := i + 1; j <= i+2; j++ {
				if b[j] >= 'A' && b[j] <= 'F' {
					b[j] += 'a' - 'A'
				}
			}
			i += 2
		}
	}
	return string(b)
}
