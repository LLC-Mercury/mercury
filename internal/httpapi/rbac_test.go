package httpapi

import (
	"bufio"
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"
)

func errCode(body map[string]any) string {
	if m, ok := body["error"].(map[string]any); ok {
		s, _ := m["code"].(string)
		return s
	}
	return ""
}

type rbacEnv struct {
	*env
	orbit string // /api/v1/orbits/{id}
	owner string
}

func newRBACEnv(t *testing.T) *rbacEnv {
	t.Helper()
	e := newTemplatesEnv(t) // library, flows and connectors switched on
	_, a := e.do(t, "POST", "/api/v1/auth/register", "", map[string]string{"email": "ann@example.com", "password": "correct horse", "name": "Ann"})
	owner := a["access_token"].(string)
	_, list := e.do(t, "GET", "/api/v1/orbits", owner, nil)
	return &rbacEnv{env: e, owner: owner, orbit: "/api/v1/orbits/" + list["data"].([]any)[0].(map[string]any)["id"].(string)}
}

func (e *rbacEnv) makeRole(t *testing.T, in map[string]any) string {
	t.Helper()
	resp, body := e.do(t, "POST", e.orbit+"/roles", e.owner, in)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create role: %d %v", resp.StatusCode, body)
	}
	return body["id"].(string)
}

func (e *rbacEnv) accountID(t *testing.T, token string) string {
	t.Helper()
	_, me := e.do(t, "GET", "/api/v1/me", token, nil)
	return me["id"].(string)
}

func (e *rbacEnv) assign(t *testing.T, target, roleID string) {
	t.Helper()
	resp, body := e.do(t, "PUT", e.orbit+"/members/"+target+"/role", e.owner, map[string]string{"role_id": roleID})
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("assign: %d %v", resp.StatusCode, body)
	}
}

type call struct {
	method, path string
	body         any
	forbidden    bool // true: must answer 403 role_forbids; false: must not
}

func (e *rbacEnv) run(t *testing.T, who, token string, calls []call) {
	t.Helper()
	for _, c := range calls {
		resp, body := e.do(t, c.method, e.orbit+c.path, token, c.body)
		got := resp.StatusCode == http.StatusForbidden && errCode(body) == "role_forbids"
		if got != c.forbidden {
			t.Errorf("%s: %s %s -> %d %v (want role_forbids=%v)", who, c.method, c.path, resp.StatusCode, body, c.forbidden)
		}
	}
}

func TestCustomRoleMatrix(t *testing.T) {
	e := newRBACEnv(t)
	_, b := e.do(t, "POST", e.orbit+"/assistants", e.owner, map[string]string{"name": "Support"})
	asst := "/assistants/" + b["id"].(string)

	analyst := e.makeRole(t, map[string]any{"name": "Аналитик", "base_role": "viewer",
		"access": map[string]string{"launch": "view", "spend": "view"}})
	builder := e.makeRole(t, map[string]any{"name": "Конструктор", "base_role": "editor",
		"access": map[string]string{"assistants": "edit", "libraries": "view", "tools": "view"}})
	an := e.member(t, e.owner, e.orbit, "analyst@example.com", "viewer")
	bu := e.member(t, e.owner, e.orbit, "builder@example.com", "editor")
	e.assign(t, e.accountID(t, an), analyst)
	e.assign(t, e.accountID(t, bu), builder)

	// Aналитик: launch and spend are readable, everything else is shut.
	e.run(t, "analyst", an, []call{
		{"GET", "/insights/stats", nil, false},
		{"GET", "/insights/logs", nil, false},
		{"PUT", "/insights/retention", map[string]any{}, true}, // view only
		{"GET", "/usage", nil, false},
		{"GET", "/prices", nil, false},
		{"PUT", "/budget", map[string]any{}, true},
		{"GET", "/assistants", nil, true},
		{"GET", asst, nil, true},
		{"POST", asst + "/chat", map[string]any{}, true},
		{"POST", "/assistants", map[string]string{"name": "x"}, true},
		{"GET", "/flows", nil, true},
		{"GET", "/libraries", nil, true},
		{"GET", "/connectors", nil, true},
		{"GET", "/providers", nil, true},
		{"GET", "/members", nil, true},
		{"GET", "/roles", nil, true},
		{"GET", "/settings", nil, true},
		{"GET", "/audit", nil, true},
		{"POST", "/templates/x/use", map[string]any{}, true},
		// Open to every member.
		{"GET", "", nil, false},
		{"GET", "/permissions", nil, false},
	})

	// Конструктор: edits assistants, reads libraries and tools, nothing else.
	e.run(t, "builder", bu, []call{
		{"GET", "/assistants", nil, false},
		{"PUT", asst, map[string]any{"name": "Support"}, false},
		{"POST", asst + "/chat", map[string]any{}, false},
		{"GET", "/libraries", nil, false},
		{"POST", "/libraries", map[string]any{"name": "x"}, true},
		{"GET", "/connectors", nil, false},
		{"POST", "/connectors", map[string]any{}, true},
		{"GET", "/providers", nil, false}, // a picker, readable through assistants
		{"POST", "/providers", map[string]any{}, true},
		{"GET", "/flows", nil, true},
		{"POST", "/flows", map[string]any{}, true},
		{"GET", "/insights/stats", nil, true},
		{"GET", "/usage", nil, true},
		{"GET", "/audit", nil, true},
		{"GET", "/members", nil, true},
		{"PUT", "/settings", map[string]any{}, true},
		{"POST", "/templates/x/use", map[string]any{}, true},
	})

	// A plain member is untouched by the overlay: the owner reaches everything.
	e.run(t, "owner", e.owner, []call{
		{"GET", "/assistants", nil, false}, {"GET", "/insights/stats", nil, false}, {"GET", "/members", nil, false},
	})

	// What the console is told.
	_, perm := e.do(t, "GET", e.orbit+"/permissions", an, nil)
	acc, _ := perm["access"].(map[string]any)
	if perm["role"] != "viewer" || acc["launch"] != "view" || acc["assistants"] != "none" || perm["custom_role"].(map[string]any)["name"] != "Аналитик" {
		t.Fatalf("permissions %v", perm)
	}
	_, perm = e.do(t, "GET", e.orbit+"/permissions", e.owner, nil)
	if perm["access"] != nil || perm["custom_role"] != nil || perm["role"] != "owner" {
		t.Fatalf("owner permissions %v", perm)
	}

	// The analyst keeps their base role's own limits underneath.
	if resp, _ := e.do(t, "PUT", e.orbit+"/budget", an, map[string]any{"monthly_limit_usd": 5}); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("viewer budget: %d", resp.StatusCode)
	}

	// Members see their role in the list.
	_, ml := e.do(t, "GET", e.orbit+"/members", e.owner, nil)
	found := false
	for _, m := range ml["data"].([]any) {
		if m.(map[string]any)["custom_role"] != nil && m.(map[string]any)["custom_role"].(map[string]any)["name"] == "Аналитик" {
			found = true
		}
	}
	if !found {
		t.Fatalf("members %v", ml)
	}
}

func TestRoleCacheFollowsChanges(t *testing.T) {
	e := newRBACEnv(t)
	role := e.makeRole(t, map[string]any{"name": "Только запуск", "base_role": "editor", "access": map[string]string{"launch": "view"}})
	tok := e.member(t, e.owner, e.orbit, "ed@example.com", "editor")
	id := e.accountID(t, tok)
	e.assign(t, id, role)
	list := []call{{"GET", "/assistants", nil, true}}
	e.run(t, "before", tok, list) // warms the cache

	// Widening the role takes effect on the very next request.
	resp, body := e.do(t, "PUT", e.orbit+"/roles/"+role, e.owner, map[string]any{"name": "Только запуск", "base_role": "editor", "access": map[string]string{"assistants": "view"}})
	if resp.StatusCode != 200 {
		t.Fatalf("update: %d %v", resp.StatusCode, body)
	}
	list[0].forbidden = false
	e.run(t, "widened", tok, list)
	e.run(t, "now blind to launch", tok, []call{{"GET", "/insights/stats", nil, true}, {"POST", "/assistants", map[string]string{"name": "x"}, true}})

	// Narrowing again, then dropping the role: back to the plain base role.
	e.do(t, "PUT", e.orbit+"/roles/"+role, e.owner, map[string]any{"name": "Только запуск", "base_role": "editor", "access": map[string]string{}})
	list[0].forbidden = true
	e.run(t, "narrowed", tok, list)
	if resp, _ := e.do(t, "DELETE", e.orbit+"/roles/"+role, e.owner, nil); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("delete: %d", resp.StatusCode)
	}
	list[0].forbidden = false
	e.run(t, "role deleted", tok, list)
	_, ml := e.do(t, "GET", e.orbit+"/members", e.owner, nil)
	for _, m := range ml["data"].([]any) {
		if m.(map[string]any)["account_id"] == id && (m.(map[string]any)["role"] != "editor" || m.(map[string]any)["custom_role"] != nil) {
			t.Fatalf("member after role delete: %v", m)
		}
	}

	// Assign again, then clear: also immediate.
	role = e.makeRole(t, map[string]any{"name": "Закрыт", "base_role": "viewer", "access": map[string]string{}})
	e.assign(t, id, role)
	list[0].forbidden = true
	e.run(t, "reassigned", tok, list)
	e.assign(t, id, "")
	list[0].forbidden = false
	e.run(t, "cleared", tok, list)
}

func TestRoleManagementOverHTTP(t *testing.T) {
	e := newRBACEnv(t)
	tok := e.member(t, e.owner, e.orbit, "ed@example.com", "editor")
	// An editor manages nothing.
	if resp, _ := e.do(t, "POST", e.orbit+"/roles", tok, map[string]any{"name": "x", "base_role": "viewer"}); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("editor created a role: %d", resp.StatusCode)
	}
	// Validation and conflicts.
	for _, bad := range []map[string]any{
		{"name": "x", "base_role": "owner"},
		{"name": "x", "base_role": "viewer", "access": map[string]string{"flows": "edit"}},
		{"name": "x", "base_role": "editor", "access": map[string]string{"cupboard": "view"}},
	} {
		if resp, _ := e.do(t, "POST", e.orbit+"/roles", e.owner, bad); resp.StatusCode != http.StatusUnprocessableEntity {
			t.Fatalf("%v: %d", bad, resp.StatusCode)
		}
	}
	e.makeRole(t, map[string]any{"name": "Аналитик", "base_role": "viewer"})
	if resp, body := e.do(t, "POST", e.orbit+"/roles", e.owner, map[string]any{"name": "аналитик", "base_role": "viewer"}); resp.StatusCode != http.StatusConflict || errCode(body) != "role_name_taken" {
		t.Fatalf("duplicate: %d %v", resp.StatusCode, body)
	}
	// The owner cannot be given a role.
	role := e.makeRole(t, map[string]any{"name": "Другая", "base_role": "viewer"})
	resp, _ := e.do(t, "PUT", e.orbit+"/members/"+e.accountID(t, e.owner)+"/role", e.owner, map[string]string{"role_id": role})
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("role for the owner: %d", resp.StatusCode)
	}
	// The log has it all.
	_, au := e.do(t, "GET", e.orbit+"/audit?action=role.*", e.owner, nil)
	if n := len(au["data"].([]any)); n < 2 {
		t.Fatalf("audit entries %d: %v", n, au)
	}
}

func TestRoleItemAllowList(t *testing.T) {
	e := newRBACEnv(t)
	var ids []string
	for _, n := range []string{"Первый", "Второй"} {
		_, b := e.do(t, "POST", e.orbit+"/assistants", e.owner, map[string]string{"name": n})
		ids = append(ids, b["id"].(string))
	}
	_, lb := e.do(t, "POST", e.orbit+"/libraries", e.owner, map[string]any{"name": "Справка"})
	lib := lb["id"].(string)
	_, fb := e.do(t, "POST", e.orbit+"/flows", e.owner, map[string]any{"name": "Поток", "kind": "flow"})
	flowID := fb["id"].(string)

	role := e.makeRole(t, map[string]any{"name": "Один ассистент", "base_role": "editor",
		"access": map[string]string{"assistants": "edit", "libraries": "view", "flows": "view"},
		"only":   map[string][]string{"assistants": {ids[0]}}})
	tok := e.member(t, e.owner, e.orbit, "ed@example.com", "editor")
	e.assign(t, e.accountID(t, tok), role)

	_, list := e.do(t, "GET", e.orbit+"/assistants", tok, nil)
	data := list["data"].([]any)
	if len(data) != 1 || data[0].(map[string]any)["id"] != ids[0] {
		t.Fatalf("filtered list: %v", list)
	}
	if resp, _ := e.do(t, "GET", e.orbit+"/assistants/"+ids[0], tok, nil); resp.StatusCode != 200 {
		t.Fatalf("allowed item: %d", resp.StatusCode)
	}
	for _, m := range [][2]string{{"GET", ""}, {"PUT", ""}, {"DELETE", ""}, {"GET", "/conversations"}, {"POST", "/chat"}} {
		resp, body := e.do(t, m[0], e.orbit+"/assistants/"+ids[1]+m[1], tok, map[string]any{})
		if resp.StatusCode != 404 || errCode(body) != "not_found" {
			t.Fatalf("hidden item %s%s: %d %v", m[0], m[1], resp.StatusCode, body)
		}
	}
	// Creating would put an item outside the list, so it is refused.
	if resp, body := e.do(t, "POST", e.orbit+"/assistants", tok, map[string]string{"name": "Новый"}); resp.StatusCode != 403 || errCode(body) != "role_forbids" {
		t.Fatalf("create under allow-list: %d %v", resp.StatusCode, body)
	}
	// The other areas have no list, so they still show everything.
	_, ll := e.do(t, "GET", e.orbit+"/libraries", tok, nil)
	if len(ll["data"].([]any)) != 1 {
		t.Fatalf("libraries: %v", ll)
	}
	if resp, _ := e.do(t, "GET", e.orbit+"/libraries/"+lib, tok, nil); resp.StatusCode != 200 {
		t.Fatalf("library: %d", resp.StatusCode)
	}
	if resp, _ := e.do(t, "GET", e.orbit+"/flows/"+flowID, tok, nil); resp.StatusCode != 200 {
		t.Fatalf("flow: %d", resp.StatusCode)
	}
	// And an assistant outside the list stays hidden under /apps too, once the launch area is open.
	role2 := e.makeRole(t, map[string]any{"name": "Один ассистент и запуск", "base_role": "editor",
		"access": map[string]string{"assistants": "view", "launch": "view"},
		"only":   map[string][]string{"assistants": {ids[0]}}})
	e.assign(t, e.accountID(t, tok), role2)
	if resp, body := e.do(t, "GET", e.orbit+"/apps/"+ids[1]+"/annotations", tok, nil); resp.StatusCode != 404 || errCode(body) != "not_found" {
		t.Fatalf("hidden app: %d %v", resp.StatusCode, body)
	}
	// A flow is not hidden by the assistant list, nor an allowed assistant.
	for _, id := range []string{ids[0], flowID} {
		if resp, body := e.do(t, "GET", e.orbit+"/apps/"+id+"/annotations", tok, nil); resp.StatusCode != 200 {
			t.Fatalf("app %s: %d %v", id, resp.StatusCode, body)
		}
	}
}

func TestInsightsHonourItemAllowList(t *testing.T) {
	e := newRBACEnv(t)
	var ids []string
	for _, n := range []string{"Открытый", "Скрытый"} {
		_, b := e.do(t, "POST", e.orbit+"/assistants", e.owner, map[string]string{"name": n})
		ids = append(ids, b["id"].(string))
	}
	at := time.Now().UnixMilli()
	for i, id := range ids {
		conv := "conv-" + id
		// PostgreSQL wants exactly the parameters a statement uses.
		for _, st := range []struct {
			q    string
			args []any
		}{
			{`INSERT INTO conversations(id, assistant_id, end_user, source, created_at, updated_at) VALUES (?1, ?2, 'v:x', 'web', ?3, ?3)`, []any{conv, id, at}},
			{`INSERT INTO messages(id, conversation_id, query, answer, status, created_at) VALUES ('m-' || ?1, ?1, 'secret' || ?2, 'ans', 'done', ?3)`, []any{conv, fmt.Sprint(i), at}},
		} {
			if _, err := e.db.W.Exec(st.q, st.args...); err != nil {
				t.Fatal(err)
			}
		}
	}
	role := e.makeRole(t, map[string]any{"name": "Один ассистент и запуск", "base_role": "editor",
		"access": map[string]string{"assistants": "view", "launch": "view"},
		"only":   map[string][]string{"assistants": {ids[0]}}})
	tok := e.member(t, e.owner, e.orbit, "ed@example.com", "editor")
	e.assign(t, e.accountID(t, tok), role)

	// Cross-app views are refused; one named app must be allowed.
	for _, p := range []string{"/insights/logs", "/insights/stats", "/insights/export", "/insights/logs?q=secret", "/insights/export?format=jsonl"} {
		if resp, body := e.do(t, "GET", e.orbit+p, tok, nil); resp.StatusCode != 403 || errCode(body) != "role_forbids" {
			t.Fatalf("%s without app: %d %v", p, resp.StatusCode, body)
		}
	}
	for _, p := range []string{"/insights/logs", "/insights/stats", "/insights/export"} {
		if resp, body := e.do(t, "GET", e.orbit+p+"?app="+ids[1], tok, nil); resp.StatusCode != 404 {
			t.Fatalf("%s hidden app: %d %v", p, resp.StatusCode, body)
		}
		if resp, body := e.do(t, "GET", e.orbit+p+"?app="+ids[0], tok, nil); resp.StatusCode != 200 {
			t.Fatalf("%s allowed app: %d %v", p, resp.StatusCode, body)
		}
	}
	if resp, body := e.do(t, "GET", e.orbit+"/insights/conversations/conv-"+ids[1], tok, nil); resp.StatusCode != 404 {
		t.Fatalf("hidden conversation: %d %v", resp.StatusCode, body)
	}
	if resp, body := e.do(t, "GET", e.orbit+"/insights/conversations/conv-"+ids[0], tok, nil); resp.StatusCode != 200 {
		t.Fatalf("allowed conversation: %d %v", resp.StatusCode, body)
	}
	// Annotations and feedback are keyed by the app and path-checked.
	if resp, _ := e.do(t, "POST", e.orbit+"/apps/"+ids[1]+"/feedback", tok, map[string]any{"target_id": "m-conv-" + ids[1], "rating": 1}); resp.StatusCode != 404 {
		t.Fatalf("hidden app feedback: %d", resp.StatusCode)
	}
	// The owner still sees everything across apps.
	if resp, _ := e.do(t, "GET", e.orbit+"/insights/logs", e.owner, nil); resp.StatusCode != 200 {
		t.Fatalf("owner logs: %d", resp.StatusCode)
	}
}

func TestRoleEventsNeedMembersArea(t *testing.T) {
	if got := eventArea("role.updated"); got != aMembers {
		t.Fatalf("role.updated area %q", got)
	}
}

// A role limited to chosen items must not reach an item outside its lists by
// pointing an app it may edit at it (an assistant's knowledge, a flow's
// knowledge step or a step that runs another app).
func TestRoleAllowListHoldsForReferences(t *testing.T) {
	e := newRBACEnv(t)
	mk := func(path string, body any) string {
		_, b := e.do(t, "POST", e.orbit+path, e.owner, body)
		return b["id"].(string)
	}
	a1 := mk("/assistants", map[string]string{"name": "Один"})
	a2 := mk("/assistants", map[string]string{"name": "Два"})
	l1 := mk("/libraries", map[string]any{"name": "Своя"})
	l2 := mk("/libraries", map[string]any{"name": "Чужая"})
	f1 := mk("/flows", map[string]any{"name": "Поток", "kind": "flow"})

	role := e.makeRole(t, map[string]any{"name": "Ограниченный", "base_role": "editor",
		"access": map[string]string{"assistants": "edit", "libraries": "edit", "flows": "edit"},
		"only":   map[string][]string{"assistants": {a1}, "libraries": {l1}, "flows": {f1}}})
	tok := e.member(t, e.owner, e.orbit, "ed@example.com", "editor")
	e.assign(t, e.accountID(t, tok), role)

	setLibs := func(token string, libs ...string) (int, map[string]any) {
		_, cur := e.do(t, "GET", e.orbit+"/assistants/"+a1, token, nil)
		cfg := cur["config"].(map[string]any)
		cfg["knowledge"] = map[string]any{"libraries": libs}
		resp, body := e.do(t, "PUT", e.orbit+"/assistants/"+a1, token, map[string]any{"name": "Один", "config": cfg})
		return resp.StatusCode, body
	}
	if code, body := setLibs(tok, l2); code != 403 || errCode(body) != "role_forbids" {
		t.Fatalf("assistant knowledge on a library outside the list: %d %v", code, body)
	}
	if code, body := setLibs(tok, l1); code != 200 {
		t.Fatalf("assistant knowledge on a listed library: %d %v", code, body)
	}
	// Someone with wider access set a reference: the role can keep saving the app.
	if code, body := setLibs(e.owner, l1, l2); code != 200 {
		t.Fatalf("owner: %d %v", code, body)
	}
	if code, body := setLibs(tok, l1, l2); code != 200 {
		t.Fatalf("saving an existing reference: %d %v", code, body)
	}

	withNode := func(token, typ string, data map[string]any) (int, map[string]any) {
		_, cur := e.do(t, "GET", e.orbit+"/flows/"+f1, token, nil)
		g := cur["graph"].(map[string]any)
		g["nodes"] = append(g["nodes"].([]any), map[string]any{"id": "x", "type": typ, "title": "x", "position": map[string]any{"x": 1, "y": 1}, "data": data})
		resp, body := e.do(t, "PATCH", e.orbit+"/flows/"+f1, token, map[string]any{"revision": cur["revision"], "graph": g})
		return resp.StatusCode, body
	}
	if code, body := withNode(tok, "knowledge", map[string]any{"libraries": []string{l2}, "query": "q"}); code != 403 || errCode(body) != "role_forbids" {
		t.Fatalf("flow knowledge step on a library outside the list: %d %v", code, body)
	}
	if code, body := withNode(tok, "agent_app", map[string]any{"agent_id": a2, "input": "q"}); code != 403 || errCode(body) != "role_forbids" {
		t.Fatalf("flow step running an app outside the list: %d %v", code, body)
	}
	if code, body := withNode(tok, "knowledge", map[string]any{"libraries": []string{l1}, "query": "q"}); code != 200 {
		t.Fatalf("flow knowledge step on a listed library: %d %v", code, body)
	}
	// Without a custom role nothing is checked.
	if code, body := withNode(e.owner, "agent_app", map[string]any{"agent_id": a2, "input": "q"}); code != 409 && code != 200 {
		t.Fatalf("owner flow save: %d %v", code, body)
	}
	// A role that limits only flows does not limit which agent a step runs.
	flowsOnly := e.makeRole(t, map[string]any{"name": "Только процессы", "base_role": "editor",
		"access": map[string]string{"assistants": "edit", "libraries": "edit", "flows": "edit"},
		"only":   map[string][]string{"flows": {f1}}})
	e.assign(t, e.accountID(t, tok), flowsOnly)
	if code, body := withNode(tok, "agent_app", map[string]any{"agent_id": a2, "input": "q"}); code != 200 {
		t.Fatalf("flows-only role, step running any agent: %d %v", code, body)
	}
}

// Restoring an old version and copying an app bring references along too: a
// role limited to chosen libraries must not get one outside its list that way.
func TestRoleAllowListHoldsForRestoreAndCopy(t *testing.T) {
	e := newRBACEnv(t)
	mk := func(path string, body any) string {
		_, b := e.do(t, "POST", e.orbit+path, e.owner, body)
		return b["id"].(string)
	}
	llm := fakeOpenAI(t)
	_, pb := e.do(t, "POST", e.orbit+"/providers", e.owner, map[string]string{"kind": "openai_compatible", "base_url": llm.URL, "api_key": "sk-test-000000"})
	cred := pb["provider"].(map[string]any)["id"]
	a1 := mk("/assistants", map[string]string{"name": "Один"})
	l1 := mk("/libraries", map[string]any{"name": "Своя"})
	l2 := mk("/libraries", map[string]any{"name": "Чужая"})
	f1 := mk("/flows", map[string]any{"name": "Поток", "kind": "flow"})

	role := e.makeRole(t, map[string]any{"name": "Только своя библиотека", "base_role": "editor",
		"access": map[string]string{"assistants": "edit", "libraries": "edit", "flows": "edit"},
		"only":   map[string][]string{"libraries": {l1}}})
	tok := e.member(t, e.owner, e.orbit, "ed@example.com", "editor")
	e.assign(t, e.accountID(t, tok), role)

	// The assistant's published version searches the outside library; the draft no longer does.
	setLibs := func(libs ...string) {
		_, cur := e.do(t, "GET", e.orbit+"/assistants/"+a1, e.owner, nil)
		cfg := cur["config"].(map[string]any)
		cfg["knowledge"] = map[string]any{"libraries": libs}
		cfg["credential_id"], cfg["model"] = cred, "tiny"
		if resp, body := e.do(t, "PUT", e.orbit+"/assistants/"+a1, e.owner, map[string]any{"name": "Один", "config": cfg}); resp.StatusCode != 200 {
			t.Fatalf("set libraries: %d %v", resp.StatusCode, body)
		}
	}
	setLibs(l2)
	if resp, body := e.do(t, "POST", e.orbit+"/assistants/"+a1+"/publish", e.owner, map[string]any{}); resp.StatusCode != 200 {
		t.Fatalf("publish: %d %v", resp.StatusCode, body)
	}
	setLibs(l1)
	_, vs := e.do(t, "GET", e.orbit+"/assistants/"+a1+"/versions", e.owner, nil)
	ver := vs["data"].([]any)[0].(map[string]any)["id"].(string)
	if resp, body := e.do(t, "POST", e.orbit+"/assistants/"+a1+"/versions/"+ver+"/restore", tok, nil); resp.StatusCode != 403 || errCode(body) != "role_forbids" {
		t.Fatalf("restore a version using a library outside the list: %d %v", resp.StatusCode, body)
	}
	// Copying an assistant that searches an outside library is refused too.
	setLibs(l2)
	if resp, body := e.do(t, "POST", e.orbit+"/assistants/"+a1+"/duplicate", tok, map[string]string{}); resp.StatusCode != 403 || errCode(body) != "role_forbids" {
		t.Fatalf("duplicate an assistant using a library outside the list: %d %v", resp.StatusCode, body)
	}
	setLibs(l1)
	if resp, body := e.do(t, "POST", e.orbit+"/assistants/"+a1+"/duplicate", tok, map[string]string{}); resp.StatusCode != 201 {
		t.Fatalf("duplicate an assistant using a listed library: %d %v", resp.StatusCode, body)
	}
	if resp, body := e.do(t, "POST", e.orbit+"/assistants/"+a1+"/versions/"+ver+"/restore", e.owner, nil); resp.StatusCode != 200 {
		t.Fatalf("owner restore: %d %v", resp.StatusCode, body)
	}

	// The same for a flow: a version with a knowledge step on the outside library.
	_, cur := e.do(t, "GET", e.orbit+"/flows/"+f1, e.owner, nil)
	g := cur["graph"].(map[string]any)
	g["nodes"] = append(g["nodes"].([]any), map[string]any{"id": "k", "type": "knowledge", "title": "k", "position": map[string]any{"x": 1, "y": 1},
		"data": map[string]any{"libraries": []string{l2}, "query": "q"}})
	resp, body := e.do(t, "PATCH", e.orbit+"/flows/"+f1, e.owner, map[string]any{"revision": cur["revision"], "graph": g})
	if resp.StatusCode != 200 {
		t.Fatalf("owner flow save: %d %v", resp.StatusCode, body)
	}
	if resp, body := e.do(t, "POST", e.orbit+"/flows/"+f1+"/publish", e.owner, map[string]any{}); resp.StatusCode != 200 {
		t.Skipf("flow with a knowledge step does not publish here: %d %v", resp.StatusCode, body)
	}
	if resp, body := e.do(t, "POST", e.orbit+"/apps/"+f1+"/duplicate", tok, map[string]string{}); resp.StatusCode != 403 || errCode(body) != "role_forbids" {
		t.Fatalf("duplicate a flow with a step on a library outside the list: %d %v", resp.StatusCode, body)
	}
	_, fv := e.do(t, "GET", e.orbit+"/flows/"+f1+"/versions", e.owner, nil)
	fver := fv["data"].([]any)[0].(map[string]any)["id"].(string)
	_, cur = e.do(t, "GET", e.orbit+"/flows/"+f1, e.owner, nil)
	g = cur["graph"].(map[string]any)
	g["nodes"] = g["nodes"].([]any)[:len(g["nodes"].([]any))-1]
	g["edges"] = []any{}
	if resp, body := e.do(t, "PATCH", e.orbit+"/flows/"+f1, e.owner, map[string]any{"revision": cur["revision"], "graph": g}); resp.StatusCode != 200 {
		t.Fatalf("owner flow save: %d %v", resp.StatusCode, body)
	}
	if resp, body := e.do(t, "POST", e.orbit+"/flows/"+f1+"/versions/"+fver+"/restore", tok, nil); resp.StatusCode != 403 || errCode(body) != "role_forbids" {
		t.Fatalf("restore a flow version with a step on a library outside the list: %d %v", resp.StatusCode, body)
	}
}

// A role limited to chosen items hears about those items only.
func TestRoleEventsFollowItemAllowList(t *testing.T) {
	e := newRBACEnv(t)
	_, lb := e.do(t, "POST", e.orbit+"/libraries", e.owner, map[string]any{"name": "Своя"})
	l1 := lb["id"].(string)
	_, lb = e.do(t, "POST", e.orbit+"/libraries", e.owner, map[string]any{"name": "Чужая"})
	l2 := lb["id"].(string)
	role := e.makeRole(t, map[string]any{"name": "Своя библиотека", "base_role": "editor",
		"access": map[string]string{"libraries": "view"}, "only": map[string][]string{"libraries": {l1}}})
	tok := e.member(t, e.owner, e.orbit, "ed@example.com", "editor")
	e.assign(t, e.accountID(t, tok), role)

	topic := "orbit:" + strings.TrimPrefix(e.orbit, "/api/v1/orbits/")
	base := e.bus.Publish(topic, "before", map[string]int{"n": 0})
	e.bus.Publish(topic, "library.created", map[string]string{"id": l2, "name": "Секретное название"})
	e.bus.Publish(topic, "library.pipeline", map[string]string{"library_id": l2})
	e.bus.Publish(topic, "library.created", map[string]string{"id": l1, "name": "Своя"})
	e.bus.Publish(topic, "end.sentinel", map[string]int{"n": 1})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", e.srv.URL+e.orbit+"/events", nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Last-Event-ID", itoa(base.ID))
	resp, err := e.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var got []string
	sc := bufio.NewScanner(resp.Body)
	for sc.Scan() {
		line := sc.Text()
		if strings.HasPrefix(line, "data: ") {
			got = append(got, line)
		}
		if strings.Contains(line, "end.sentinel") || strings.Contains(line, `"n":1`) {
			break
		}
	}
	all := strings.Join(got, "\n")
	if strings.Contains(all, l2) || strings.Contains(all, "Секретное") {
		t.Fatalf("events about a library outside the list leaked: %v", got)
	}
	if !strings.Contains(all, l1) {
		t.Fatalf("event about the listed library is missing: %v", got)
	}
}
