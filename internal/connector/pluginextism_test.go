package connector

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"mercury/internal/identity"
)

// plugins/examples/extismtest is built with the Extism Go PDK (plugins/build.sh).

func TestExtismDescribeAndCall(t *testing.T) {
	s := setupPlugins(t, false)
	up := upload(t, s, sample(t, "extismtest"), nil) // the module's describe export
	if up.Manifest.Name != "Extism test plugin" || len(up.Manifest.Tools) != 8 {
		t.Fatalf("manifest: %+v", up.Manifest)
	}
	c := createPlugin(t, s, up, map[string]string{"greeting": "hi"})
	out := tryTool(t, s, c.ID, "count_vowels", `{"text":"Mercury Extism"}`)
	if out.IsError || out.Text != `{"count":4}` {
		t.Fatalf("count_vowels: %+v", out)
	}
	// The tool's input is the arguments; the settings come through config_get.
	if out := tryTool(t, s, c.ID, "greet", `"orbit"`); out.IsError || out.Text != `hi, "orbit"` {
		t.Fatalf("greet: %+v", out)
	}
	out = tryTool(t, s, c.ID, "vars", `{}`)
	if out.IsError || out.Text != "v1" || !strings.Contains(out.Logs, "[info] stored") {
		t.Fatalf("vars: %+v", out)
	}
	if r, err := s.Refresh(t.Context(), "o1", "admin", c.ID); err != nil || len(r.Tools) != 8 {
		t.Fatalf("refresh: %+v %v", r, err)
	}
}

func TestExtismManifestUpload(t *testing.T) {
	s := setupPlugins(t, false)
	manifest := `{"name":"Vowels","tools":[{"name":"count_vowels","description":"d",
		"input_schema":{"type":"object","properties":{"text":{"type":"string"}}}}]}`
	up := upload(t, s, sample(t, "extismtest"), []byte(manifest))
	if up.Manifest.Name != "Vowels" || len(up.Manifest.Tools) != 1 {
		t.Fatalf("manifest: %+v", up.Manifest)
	}
	c := createPlugin(t, s, up, nil)
	if out := tryTool(t, s, c.ID, "count_vowels", `{"text":"aeiou"}`); out.Text != `{"count":5}` {
		t.Fatalf("call: %+v", out)
	}
	// A tool must name an exported function that takes no arguments.
	for _, bad := range []string{"nope", "malloc", "_initialize"} {
		m := `{"name":"x","tools":[{"name":"` + bad + `"}]}`
		_, err := s.UploadPlugin(t.Context(), "o1", "admin", strings.NewReader(string(sample(t, "extismtest"))), []byte(m))
		var ve *identity.ValidationError
		if !errors.As(err, &ve) {
			t.Fatalf("tool %s: %v", bad, err)
		}
	}
}

func TestExtismErrorBecomesToolError(t *testing.T) {
	s := setupPlugins(t, false)
	c := createPlugin(t, s, upload(t, s, sample(t, "extismtest"), nil), nil)
	out := tryTool(t, s, c.ID, "fail", `{}`)
	if !out.IsError || !strings.Contains(out.Text, "this tool always fails") {
		t.Fatalf("fail: %+v", out)
	}
	// Bad input is the plugin's own error.
	if out := tryTool(t, s, c.ID, "count_vowels", `[1]`); !out.IsError {
		t.Fatalf("bad input: %+v", out)
	}
}

func TestExtismTimeoutKillsBusyLoop(t *testing.T) {
	s := setupPlugins(t, false)
	up := upload(t, s, sample(t, "extismtest"), nil)
	up.Manifest.Permissions.TimeoutMS = 400
	c := createPlugin(t, s, up, nil)
	start := time.Now()
	out := tryTool(t, s, c.ID, "spin", `{}`)
	if !out.IsError || !strings.Contains(out.Text, "ran longer than") {
		t.Fatalf("spin: %+v", out)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("took %s", d)
	}
	if out := tryTool(t, s, c.ID, "count_vowels", `{"text":"a"}`); out.IsError || out.Text != `{"count":1}` {
		t.Fatalf("after timeout: %+v", out)
	}
}

func TestExtismMemoryCap(t *testing.T) {
	s := setupPlugins(t, false)
	up := upload(t, s, sample(t, "extismtest"), nil)
	up.Manifest.Permissions.MaxMemoryPages = 512 // 32 MiB
	c := createPlugin(t, s, up, nil)
	// Host memory (the PDK's allocations) stops at the cap.
	out := tryTool(t, s, c.ID, "hog_host", `{}`)
	if !out.IsError || !strings.Contains(out.Text, "memory limit") {
		t.Fatalf("hog_host: %+v", out)
	}
	// So does the module's own memory.
	out = tryTool(t, s, c.ID, "hog_heap", `{}`)
	if !out.IsError {
		t.Fatalf("hog_heap: %+v", out)
	}
	if out := tryTool(t, s, c.ID, "count_vowels", `{"text":"a"}`); out.IsError {
		t.Fatalf("after hog: %+v", out)
	}
}

func TestExtismHTTPAllowedAndBlocked(t *testing.T) {
	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		w.Write([]byte("hello from " + r.URL.Path))
	}))
	defer srv.Close()
	host := strings.Split(strings.TrimPrefix(srv.URL, "http://"), ":")[0] // 127.0.0.1
	manifest := func(hosts ...string) []byte {
		m := map[string]any{"name": "X", "tools": []map[string]any{{"name": "fetch"}}, "permissions": map[string]any{"hosts": hosts}}
		b, _ := json.Marshal(m)
		return b
	}

	// Test-only: the client may reach loopback; the manifest must list the host.
	s := setupPlugins(t, true)
	c := createPlugin(t, s, upload(t, s, sample(t, "extismtest"), manifest(host)), nil)
	out := tryTool(t, s, c.ID, "fetch", `{"url":"`+srv.URL+`/page"}`)
	if out.IsError || !strings.Contains(out.Text, "hello from /page") || !strings.Contains(out.Text, `"status":200`) {
		t.Fatalf("allowed host: %+v", out)
	}
	before := hits
	out = tryTool(t, s, c.ID, "fetch", `{"url":"http://not-allowed.example.net/x"}`)
	if !out.IsError || !strings.Contains(out.Text, "not in the plugin's allowed hosts") {
		t.Fatalf("disallowed host: %+v", out)
	}
	if hits != before {
		t.Fatal("a blocked request reached the server")
	}

	// The public client refuses private addresses even when they are listed.
	s2 := setupPlugins(t, false)
	c2 := createPlugin(t, s2, upload(t, s2, sample(t, "extismtest"), manifest(host)), nil)
	out = tryTool(t, s2, c2.ID, "fetch", `{"url":"`+srv.URL+`/page"}`)
	if !out.IsError || !strings.Contains(out.Text, "private network") || hits != before {
		t.Fatalf("private address: %+v", out)
	}
}

func TestExtismNoHTTPWithoutHosts(t *testing.T) {
	s := setupPlugins(t, true)
	c := createPlugin(t, s, upload(t, s, sample(t, "extismtest"), nil), nil)
	out := tryTool(t, s, c.ID, "fetch", `{"url":"http://127.0.0.1:1/x"}`)
	if !out.IsError || !strings.Contains(out.Text, "allowed hosts") {
		t.Fatalf("no hosts: %+v", out)
	}
}
