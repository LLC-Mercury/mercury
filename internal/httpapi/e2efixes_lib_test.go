package httpapi

import "testing"

func libEnv(t *testing.T) (e *env, owner, orbit string) {
	t.Helper()
	e = newLibraryEnv(t)
	_, a := e.do(t, "POST", "/api/v1/auth/register", "", map[string]string{"email": "ann@example.com", "password": "correct horse", "name": "Ann"})
	owner = a["access_token"].(string)
	_, list := e.do(t, "GET", "/api/v1/orbits", owner, nil)
	orbit = "/api/v1/orbits/" + list["data"].([]any)[0].(map[string]any)["id"].(string)
	return
}

func addProvider(t *testing.T, e *env, owner, orbit, name string) string {
	t.Helper()
	llm := fakeOpenAI(t)
	resp, body := e.do(t, "POST", orbit+"/providers", owner, map[string]string{"kind": "openai_compatible", "base_url": llm.URL, "api_key": "sk-test-000000", "name": name})
	if resp.StatusCode != 201 {
		t.Fatalf("provider: %d %v", resp.StatusCode, body)
	}
	return body["provider"].(map[string]any)["id"].(string)
}

func TestProviderDeleteClearsLibraryRerankAndFallback(t *testing.T) {
	e, owner, orbit := libEnv(t)
	main := addProvider(t, e, owner, orbit, "Main")
	other := addProvider(t, e, owner, orbit, "Other")
	resp, lib := e.do(t, "POST", orbit+"/libraries", owner, map[string]any{"name": "Docs", "credential_id": main, "embedding_model": "emb",
		"embedding_fallback": map[string]any{"credential_id": other, "model": "emb", "compatible": true},
		"search":             map[string]any{"mode": "hybrid", "top_k": 5, "rerank": map[string]any{"mode": "llm", "credential_id": other, "model": "tiny"}}})
	if resp.StatusCode != 201 {
		t.Fatalf("create: %d %v", resp.StatusCode, lib)
	}
	libPath := orbit + "/libraries/" + lib["id"].(string)
	if resp, _ := e.do(t, "DELETE", orbit+"/providers/"+other, owner, nil); resp.StatusCode != 204 {
		t.Fatalf("delete provider: %d", resp.StatusCode)
	}
	_, got := e.do(t, "GET", libPath, owner, nil)
	search := got["search"].(map[string]any)
	if got["embedding_fallback"] != nil || search["rerank"] != nil || got["credential_id"] != main {
		t.Fatalf("dangling references: %v", got)
	}
	// Saving what the console now holds works.
	resp, body := e.do(t, "PUT", libPath, owner, map[string]any{"name": "Docs", "credential_id": main, "embedding_model": "emb", "search": search,
		"embedding_fallback": got["embedding_fallback"]})
	if resp.StatusCode != 200 {
		t.Fatalf("resave: %d %v", resp.StatusCode, body)
	}
}

func TestLibrarySearchSettingsAreChecked(t *testing.T) {
	e, owner, orbit := libEnv(t)
	main := addProvider(t, e, owner, orbit, "Main")
	_, lib := e.do(t, "POST", orbit+"/libraries", owner, map[string]any{"name": "Docs",
		"search": map[string]any{"mode": "keyword", "top_k": 5, "rerank": map[string]any{"mode": "llm", "credential_id": main, "model": "tiny"}}})
	libPath := orbit + "/libraries/" + lib["id"].(string)
	_, got := e.do(t, "GET", libPath, owner, nil)
	if got["search"].(map[string]any)["rerank"] == nil {
		t.Fatalf("rerank not saved: %v", got)
	}
	// A search object without rerank turns it off.
	resp, body := e.do(t, "PUT", libPath, owner, map[string]any{"name": "Docs", "search": map[string]any{"mode": "keyword", "top_k": 3}})
	if resp.StatusCode != 200 || body["search"].(map[string]any)["rerank"] != nil || body["search"].(map[string]any)["top_k"] != 3.0 {
		t.Fatalf("search without rerank: %d %v", resp.StatusCode, body)
	}
	// Plainly wrong settings are refused, not reset.
	for field, search := range map[string]map[string]any{
		"search.mode":   {"mode": "fuzzy"},
		"search.weight": {"mode": "hybrid", "weight": 1.5},
		"search.top_k":  {"mode": "keyword", "top_k": -1},
	} {
		resp, body = e.do(t, "PUT", libPath, owner, map[string]any{"name": "Docs", "search": search})
		if resp.StatusCode != 422 || body["error"].(map[string]any)["field"] != field {
			t.Fatalf("%s: %d %v", field, resp.StatusCode, body)
		}
	}
	// A too large top_k is still cut to the maximum.
	resp, body = e.do(t, "PUT", libPath, owner, map[string]any{"name": "Docs", "search": map[string]any{"mode": "keyword", "top_k": 500}})
	if resp.StatusCode != 200 || body["search"].(map[string]any)["top_k"] != 20.0 {
		t.Fatalf("big top_k: %d %v", resp.StatusCode, body)
	}
	// The sandbox refuses an unknown mode and a library of another orbit.
	if resp, body = e.do(t, "POST", libPath+"/search", owner, map[string]any{"query": "x", "mode": "fuzzy"}); resp.StatusCode != 422 {
		t.Fatalf("sandbox mode: %d %v", resp.StatusCode, body)
	}
	resp, body = e.do(t, "POST", orbit+"/libraries/nope/search", owner, map[string]any{"query": "x"})
	if resp.StatusCode != 404 || body["error"].(map[string]any)["code"] != "not_found" {
		t.Fatalf("missing library: %d %v", resp.StatusCode, body)
	}
	if resp, body = e.do(t, "POST", libPath+"/search", owner, map[string]any{"query": "x"}); resp.StatusCode != 200 {
		t.Fatalf("search: %d %v", resp.StatusCode, body)
	}
	// Out-of-range numbers are refused; leaving them out follows the library.
	for field, q := range map[string]map[string]any{
		"min_score": {"query": "x", "min_score": 1.5},
		"top_k":     {"query": "x", "top_k": 0},
	} {
		if resp, body = e.do(t, "POST", libPath+"/search", owner, q); resp.StatusCode != 422 || body["error"].(map[string]any)["field"] != field {
			t.Fatalf("sandbox %s: %d %v", field, resp.StatusCode, body)
		}
	}
	for _, q := range []map[string]any{{"query": "x", "min_score": -0.1}, {"query": "x", "top_k": -3}} {
		if resp, body = e.do(t, "POST", libPath+"/search", owner, q); resp.StatusCode != 422 {
			t.Fatalf("sandbox %v: %d %v", q, resp.StatusCode, body)
		}
	}
	if resp, body = e.do(t, "POST", libPath+"/search", owner, map[string]any{"query": "x", "top_k": 3, "min_score": 0.5}); resp.StatusCode != 200 {
		t.Fatalf("search with limits: %d %v", resp.StatusCode, body)
	}
	// A chunk preview with an unknown mode is refused too.
	doc := e.uploadFile(t, libPath+"/documents", owner, "a.txt", "Some text to cut into passages.")
	if resp, body = e.do(t, "POST", libPath+"/documents/"+doc["id"].(string)+"/preview", owner, map[string]any{"mode": "fuzzy"}); resp.StatusCode != 422 {
		t.Fatalf("preview mode: %d %v", resp.StatusCode, body)
	}
	if resp, body = e.do(t, "POST", libPath+"/documents/"+doc["id"].(string)+"/preview", owner, map[string]any{"mode": "plain"}); resp.StatusCode != 200 {
		t.Fatalf("preview: %d %v", resp.StatusCode, body)
	}
}
