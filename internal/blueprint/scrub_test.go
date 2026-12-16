package blueprint

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestScrubRemovesSecretsAndKeepsSettings(t *testing.T) {
	in := `{
	  "max_tokens": 100, "history_tokens": 4000, "credential_id": "provider-1",
	  "api_key": "sk-live", "client_secret": "x", "public_code": "abc", "Authorization": "Bearer abcdefghijklmnop1234",
	  "headers": [{"name": "Authorization", "value": "Token zzz"}, {"name": "Accept", "value": "json"},
	              {"name": "token", "value": "{{start.token}}"}],
	  "prompt": "key sk-abcdefghijklmnopqrstuvwxyz and ghp_abcdefghijklmnopqrstuvwxyz0123 and Bearer abcdefghijklmnopqrst",
	  "url": "https://user:hunter2@example.com/x?api_key=SECRET&page=2&token=t0k",
	  "nested": {"password": "p", "title": "Support"}
	}`
	var v any
	if err := json.Unmarshal([]byte(in), &v); err != nil {
		t.Fatal(err)
	}
	out, _ := json.Marshal(Scrub(v))
	got := string(out)
	for _, bad := range []string{"sk-live", "client_secret", "public_code", "abcdefghijklmnop", "Token zzz", "hunter2", "SECRET", "t0k", "ghp_", "sk-abc", `"password"`} {
		if strings.Contains(got, bad) {
			t.Errorf("%q survived: %s", bad, got)
		}
	}
	for _, keep := range []string{`"max_tokens":100`, `"history_tokens":4000`, `"credential_id":"provider-1"`, `"value":"json"`,
		`{{start.token}}`, `"title":"Support"`, "page=2", "https://example.com/x"} {
		if !strings.Contains(got, keep) {
			t.Errorf("%q was removed: %s", keep, got)
		}
	}
}

func TestExportStripsSecrets(t *testing.T) {
	raw := json.RawMessage(`{"prompt":"hi","credential_id":"c1","model":"m","api_key":"sk-aaaaaaaaaaaaaaaaaaaa",
	  "knowledge":{"libraries":["l1"]},"agent":{"tools":[{"connector":"k1","tools":["x"],"token":"t"}]}}`)
	site := map[string]any{"title": "T", "voice": map[string]any{"tts": map[string]any{"credential_id": "c1", "model": "v", "api_key": "k"}}}
	o := Orbit{Providers: []Item{{ID: "c1", Kind: "openai", Name: "Main"}}, Libraries: []Item{{ID: "l1", Name: "KB"}},
		Connectors: []Item{{ID: "k1", Kind: "mcp", Name: "Tools"}}}
	out, err := Export("assistant", "A", "", raw, site, o)
	if err != nil {
		t.Fatal(err)
	}
	text := string(out)
	for _, bad := range []string{"sk-aaaa", "api_key", "token", "c1", "l1", "k1"} {
		if strings.Contains(text, bad) {
			t.Errorf("export holds %q:\n%s", bad, text)
		}
	}
	// The file still imports against an orbit with the same names.
	p, err := Import(out, o)
	if err != nil || len(p.Warnings) != 0 {
		t.Fatalf("import %v %v", err, p)
	}
}

func TestTemplateInputs(t *testing.T) {
	src := `mercury: blueprint/1
kind: assistant
name: "[[who]] bot"
config: {prompt: "Hi [[who]]", credential_id: "", model: ""}
gallery:
  id: x
  category: support
  title: {ru: "a", en: "a"}
  description: {ru: "b", en: "b"}
  inputs:
    - {name: who, required: true}
    - {name: tone, type: select, options: [a, b], default: a}
`
	tpl, err := ParseTemplate([]byte(src), "builtin")
	if err != nil || len(tpl.Inputs) != 2 {
		t.Fatalf("parse %v %v", tpl, err)
	}
	out, err := tpl.RenderWith("en", map[string]string{"who": "Ann"})
	if err != nil || !strings.Contains(string(out), "Hi Ann") || strings.Contains(string(out), "[[who]]") {
		t.Fatalf("render %v\n%s", err, out)
	}
	bad := strings.Replace(src, "type: select, options: [a, b], default: a", "type: select", 1)
	if _, err := ParseTemplate([]byte(bad), "builtin"); err == nil {
		t.Fatal("a choice without options was accepted")
	}
}
