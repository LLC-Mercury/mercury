package httpapi

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

func snippetBody() map[string]any {
	return map[string]any{
		"name": "Greeter", "description": "Says hi",
		"nodes": []any{
			map[string]any{"id": "greet", "type": "llm", "title": "Greet", "position": map[string]any{"x": 0, "y": 0},
				"data": map[string]any{"prompt": "Hi {{ext.name}} key sk-abcdefghijklmnopqrstuvwxyz0123", "credential_id": "cred-1", "model": "m", "api_key": "hunter2"}},
			map[string]any{"id": "reply", "type": "template", "title": "Reply", "position": map[string]any{"x": 200, "y": 0},
				"data": map[string]any{"template": "{{greet.text}}"}},
		},
		"edges": []any{map[string]any{"id": "e1", "source": "greet", "target": "reply"}},
	}
}

func TestSnippetsAPI(t *testing.T) {
	e := newRBACEnv(t)
	base := e.orbit + "/snippets"

	resp, b := e.do(t, "POST", base, e.owner, snippetBody())
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create: %d %v", resp.StatusCode, b)
	}
	id := b["id"].(string)
	// Secrets are stripped, the input is found.
	raw, _ := json.Marshal(b)
	if strings.Contains(string(raw), "hunter2") || strings.Contains(string(raw), "sk-abcdefghijkl") {
		t.Fatalf("a secret was stored: %s", raw)
	}
	inputs := b["inputs"].([]any)
	if len(inputs) != 1 || inputs[0].(map[string]any)["ref"] != "ext.name" {
		t.Fatalf("inputs = %v", inputs)
	}

	// A broken fragment is refused with its issues.
	bad := snippetBody()
	bad["edges"] = []any{map[string]any{"id": "e1", "source": "greet", "target": "outside"}}
	resp, b = e.do(t, "POST", base, e.owner, bad)
	if resp.StatusCode != http.StatusUnprocessableEntity || errCode(b) != "flow_invalid" {
		t.Fatalf("bad fragment: %d %v", resp.StatusCode, b)
	}

	// Export carries no orbit ids; import makes a new snippet.
	resp, file := e.do(t, "GET", base+"/"+id+"/export", e.owner, nil)
	if resp.StatusCode != 200 || !strings.Contains(resp.Header.Get("Content-Disposition"), "attachment") || file["mercury_snippet"] != float64(1) {
		t.Fatalf("export: %d %v", resp.StatusCode, file)
	}
	if exp, _ := json.Marshal(file); strings.Contains(string(exp), "cred-1") {
		t.Fatalf("export file keeps an orbit id: %s", exp)
	}
	resp, b = e.do(t, "POST", base+"/import", e.owner, file)
	if resp.StatusCode != http.StatusCreated || b["id"] == id {
		t.Fatalf("import: %d %v", resp.StatusCode, b)
	}
	resp, b = e.do(t, "POST", base+"/import", e.owner, map[string]any{"name": "x"})
	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("import of a non-snippet: %d %v", resp.StatusCode, b)
	}

	// Rename, duplicate, list, delete.
	if resp, b = e.do(t, "PATCH", base+"/"+id, e.owner, map[string]string{"name": "Hello"}); resp.StatusCode != 200 || b["name"] != "Hello" {
		t.Fatalf("rename: %d %v", resp.StatusCode, b)
	}
	if resp, b = e.do(t, "POST", base+"/"+id+"/duplicate", e.owner, nil); resp.StatusCode != http.StatusCreated || b["name"] != "Hello (copy)" {
		t.Fatalf("duplicate: %d %v", resp.StatusCode, b)
	}
	_, b = e.do(t, "GET", base, e.owner, nil)
	if len(b["data"].([]any)) != 3 {
		t.Fatalf("list = %v", b)
	}

	// A viewer reads but does not change.
	vw := e.member(t, e.owner, e.orbit, "viewer@example.com", "viewer")
	if resp, _ = e.do(t, "GET", base, vw, nil); resp.StatusCode != 200 {
		t.Fatalf("viewer list: %d", resp.StatusCode)
	}
	for _, c := range []struct{ m, p string }{{"POST", base}, {"PATCH", base + "/" + id}, {"DELETE", base + "/" + id}, {"POST", base + "/" + id + "/duplicate"}, {"POST", base + "/import"}} {
		body := any(snippetBody())
		if c.m == "PATCH" {
			body = map[string]string{"name": "x"}
		} else if c.p == base+"/import" {
			body = file
		}
		if resp, _ = e.do(t, c.m, c.p, vw, body); resp.StatusCode != http.StatusForbidden {
			t.Errorf("viewer %s %s: %d", c.m, c.p, resp.StatusCode)
		}
	}

	// A custom role without access to flows is shut out of snippets too.
	role := e.makeRole(t, map[string]any{"name": "NoFlows", "base_role": "editor", "access": map[string]string{"assistants": "edit"}})
	nf := vw // one member, given one role after another (sign-ups share a small per-IP budget)
	e.assign(t, e.accountID(t, nf), role)
	e.run(t, "noflows", nf, []call{
		{"GET", "/snippets", nil, true},
		{"POST", "/snippets", snippetBody(), true},
		{"GET", "/snippets/" + id, nil, true},
		{"DELETE", "/snippets/" + id, nil, true},
	})
	// Flows "view" access reads but cannot write.
	role2 := e.makeRole(t, map[string]any{"name": "FlowView", "base_role": "editor", "access": map[string]string{"flows": "view"}})
	fv := vw
	e.assign(t, e.accountID(t, fv), role2)
	e.run(t, "flowview", fv, []call{
		{"GET", "/snippets", nil, false},
		{"POST", "/snippets", snippetBody(), true},
		{"POST", "/snippets/" + id + "/duplicate", nil, true},
	})

	if resp, _ = e.do(t, "DELETE", base+"/"+id, e.owner, nil); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("delete: %d", resp.StatusCode)
	}
	if resp, _ = e.do(t, "GET", base+"/"+id, e.owner, nil); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("deleted snippet: %d", resp.StatusCode)
	}
}
