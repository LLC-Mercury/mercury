package blueprint

import (
	"regexp"
	"strings"
)

// Scrub removes anything that looks like a secret from a decoded blueprint
// value (JSON shapes): fields named like keys, tokens, passwords or cookies,
// the value of a header or query entry with such a name, credentials in URLs
// and strings that are shaped like provider keys. Provider keys, connector
// credentials, public-page codes and API keys are not part of an app's
// settings; this is the second line behind that, for what a person pasted
// into a prompt or a request step.
func Scrub(v any) any {
	switch x := v.(type) {
	case map[string]any:
		for k, val := range x {
			if sensitiveKey(k) {
				delete(x, k)
				continue
			}
			x[k] = Scrub(val)
		}
		// A {name, value} pair (a header, a query parameter) is blanked by name.
		if name, ok := x["name"].(string); ok && sensitiveKey(name) {
			if val, has := x["value"]; has && !isReference(val) {
				x["value"] = ""
			}
		}
		return x
	case []any:
		for i := range x {
			x[i] = Scrub(x[i])
		}
		return x
	case string:
		return scrubString(x)
	}
	return v
}

// isReference reports a value that only points at another step's output
// ("{{start.token}}"): it holds no secret itself.
func isReference(v any) bool {
	s, ok := v.(string)
	s = strings.TrimSpace(s)
	return ok && strings.HasPrefix(s, "{{") && strings.HasSuffix(s, "}}") && strings.Count(s, "{{") == 1
}

var secretKeys = map[string]bool{
	"api_key": true, "apikey": true, "secret": true, "password": true, "passwd": true,
	"token": true, "access_token": true, "refresh_token": true, "auth_token": true,
	"bearer_token": true, "bot_token": true, "api_token": true, "authorization": true,
	"proxy_authorization": true, "cookie": true, "set_cookie": true, "private_key": true,
	"secret_key": true, "client_secret": true, "signing_secret": true, "webhook_secret": true,
	"public_code": true, "key_hash": true, "wrapped_dek": true, "x_api_key": true,
}

func sensitiveKey(k string) bool {
	k = strings.ToLower(strings.ReplaceAll(strings.TrimSpace(k), "-", "_"))
	if secretKeys[k] {
		return true
	}
	for s := range secretKeys {
		if strings.HasSuffix(k, "_"+s) {
			return true
		}
	}
	return false
}

var secretStrings = []*regexp.Regexp{
	regexp.MustCompile(`\b(?:sk|mk|pk|rk)-[A-Za-z0-9_-]{16,}`),
	regexp.MustCompile(`\bgh[pousr]_[A-Za-z0-9]{20,}`),
	regexp.MustCompile(`\bxox[abprs]-[A-Za-z0-9-]{10,}`),
	regexp.MustCompile(`\bAIza[0-9A-Za-z_-]{30,}`),
	regexp.MustCompile(`\bAKIA[0-9A-Z]{16}\b`),
	regexp.MustCompile(`(?i)\bBearer\s+[A-Za-z0-9._~+/=-]{12,}`),
}

var (
	urlUserinfo = regexp.MustCompile(`(?i)(https?://)[^/\s:@]+:[^/\s@]+@`)
	urlSecret   = regexp.MustCompile(`(?i)([?&](?:api_?key|key|token|access_token|secret|password|sig|signature)=)[^&\s"']+`)
)

func scrubString(s string) string {
	for _, re := range secretStrings {
		s = re.ReplaceAllString(s, "")
	}
	s = urlUserinfo.ReplaceAllString(s, "$1")
	return urlSecret.ReplaceAllString(s, "$1")
}
