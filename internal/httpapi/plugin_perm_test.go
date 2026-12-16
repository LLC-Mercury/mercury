package httpapi

import (
	"bytes"
	"mime/multipart"
	"net/http"
	"testing"
)

// uploadWasm sends a plugin file to the orbit's plugin-upload endpoint.
func (e *env) uploadWasm(t *testing.T, orbit, token, name string, wasm []byte) (*http.Response, map[string]any) {
	t.Helper()
	var b bytes.Buffer
	mw := multipart.NewWriter(&b)
	fw, _ := mw.CreateFormFile("file", name)
	fw.Write(wasm)
	mw.Close()
	req, _ := http.NewRequest("POST", e.srv.URL+orbit+"/connectors/plugin-upload", &b)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := e.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	decodeBody(resp.Body, &out)
	return resp, out
}

func pluginConnectors(t *testing.T, e *env, orbit, tok string) []map[string]any {
	t.Helper()
	_, b := e.do(t, "GET", orbit+"/connectors", tok, nil)
	var out []map[string]any
	for _, x := range b["data"].([]any) {
		if c := x.(map[string]any); c["kind"] == "plugin" {
			out = append(out, c)
		}
	}
	return out
}

// TestPluginInstallPolicyEveryPath checks the orbit's install policy on each
// way a plugin gets in (file upload, connector create/update/delete, one
// marketplace entry, a marketplace bundle) for each role.
func TestPluginInstallPolicyEveryPath(t *testing.T) {
	allowed := map[string]map[string]bool{
		"owners":  {"owner": true},
		"admins":  {"owner": true, "admin": true},
		"editors": {"owner": true, "admin": true, "editor": true},
	}
	for _, policy := range []string{"owners", "admins", "editors"} {
		for _, role := range []string{"admin", "editor", "viewer"} {
			t.Run(policy+"/"+role, func(t *testing.T) {
				me := newMarketEnv(t, false)
				mem := me.member(t, me.ann, me.orbit, "m@example.com", role)
				ok := allowed[policy][role]
				code := func(want201 bool) int {
					if want201 {
						return 201
					}
					return 403
				}

				// The default, before anyone changed anything: admins.
				_, set := me.do(t, "GET", me.orbit+"/plugin-settings", mem, nil)
				if set["install_policy"] != "admins" || set["debug_policy"] != "off" {
					t.Fatalf("defaults: %v", set)
				}
				if resp, b := me.do(t, "PUT", me.orbit+"/plugin-settings", me.ann, map[string]string{"install_policy": policy, "debug_policy": "off"}); resp.StatusCode != 200 {
					t.Fatalf("set policy: %d %v", resp.StatusCode, b)
				}

				// 1. A file upload.
				resp, up := me.uploadWasm(t, me.orbit, mem, "t.wasm", me.files["/tt.wasm"])
				if resp.StatusCode != code(ok) {
					t.Fatalf("upload: %d %v", resp.StatusCode, up)
				}
				// 2. A single marketplace entry.
				resp, b := me.do(t, "POST", me.orbit+"/marketplace/acme-text/install", mem, map[string]any{})
				if resp.StatusCode != code(ok) {
					t.Fatalf("marketplace install: %d %v", resp.StatusCode, b)
				}
				if got := len(pluginConnectors(t, me.env, me.orbit, me.ann)); (got == 1) != ok {
					t.Fatalf("connectors after install: %d (allowed %v)", got, ok)
				}
				if ok {
					// 3. Update from the marketplace and delete by connector.
					id := b["connector"].(map[string]any)["id"].(string)
					if resp, b := me.do(t, "PATCH", me.orbit+"/connectors/"+id, mem, map[string]any{"name": "Renamed"}); resp.StatusCode != 200 {
						t.Fatalf("update: %d %v", resp.StatusCode, b)
					}
					if resp, _ := me.do(t, "DELETE", me.orbit+"/connectors/"+id, mem, nil); resp.StatusCode != 204 {
						t.Fatalf("delete: %d", resp.StatusCode)
					}
				} else {
					// The owner installs one; a member who may not cannot touch it.
					_, b := me.do(t, "POST", me.orbit+"/marketplace/acme-text/install", me.ann, map[string]any{})
					id := b["connector"].(map[string]any)["id"].(string)
					if resp, _ := me.do(t, "PATCH", me.orbit+"/connectors/"+id, mem, map[string]any{"name": "Renamed"}); resp.StatusCode != 403 {
						t.Fatalf("update: %d", resp.StatusCode)
					}
					if resp, _ := me.do(t, "DELETE", me.orbit+"/connectors/"+id, mem, nil); resp.StatusCode != 403 {
						t.Fatalf("delete: %d", resp.StatusCode)
					}
					if resp, _ := me.do(t, "DELETE", me.orbit+"/connectors/"+id, me.ann, nil); resp.StatusCode != 204 {
						t.Fatalf("owner delete: %d", resp.StatusCode)
					}
				}

				// 4. A bundle: the template always comes, the plugin only when allowed.
				resp, b = me.do(t, "POST", me.orbit+"/marketplace/acme-pack/install", mem, map[string]any{})
				if role == "viewer" {
					if resp.StatusCode != 403 {
						t.Fatalf("viewer bundle: %d %v", resp.StatusCode, b)
					}
				} else {
					st := map[string]string{}
					for _, it := range b["items"].([]any) {
						m := it.(map[string]any)
						st[m["id"].(string)] = m["status"].(string)
					}
					want := "failed"
					if ok {
						want = "installed"
					}
					if resp.StatusCode != 201 || st["acme-text"] != want {
						t.Fatalf("bundle: %d %v", resp.StatusCode, st)
					}
				}
				if got := len(pluginConnectors(t, me.env, me.orbit, me.ann)); (got == 1) != (ok && role != "viewer") {
					t.Fatalf("connectors after bundle: %d", got)
				}
			})
		}
	}
}

func TestPluginSettingsAPI(t *testing.T) {
	me := newMarketEnv(t, false)
	mem := me.member(t, me.ann, me.orbit, "m@example.com", "admin")
	put := func(tok string, body map[string]string) (*http.Response, map[string]any) {
		return me.do(t, "PUT", me.orbit+"/plugin-settings", tok, body)
	}
	if resp, _ := me.do(t, "GET", me.orbit+"/plugin-settings", "", nil); resp.StatusCode != 401 {
		t.Fatalf("anonymous: %d", resp.StatusCode)
	}
	// Admins read but only owners change.
	if resp, _ := me.do(t, "GET", me.orbit+"/plugin-settings", mem, nil); resp.StatusCode != 200 {
		t.Fatalf("admin read: %d", resp.StatusCode)
	}
	if resp, _ := put(mem, map[string]string{"install_policy": "editors", "debug_policy": "admins"}); resp.StatusCode != 403 {
		t.Fatalf("admin change: %d", resp.StatusCode)
	}
	for _, bad := range []map[string]string{{"install_policy": "everyone", "debug_policy": "off"}, {"install_policy": "admins", "debug_policy": "yes"}, {}} {
		if resp, _ := put(me.ann, bad); resp.StatusCode != 422 {
			t.Fatalf("%v: %d", bad, resp.StatusCode)
		}
	}
	if resp, b := put(me.ann, map[string]string{"install_policy": "owners", "debug_policy": "admins"}); resp.StatusCode != 200 || b["install_policy"] != "owners" {
		t.Fatalf("change: %d %v", resp.StatusCode, b)
	}
	// An admin may no longer install, and the change is audited.
	if resp, _ := me.uploadWasm(t, me.orbit, mem, "t.wasm", me.files["/tt.wasm"]); resp.StatusCode != 403 {
		t.Fatalf("admin upload under owners: %d", resp.StatusCode)
	}
	_, a := me.do(t, "GET", me.orbit+"/audit?action=plugin.settings_update", me.ann, nil)
	if list := a["data"].([]any); len(list) != 1 || list[0].(map[string]any)["action"] != "plugin.settings_update" {
		t.Fatalf("audit: %v", a)
	}
}
