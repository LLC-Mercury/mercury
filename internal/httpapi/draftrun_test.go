package httpapi

import (
	"testing"

	"mercury/internal/flow"
)

func TestDraftRunEndpoint(t *testing.T) {
	e := newEnv(t, func(d *Deps) { d.Flows = flow.New(d.DB, d.Identity, nil, flow.Options{}) })
	_, a := e.do(t, "POST", "/api/v1/auth/register", "", map[string]string{"email": "ann@example.com", "password": "correct horse", "name": "Ann"})
	tok := a["access_token"].(string)
	_, list := e.do(t, "GET", "/api/v1/orbits", tok, nil)
	orbit := "/api/v1/orbits/" + list["data"].([]any)[0].(map[string]any)["id"].(string)
	_, f := e.do(t, "POST", orbit+"/flows", tok, map[string]string{"name": "F", "kind": "flow"})
	path := orbit + "/flows/" + f["id"].(string) + "/draft-run"

	resp, body := e.do(t, "GET", path, tok, nil)
	if resp.StatusCode != 200 {
		t.Fatalf("status %d", resp.StatusCode)
	}
	if v, ok := body["run"]; !ok || v != nil {
		t.Fatalf("no run yet: %v", body)
	}
	if resp, _ := e.do(t, "GET", path, "", nil); resp.StatusCode != 401 {
		t.Fatalf("anonymous: %d", resp.StatusCode)
	}
}
