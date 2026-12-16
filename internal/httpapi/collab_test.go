package httpapi

import (
	"bufio"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"mercury/internal/flow"
)

type collabEvent struct{ typ, data string }

// openCollab connects to the room's stream and returns its events on a channel.
func openCollab(t *testing.T, e *env, path, token string, rev any) (<-chan collabEvent, func()) {
	t.Helper()
	req, _ := http.NewRequest("GET", e.srv.URL+path+"/collab?rev="+toS(rev), nil)
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := e.client.Do(req)
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("collab stream: %v %v", err, resp)
	}
	ch := make(chan collabEvent, 64)
	go func() {
		defer close(ch)
		var ev string
		sc := bufio.NewScanner(resp.Body)
		sc.Buffer(make([]byte, 1<<20), 8<<20)
		for sc.Scan() {
			line := sc.Text()
			if strings.HasPrefix(line, "event: ") {
				ev = line[7:]
			} else if strings.HasPrefix(line, "data: ") {
				ch <- collabEvent{ev, line[6:]}
			}
		}
	}()
	return ch, func() { resp.Body.Close() }
}

func toS(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func waitEvent(t *testing.T, ch <-chan collabEvent, typ string) map[string]any {
	t.Helper()
	for {
		select {
		case ev, ok := <-ch:
			if !ok {
				t.Fatalf("stream closed before %q", typ)
			}
			if ev.typ == typ {
				var m map[string]any
				_ = json.Unmarshal([]byte(ev.data), &m)
				return m
			}
		case <-time.After(3 * time.Second):
			t.Fatalf("no %q event", typ)
		}
	}
}

func TestCollabOverHTTP(t *testing.T) {
	e := newEnv(t, func(d *Deps) {
		d.Flows = flow.New(d.DB, d.Identity, nil, flow.Options{Log: d.Log, OutputsDir: t.TempDir()})
	})
	_, a := e.do(t, "POST", "/api/v1/auth/register", "", map[string]string{"email": "ann@example.com", "password": "correct horse", "name": "Ann"})
	ann := a["access_token"].(string)
	_, list := e.do(t, "GET", "/api/v1/orbits", ann, nil)
	orbit := "/api/v1/orbits/" + list["data"].([]any)[0].(map[string]any)["id"].(string)
	viewer := e.member(t, ann, orbit, "vi@example.com", "viewer")
	_, f := e.do(t, "POST", orbit+"/flows", ann, map[string]string{"name": "Shared", "kind": "flow"})
	path := orbit + "/flows/" + f["id"].(string)
	rev := f["revision"]

	post := func(tok string, body map[string]any) (*http.Response, map[string]any) {
		return e.do(t, "POST", path+"/collab", tok, body)
	}
	b64 := func(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }

	annEv, closeAnn := openCollab(t, e, path, ann, rev)
	defer closeAnn()
	h1 := waitEvent(t, annEv, "hello")
	annSession := h1["session"].(string)
	if h1["seed"] != true {
		t.Fatalf("first editor should seed: %v", h1)
	}
	viEv, closeVi := openCollab(t, e, path, viewer, rev)
	defer closeVi()
	h2 := waitEvent(t, viEv, "hello")
	viSession := h2["session"].(string)
	if h2["seed"] != false || len(h2["peers"].([]any)) != 2 {
		t.Fatalf("viewer hello: %v", h2)
	}
	waitEvent(t, annEv, "join") // the viewer's arrival (ann's own comes first, so wait twice)
	waitEvent(t, annEv, "join")

	if resp, body := post(ann, map[string]any{"session": annSession, "kind": "update", "data": b64("seed"), "seed": true}); resp.StatusCode != 200 {
		t.Fatalf("seed: %d %v", resp.StatusCode, body)
	}
	got := waitEvent(t, viEv, "update")
	if raw, _ := base64.StdEncoding.DecodeString(got["data"].(string)); string(raw) != "seed" || got["session"] != annSession {
		t.Fatalf("relayed %v", got)
	}

	// A viewer follows along but cannot write; presence is fine.
	if resp, _ := post(viewer, map[string]any{"session": viSession, "kind": "update", "data": b64("x")}); resp.StatusCode != 403 {
		t.Fatalf("viewer update: %d", resp.StatusCode)
	}
	if resp, _ := post(viewer, map[string]any{"session": viSession, "kind": "aware", "aware": map[string]any{"cursor": map[string]int{"x": 3, "y": 4}}}); resp.StatusCode != 204 {
		t.Fatalf("viewer presence: %d", resp.StatusCode)
	}
	if aw := waitEvent(t, annEv, "aware"); aw["session"] != viSession {
		t.Fatalf("presence %v", aw)
	}
	// Someone else's session id does not work for another account.
	if resp, _ := post(viewer, map[string]any{"session": annSession, "kind": "aware", "aware": map[string]any{}}); resp.StatusCode != 410 {
		t.Fatalf("foreign session: %d", resp.StatusCode)
	}
	// Size cap: 256 KB.
	if resp, body := post(ann, map[string]any{"session": annSession, "kind": "update", "data": base64.StdEncoding.EncodeToString(make([]byte, 256<<10+1))}); resp.StatusCode != 413 {
		t.Fatalf("big update: %d %v", resp.StatusCode, body)
	}
	// Strangers get nothing.
	if resp, _ := e.do(t, "GET", path+"/collab", "", nil); resp.StatusCode != 401 {
		t.Fatalf("anonymous: %d", resp.StatusCode)
	}
	_, o := e.do(t, "POST", "/api/v1/auth/register", "", map[string]string{"email": "out@example.com", "password": "correct horse", "name": "Out"})
	if resp, _ := e.do(t, "GET", path+"/collab", o["access_token"].(string), nil); resp.StatusCode != 403 && resp.StatusCode != 404 {
		t.Fatalf("outsider: %d", resp.StatusCode)
	}

	// A save from the room's own session moves the room on; anyone else's is "external".
	if resp, body := e.do(t, "PATCH", path, ann, map[string]any{"name": "Shared 2", "revision": rev}, collabHeader, annSession); resp.StatusCode != 200 {
		t.Fatalf("save: %d %v", resp.StatusCode, body)
	}
	if sv := waitEvent(t, viEv, "saved"); sv["session"] != annSession {
		t.Fatalf("saved %v", sv)
	}
	_, cur := e.do(t, "GET", path, ann, nil)
	if resp, _ := e.do(t, "PATCH", path, ann, map[string]any{"name": "Shared 3", "revision": cur["revision"]}); resp.StatusCode != 200 {
		t.Fatalf("api save: %d", resp.StatusCode)
	}
	waitEvent(t, viEv, "external")
}
