package pyruntime

import (
	"fmt"
	"regexp"
	"strings"
)

// A package spec is a PEP 508 name, optional extras and optional version
// specifiers: "pandas", "numpy>=1.26,<3", "requests[socks]==2.32.3". Anything
// else (URLs, paths, options, environment markers, direct references) is
// refused, so what reaches pip is always a plain index lookup.
var (
	nameRe    = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9._-]*[A-Za-z0-9])?`)
	extrasRe  = regexp.MustCompile(`^\[\s*([A-Za-z0-9](?:[A-Za-z0-9._-]*[A-Za-z0-9])?(?:\s*,\s*[A-Za-z0-9](?:[A-Za-z0-9._-]*[A-Za-z0-9])?)*)?\s*\]`)
	clauseRe  = regexp.MustCompile(`^(~=|===|==|!=|<=|>=|<|>)\s*([A-Za-z0-9][A-Za-z0-9.*+!_-]*)$`)
	sepRunsRe = regexp.MustCompile(`[-_.]+`)
)

// MaxSpecLen bounds a spec.
const MaxSpecLen = 200

// ParseSpec checks a package spec and returns its normalized name (the key in
// the list) and the cleaned spec to give pip.
func ParseSpec(in string) (name, spec string, err error) {
	s := strings.TrimSpace(in)
	if s == "" {
		return "", "", fmt.Errorf("empty package name")
	}
	if len(s) > MaxSpecLen {
		return "", "", fmt.Errorf("a package spec is at most %d characters", MaxSpecLen)
	}
	if s[0] == '-' {
		return "", "", fmt.Errorf("options are not allowed, only a package name and a version")
	}
	for _, r := range s {
		if r < 0x20 || r == 0x7f || r > 0x7e {
			return "", "", fmt.Errorf("a package spec is plain ASCII text")
		}
	}
	raw := nameRe.FindString(s)
	if raw == "" {
		return "", "", fmt.Errorf("a package name starts with a letter or digit")
	}
	rest := strings.TrimSpace(s[len(raw):])
	var extras string
	if strings.HasPrefix(rest, "[") {
		m := extrasRe.FindStringSubmatch(rest)
		if m == nil {
			return "", "", fmt.Errorf("extras look like [name1,name2]")
		}
		parts := strings.Split(m[1], ",")
		for i := range parts {
			parts[i] = strings.TrimSpace(parts[i])
		}
		if m[1] != "" {
			extras = "[" + strings.Join(parts, ",") + "]"
		}
		rest = strings.TrimSpace(rest[len(m[0]):])
	}
	var clauses []string
	if rest != "" {
		if strings.ContainsAny(rest, ";@:/\\") {
			return "", "", fmt.Errorf("only a name and version specifiers like >=1.2,<2 are allowed (no URLs, paths or markers)")
		}
		for _, c := range strings.Split(rest, ",") {
			m := clauseRe.FindStringSubmatch(strings.TrimSpace(c))
			if m == nil {
				return "", "", fmt.Errorf("%q is not a version specifier (use ==, >=, <=, >, <, !=, ~=)", strings.TrimSpace(c))
			}
			clauses = append(clauses, m[1]+m[2])
		}
	}
	return normalizeName(raw), raw + extras + strings.Join(clauses, ","), nil
}

// normalizeName is PEP 503 normalization.
func normalizeName(n string) string {
	return strings.ToLower(sepRunsRe.ReplaceAllString(n, "-"))
}
