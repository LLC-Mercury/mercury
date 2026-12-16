package httpapi

import (
	"net/http"
	"strconv"
	"strings"
	"testing"
)

func createPolicy(t *testing.T, e *env, orbit, tok, name string, cidrs ...string) string {
	t.Helper()
	var entries []map[string]string
	for _, c := range cidrs {
		entries = append(entries, map[string]string{"cidr": c})
	}
	resp, body := e.do(t, "POST", orbit+"/ip-policies", tok, map[string]any{"name": name, "entries": entries})
	if resp.StatusCode != 201 {
		t.Fatalf("create policy: %d %v", resp.StatusCode, body)
	}
	return body["id"].(string)
}

func setPoint(t *testing.T, e *env, orbit, app, point, tok string, ids ...string) map[string]any {
	t.Helper()
	if ids == nil {
		ids = []string{}
	}
	resp, body := e.do(t, "PUT", orbit+"/apps/"+app+"/ip-policies/"+point, tok, map[string]any{"policy_ids": ids})
	if resp.StatusCode != 200 {
		t.Fatalf("assign %s: %d %v", point, resp.StatusCode, body)
	}
	return body
}

// TestIPPolicyEnforcement checks each access point with trust-proxy on, so
// the test can play different callers with X-Forwarded-For.
func TestIPPolicyEnforcement(t *testing.T) {
	e := newEnv(t, func(d *Deps) { d.TrustProxy = true })
	tok, orbit, id, code := publishedAssistant(t, e)
	_, body := e.do(t, "POST", orbit+"/assistants/"+id+"/api-keys", tok, map[string]string{"name": "Backend"})
	key := body["secret"].(string)
	pid := createPolicy(t, e, orbit, tok, "Office", "203.0.113.0/24", "2001:db8::/32")

	xff := func(ip string) []string { return []string{"X-Forwarded-For", ip} }
	pageGet := func(ip string) int {
		resp, _ := e.do(t, "GET", "/api/v1/public/"+code, "", nil, xff(ip)...)
		return resp.StatusCode
	}
	svcGet := func(ip string) (int, string) {
		resp, b := e.do(t, "GET", "/api/v1/service/app", key, nil, xff(ip)...)
		return resp.StatusCode, errCode(b)
	}
	mcpKey := func(ip string) int {
		resp, _ := rawPost(t, e, "/mcp", "application/json", []byte(`{"jsonrpc":"2.0","id":1,"method":"ping"}`), "Authorization", "Bearer "+key, "X-Forwarded-For", ip)
		return resp.StatusCode
	}
	mcpPublic := func(ip string) int {
		resp, _ := rawPost(t, e, "/mcp/"+code, "application/json", []byte(`{"jsonrpc":"2.0","id":1,"method":"ping"}`), "X-Forwarded-For", ip)
		return resp.StatusCode
	}
	pageHTML := func(ip string) int {
		req, _ := http.NewRequest("GET", e.srv.URL+"/c/"+code, nil)
		req.Header.Set("X-Forwarded-For", ip)
		resp, err := e.client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}

	// No policy: everything is open.
	for _, ip := range []string{"198.51.100.1", "203.0.113.9"} {
		if c := pageGet(ip); c != 200 {
			t.Fatalf("open page from %s: %d", ip, c)
		}
	}

	// Guard only the page: the Service API and MCP stay open.
	setPoint(t, e, orbit, id, "web", tok, pid)
	if c := pageGet("198.51.100.1"); c != 403 {
		t.Fatalf("page from outside: %d", c)
	}
	resp, b := e.do(t, "GET", "/api/v1/public/"+code, "", nil, xff("198.51.100.1")...)
	if errCode(b) != "ip_not_allowed" || resp.StatusCode != 403 {
		t.Fatalf("error shape: %d %v", resp.StatusCode, b)
	}
	if c := pageHTML("198.51.100.1"); c != 403 {
		t.Fatalf("page html from outside: %d", c)
	}
	for _, ip := range []string{"203.0.113.9", "2001:db8::5", "::ffff:203.0.113.9", "203.0.113.9, 198.51.100.1"} {
		// the last entry is the one the nearest proxy added, so the last one counts
		want := 200
		if strings.HasSuffix(ip, "198.51.100.1") {
			want = 403
		}
		if c := pageGet(ip); c != want {
			t.Fatalf("page from %q: %d want %d", ip, c, want)
		}
	}
	if c, _ := svcGet("198.51.100.1"); c != 200 {
		t.Fatalf("Service API must be open when only web is guarded: %d", c)
	}
	if c := mcpPublic("198.51.100.1"); c != 200 {
		t.Fatalf("public MCP must be open when only web is guarded: %d", c)
	}

	// Guard the Service API and both MCP endpoints.
	setPoint(t, e, orbit, id, "api", tok, pid)
	setPoint(t, e, orbit, id, "mcp", tok, pid)
	if c, code := svcGet("198.51.100.1"); c != 403 || code != "ip_not_allowed" {
		t.Fatalf("Service API from outside: %d %s", c, code)
	}
	if c, _ := svcGet("2001:db8::99"); c != 200 {
		t.Fatalf("Service API from inside (IPv6): %d", c)
	}
	if c := mcpKey("198.51.100.1"); c != 403 {
		t.Fatalf("MCP with key from outside: %d", c)
	}
	if c := mcpKey("203.0.113.1"); c != 200 {
		t.Fatalf("MCP with key from inside: %d", c)
	}
	if c := mcpPublic("198.51.100.1"); c != 403 {
		t.Fatalf("public MCP from outside: %d", c)
	}
	if c := mcpPublic("203.0.113.1"); c != 200 {
		t.Fatalf("public MCP from inside: %d", c)
	}
	// A key that does not exist is not a reason to answer 403: the endpoint says 401.
	if resp, _ := e.do(t, "GET", "/api/v1/service/app", "mk-nope", nil, xff("198.51.100.1")...); resp.StatusCode != 401 {
		t.Fatalf("unknown key: %d", resp.StatusCode)
	}

	// The console is not affected, whatever the caller's address.
	if resp, _ := e.do(t, "GET", "/api/v1/orbits", tok, nil, xff("198.51.100.1")...); resp.StatusCode != 200 {
		t.Fatalf("console from outside: %d", resp.StatusCode)
	}

	// Editing the policy takes effect at once.
	e.do(t, "PUT", orbit+"/ip-policies/"+pid, tok, map[string]any{"name": "Office", "entries": []map[string]string{{"cidr": "198.51.100.0/24"}}})
	if c := pageGet("198.51.100.1"); c != 200 {
		t.Fatalf("after edit, new range: %d", c)
	}
	if c := pageGet("203.0.113.9"); c != 403 {
		t.Fatalf("after edit, old range: %d", c)
	}

	// Two policies on a point: a request passing either one is allowed.
	p2 := createPolicy(t, e, orbit, tok, "Partner", "192.0.2.0/28")
	setPoint(t, e, orbit, id, "web", tok, pid, p2)
	if c := pageGet("192.0.2.5"); c != 200 {
		t.Fatalf("second policy: %d", c)
	}
	if c := pageGet("192.0.2.200"); c != 403 {
		t.Fatalf("outside both: %d", c)
	}

	// Removing the policies opens the access point again; deleting a policy too.
	setPoint(t, e, orbit, id, "web", tok)
	if c := pageGet("192.0.2.200"); c != 200 {
		t.Fatalf("unassigned: %d", c)
	}
	if resp, _ := e.do(t, "DELETE", orbit+"/ip-policies/"+pid, tok, nil); resp.StatusCode != 204 {
		t.Fatalf("delete: %d", resp.StatusCode)
	}
	if c, _ := svcGet("198.51.100.1"); c != 403 {
		// "api" held only the deleted policy; with none left it is open
		if c != 200 {
			t.Fatalf("after delete: %d", c)
		}
	}
	if c, _ := svcGet("198.51.100.1"); c != 200 {
		t.Fatalf("a deleted policy must stop guarding: %d", c)
	}
}

// Without -trust-proxy the header is ignored: callers are told apart by the
// connection address only (here always 127.0.0.1).
func TestIPPolicyIgnoresForwardedForWithoutTrustProxy(t *testing.T) {
	e := newEnv(t)
	tok, orbit, id, code := publishedAssistant(t, e)
	pid := createPolicy(t, e, orbit, tok, "Office", "203.0.113.0/24")
	setPoint(t, e, orbit, id, "web", tok, pid)
	resp, _ := e.do(t, "GET", "/api/v1/public/"+code, "", nil, "X-Forwarded-For", "203.0.113.9")
	if resp.StatusCode != 403 {
		t.Fatalf("a forged X-Forwarded-For got in: %d", resp.StatusCode)
	}
	// The connection address itself counts, mapped IPv6 form or not.
	e.do(t, "PUT", orbit+"/ip-policies/"+pid, tok, map[string]any{"name": "Office", "entries": []map[string]string{{"cidr": "::ffff:127.0.0.1"}}})
	if resp, _ := e.do(t, "GET", "/api/v1/public/"+code, "", nil); resp.StatusCode != 200 {
		t.Fatalf("loopback in the list: %d", resp.StatusCode)
	}
	// "My IP" reports what the server sees, and says the proxy header is not trusted.
	resp, body := e.do(t, "GET", "/api/v1/me/ip", tok, nil, "X-Forwarded-For", "203.0.113.9")
	if resp.StatusCode != 200 || body["ip"] != "127.0.0.1" || body["trust_proxy"] != false {
		t.Fatalf("me/ip: %d %v", resp.StatusCode, body)
	}
}

func TestIPPolicyManagementAndRBAC(t *testing.T) {
	e := newEnv(t, func(d *Deps) { d.TrustProxy = true })
	tok, orbit, id, _ := publishedAssistant(t, e)

	// Validation names the bad entry.
	resp, body := e.do(t, "POST", orbit+"/ip-policies", tok, map[string]any{"name": "Bad", "entries": []map[string]string{{"cidr": "10.0.0.0/8"}, {"cidr": "10.0.0.0/33"}}})
	er, _ := body["error"].(map[string]any)
	if resp.StatusCode != 422 || er["field"] != "entries.1" {
		t.Fatalf("bad cidr: %d %v", resp.StatusCode, body)
	}
	if resp, _ := e.do(t, "POST", orbit+"/ip-policies", tok, map[string]any{"name": "Empty", "entries": []any{}}); resp.StatusCode != 422 {
		t.Fatalf("empty policy: %d", resp.StatusCode)
	}
	pid := createPolicy(t, e, orbit, tok, "Office", "10.0.0.5/8", "10.0.0.0/8", "203.0.113.7")
	_, got := e.do(t, "GET", orbit+"/ip-policies", tok, nil)
	list := got["data"].([]any)
	entries := list[0].(map[string]any)["entries"].([]any)
	if len(list) != 1 || len(entries) != 2 || entries[0].(map[string]any)["cidr"] != "10.0.0.0/8" {
		t.Fatalf("normalized and deduplicated: %v", list)
	}
	if resp, body := e.do(t, "POST", orbit+"/ip-policies", tok, map[string]any{"name": "Office", "entries": []map[string]string{{"cidr": "1.1.1.1"}}}); resp.StatusCode != 409 || errCode(body) != "ip_policy_name_taken" {
		t.Fatalf("duplicate name: %d %v", resp.StatusCode, body)
	}
	if resp, body := e.do(t, "PUT", orbit+"/apps/"+id+"/ip-policies/webhook", tok, map[string]any{"policy_ids": []string{pid}}); resp.StatusCode != 422 {
		t.Fatalf("an assistant has no webhook: %d %v", resp.StatusCode, body)
	}
	if resp, _ := e.do(t, "PUT", orbit+"/apps/"+id+"/ip-policies/web", tok, map[string]any{"policy_ids": []string{"nope"}}); resp.StatusCode != 422 {
		t.Fatalf("unknown policy: %d", resp.StatusCode)
	}

	// "Would I be locked out": the caller (127.0.0.1 behind no proxy header here) is not in the policy.
	resp, body = e.do(t, "POST", orbit+"/apps/"+id+"/ip-policies/web/check", tok, map[string]any{"policy_ids": []string{pid}}, "X-Forwarded-For", "10.9.9.9")
	if resp.StatusCode != 200 || body["allowed"] != true || body["ip"] != "10.9.9.9" {
		t.Fatalf("check inside: %d %v", resp.StatusCode, body)
	}
	_, body = e.do(t, "POST", orbit+"/apps/"+id+"/ip-policies/web/check", tok, map[string]any{"policy_ids": []string{pid}}, "X-Forwarded-For", "8.8.8.8")
	if body["allowed"] != false {
		t.Fatalf("check outside: %v", body)
	}
	state := setPoint(t, e, orbit, id, "web", tok, pid)
	if state["allows_me"].(map[string]any)["web"] != false || state["allows_me"].(map[string]any)["api"] != true {
		t.Fatalf("state: %v", state)
	}
	_, got = e.do(t, "GET", orbit+"/ip-policies", tok, nil)
	used := got["data"].([]any)[0].(map[string]any)["used_by"].([]any)
	if len(used) != 1 || used[0].(map[string]any)["app_name"] != "Support" || used[0].(map[string]any)["access_point"] != "web" {
		t.Fatalf("used_by: %v", used)
	}

	// Only owners and admins manage policies; editors, viewers and strangers do not.
	_, o := e.do(t, "GET", orbit, tok, nil)
	_ = o
	for _, role := range []string{"viewer", "editor", "admin"} {
		email := role + "@example.com"
		_, inv := e.do(t, "POST", orbit+"/invites", tok, map[string]string{"email": email, "role": role})
		invURL := inv["url"].(string)
		_, r := e.do(t, "POST", "/api/v1/auth/register", "", map[string]string{"email": email, "password": "correct horse", "name": role}, "X-Forwarded-For", "192.0.2."+strconv.Itoa(len(role)))
		mt := r["access_token"].(string)
		if resp, b := e.do(t, "POST", "/api/v1/invites/"+invURL[strings.LastIndex(invURL, "/")+1:]+"/accept", mt, nil, "X-Forwarded-For", "192.0.2."+strconv.Itoa(len(role))); resp.StatusCode != 200 {
			t.Fatalf("accept: %d %v", resp.StatusCode, b)
		}
		want := 403
		if role == "admin" {
			want = 200
		}
		if resp, _ := e.do(t, "GET", orbit+"/ip-policies", mt, nil); resp.StatusCode != want {
			t.Fatalf("%s list: %d", role, resp.StatusCode)
		}
		if resp, _ := e.do(t, "GET", orbit+"/apps/"+id+"/ip-policies", mt, nil); resp.StatusCode != want {
			t.Fatalf("%s app state: %d", role, resp.StatusCode)
		}
		resp, _ := e.do(t, "POST", orbit+"/ip-policies", mt, map[string]any{"name": "By " + role, "entries": []map[string]string{{"cidr": "1.1.1.1"}}})
		if want == 403 && resp.StatusCode != 403 || want == 200 && resp.StatusCode != 201 {
			t.Fatalf("%s create: %d", role, resp.StatusCode)
		}
		if resp, _ := e.do(t, "PUT", orbit+"/apps/"+id+"/ip-policies/web", mt, map[string]any{"policy_ids": []string{}}); (resp.StatusCode == 200) != (role == "admin") {
			t.Fatalf("%s assign: %d", role, resp.StatusCode)
		}
		if resp, _ := e.do(t, "GET", "/api/v1/me/ip", mt, nil); resp.StatusCode != 200 {
			t.Fatalf("%s may ask for their own address: %d", role, resp.StatusCode)
		}
		if role == "admin" {
			e.do(t, "PUT", orbit+"/apps/"+id+"/ip-policies/web", tok, map[string]any{"policy_ids": []string{pid}})
		}
	}
	_, r := e.do(t, "POST", "/api/v1/auth/register", "", map[string]string{"email": "eve@example.com", "password": "correct horse", "name": "Eve"}, "X-Forwarded-For", "192.0.2.99")
	if resp, _ := e.do(t, "GET", orbit+"/ip-policies", r["access_token"].(string), nil); resp.StatusCode != 403 {
		t.Fatalf("stranger: %d", resp.StatusCode)
	}
	if resp, _ := e.do(t, "GET", "/api/v1/me/ip", "", nil); resp.StatusCode != 401 {
		t.Fatalf("me/ip needs a session: %d", resp.StatusCode)
	}

	// Every change is in the audit log.
	_, au := e.do(t, "GET", orbit+"/audit?action=ip_policy.*&limit=50", tok, nil)
	seen := map[string]bool{}
	for _, x := range au["data"].([]any) {
		seen[x.(map[string]any)["action"].(string)] = true
	}
	for _, a := range []string{"ip_policy.create", "ip_policy.assign"} {
		if !seen[a] {
			t.Fatalf("audit lacks %s: %v", a, seen)
		}
	}
	e.do(t, "PUT", orbit+"/ip-policies/"+pid, tok, map[string]any{"name": "Office 2", "entries": []map[string]string{{"cidr": "10.0.0.0/8"}}})
	e.do(t, "DELETE", orbit+"/ip-policies/"+pid, tok, nil)
	_, au = e.do(t, "GET", orbit+"/audit?action=ip_policy.*&limit=50", tok, nil)
	seen = map[string]bool{}
	for _, x := range au["data"].([]any) {
		seen[x.(map[string]any)["action"].(string)] = true
	}
	if !seen["ip_policy.update"] || !seen["ip_policy.delete"] {
		t.Fatalf("audit: %v", seen)
	}
}

// A flow's webhook can be guarded, and so can its Service API (flow keys).
func TestIPPolicyWebhookAndFlowKey(t *testing.T) {
	e := newTriggerEnv(t)
	_, a := e.do(t, "POST", "/api/v1/auth/register", "", map[string]string{"email": "ann@example.com", "password": "correct horse", "name": "Ann"})
	ann := a["access_token"].(string)
	_, list := e.do(t, "GET", "/api/v1/orbits", ann, nil)
	orbit := "/api/v1/orbits/" + list["data"].([]any)[0].(map[string]any)["id"].(string)
	_, f := e.do(t, "POST", orbit+"/flows", ann, map[string]string{"name": "Greeter", "kind": "flow"})
	flowID := f["id"].(string)
	path := orbit + "/flows/" + flowID
	graph := map[string]any{"nodes": []any{
		map[string]any{"id": "start", "type": "start", "title": "Start", "position": map[string]int{}, "data": map[string]any{
			"inputs": []any{map[string]any{"name": "name", "label": "Name", "type": "text", "required": true}}}},
		map[string]any{"id": "end", "type": "end", "title": "Result", "position": map[string]int{}, "data": map[string]any{
			"outputs": []any{map[string]any{"name": "greeting", "value": "{{start.name}}"}}}},
	}, "edges": []any{map[string]any{"id": "e1", "source": "start", "target": "end"}}}
	if resp, body := e.do(t, "PATCH", path, ann, map[string]any{"graph": graph, "revision": f["revision"]}); resp.StatusCode != 200 {
		t.Fatalf("save: %d %v", resp.StatusCode, body)
	}
	e.do(t, "POST", path+"/publish", ann, map[string]any{})
	_, tr := e.do(t, "POST", path+"/triggers", ann, map[string]any{"kind": "webhook", "name": "CRM"})
	url := tr["webhook"].(map[string]any)["url"].(string)
	hook := e.srv.URL + "/api/v1/hooks/" + url[strings.LastIndex(url, "/")+1:]
	_, kb := e.do(t, "POST", path+"/api-keys", ann, map[string]string{"name": "Backend"})
	fkey := kb["secret"].(string)

	// Unsigned calls reach the endpoint (401) when the address is allowed, and stop at 403 when it is not.
	status := func() int { resp, _ := e.hook(t, hook, []byte(`{}`), ""); return resp.StatusCode }
	flowKey := func() int {
		resp, _ := e.do(t, "POST", "/api/v1/service/flows/run", fkey, map[string]any{"inputs": map[string]any{"name": "x"}, "stream": false})
		return resp.StatusCode
	}
	if c := status(); c != 401 {
		t.Fatalf("open hook: %d", c)
	}
	out := createPolicy(t, e, orbit, ann, "Elsewhere", "198.51.100.0/24")
	home := createPolicy(t, e, orbit, ann, "Loopback", "127.0.0.0/8", "::1")
	setPoint(t, e, orbit, flowID, "webhook", ann, out)
	setPoint(t, e, orbit, flowID, "api", ann, out)
	if c := status(); c != 403 {
		t.Fatalf("hook from a foreign range: %d", c)
	}
	if c := flowKey(); c != 403 {
		t.Fatalf("flow key from a foreign range: %d", c)
	}
	setPoint(t, e, orbit, flowID, "webhook", ann, out, home)
	setPoint(t, e, orbit, flowID, "api", ann, home)
	if c := status(); c != 401 {
		t.Fatalf("hook from an allowed range: %d", c)
	}
	if c := flowKey(); c != 200 {
		t.Fatalf("flow key from an allowed range: %d", c)
	}
	// A guarded flow's webhook point shows in the app state with all four points.
	_, st := e.do(t, "GET", orbit+"/apps/"+flowID+"/ip-policies", ann, nil)
	if len(st["points"].([]any)) != 4 || st["kind"] != "flow" {
		t.Fatalf("flow state: %v", st)
	}
}
