package httpapi

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
)

func (e *rbacEnv) mkTag(t *testing.T, token, name string) string {
	t.Helper()
	resp, b := e.do(t, "POST", e.orbit+"/tags", token, map[string]string{"name": name})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create tag %q: %d %v", name, resp.StatusCode, b)
	}
	return b["id"].(string)
}

func (e *rbacEnv) tagIDs(t *testing.T, path string) []string {
	t.Helper()
	_, b := e.do(t, "GET", e.orbit+path, e.owner, nil)
	return idList(b["tag_ids"])
}

func idList(v any) []string {
	out := []string{}
	for _, x := range v.([]any) {
		out = append(out, x.(string))
	}
	return out
}

func (e *rbacEnv) count(t *testing.T, q string, args ...any) int {
	t.Helper()
	var n int
	if err := e.db.R.QueryRow(q, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestTagsCRUDAndLimits(t *testing.T) {
	e := newRBACEnv(t)
	base := e.orbit + "/tags"

	id := e.mkTag(t, e.owner, "Support")
	// Unique per orbit, whatever the case.
	for _, n := range []string{"support", "SUPPORT"} {
		resp, b := e.do(t, "POST", base, e.owner, map[string]string{"name": n})
		if resp.StatusCode != http.StatusConflict || errCode(b) != "tag_name_taken" {
			t.Fatalf("duplicate %q: %d %v", n, resp.StatusCode, b)
		}
	}
	// Name length and colour.
	if resp, _ := e.do(t, "POST", base, e.owner, map[string]string{"name": "  "}); resp.StatusCode != 422 {
		t.Fatalf("empty name: %d", resp.StatusCode)
	}
	if resp, _ := e.do(t, "POST", base, e.owner, map[string]string{"name": strings.Repeat("я", 33)}); resp.StatusCode != 422 {
		t.Fatalf("33 chars: %d", resp.StatusCode)
	}
	if resp, _ := e.do(t, "POST", base, e.owner, map[string]string{"name": strings.Repeat("я", 32), "color": "blue"}); resp.StatusCode != 201 {
		t.Fatalf("32 chars: %d", resp.StatusCode)
	}
	if resp, _ := e.do(t, "POST", base, e.owner, map[string]string{"name": "x", "color": "magenta"}); resp.StatusCode != 422 {
		t.Fatalf("bad colour: %d", resp.StatusCode)
	}

	// Rename and recolour; a rename onto another tag is refused.
	other := e.mkTag(t, e.owner, "Sales")
	resp, b := e.do(t, "PATCH", base+"/"+id, e.owner, map[string]string{"name": "Helpdesk", "color": "green"})
	if resp.StatusCode != 200 || b["name"] != "Helpdesk" || b["color"] != "green" {
		t.Fatalf("patch: %d %v", resp.StatusCode, b)
	}
	if resp, b := e.do(t, "PATCH", base+"/"+id, e.owner, map[string]string{"name": "sales"}); resp.StatusCode != 409 || errCode(b) != "tag_name_taken" {
		t.Fatalf("rename clash: %d %v", resp.StatusCode, b)
	}
	// Only a case change of its own name is fine.
	if resp, _ := e.do(t, "PATCH", base+"/"+other, e.owner, map[string]string{"name": "SALES"}); resp.StatusCode != 200 {
		t.Fatalf("own case change: %d", resp.StatusCode)
	}

	_, list := e.do(t, "GET", base, e.owner, nil)
	if len(list["data"].([]any)) != 3 || len(list["colors"].([]any)) == 0 {
		t.Fatalf("list: %v", list)
	}

	// 100 tags at most.
	for i := 3; i < 100; i++ {
		e.mkTag(t, e.owner, fmt.Sprintf("t%03d", i))
	}
	if resp, b := e.do(t, "POST", base, e.owner, map[string]string{"name": "one too many"}); resp.StatusCode != 409 || errCode(b) != "too_many_tags" {
		t.Fatalf("101st: %d %v", resp.StatusCode, b)
	}
	// Another orbit has its own names and its own count.
	_, o2 := e.do(t, "POST", "/api/v1/orbits", e.owner, map[string]string{"name": "Second"})
	if resp, _ := e.do(t, "POST", "/api/v1/orbits/"+o2["id"].(string)+"/tags", e.owner, map[string]string{"name": "Helpdesk"}); resp.StatusCode != 201 {
		t.Fatalf("same name in another orbit: %d", resp.StatusCode)
	}

	if resp, _ := e.do(t, "DELETE", base+"/"+id, e.owner, nil); resp.StatusCode != 204 {
		t.Fatalf("delete: %d", resp.StatusCode)
	}
	if resp, _ := e.do(t, "DELETE", base+"/"+id, e.owner, nil); resp.StatusCode != 404 {
		t.Fatalf("delete again: %d", resp.StatusCode)
	}
}

func TestAppTagsListsAndCascades(t *testing.T) {
	e := newRBACEnv(t)
	_, a := e.do(t, "POST", e.orbit+"/assistants", e.owner, map[string]string{"name": "Chat"})
	asst := a["id"].(string)
	fl := e.newFlow(t, "chat")
	me := e.accountID(t, e.owner)

	// Author is recorded for both kinds.
	if a["created_by"] != me {
		t.Fatalf("assistant created_by = %v, want %v", a["created_by"], me)
	}
	_, f := e.do(t, "GET", e.orbit+"/flows/"+fl, e.owner, nil)
	if f["created_by"] != me {
		t.Fatalf("flow created_by = %v", f["created_by"])
	}

	t1, t2, t3 := e.mkTag(t, e.owner, "alpha"), e.mkTag(t, e.owner, "beta"), e.mkTag(t, e.owner, "gamma")

	// Before any tagging the field is an empty list, not null.
	_, lst := e.do(t, "GET", e.orbit+"/assistants", e.owner, nil)
	if got := lst["data"].([]any)[0].(map[string]any)["tag_ids"]; got == nil || len(got.([]any)) != 0 {
		t.Fatalf("tag_ids before = %v", got)
	}

	// Set (replaces), duplicates in the request collapse.
	resp, b := e.do(t, "PUT", e.orbit+"/assistants/"+asst+"/tags", e.owner, map[string]any{"tag_ids": []string{t1, t2, t1}})
	if resp.StatusCode != 200 || len(idList(b["tag_ids"])) != 2 {
		t.Fatalf("set: %d %v", resp.StatusCode, b)
	}
	if resp, _ := e.do(t, "PUT", e.orbit+"/flows/"+fl+"/tags", e.owner, map[string]any{"tag_ids": []string{t2, t3}}); resp.StatusCode != 200 {
		t.Fatalf("set flow: %d", resp.StatusCode)
	}

	// List and single responses carry the ids.
	_, lst = e.do(t, "GET", e.orbit+"/assistants", e.owner, nil)
	if got := idList(lst["data"].([]any)[0].(map[string]any)["tag_ids"]); len(got) != 2 {
		t.Fatalf("assistant list tag_ids = %v", got)
	}
	if got := e.tagIDs(t, "/assistants/"+asst); len(got) != 2 {
		t.Fatalf("assistant get tag_ids = %v", got)
	}
	_, lst = e.do(t, "GET", e.orbit+"/flows", e.owner, nil)
	if got := idList(lst["data"].([]any)[0].(map[string]any)["tag_ids"]); len(got) != 2 {
		t.Fatalf("flow list tag_ids = %v", got)
	}
	_, tl := e.do(t, "GET", e.orbit+"/tags", e.owner, nil)
	for _, x := range tl["data"].([]any) {
		m := x.(map[string]any)
		if m["id"] == t2 && m["apps"] != float64(2) {
			t.Fatalf("usage of shared tag = %v", m["apps"])
		}
	}

	// Agents and text generators come through the same lists.
	if resp, _ := e.do(t, "GET", e.orbit+"/agents", e.owner, nil); resp.StatusCode != 200 {
		t.Fatalf("agents list: %d", resp.StatusCode)
	}

	// Refused: unknown tag, a tag of another orbit, more than ten, a missing app.
	_, o2 := e.do(t, "POST", "/api/v1/orbits", e.owner, map[string]string{"name": "Second"})
	o2base := "/api/v1/orbits/" + o2["id"].(string)
	_, foreign := e.do(t, "POST", o2base+"/tags", e.owner, map[string]string{"name": "foreign"})
	for _, bad := range []string{"nope", foreign["id"].(string)} {
		if resp, _ := e.do(t, "PUT", e.orbit+"/assistants/"+asst+"/tags", e.owner, map[string]any{"tag_ids": []string{bad}}); resp.StatusCode != 422 {
			t.Fatalf("bad tag %q: %d", bad, resp.StatusCode)
		}
	}
	many := []string{}
	for i := 0; i < 11; i++ {
		many = append(many, e.mkTag(t, e.owner, fmt.Sprintf("m%02d", i)))
	}
	if resp, _ := e.do(t, "PUT", e.orbit+"/assistants/"+asst+"/tags", e.owner, map[string]any{"tag_ids": many}); resp.StatusCode != 422 {
		t.Fatalf("11 tags: %d", resp.StatusCode)
	}
	if resp, _ := e.do(t, "PUT", e.orbit+"/assistants/"+asst+"/tags", e.owner, map[string]any{"tag_ids": many[:10]}); resp.StatusCode != 200 {
		t.Fatalf("10 tags: %d", resp.StatusCode)
	}
	if resp, _ := e.do(t, "PUT", e.orbit+"/assistants/missing/tags", e.owner, map[string]any{"tag_ids": []string{}}); resp.StatusCode != 404 {
		t.Fatalf("missing app: %d", resp.StatusCode)
	}
	// The failed calls changed nothing.
	if got := e.tagIDs(t, "/assistants/"+asst); len(got) != 10 {
		t.Fatalf("after failures: %v", got)
	}

	// Deleting a tag removes it from its apps.
	e.do(t, "PUT", e.orbit+"/assistants/"+asst+"/tags", e.owner, map[string]any{"tag_ids": []string{t1, t2}})
	if resp, _ := e.do(t, "DELETE", e.orbit+"/tags/"+t2, e.owner, nil); resp.StatusCode != 204 {
		t.Fatalf("delete tag: %d", resp.StatusCode)
	}
	if got := e.tagIDs(t, "/assistants/"+asst); len(got) != 1 || got[0] != t1 {
		t.Fatalf("assistant after tag delete: %v", got)
	}
	if got := e.tagIDs(t, "/flows/"+fl); len(got) != 1 || got[0] != t3 {
		t.Fatalf("flow after tag delete: %v", got)
	}

	// Deleting an app removes its links but not the tag.
	if resp, _ := e.do(t, "DELETE", e.orbit+"/assistants/"+asst, e.owner, nil); resp.StatusCode != 204 {
		t.Fatalf("delete assistant: %d", resp.StatusCode)
	}
	if n := e.count(t, `SELECT COUNT(*) FROM assistant_tags WHERE assistant_id = ?`, asst); n != 0 {
		t.Fatalf("%d assistant links left", n)
	}
	if resp, _ := e.do(t, "DELETE", e.orbit+"/flows/"+fl, e.owner, nil); resp.StatusCode != 204 {
		t.Fatalf("delete flow: %d", resp.StatusCode)
	}
	if n := e.count(t, `SELECT COUNT(*) FROM flow_tags WHERE flow_id = ?`, fl); n != 0 {
		t.Fatalf("%d flow links left", n)
	}
	if n := e.count(t, `SELECT COUNT(*) FROM app_tags WHERE id = ?`, t1); n != 1 {
		t.Fatalf("tag vanished with its app")
	}

	// Deleting the orbit takes tags and links with it.
	_, oa := e.do(t, "POST", o2base+"/assistants", e.owner, map[string]string{"name": "X"})
	e.do(t, "PUT", o2base+"/assistants/"+oa["id"].(string)+"/tags", e.owner, map[string]any{"tag_ids": []string{foreign["id"].(string)}})
	oid := o2["id"].(string)
	if n := e.count(t, `SELECT COUNT(*) FROM assistant_tags l JOIN app_tags t ON t.id = l.tag_id WHERE t.orbit_id = ?`, oid); n != 1 {
		t.Fatalf("setup: %d links", n)
	}
	if resp, b := e.do(t, "DELETE", o2base, e.owner, map[string]string{"confirm": "Second"}); resp.StatusCode != 204 {
		t.Fatalf("delete orbit: %d %v", resp.StatusCode, b)
	}
	if n := e.count(t, `SELECT COUNT(*) FROM app_tags WHERE orbit_id = ?`, oid); n != 0 {
		t.Fatalf("%d tags left after orbit delete", n)
	}
	if n := e.count(t, `SELECT COUNT(*) FROM assistant_tags WHERE assistant_id = ?`, oa["id"]); n != 0 {
		t.Fatalf("%d links left after orbit delete", n)
	}
}

func TestTagPermissions(t *testing.T) {
	e := newRBACEnv(t)
	viewer := e.member(t, e.owner, e.orbit, "vi@example.com", "viewer")
	editor := e.member(t, e.owner, e.orbit, "ed@example.com", "editor")
	_, a := e.do(t, "POST", e.orbit+"/assistants", e.owner, map[string]string{"name": "Chat"})
	asst := a["id"].(string)

	// A viewer reads, nothing more.
	if resp, _ := e.do(t, "GET", e.orbit+"/tags", viewer, nil); resp.StatusCode != 200 {
		t.Fatalf("viewer list: %d", resp.StatusCode)
	}
	if resp, _ := e.do(t, "POST", e.orbit+"/tags", viewer, map[string]string{"name": "v"}); resp.StatusCode != 403 {
		t.Fatalf("viewer create: %d", resp.StatusCode)
	}

	// An editor makes tags and tags apps, but cannot rename or delete.
	id := e.mkTag(t, editor, "mine")
	if resp, _ := e.do(t, "PUT", e.orbit+"/assistants/"+asst+"/tags", editor, map[string]any{"tag_ids": []string{id}}); resp.StatusCode != 200 {
		t.Fatalf("editor set: %d", resp.StatusCode)
	}
	if resp, _ := e.do(t, "PUT", e.orbit+"/assistants/"+asst+"/tags", viewer, map[string]any{"tag_ids": []string{}}); resp.StatusCode != 403 {
		t.Fatalf("viewer set: %d", resp.StatusCode)
	}
	if resp, _ := e.do(t, "PATCH", e.orbit+"/tags/"+id, editor, map[string]string{"name": "renamed"}); resp.StatusCode != 403 {
		t.Fatalf("editor rename: %d", resp.StatusCode)
	}
	if resp, _ := e.do(t, "DELETE", e.orbit+"/tags/"+id, editor, nil); resp.StatusCode != 403 {
		t.Fatalf("editor delete: %d", resp.StatusCode)
	}
	// An admin can.
	if resp, _ := e.do(t, "PATCH", e.orbit+"/members/"+e.accountID(t, editor), e.owner, map[string]string{"role": "admin"}); resp.StatusCode != 200 && resp.StatusCode != 204 {
		t.Fatalf("promote: %d", resp.StatusCode)
	}
	if resp, _ := e.do(t, "PATCH", e.orbit+"/tags/"+id, editor, map[string]string{"name": "renamed"}); resp.StatusCode != 200 {
		t.Fatalf("admin rename: %d", resp.StatusCode)
	}
	if resp, _ := e.do(t, "DELETE", e.orbit+"/tags/"+id, editor, nil); resp.StatusCode != 204 {
		t.Fatalf("admin delete: %d", resp.StatusCode)
	}
}

func TestTagsCustomRoles(t *testing.T) {
	e := newRBACEnv(t)
	launchOnly := e.makeRole(t, map[string]any{"name": "Launch", "base_role": "editor", "access": map[string]string{"launch": "view"}})
	flowsView := e.makeRole(t, map[string]any{"name": "FlowsView", "base_role": "editor", "access": map[string]string{"flows": "view"}})
	lo := e.member(t, e.owner, e.orbit, "lo@example.com", "editor")
	fv := e.member(t, e.owner, e.orbit, "fv@example.com", "editor")
	e.assign(t, e.accountID(t, lo), launchOnly)
	e.assign(t, e.accountID(t, fv), flowsView)
	e.run(t, "launch-only", lo, []call{
		{"GET", "/tags", nil, true},
		{"POST", "/tags", map[string]string{"name": "a"}, true},
	})
	e.run(t, "flows-view", fv, []call{
		{"GET", "/tags", nil, false},
		{"POST", "/tags", map[string]string{"name": "a"}, true}, // view only: cannot change
		{"PUT", "/assistants/x/tags", map[string]any{"tag_ids": []string{}}, true},
	})
}

func TestTagsBlueprintAndDuplicate(t *testing.T) {
	e := newRBACEnv(t)
	_, a := e.do(t, "POST", e.orbit+"/assistants", e.owner, map[string]string{"name": "Chat"})
	asst := a["id"].(string)
	fl := e.newFlow(t, "flow")
	ta, tb := e.mkTag(t, e.owner, "Support"), e.mkTag(t, e.owner, "Internal")
	e.do(t, "PUT", e.orbit+"/assistants/"+asst+"/tags", e.owner, map[string]any{"tag_ids": []string{ta, tb}})
	e.do(t, "PUT", e.orbit+"/flows/"+fl+"/tags", e.owner, map[string]any{"tag_ids": []string{tb}})

	// The export names the tags.
	req, _ := http.NewRequest("GET", e.srv.URL+e.orbit+"/apps/"+asst+"/blueprint", nil)
	req.Header.Set("Authorization", "Bearer "+e.owner)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var sb strings.Builder
	buf := make([]byte, 4096)
	for {
		n, err := resp.Body.Read(buf)
		sb.Write(buf[:n])
		if err != nil {
			break
		}
	}
	resp.Body.Close()
	file := sb.String()
	if !strings.Contains(file, "tags:") || !strings.Contains(file, "- Internal") || !strings.Contains(file, "- Support") {
		t.Fatalf("blueprint has no tags:\n%s", file)
	}

	// Import into the same orbit reuses the tags by name (any case).
	file = strings.Replace(file, "- Support", "- SUPPORT", 1)
	resp2, b := e.do(t, "POST", e.orbit+"/blueprints", e.owner, map[string]string{"blueprint": file})
	if resp2.StatusCode != 201 {
		t.Fatalf("import: %d %v", resp2.StatusCode, b)
	}
	got := e.tagIDs(t, "/assistants/"+b["id"].(string))
	if len(got) != 2 {
		t.Fatalf("imported tags = %v", got)
	}
	_, tl := e.do(t, "GET", e.orbit+"/tags", e.owner, nil)
	if len(tl["data"].([]any)) != 2 {
		t.Fatalf("import made duplicate tags: %v", tl["data"])
	}

	// Import into another orbit makes the tags there.
	_, o2 := e.do(t, "POST", "/api/v1/orbits", e.owner, map[string]string{"name": "Second"})
	o2base := "/api/v1/orbits/" + o2["id"].(string)
	resp2, b = e.do(t, "POST", o2base+"/blueprints", e.owner, map[string]string{"blueprint": file})
	if resp2.StatusCode != 201 {
		t.Fatalf("import elsewhere: %d %v", resp2.StatusCode, b)
	}
	_, tl = e.do(t, "GET", o2base+"/tags", e.owner, nil)
	names := map[string]bool{}
	for _, x := range tl["data"].([]any) {
		names[x.(map[string]any)["name"].(string)] = true
	}
	if !names["SUPPORT"] || !names["Internal"] || len(names) != 2 {
		t.Fatalf("tags made on import: %v", names)
	}

	// Duplicating copies the tags: an assistant and a flow.
	resp2, b = e.do(t, "POST", e.orbit+"/apps/"+asst+"/duplicate", e.owner, nil)
	if resp2.StatusCode != 201 || b["name"] != "Chat (copy)" || b["id"] == asst {
		t.Fatalf("duplicate: %d %v", resp2.StatusCode, b)
	}
	if got := e.tagIDs(t, "/assistants/"+b["id"].(string)); len(got) != 2 {
		t.Fatalf("copy tags = %v", got)
	}
	resp2, b = e.do(t, "POST", e.orbit+"/apps/"+fl+"/duplicate", e.owner, nil)
	if resp2.StatusCode != 201 {
		t.Fatalf("duplicate flow: %d %v", resp2.StatusCode, b)
	}
	if got := e.tagIDs(t, "/flows/"+b["id"].(string)); len(got) != 1 || got[0] != tb {
		t.Fatalf("flow copy tags = %v", got)
	}

	// An agent copied from the Studio list stays an agent and keeps its tags.
	_, ag := e.do(t, "POST", e.orbit+"/agents", e.owner, map[string]string{"name": "Scout", "role": "Researcher"})
	agent := ag["id"].(string)
	e.do(t, "PUT", e.orbit+"/assistants/"+agent+"/tags", e.owner, map[string]any{"tag_ids": []string{ta}})
	resp2, b = e.do(t, "POST", e.orbit+"/apps/"+agent+"/duplicate", e.owner, nil)
	if resp2.StatusCode != 201 {
		t.Fatalf("duplicate agent: %d %v", resp2.StatusCode, b)
	}
	copyID := b["id"].(string)
	_, full := e.do(t, "GET", e.orbit+"/assistants/"+copyID, e.owner, nil)
	if cfg, _ := full["config"].(map[string]any); cfg["kind"] != "agent" {
		t.Fatalf("agent copy lost its kind: %v", full["config"])
	}
	if ids := e.tagIDs(t, "/assistants/"+copyID); len(ids) != 1 || ids[0] != ta {
		t.Fatalf("agent copy tags = %v", ids)
	}
}
