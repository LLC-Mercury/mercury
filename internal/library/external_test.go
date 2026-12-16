package library

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"mercury/internal/identity"
	"mercury/internal/library/meta"
)

// extServer is an external knowledge API: it records what it was asked and
// answers with whatever the test sets.
type extServer struct {
	srv   *httptest.Server
	mu    sync.Mutex
	last  map[string]any
	auth  string
	calls int
	// reply is the JSON body; status the HTTP status; delay holds the answer back.
	reply  string
	status int
	delay  time.Duration
}

func newExtServer(t *testing.T) *extServer {
	x := &extServer{status: 200, reply: `{"records":[
		{"content":"Delivery takes two days.","score":0.91,"title":"Delivery","metadata":{"section":"shipping"}},
		{"content":"Returns within 14 days.","score":0.62,"title":"Returns","metadata":{}},
		{"content":"Weak match.","score":0.1,"title":"Weak"},
		{"content":"","score":0.99,"title":"Empty"}]}`}
	x.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		x.mu.Lock()
		x.calls++
		x.auth = r.Header.Get("Authorization")
		x.last = nil
		json.Unmarshal(body, &x.last)
		reply, status, delay := x.reply, x.status, x.delay
		x.mu.Unlock()
		if r.Method != http.MethodPost || r.Header.Get("Content-Type") != "application/json" {
			w.WriteHeader(405)
			return
		}
		if delay > 0 {
			select {
			case <-time.After(delay):
			case <-r.Context().Done():
				return
			}
		}
		w.WriteHeader(status)
		io.WriteString(w, reply)
	}))
	t.Cleanup(x.srv.Close)
	return x
}

func (x *extServer) set(status int, reply string) {
	x.mu.Lock()
	x.status, x.reply = status, reply
	x.mu.Unlock()
}

func str(s string) *string { return &s }

func (e *srcEnv) extAPI(t *testing.T, x *extServer, key string) *ExternalAPI {
	t.Helper()
	a, err := e.s.CreateExternalAPI(context.Background(), e.orbit, "owner", ExternalAPIInput{Name: str("Corp wiki"), Endpoint: str(x.srv.URL + "/retrieve"), APIKey: str(key)})
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func (e *srcEnv) extLib(t *testing.T, apiID, name string, top int, threshold float64) *Library {
	t.Helper()
	l, err := e.s.CreateLibrary(context.Background(), e.orbit, "owner", LibraryInput{Name: name, Kind: KindExternal,
		External: &ExternalBinding{APIID: apiID, KnowledgeID: "kb-7", TopK: top, Threshold: threshold}})
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func TestExternalProtocol(t *testing.T) {
	x := newExtServer(t)
	e := setupSourcesOpts(t, true, SourceOptions{})
	ctx := context.Background()
	api := e.extAPI(t, x, "s3cret-key")
	lib := e.extLib(t, api.ID, "Wiki", 3, 0.3)
	if lib.Kind != KindExternal || lib.External == nil || lib.External.KnowledgeID != "kb-7" || lib.Semantic() {
		t.Fatalf("library: %+v", lib)
	}

	res, err := e.s.Search(ctx, e.orbit, "viewer", []string{lib.ID}, Query{Text: "how long is delivery"})
	if err != nil {
		t.Fatal(err)
	}
	// request: bearer key, the four fields, no filter
	x.mu.Lock()
	got, auth := x.last, x.auth
	x.mu.Unlock()
	if auth != "Bearer s3cret-key" {
		t.Errorf("authorization %q", auth)
	}
	if got["knowledge_id"] != "kb-7" || got["query"] != "how long is delivery" || got["top_k"] != float64(3) || got["score_threshold"] != 0.3 {
		t.Errorf("request body: %v", got)
	}
	if _, has := got["metadata_filter"]; has {
		t.Errorf("a filter was sent without one asked for: %v", got)
	}
	// response: the weak and the empty records are dropped, the rest keep score, title, metadata
	if len(res.Hits) != 2 || res.Partial || len(res.Errors) != 0 {
		t.Fatalf("hits: %+v", res)
	}
	h := res.Hits[0]
	if h.Content != "Delivery takes two days." || h.Score != 0.91 || h.DocumentName != "Delivery" || h.Metadata["section"] != "shipping" || !h.External || h.LibraryID != lib.ID {
		t.Errorf("first hit: %+v", h)
	}
	if res.Hits[1].Score != 0.62 {
		t.Errorf("order: %+v", res.Hits)
	}

	// the query may override top_k and the threshold, and carry a metadata filter
	f := &meta.Filter{All: []meta.Cond{{Key: "section", Op: "eq", Value: "shipping"}}}
	if _, err := e.s.Search(ctx, e.orbit, "viewer", []string{lib.ID}, Query{Text: "q", TopK: 1, MinScore: 0.8, Filter: f}); err != nil {
		t.Fatal(err)
	}
	x.mu.Lock()
	got = x.last
	x.mu.Unlock()
	mf, _ := got["metadata_filter"].(map[string]any)
	if got["top_k"] != float64(1) || got["score_threshold"] != 0.8 || mf == nil || mf["all"] == nil {
		t.Errorf("overrides not sent: %v", got)
	}

	// the key is sealed at rest and never returned
	var sealed []byte
	e.db.R.QueryRow(`SELECT key_sealed FROM external_knowledge_apis WHERE id = ?`, api.ID).Scan(&sealed)
	if len(sealed) == 0 || strings.Contains(string(sealed), "s3cret-key") {
		t.Fatal("the key is not sealed")
	}
	list, _ := e.s.ListExternalAPIs(ctx, e.orbit, "viewer")
	raw, _ := json.Marshal(list)
	if len(list) != 1 || !list[0].HasKey || list[0].Libraries != 1 || strings.Contains(string(raw), "s3cret") || strings.Contains(string(raw), "sealed") {
		t.Fatalf("list: %s", raw)
	}
}

func TestExternalErrors(t *testing.T) {
	x := newExtServer(t)
	e := setupSourcesOpts(t, true, SourceOptions{ExternalTimeout: 300 * time.Millisecond})
	ctx := context.Background()
	api := e.extAPI(t, x, "k")
	lib := e.extLib(t, api.ID, "Wiki", 3, 0)
	code := func() string {
		_, err := e.s.Search(ctx, e.orbit, "viewer", []string{lib.ID}, Query{Text: "q"})
		var ee *ExternalError
		if !errors.As(err, &ee) {
			t.Fatalf("expected an external error, got %v", err)
		}
		return ee.Code
	}
	x.set(401, `{"error":"no"}`)
	if c := code(); c != "external_unauthorized" {
		t.Errorf("401: %s", c)
	}
	x.set(500, `oops`)
	if c := code(); c != "external_error" {
		t.Errorf("500: %s", c)
	}
	x.set(200, `not json`)
	if c := code(); c != "external_bad_response" {
		t.Errorf("not json: %s", c)
	}
	x.set(200, `{"results":[]}`)
	if c := code(); c != "external_bad_response" {
		t.Errorf("wrong shape: %s", c)
	}
	x.set(200, `{"records":[]}`)
	if res, err := e.s.Search(ctx, e.orbit, "viewer", []string{lib.ID}, Query{Text: "q"}); err != nil || len(res.Hits) != 0 {
		t.Errorf("empty records: %v %+v", err, res)
	}
	x.mu.Lock()
	x.delay = 3 * time.Second
	x.mu.Unlock()
	start := time.Now()
	if c := code(); c != "external_timeout" || time.Since(start) > 2*time.Second {
		t.Errorf("timeout: %s after %v", c, time.Since(start))
	}
	x.mu.Lock()
	x.delay = 0
	x.mu.Unlock()
	dead := httptest.NewServer(http.NotFoundHandler())
	url := dead.URL
	dead.Close()
	if _, err := e.s.UpdateExternalAPI(ctx, e.orbit, api.ID, "owner", ExternalAPIInput{Endpoint: str(url)}); err != nil {
		t.Fatal(err)
	}
	if c := code(); c != "external_unreachable" {
		t.Errorf("closed port: %s", c)
	}
}

// One library that fails must not take the others with it.
func TestExternalFailureIsolation(t *testing.T) {
	good, bad := newExtServer(t), newExtServer(t)
	bad.set(500, `down`)
	e := setupSourcesOpts(t, true, SourceOptions{})
	ctx := context.Background()
	goodLib := e.extLib(t, e.extAPI(t, good, "k").ID, "Good", 5, 0)
	badLib := e.extLib(t, e.extAPI(t, bad, "k").ID, "Bad", 5, 0)
	internal := e.library(t)
	e.upload(t, internal, "d.md", "Delivery of orders. Couriers deliver in two days.")
	e.wait(t, internal)

	res, err := e.s.Search(ctx, e.orbit, "viewer", []string{internal, badLib.ID, goodLib.ID}, Query{Text: "delivery couriers"})
	if err != nil {
		t.Fatal(err)
	}
	if !res.Partial || len(res.Errors) != 1 || res.Errors[0].LibraryID != badLib.ID || res.Errors[0].Code != "external_error" {
		t.Fatalf("errors: %+v", res)
	}
	var fromInternal, fromGood bool
	for _, h := range res.Hits {
		fromInternal = fromInternal || (h.LibraryID == internal && !h.External)
		fromGood = fromGood || h.LibraryID == goodLib.ID
		if h.LibraryID == badLib.ID {
			t.Errorf("a hit from the failed library: %+v", h)
		}
	}
	if !fromInternal || !fromGood {
		t.Fatalf("hits lost: internal %v external %v: %+v", fromInternal, fromGood, res.Hits)
	}
	for i := 1; i < len(res.Hits); i++ {
		if res.Hits[i].Score > res.Hits[i-1].Score {
			t.Fatalf("hits not in score order: %+v", res.Hits)
		}
	}
	// what assistants, agents and flows call: no permission check, same answer
	res2, err := e.s.Retrieve(ctx, e.orbit, []string{badLib.ID, goodLib.ID}, Query{Text: "delivery", TopK: 1})
	if err != nil || len(res2.Hits) != 1 || len(res2.Errors) != 1 {
		t.Fatalf("retrieve: %v %+v", err, res2)
	}
	// only external libraries, all failing: Retrieve reports them, the sandbox fails loudly
	res3, err := e.s.Retrieve(ctx, e.orbit, []string{badLib.ID}, Query{Text: "delivery"})
	if err != nil || len(res3.Hits) != 0 || len(res3.Errors) != 1 {
		t.Fatalf("retrieve of a failing library: %v %+v", err, res3)
	}
}

func TestExternalEgressBlocked(t *testing.T) {
	x := newExtServer(t)
	e := setupSourcesOpts(t, false, SourceOptions{}) // private addresses blocked
	ctx := context.Background()
	api := e.extAPI(t, x, "k")
	lib := e.extLib(t, api.ID, "Wiki", 3, 0)
	_, err := e.s.Search(ctx, e.orbit, "viewer", []string{lib.ID}, Query{Text: "q"})
	var ee *ExternalError
	if !errors.As(err, &ee) || ee.Code != "egress_blocked" {
		t.Fatalf("search: %v", err)
	}
	chk, err := e.s.CheckExternalAPI(ctx, e.orbit, "owner", ExternalCheckInput{ID: api.ID})
	if err != nil || chk.OK || chk.Code != "egress_blocked" {
		t.Fatalf("check: %v %+v", err, chk)
	}
	x.mu.Lock()
	calls := x.calls
	x.mu.Unlock()
	if calls != 0 {
		t.Fatalf("the blocked address was contacted %d times", calls)
	}
}

func TestExternalCheckConnection(t *testing.T) {
	x := newExtServer(t)
	e := setupSourcesOpts(t, true, SourceOptions{})
	ctx := context.Background()
	api := e.extAPI(t, x, "saved-key")
	chk, err := e.s.CheckExternalAPI(ctx, e.orbit, "owner", ExternalCheckInput{ID: api.ID, KnowledgeID: "kb-1"})
	if err != nil || !chk.OK || chk.Status != 200 || chk.Records != 4 {
		t.Fatalf("check: %v %+v", err, chk)
	}
	x.mu.Lock()
	if x.auth != "Bearer saved-key" || x.last["knowledge_id"] != "kb-1" {
		t.Errorf("check request: %q %v", x.auth, x.last)
	}
	x.mu.Unlock()
	// a form not saved yet: its own endpoint and key
	chk, _ = e.s.CheckExternalAPI(ctx, e.orbit, "owner", ExternalCheckInput{Endpoint: x.srv.URL, APIKey: "typed"})
	x.mu.Lock()
	typed := x.auth
	x.mu.Unlock()
	if !chk.OK || typed != "Bearer typed" {
		t.Fatalf("unsaved check: %+v %q", chk, typed)
	}
	x.set(403, "")
	if chk, _ = e.s.CheckExternalAPI(ctx, e.orbit, "owner", ExternalCheckInput{ID: api.ID}); chk.OK || chk.Code != "external_unauthorized" || chk.Status != 403 {
		t.Fatalf("403: %+v", chk)
	}
	if _, err := e.s.CheckExternalAPI(ctx, e.orbit, "owner", ExternalCheckInput{Endpoint: "ftp://x"}); err == nil {
		t.Fatal("a bad endpoint was checked")
	}
	if _, err := e.s.CheckExternalAPI(ctx, e.orbit, "editor", ExternalCheckInput{ID: api.ID}); !errors.Is(err, identity.ErrForbidden) {
		t.Fatalf("editor check: %v", err)
	}
}

func TestExternalAPIManagement(t *testing.T) {
	x := newExtServer(t)
	e := setupSourcesOpts(t, true, SourceOptions{})
	ctx := context.Background()
	in := ExternalAPIInput{Name: str("Wiki"), Endpoint: str(x.srv.URL), APIKey: str("k")}
	for _, role := range []string{"editor", "viewer"} {
		if _, err := e.s.CreateExternalAPI(ctx, e.orbit, role, in); !errors.Is(err, identity.ErrForbidden) {
			t.Errorf("%s create: %v", role, err)
		}
	}
	for name, bad := range map[string]ExternalAPIInput{
		"no name":     {Endpoint: str(x.srv.URL)},
		"empty name":  {Name: str(" "), Endpoint: str(x.srv.URL)},
		"no endpoint": {Name: str("W")},
		"ftp":         {Name: str("W"), Endpoint: str("ftp://example.com")},
		"creds":       {Name: str("W"), Endpoint: str("http://u:p@example.com")},
		"no host":     {Name: str("W"), Endpoint: str("http://")},
	} {
		if _, err := e.s.CreateExternalAPI(ctx, e.orbit, "owner", bad); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	api, err := e.s.CreateExternalAPI(ctx, e.orbit, "owner", in)
	if err != nil {
		t.Fatal(err)
	}
	// editors read the list (to pick one), only admins change it
	if list, err := e.s.ListExternalAPIs(ctx, e.orbit, "editor"); err != nil || len(list) != 1 {
		t.Fatalf("editor list: %v", err)
	}
	if _, err := e.s.UpdateExternalAPI(ctx, e.orbit, api.ID, "editor", ExternalAPIInput{Name: str("x")}); !errors.Is(err, identity.ErrForbidden) {
		t.Errorf("editor update: %v", err)
	}
	up, err := e.s.UpdateExternalAPI(ctx, e.orbit, api.ID, "owner", ExternalAPIInput{Name: str("Renamed")})
	if err != nil || up.Name != "Renamed" || !up.HasKey || up.Endpoint != api.Endpoint {
		t.Fatalf("update keeps the key: %v %+v", err, up)
	}
	if up, _ = e.s.UpdateExternalAPI(ctx, e.orbit, api.ID, "owner", ExternalAPIInput{APIKey: str("")}); up.HasKey {
		t.Error("an empty key should remove the key")
	}

	// an API used by a library cannot be deleted
	lib := e.extLib(t, api.ID, "Wiki", 0, 0)
	if lib.External.TopK != DefaultSearch.TopK {
		t.Errorf("default top_k: %d", lib.External.TopK)
	}
	if err := e.s.DeleteExternalAPI(ctx, e.orbit, api.ID, "owner"); err == nil || !strings.Contains(err.Error(), "use this API") {
		t.Fatalf("delete in use: %v", err)
	}
	if err := e.s.DeleteExternalAPI(ctx, e.orbit, api.ID, "editor"); !errors.Is(err, identity.ErrForbidden) {
		t.Fatalf("editor delete: %v", err)
	}
	if err := e.s.DeleteLibrary(ctx, e.orbit, lib.ID, "owner"); err != nil {
		t.Fatal(err)
	}
	if err := e.s.DeleteExternalAPI(ctx, e.orbit, api.ID, "owner"); err != nil {
		t.Fatal(err)
	}
	if err := e.s.DeleteExternalAPI(ctx, e.orbit, api.ID, "owner"); !errors.Is(err, identity.ErrNotFound) {
		t.Fatalf("delete twice: %v", err)
	}
}

func TestExternalLibraryHasNoDocuments(t *testing.T) {
	x := newExtServer(t)
	e := setupSourcesOpts(t, true, SourceOptions{})
	ctx := context.Background()
	api := e.extAPI(t, x, "k")
	lib := e.extLib(t, api.ID, "Wiki", 3, 0)

	for name, in := range map[string]LibraryInput{
		"no binding":    {Name: "X", Kind: KindExternal},
		"no knowledge":  {Name: "X", Kind: KindExternal, External: &ExternalBinding{APIID: api.ID}},
		"unknown api":   {Name: "X", Kind: KindExternal, External: &ExternalBinding{APIID: "nope", KnowledgeID: "k"}},
		"top_k":         {Name: "X", Kind: KindExternal, External: &ExternalBinding{APIID: api.ID, KnowledgeID: "k", TopK: 99}},
		"threshold":     {Name: "X", Kind: KindExternal, External: &ExternalBinding{APIID: api.ID, KnowledgeID: "k", Threshold: 2}},
		"bad kind":      {Name: "X", Kind: "remote"},
		"internal+bind": {Name: "X", External: &ExternalBinding{APIID: api.ID, KnowledgeID: "k"}},
	} {
		if _, err := e.s.CreateLibrary(ctx, e.orbit, "owner", in); err == nil {
			t.Errorf("%s: created", name)
		}
	}
	if _, err := e.s.CreateLibrary(ctx, e.orbit, "viewer", LibraryInput{Name: "X", Kind: KindExternal, External: lib.External}); !errors.Is(err, identity.ErrForbidden) {
		t.Errorf("viewer create: %v", err)
	}

	if _, err := e.s.Upload(ctx, e.orbit, lib.ID, "owner", "a.txt", strings.NewReader("hello")); err == nil {
		t.Error("upload to an external library")
	}
	if _, err := e.s.ImportQA(ctx, e.orbit, lib.ID, "owner", "a.csv", strings.NewReader("q,a\nx,y\n")); err == nil {
		t.Error("qa import into an external library")
	}
	if _, err := e.s.CreateSource(ctx, e.orbit, lib.ID, "owner", SourceInput{Kind: "web"}); err == nil {
		t.Error("a source of an external library")
	}
	if _, err := e.s.GetPipeline(ctx, e.orbit, lib.ID, "owner"); err == nil {
		t.Error("a pipeline of an external library")
	}
	if _, err := e.s.ReprocessPipeline(ctx, e.orbit, lib.ID, "owner"); err == nil {
		t.Error("reprocess of an external library")
	}
	if _, err := e.s.PreviewPipeline(ctx, e.orbit, lib.ID, "owner", PreviewInput{Name: "a.txt", Data: strings.NewReader("hello")}); err == nil {
		t.Error("pipeline preview of an external library")
	}
	if docs, err := e.s.ListDocuments(ctx, e.orbit, lib.ID, "viewer"); err != nil || len(docs) != 0 {
		t.Errorf("documents: %v %v", err, docs)
	}

	// update: the binding changes, the kind does not
	up, err := e.s.UpdateLibrary(ctx, e.orbit, lib.ID, "editor", LibraryInput{Name: "Wiki 2", Description: "d",
		External: &ExternalBinding{APIID: api.ID, KnowledgeID: "kb-9", TopK: 2, Threshold: 0.5}})
	if err != nil || up.Name != "Wiki 2" || up.External.KnowledgeID != "kb-9" || up.External.TopK != 2 || up.Kind != KindExternal {
		t.Fatalf("update: %v %+v", err, up)
	}
	if _, err := e.s.UpdateLibrary(ctx, e.orbit, lib.ID, "editor", LibraryInput{Name: "Wiki", Kind: KindInternal}); err == nil {
		t.Error("the kind changed")
	}
	kept, err := e.s.UpdateLibrary(ctx, e.orbit, lib.ID, "editor", LibraryInput{Name: "Renamed only"})
	if err != nil || kept.External.KnowledgeID != "kb-9" {
		t.Fatalf("a rename lost the binding: %v %+v", err, kept)
	}
	internal := e.library(t)
	if _, err := e.s.UpdateLibrary(ctx, e.orbit, internal, "editor", LibraryInput{Name: "Site", Kind: KindExternal}); err == nil {
		t.Error("an internal library became external")
	}
	// it is listed with the others and searched by name
	all, _ := e.s.ListLibraries(ctx, e.orbit, "viewer")
	if len(all) != 2 {
		t.Fatalf("libraries: %d", len(all))
	}
}
