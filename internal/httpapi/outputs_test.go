package httpapi

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"mercury/internal/flow"
)

func TestBigStepOutputOverHTTP(t *testing.T) {
	e := newEnv(t, func(d *Deps) {
		d.Flows = flow.New(d.DB, d.Identity, nil, flow.Options{Log: d.Log, OutputsDir: t.TempDir()})
		d.PythonEnabled = true
	})
	// The console learns from /meta whether Python is on.
	if _, meta := e.do(t, "GET", "/api/v1/meta", "", nil); meta["python"] != true {
		t.Fatalf("meta: %v", meta)
	}
	_, a := e.do(t, "POST", "/api/v1/auth/register", "", map[string]string{"email": "ann@example.com", "password": "correct horse", "name": "Ann"})
	tok := a["access_token"].(string)
	_, list := e.do(t, "GET", "/api/v1/orbits", tok, nil)
	orbit := "/api/v1/orbits/" + list["data"].([]any)[0].(map[string]any)["id"].(string)
	_, f := e.do(t, "POST", orbit+"/flows", tok, map[string]string{"name": "Big", "kind": "flow"})
	path := orbit + "/flows/" + f["id"].(string)
	graph := map[string]any{"nodes": []any{
		map[string]any{"id": "start", "type": "start", "title": "Start", "position": map[string]int{}, "data": map[string]any{"inputs": []any{}}},
		map[string]any{"id": "big", "type": "variables", "title": "Big", "position": map[string]int{}, "data": map[string]any{
			"vars": []any{map[string]any{"name": "text", "value": strings.Repeat("y", 100_000)}}}},
		map[string]any{"id": "end", "type": "end", "title": "Result", "position": map[string]int{}, "data": map[string]any{
			"outputs": []any{map[string]any{"name": "n", "value": "1"}}}},
	}, "edges": []any{
		map[string]any{"id": "e1", "source": "start", "target": "big"},
		map[string]any{"id": "e2", "source": "big", "target": "end"},
	}}
	if resp, body := e.do(t, "PATCH", path, tok, map[string]any{"graph": graph, "revision": f["revision"]}); resp.StatusCode != 200 {
		t.Fatalf("save: %d %v", resp.StatusCode, body)
	}
	if resp, body := e.do(t, "POST", path+"/publish", tok, map[string]any{}); resp.StatusCode != 200 {
		t.Fatalf("publish: %d %v", resp.StatusCode, body)
	}
	_, key := e.do(t, "POST", path+"/api-keys", tok, map[string]string{"name": "k"})
	resp, run := e.do(t, "POST", "/api/v1/service/flows/run", key["secret"].(string), map[string]any{"inputs": map[string]any{}, "stream": false})
	if resp.StatusCode != 200 || run["status"] != "succeeded" {
		t.Fatalf("run: %d %v", resp.StatusCode, run)
	}
	if _, ok := run["usage"]; !ok {
		t.Fatalf("service run lacks usage: %v", run)
	}
	runPath := path + "/runs/" + run["run_id"].(string)
	_, trace := e.do(t, "GET", runPath, tok, nil)
	var node map[string]any
	for _, n := range trace["nodes"].([]any) {
		if n.(map[string]any)["node_id"] == "big" {
			node = n.(map[string]any)
		}
	}
	url, _ := node["outputs_url"].(string)
	if url != runPath+"/nodes/"+node["id"].(string)+"/outputs" || node["outputs"].(map[string]any)["_truncated"] != true {
		t.Fatalf("node: %v", node)
	}

	resp, full := e.do(t, "GET", url, tok, nil)
	if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "application/json" || len(full["text"].(string)) != 100_000 {
		t.Fatalf("outputs: %d %v", resp.StatusCode, resp.Header)
	}
	// ?download=1 saves it as a file.
	req, _ := http.NewRequest("GET", e.srv.URL+url+"?download=1", nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	r2, err := e.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(r2.Body)
	r2.Body.Close()
	if !strings.HasPrefix(r2.Header.Get("Content-Disposition"), "attachment;") || len(body) < 100_000 {
		t.Fatalf("download: %v %d", r2.Header, len(body))
	}
	// Needs a signed-in member of the orbit; unknown steps are 404.
	if resp, _ := e.do(t, "GET", url, "", nil); resp.StatusCode != 401 {
		t.Fatalf("anonymous: %d", resp.StatusCode)
	}
	if resp, _ := e.do(t, "GET", runPath+"/nodes/nope/outputs", tok, nil); resp.StatusCode != 404 {
		t.Fatalf("unknown node: %d", resp.StatusCode)
	}
}
