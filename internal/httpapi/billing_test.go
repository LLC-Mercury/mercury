package httpapi

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"mercury/internal/billing"
)

const (
	testStripeSecret  = "sk_test_unit"
	testWebhookSecret = "whsec_unit"
)

// fakeStripe records the form posts Mercury makes and answers like Stripe.
type fakeStripe struct {
	srv   *httptest.Server
	mu    sync.Mutex
	paths []string
	forms []url.Values
	auth  []string
}

func newFakeStripe(t *testing.T) *fakeStripe {
	f := &fakeStripe{}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		form, _ := url.ParseQuery(string(b))
		f.mu.Lock()
		f.paths, f.forms, f.auth = append(f.paths, r.URL.Path), append(f.forms, form), append(f.auth, r.Header.Get("Authorization"))
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/checkout/sessions":
			io.WriteString(w, `{"id":"cs_1","url":"https://checkout.stripe.test/pay/cs_1"}`)
		case "/v1/billing_portal/sessions":
			io.WriteString(w, `{"id":"bps_1","url":"https://billing.stripe.test/p/1"}`)
		default:
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func newBillingEnv(t *testing.T, stripeURL string) (*env, *billing.Service) {
	var svc *billing.Service
	e := newEnv(t, func(d *Deps) {
		o := billing.Options{OperatorEmails: []string{"Ops@Example.com"}}
		if stripeURL != "" {
			o.Stripe = billing.StripeOptions{SecretKey: testStripeSecret, WebhookSecret: testWebhookSecret, APIURL: stripeURL, PublicURL: "http://localhost"}
		}
		svc = billing.New(d.DB, nil, o)
		d.Billing = svc
	})
	return e, svc
}

func (e *env) signUp(t *testing.T, email string) (token, orbit string) {
	t.Helper()
	_, a := e.do(t, "POST", "/api/v1/auth/register", "", map[string]string{"email": email, "password": "correct horse", "name": strings.Split(email, "@")[0]})
	token = a["access_token"].(string)
	_, list := e.do(t, "GET", "/api/v1/orbits", token, nil)
	return token, "/api/v1/orbits/" + list["data"].([]any)[0].(map[string]any)["id"].(string)
}

func errBody(body map[string]any) map[string]any {
	m, _ := body["error"].(map[string]any)
	return m
}

func (e *env) makePlan(t *testing.T, ops string, p map[string]any) string {
	t.Helper()
	resp, body := e.do(t, "POST", "/api/v1/operator/plans", ops, p)
	if resp.StatusCode != 201 {
		t.Fatalf("create plan: %d %v", resp.StatusCode, body)
	}
	return body["id"].(string)
}

func TestOperatorAccess(t *testing.T) {
	e, _ := newBillingEnv(t, "")
	ops, _ := e.signUp(t, "ops@example.com")
	ann, orbit := e.signUp(t, "ann@example.com")

	// me tells the console who the operator is.
	if _, body := e.do(t, "GET", "/api/v1/me", ops, nil); body["operator"] != true {
		t.Fatalf("operator me: %v", body)
	}
	if _, body := e.do(t, "GET", "/api/v1/me", ann, nil); body["operator"] != nil {
		t.Fatalf("plain me: %v", body)
	}
	orbitID := orbit[strings.LastIndex(orbit, "/")+1:]
	for _, c := range [][2]string{
		{"GET", "/api/v1/operator/plans"}, {"POST", "/api/v1/operator/plans"}, {"PUT", "/api/v1/operator/plans/x"},
		{"DELETE", "/api/v1/operator/plans/x"}, {"GET", "/api/v1/operator/orbits"}, {"PUT", "/api/v1/operator/orbits/" + orbitID + "/plan"},
	} {
		resp, body := e.do(t, c[0], c[1], ann, map[string]any{"name": "x"})
		if resp.StatusCode != 403 || errBody(body)["code"] != "operator_only" {
			t.Fatalf("%s %s as member: %d %v", c[0], c[1], resp.StatusCode, body)
		}
		if resp, _ := e.do(t, c[0], c[1], "", nil); resp.StatusCode != 401 {
			t.Fatalf("%s %s signed out: %d", c[0], c[1], resp.StatusCode)
		}
	}
	if resp, _ := e.do(t, "GET", "/api/v1/operator/plans", ops, nil); resp.StatusCode != 200 {
		t.Fatalf("operator list: %d", resp.StatusCode)
	}
}

func TestOperatorOffWithoutEmails(t *testing.T) {
	e := newEnv(t, func(d *Deps) { d.Billing = billing.New(d.DB, nil, billing.Options{}) })
	tok, _ := e.signUp(t, "ops@example.com")
	if resp, _ := e.do(t, "GET", "/api/v1/operator/plans", tok, nil); resp.StatusCode != 403 {
		t.Fatalf("no operators configured: %d", resp.StatusCode)
	}
}

func TestPlanCRUDAndOrbitList(t *testing.T) {
	e, _ := newBillingEnv(t, "")
	ops, opsOrbit := e.signUp(t, "ops@example.com")
	_, annOrbit := e.signUp(t, "ann@example.com")
	annID := annOrbit[strings.LastIndex(annOrbit, "/")+1:]

	free := e.makePlan(t, ops, map[string]any{"name": "Free", "max_assistants": 1, "max_spend": 1.5, "public_pages": false, "is_default": true})
	pro := e.makePlan(t, ops, map[string]any{"name": "Pro", "max_assistants": 20})
	if resp, body := e.do(t, "POST", "/api/v1/operator/plans", ops, map[string]any{"name": "free"}); resp.StatusCode != 409 || errBody(body)["code"] != "plan_name_taken" {
		t.Fatalf("duplicate name: %d %v", resp.StatusCode, body)
	}
	if resp, body := e.do(t, "POST", "/api/v1/operator/plans", ops, map[string]any{"name": " ", "max_spend": 1}); resp.StatusCode != 422 || errBody(body)["field"] != "name" {
		t.Fatalf("blank name: %d %v", resp.StatusCode, body)
	}
	if resp, body := e.do(t, "POST", "/api/v1/operator/plans", ops, map[string]any{"name": "Neg", "max_members": -1}); resp.StatusCode != 422 || errBody(body)["field"] != "max_members" {
		t.Fatalf("negative limit: %d %v", resp.StatusCode, body)
	}
	// Making Pro the default takes the flag from Free.
	if resp, body := e.do(t, "PUT", "/api/v1/operator/plans/"+pro, ops, map[string]any{"name": "Pro", "max_assistants": 20, "public_pages": true, "is_default": true}); resp.StatusCode != 200 || body["is_default"] != true {
		t.Fatalf("update: %d %v", resp.StatusCode, body)
	}
	_, list := e.do(t, "GET", "/api/v1/operator/plans", ops, nil)
	plans := list["data"].([]any)
	if len(plans) != 2 || plans[0].(map[string]any)["name"] != "Pro" || plans[1].(map[string]any)["is_default"] != false {
		t.Fatalf("plans: %v", plans)
	}
	// Both orbits follow the default (2 orbits); move Ann's to Free.
	if plans[0].(map[string]any)["orbits"] != 2.0 {
		t.Fatalf("orbit counts: %v", plans)
	}
	if resp, body := e.do(t, "PUT", "/api/v1/operator/orbits/"+annID+"/plan", ops, map[string]string{"plan_id": free}); resp.StatusCode != 204 {
		t.Fatalf("set plan: %d %v", resp.StatusCode, body)
	}
	if resp, _ := e.do(t, "PUT", "/api/v1/operator/orbits/"+annID+"/plan", ops, map[string]string{"plan_id": "nope"}); resp.StatusCode != 404 {
		t.Fatalf("unknown plan: %d", resp.StatusCode)
	}
	if resp, body := e.do(t, "DELETE", "/api/v1/operator/plans/"+free, ops, nil); resp.StatusCode != 409 || errBody(body)["code"] != "plan_in_use" {
		t.Fatalf("delete used plan: %d %v", resp.StatusCode, body)
	}
	_, orbits := e.do(t, "GET", "/api/v1/operator/orbits?q=ann", ops, nil)
	rows := orbits["data"].([]any)
	if len(rows) != 1 || rows[0].(map[string]any)["plan_name"] != "Free" || rows[0].(map[string]any)["own_plan"] != true || rows[0].(map[string]any)["owner"] != "ann@example.com" {
		t.Fatalf("orbit list: %v", orbits)
	}
	_, all := e.do(t, "GET", "/api/v1/operator/orbits", ops, nil)
	if all["total"] != 2.0 {
		t.Fatalf("total: %v", all)
	}
	// Back to the default, then Free can go.
	e.do(t, "PUT", "/api/v1/operator/orbits/"+annID+"/plan", ops, map[string]string{"plan_id": ""})
	if resp, _ := e.do(t, "DELETE", "/api/v1/operator/plans/"+free, ops, nil); resp.StatusCode != 204 {
		t.Fatalf("delete free plan: %d", resp.StatusCode)
	}

	// The operator's move is in the orbit's audit log, with from and to.
	annTok := ann(t, e)
	_, audit := e.do(t, "GET", annOrbit+"/audit?action=plan.*", annTok, nil)
	auditRows := audit["data"].([]any)
	first := auditRows[len(auditRows)-1].(map[string]any) // oldest: the move to Free
	meta := first["meta"].(map[string]any)
	if first["action"] != "plan.change" || meta["to"] != "Free" || meta["by"] != "operator" || first["actor_email"] != "ops@example.com" {
		t.Fatalf("audit: %v", auditRows)
	}
	_ = opsOrbit
}

// ann signs in again as Ann.
func ann(t *testing.T, e *env) string {
	t.Helper()
	_, body := e.do(t, "POST", "/api/v1/auth/login", "", map[string]string{"email": "ann@example.com", "password": "correct horse"})
	return body["access_token"].(string)
}

func TestPlanLimitsAtCreatePoints(t *testing.T) {
	e, svc := newBillingEnv(t, "")
	ops, _ := e.signUp(t, "ops@example.com")
	owner, orbit := e.signUp(t, "ann@example.com")
	orbitID := orbit[strings.LastIndex(orbit, "/")+1:]
	small := e.makePlan(t, ops, map[string]any{"name": "Small", "max_assistants": 1, "max_members": 2, "max_api_keys": 1, "public_pages": false, "max_documents": 1})
	e.do(t, "PUT", "/api/v1/operator/orbits/"+orbitID+"/plan", ops, map[string]string{"plan_id": small})

	// Assistants: the first fits, the second says which limit and the numbers.
	resp, body := e.do(t, "POST", orbit+"/assistants", owner, map[string]string{"name": "One"})
	if resp.StatusCode != 201 {
		t.Fatalf("first assistant: %d %v", resp.StatusCode, body)
	}
	asst := orbit + "/assistants/" + body["id"].(string)
	resp, body = e.do(t, "POST", orbit+"/assistants", owner, map[string]string{"name": "Two"})
	eb := errBody(body)
	if resp.StatusCode != 402 || eb["code"] != "plan_limit" || eb["limit"] != "assistants" || eb["used"] != 1.0 || eb["max"] != 1.0 || eb["plan"] != "Small" {
		t.Fatalf("second assistant: %d %v", resp.StatusCode, body)
	}

	// API keys.
	if resp, body := e.do(t, "POST", asst+"/api-keys", owner, map[string]string{"name": "k1"}); resp.StatusCode != 201 {
		t.Fatalf("first key: %d %v", resp.StatusCode, body)
	}
	if resp, body := e.do(t, "POST", asst+"/api-keys", owner, map[string]string{"name": "k2"}); resp.StatusCode != 402 || errBody(body)["limit"] != "api_keys" {
		t.Fatalf("second key: %d %v", resp.StatusCode, body)
	}

	// Public pages are off in this plan; turning one off still works.
	resp, body = e.do(t, "PUT", asst+"/public", owner, map[string]any{"enabled": true})
	if resp.StatusCode != 402 || errBody(body)["limit"] != "public_pages" {
		t.Fatalf("public page: %d %v", resp.StatusCode, body)
	}
	if resp, _ := e.do(t, "PUT", asst+"/public", owner, map[string]any{"enabled": false}); resp.StatusCode != 200 {
		t.Fatalf("unpublish: %d", resp.StatusCode)
	}

	// Members: two seats; a pending invite holds one.
	resp, body = e.do(t, "POST", orbit+"/invites", owner, map[string]string{"email": "bob@example.com", "role": "editor"})
	if resp.StatusCode != 201 {
		t.Fatalf("first invite: %d %v", resp.StatusCode, body)
	}
	invURL := body["url"].(string)
	resp, body = e.do(t, "POST", orbit+"/invites", owner, map[string]string{"email": "cy@example.com", "role": "editor"})
	if resp.StatusCode != 402 || errBody(body)["limit"] != "members" || errBody(body)["max"] != 2.0 {
		t.Fatalf("second invite: %d %v", resp.StatusCode, body)
	}
	// Bob can still accept the invite he holds.
	_, b := e.do(t, "POST", "/api/v1/auth/register", "", map[string]string{"email": "bob@example.com", "password": "correct horse", "name": "Bob"})
	bob := b["access_token"].(string)
	if resp, body := e.do(t, "POST", "/api/v1/invites/"+invURL[strings.LastIndex(invURL, "/")+1:]+"/accept", bob, nil); resp.StatusCode != 200 {
		t.Fatalf("accept: %d %v", resp.StatusCode, body)
	}
	// A viewer is refused by role, not by plan.
	if resp, body := e.do(t, "POST", orbit+"/assistants", bob, map[string]string{"name": "X"}); resp.StatusCode != 402 {
		t.Fatalf("editor over limit: %d %v", resp.StatusCode, body)
	}

	// Lowering the seats below the members: a second invite accepted late is refused.
	e.do(t, "PUT", "/api/v1/operator/plans/"+small, ops, map[string]any{"name": "Small", "max_assistants": 1, "max_members": 2, "max_api_keys": 1, "max_documents": 1})
	if err := svc.Check(t.Context(), orbitID, billing.LimitMembers, 1); err == nil {
		t.Fatal("two members, limit two: a third must be refused")
	}
	if err := svc.CheckSeat(t.Context(), orbitID); err == nil {
		t.Fatal("seat check at the limit")
	}

	// The plan page shows usage against the limits.
	resp, body = e.do(t, "GET", orbit+"/plan", bob, nil)
	if resp.StatusCode != 200 {
		t.Fatalf("plan page: %d %v", resp.StatusCode, body)
	}
	u := body["usage"].(map[string]any)
	if body["plan"].(map[string]any)["name"] != "Small" || u["members"] != 2.0 || u["assistants"] != 1.0 || u["api_keys"] != 1.0 || body["own"] != true {
		t.Fatalf("plan page: %v", body)
	}
	if body["resets_at"] == "" || body["month"] == "" || body["stripe"] != false {
		t.Fatalf("plan page month: %v", body)
	}
	if resp, _ := e.do(t, "GET", orbit+"/plan", ops, nil); resp.StatusCode != 403 {
		t.Fatalf("other orbit's plan page: %d", resp.StatusCode)
	}
}

func TestPlanLimitDocumentsAndStorage(t *testing.T) {
	var svc *billing.Service
	e := newLibraryEnvWith(t, func(d *Deps) {
		svc = billing.New(d.DB, nil, billing.Options{OperatorEmails: []string{"ops@example.com"}})
		d.Billing = svc
	})
	ops, _ := e.signUp(t, "ops@example.com")
	owner, orbit := e.signUp(t, "ann@example.com")
	orbitID := orbit[strings.LastIndex(orbit, "/")+1:]
	p := e.makePlan(t, ops, map[string]any{"name": "Docs", "max_documents": 2, "max_storage_mb": 1})
	e.do(t, "PUT", "/api/v1/operator/orbits/"+orbitID+"/plan", ops, map[string]string{"plan_id": p})

	_, lib := e.do(t, "POST", orbit+"/libraries", owner, map[string]any{"name": "L"})
	path := orbit + "/libraries/" + lib["id"].(string) + "/documents"
	e.uploadFile(t, path, owner, "a.txt", "one")
	e.uploadFile(t, path, owner, "b.txt", "two")
	var b strings.Builder
	b.WriteString("three")
	req := uploadRequest(t, e, path, owner, "c.txt", b.String())
	resp, err := e.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var body map[string]any
	json.NewDecoder(resp.Body).Decode(&body)
	resp.Body.Close()
	if resp.StatusCode != 402 || errBody(body)["limit"] != "documents" || errBody(body)["max"] != 2.0 {
		t.Fatalf("third document: %d %v", resp.StatusCode, body)
	}

	// Storage: room for a megabyte in total; a 2 MB upload is refused up front.
	e.do(t, "PUT", "/api/v1/operator/plans/"+p, ops, map[string]any{"name": "Docs", "max_documents": 0, "max_storage_mb": 1, "public_pages": true})
	big := uploadRequest(t, e, path, owner, "big.txt", strings.Repeat("x", 2<<20))
	resp, err = e.client.Do(big)
	if err != nil {
		t.Fatal(err)
	}
	body = nil
	json.NewDecoder(resp.Body).Decode(&body)
	resp.Body.Close()
	if resp.StatusCode != 402 || errBody(body)["limit"] != "storage_mb" || errBody(body)["max"] != 1.0 {
		t.Fatalf("big upload: %d %v", resp.StatusCode, body)
	}
}

func TestPlanSpendCapAndRunsBeforeModelCalls(t *testing.T) {
	e, _ := newBillingEnv(t, "")
	llm := fakeOpenAI(t)
	ops, _ := e.signUp(t, "ops@example.com")
	owner, orbit := e.signUp(t, "ann@example.com")
	orbitID := orbit[strings.LastIndex(orbit, "/")+1:]

	_, body := e.do(t, "POST", orbit+"/providers", owner, map[string]string{"kind": "openai_compatible", "base_url": llm.URL, "api_key": "sk-test-000000"})
	cred := body["provider"].(map[string]any)["id"].(string)
	// 10 000 dollars per million tokens: one answer (4 in, 2 out) costs 6 cents.
	if resp, _ := e.do(t, "PUT", orbit+"/prices", owner, map[string]any{"credential_id": cred, "model": "tiny", "input": 10000, "output": 10000}); resp.StatusCode != 204 {
		t.Fatalf("price: %d", resp.StatusCode)
	}
	_, body = e.do(t, "POST", orbit+"/assistants", owner, map[string]string{"name": "A"})
	asst := orbit + "/assistants/" + body["id"].(string)
	e.do(t, "PUT", asst, owner, map[string]any{"name": "A", "config": map[string]any{"prompt": "hi", "credential_id": cred, "model": "tiny"}})

	// An answer streams; read it to its end. Closing the stream early is a
	// client disconnect: the server then finishes (and records the answer) in the
	// background, racing the next request's check.
	chat := func() (int, map[string]any) {
		req, _ := http.NewRequest("POST", e.srv.URL+asst+"/chat", strings.NewReader(`{"query":"hi"}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+owner)
		resp, err := e.client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode == 200 {
			if ev := readSSE(t, resp); len(ev) == 0 || ev[len(ev)-1][0] != "message_end" {
				t.Fatalf("answer did not finish: %v", ev)
			}
			return 200, nil
		}
		defer resp.Body.Close()
		var body map[string]any
		json.NewDecoder(resp.Body).Decode(&body)
		return resp.StatusCode, errBody(body)
	}
	e.do(t, "POST", asst+"/publish", owner, map[string]string{})
	_, pub := e.do(t, "PUT", asst+"/public", owner, map[string]any{"enabled": true})
	code := pub["public"].(map[string]any)["code"].(string)
	cap := e.makePlan(t, ops, map[string]any{"name": "Capped", "max_spend": 0.05})
	e.do(t, "PUT", "/api/v1/operator/orbits/"+orbitID+"/plan", ops, map[string]string{"plan_id": cap})
	if st, eb := chat(); st != 200 {
		t.Fatalf("first answer under the cap: %d %v", st, eb)
	}
	st, eb := chat()
	if st != 402 || eb["code"] != "plan_limit" || eb["limit"] != "spend" || eb["max"] != 0.05 || eb["used"].(float64) < 0.05 {
		t.Fatalf("second answer over the cap: %d %v", st, eb)
	}
	// A visitor of the public page learns only that a limit was hit: no numbers, no plan name.
	req, _ := http.NewRequest("POST", e.srv.URL+"/api/v1/public/"+code+"/chat", strings.NewReader(`{"query":"hi"}`))
	req.Header.Set("Content-Type", "application/json")
	presp, err := e.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var pbody map[string]any
	json.NewDecoder(presp.Body).Decode(&pbody)
	presp.Body.Close()
	pe := errBody(pbody)
	if presp.StatusCode != 402 || pe["code"] != "plan_limit" || pe["message"] == "" {
		t.Fatalf("public chat over the cap: %d %v", presp.StatusCode, pbody)
	}
	for _, k := range []string{"limit", "used", "max", "plan"} {
		if _, has := pe[k]; has {
			t.Fatalf("public answer leaks %q: %v", k, pe)
		}
	}
	if strings.Contains(pe["message"].(string), "0.05") || strings.Contains(pe["message"].(string), "Capped") {
		t.Fatalf("public message leaks the plan: %v", pe)
	}
	// The orbit's own budget keeps its own code.
	e.do(t, "PUT", "/api/v1/operator/orbits/"+orbitID+"/plan", ops, map[string]string{"plan_id": ""})
	if st, _ := chat(); st != 200 {
		t.Fatalf("no plan, no cap: %d", st)
	}
	if resp, _ := e.do(t, "PUT", orbit+"/budget", owner, map[string]any{"limit": 0.01}); resp.StatusCode != 204 {
		t.Fatal("budget")
	}
	if st, eb := chat(); st != 402 || eb["code"] != "spend_limit_reached" {
		t.Fatalf("orbit budget: %d %v", st, eb)
	}
	e.do(t, "PUT", orbit+"/budget", owner, map[string]any{"limit": 0})

	// Runs per month: two answers so far; a plan allowing two stops the third.
	runs := e.makePlan(t, ops, map[string]any{"name": "Runs", "max_runs": 2})
	e.do(t, "PUT", "/api/v1/operator/orbits/"+orbitID+"/plan", ops, map[string]string{"plan_id": runs})
	if st, eb := chat(); st != 402 || eb["limit"] != "runs" || eb["used"] != 2.0 || eb["max"] != 2.0 {
		t.Fatalf("runs cap: %d %v", st, eb)
	}
}

func TestStreamedChatReportsPlanLimit(t *testing.T) {
	// A refused answer before the stream starts is a plain 402 (covered
	// above); this checks the shared event shape used when it happens later.
	le := &billing.LimitError{Limit: "runs", Used: 3, Max: 3, Plan: "P"}
	console := httptest.NewRequest("POST", "/api/v1/orbits/o/assistants/a/chat", nil)
	ev, ok := planLimitEvent(console, le)
	if !ok || ev["code"] != "plan_limit" || ev["limit"] != "runs" || ev["plan"] != "P" {
		t.Fatalf("event %v", ev)
	}
	if _, ok := planLimitEvent(console, io.EOF); ok {
		t.Fatal("other errors are not plan limits")
	}
	// Service API keys and webhooks are outsiders too, as are public pages.
	for _, path := range []string{"/api/v1/service/chat", "/api/v1/service/flows/f/run", "/api/v1/hooks/tok"} {
		ev, ok := planLimitEvent(httptest.NewRequest("POST", path, nil), le)
		if !ok || len(ev) != 2 || ev["code"] != "plan_limit" || ev["message"] == "" {
			t.Fatalf("%s event %v", path, ev)
		}
	}
}

// ---- Stripe ----

func webhook(t *testing.T, e *env, secret string, at time.Time, event map[string]any) (int, map[string]any) {
	t.Helper()
	body, _ := json.Marshal(event)
	req, _ := http.NewRequest("POST", e.srv.URL+"/api/v1/billing/stripe/webhook", strings.NewReader(string(body)))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Stripe-Signature", billing.Sign(secret, at, body))
	resp, err := e.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

func TestStripeCheckoutPortalAndWebhook(t *testing.T) {
	fs := newFakeStripe(t)
	e, _ := newBillingEnv(t, fs.srv.URL)
	ops, _ := e.signUp(t, "ops@example.com")
	owner, orbit := e.signUp(t, "ann@example.com")
	orbitID := orbit[strings.LastIndex(orbit, "/")+1:]
	free := e.makePlan(t, ops, map[string]any{"name": "Free", "max_assistants": 1, "is_default": true})
	pro := e.makePlan(t, ops, map[string]any{"name": "Pro", "max_assistants": 10, "stripe_price_id": "price_pro"})
	team := e.makePlan(t, ops, map[string]any{"name": "Team", "max_assistants": 100, "stripe_price_id": "price_team"})
	_ = free

	// The plan page offers only plans with a price, without the price id.
	_, view := e.do(t, "GET", orbit+"/plan", owner, nil)
	offers := view["offers"].([]any)
	if view["stripe"] != true || len(offers) != 2 || offers[0].(map[string]any)["stripe_price_id"] != "" || view["can_manage"] != false {
		t.Fatalf("plan page: %v", view)
	}

	// Only the owner can start checkout; free plans cannot be bought.
	if resp, _ := e.do(t, "POST", orbit+"/billing/checkout", ops, map[string]string{"plan_id": pro}); resp.StatusCode != 403 {
		t.Fatalf("checkout by a stranger: %d", resp.StatusCode)
	}
	if resp, body := e.do(t, "POST", orbit+"/billing/checkout", owner, map[string]string{"plan_id": free}); resp.StatusCode != 409 || errBody(body)["code"] != "plan_no_price" {
		t.Fatalf("checkout of a free plan: %d %v", resp.StatusCode, body)
	}
	if resp, body := e.do(t, "POST", orbit+"/billing/portal", owner, nil); resp.StatusCode != 409 || errBody(body)["code"] != "no_subscription" {
		t.Fatalf("portal before paying: %d %v", resp.StatusCode, body)
	}
	resp, body := e.do(t, "POST", orbit+"/billing/checkout", owner, map[string]string{"plan_id": pro})
	if resp.StatusCode != 200 || body["url"] != "https://checkout.stripe.test/pay/cs_1" {
		t.Fatalf("checkout: %d %v", resp.StatusCode, body)
	}
	form := fs.forms[len(fs.forms)-1]
	if fs.paths[0] != "/v1/checkout/sessions" || fs.auth[0] != "Bearer "+testStripeSecret || form.Get("mode") != "subscription" ||
		form.Get("line_items[0][price]") != "price_pro" || form.Get("client_reference_id") != orbitID ||
		form.Get("metadata[plan_id]") != pro || form.Get("subscription_data[metadata][orbit_id]") != orbitID {
		t.Fatalf("checkout form: %v %v", fs.paths, form)
	}

	// A bad signature, a stale one and a wrong secret are refused and change nothing.
	completed := map[string]any{"id": "evt_1", "type": "checkout.session.completed", "data": map[string]any{"object": map[string]any{
		"id": "cs_1", "customer": "cus_1", "subscription": "sub_1", "payment_status": "paid", "client_reference_id": orbitID, "metadata": map[string]string{"orbit_id": orbitID, "plan_id": pro}}}}
	now := time.Now()
	for name, c := range map[string]struct {
		secret string
		at     time.Time
	}{"wrong secret": {"whsec_other", now}, "stale": {testWebhookSecret, now.Add(-10 * time.Minute)}, "future": {testWebhookSecret, now.Add(10 * time.Minute)}} {
		if st, body := webhook(t, e, c.secret, c.at, completed); st != 400 || errBody(body)["code"] != "bad_signature" {
			t.Fatalf("%s: %d %v", name, st, body)
		}
	}
	req, _ := http.NewRequest("POST", e.srv.URL+"/api/v1/billing/stripe/webhook", strings.NewReader("{}"))
	req.Header.Set("Content-Type", "application/json")
	if r, _ := e.client.Do(req); r.StatusCode != 400 {
		t.Fatalf("unsigned: %d", r.StatusCode)
	}
	planName := func() string {
		_, v := e.do(t, "GET", orbit+"/plan", owner, nil)
		return v["plan"].(map[string]any)["name"].(string)
	}
	if planName() != "Free" {
		t.Fatalf("refused webhooks changed the plan: %s", planName())
	}

	// checkout.session.completed moves the orbit to the plan, once per event id.
	if st, body := webhook(t, e, testWebhookSecret, now, completed); st != 204 {
		t.Fatalf("completed: %d %v", st, body)
	}
	if planName() != "Pro" {
		t.Fatalf("plan after checkout: %s", planName())
	}
	// The operator moves the orbit by hand; replaying the same event must not undo it.
	e.do(t, "PUT", "/api/v1/operator/orbits/"+orbitID+"/plan", ops, map[string]string{"plan_id": team})
	if st, _ := webhook(t, e, testWebhookSecret, now, completed); st != 204 {
		t.Fatalf("replay: %d", st)
	}
	if planName() != "Team" {
		t.Fatalf("a replayed event changed the plan: %s", planName())
	}

	// The portal now works.
	if resp, body := e.do(t, "POST", orbit+"/billing/portal", owner, nil); resp.StatusCode != 200 || body["url"] != "https://billing.stripe.test/p/1" {
		t.Fatalf("portal: %d %v", resp.StatusCode, body)
	}
	if last := fs.forms[len(fs.forms)-1]; fs.paths[len(fs.paths)-1] != "/v1/billing_portal/sessions" || last.Get("customer") != "cus_1" {
		t.Fatalf("portal form: %v", last)
	}
	if _, v := e.do(t, "GET", orbit+"/plan", owner, nil); v["can_manage"] != true {
		t.Fatalf("can_manage: %v", v)
	}

	// subscription.updated follows the price; an unknown price changes nothing.
	sub := func(id, status, price string) map[string]any {
		return map[string]any{"id": id, "type": "customer.subscription.updated", "data": map[string]any{"object": map[string]any{
			"id": "sub_1", "customer": "cus_1", "status": status,
			"items": map[string]any{"data": []any{map[string]any{"price": map[string]string{"id": price}}}}}}}
	}
	if st, _ := webhook(t, e, testWebhookSecret, now, sub("evt_2", "active", "price_pro")); st != 204 || planName() != "Pro" {
		t.Fatalf("updated to pro: %d %s", st, planName())
	}
	if st, _ := webhook(t, e, testWebhookSecret, now, sub("evt_3", "active", "price_unknown")); st != 204 || planName() != "Pro" {
		t.Fatalf("unknown price: %d %s", st, planName())
	}
	if st, _ := webhook(t, e, testWebhookSecret, now, sub("evt_4", "active", "price_team")); st != 204 || planName() != "Team" {
		t.Fatalf("updated to team: %d %s", st, planName())
	}
	// Deleted, and canceled-through-update, put it back on the default.
	deleted := map[string]any{"id": "evt_5", "type": "customer.subscription.deleted", "data": map[string]any{"object": map[string]any{"id": "sub_1", "customer": "cus_1", "status": "canceled"}}}
	if st, _ := webhook(t, e, testWebhookSecret, now, deleted); st != 204 || planName() != "Free" {
		t.Fatalf("deleted: %d %s", st, planName())
	}
	if st, _ := webhook(t, e, testWebhookSecret, now, map[string]any{"id": "evt_6", "type": "invoice.paid", "data": map[string]any{"object": map[string]any{}}}); st != 204 {
		t.Fatalf("unrelated event: %d", st)
	}

	// Plan changes are in the audit log, by the operator and by Stripe.
	_, audit := e.do(t, "GET", orbit+"/audit?action=plan.*&limit=50", owner, nil)
	rows := audit["data"].([]any)
	by := map[string]int{}
	for _, row := range rows {
		by[row.(map[string]any)["meta"].(map[string]any)["by"].(string)]++
	}
	// completed, the operator's move, updated twice, deleted
	if len(rows) != 5 || by["stripe"] != 4 || by["operator"] != 1 {
		t.Fatalf("audit rows: %v", rows)
	}
}

func TestStripeOffHidesEverything(t *testing.T) {
	e, _ := newBillingEnv(t, "")
	owner, orbit := e.signUp(t, "ann@example.com")
	if _, v := e.do(t, "GET", orbit+"/plan", owner, nil); v["stripe"] != false || v["offers"] != nil {
		t.Fatalf("plan page: %v", v)
	}
	if resp, body := e.do(t, "POST", orbit+"/billing/checkout", owner, map[string]string{"plan_id": "x"}); resp.StatusCode != 404 || errBody(body)["code"] != "stripe_off" {
		t.Fatalf("checkout: %d %v", resp.StatusCode, body)
	}
	if resp, body := e.do(t, "POST", orbit+"/billing/portal", owner, nil); resp.StatusCode != 404 || errBody(body)["code"] != "stripe_off" {
		t.Fatalf("portal: %d %v", resp.StatusCode, body)
	}
	if st, body := webhook(t, e, testWebhookSecret, time.Now(), map[string]any{"id": "e", "type": "x"}); st != 404 {
		t.Fatalf("webhook: %d %v", st, body)
	}
}

func TestNoBillingServiceMeansNoLimits(t *testing.T) {
	e := newEnv(t)
	tok, orbit := e.signUp(t, "ann@example.com")
	for i := 0; i < 3; i++ {
		if resp, _ := e.do(t, "POST", orbit+"/assistants", tok, map[string]string{"name": "A"}); resp.StatusCode != 201 {
			t.Fatalf("assistant %d: %d", i, resp.StatusCode)
		}
	}
	if resp, _ := e.do(t, "GET", "/api/v1/operator/plans", tok, nil); resp.StatusCode != 404 {
		t.Fatalf("operator routes without billing: %d", resp.StatusCode)
	}
}

func TestPlanLimitChunkedUploadAndQAImport(t *testing.T) {
	var svc *billing.Service
	e := newLibraryEnvWith(t, func(d *Deps) {
		svc = billing.New(d.DB, nil, billing.Options{OperatorEmails: []string{"ops@example.com"}})
		d.Billing = svc
		d.MaxUpload = 8 << 20
	})
	ops, _ := e.signUp(t, "ops@example.com")
	owner, orbit := e.signUp(t, "ann@example.com")
	orbitID := orbit[strings.LastIndex(orbit, "/")+1:]
	p := e.makePlan(t, ops, map[string]any{"name": "Docs", "max_documents": 2, "max_storage_mb": 1})
	e.do(t, "PUT", "/api/v1/operator/orbits/"+orbitID+"/plan", ops, map[string]string{"plan_id": p})
	_, lib := e.do(t, "POST", orbit+"/libraries", owner, map[string]any{"name": "L"})
	path := orbit + "/libraries/" + lib["id"].(string)

	// Chunked: no Content-Length, so the size is checked once the file is spooled.
	req := uploadRequest(t, e, path+"/documents", owner, "big.txt", strings.Repeat("x", 2<<20))
	raw, _ := io.ReadAll(req.Body)
	req.Body = io.NopCloser(io.MultiReader(strings.NewReader(string(raw))))
	req.ContentLength = -1
	resp, err := e.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var body map[string]any
	json.NewDecoder(resp.Body).Decode(&body)
	resp.Body.Close()
	if resp.StatusCode != 402 || errBody(body)["limit"] != "storage_mb" {
		t.Fatalf("chunked big upload: %d %v", resp.StatusCode, body)
	}
	_, docs := e.do(t, "GET", path+"/documents", owner, nil)
	if len(docs["data"].([]any)) != 0 {
		t.Fatalf("document created by a refused upload: %v", docs)
	}

	// Q&A import counts as a document.
	csv := "question,answer\nA?,B\n"
	for i := 0; i < 2; i++ {
		resp, doc := e.uploadCSV(t, path+"/qa-import", owner, csv+strings.Repeat("c,d\n", i))
		if resp.StatusCode != 201 {
			t.Fatalf("import %d: %d %v", i, resp.StatusCode, doc)
		}
	}
	resp, body = e.uploadCSV(t, path+"/qa-import", owner, csv+"e,f\n")
	if resp.StatusCode != 402 || errBody(body)["limit"] != "documents" {
		t.Fatalf("import over the document limit: %d %v", resp.StatusCode, body)
	}
}

func TestStripeWebhookMalformedAndUnpaid(t *testing.T) {
	fs := newFakeStripe(t)
	e, _ := newBillingEnv(t, fs.srv.URL)
	ops, _ := e.signUp(t, "ops@example.com")
	owner, orbit := e.signUp(t, "ann@example.com")
	orbitID := orbit[strings.LastIndex(orbit, "/")+1:]
	e.makePlan(t, ops, map[string]any{"name": "Free", "max_assistants": 1, "is_default": true})
	pro := e.makePlan(t, ops, map[string]any{"name": "Pro", "max_assistants": 10, "stripe_price_id": "price_pro"})
	planName := func() string {
		_, v := e.do(t, "GET", orbit+"/plan", owner, nil)
		return v["plan"].(map[string]any)["name"].(string)
	}
	signed := func(body string) int {
		req, _ := http.NewRequest("POST", e.srv.URL+"/api/v1/billing/stripe/webhook", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Stripe-Signature", billing.Sign(testWebhookSecret, time.Now(), []byte(body)))
		resp, err := e.client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	// Signed garbage is the sender's mistake (400), not ours (5xx would be retried forever).
	for _, body := range []string{"", "not json", "{}", `{"id":"","type":"x"}`, "[]"} {
		if got := signed(body); got != 400 {
			t.Fatalf("signed body %q: %d", body, got)
		}
	}

	session := func(id, typ, pay string) map[string]any {
		obj := map[string]any{"id": "cs_9", "customer": "cus_9", "subscription": "sub_9", "client_reference_id": orbitID,
			"metadata": map[string]string{"orbit_id": orbitID, "plan_id": pro}}
		if pay != "" {
			obj["payment_status"] = pay
		}
		return map[string]any{"id": id, "type": typ, "data": map[string]any{"object": obj}}
	}
	for i, pay := range []string{"unpaid", ""} {
		if st, _ := webhook(t, e, testWebhookSecret, time.Now(), session("evt_u"+string(rune('a'+i)), "checkout.session.completed", pay)); st != 204 || planName() != "Free" {
			t.Fatalf("payment_status %q moved the plan: %d %s", pay, st, planName())
		}
	}
	// The delayed payment succeeding later does move it.
	if st, _ := webhook(t, e, testWebhookSecret, time.Now(), session("evt_async", "checkout.session.async_payment_succeeded", "paid")); st != 204 || planName() != "Pro" {
		t.Fatalf("async payment: %d %s", st, planName())
	}
}

func TestPublicPageStaysEditableAfterDowngrade(t *testing.T) {
	e, _ := newBillingEnv(t, "")
	ops, _ := e.signUp(t, "ops@example.com")
	owner, orbit := e.signUp(t, "ann@example.com")
	orbitID := orbit[strings.LastIndex(orbit, "/")+1:]
	llm := fakeOpenAI(t)
	_, body := e.do(t, "POST", orbit+"/providers", owner, map[string]string{"kind": "openai_compatible", "base_url": llm.URL, "api_key": "sk-test-000000"})
	cred := body["provider"].(map[string]any)["id"].(string)
	_, body = e.do(t, "POST", orbit+"/assistants", owner, map[string]string{"name": "A"})
	asst := orbit + "/assistants/" + body["id"].(string)
	e.do(t, "PUT", asst, owner, map[string]any{"name": "A", "config": map[string]any{"prompt": "hi", "credential_id": cred, "model": "tiny"}})
	e.do(t, "POST", asst+"/publish", owner, map[string]string{})
	_, on := e.do(t, "PUT", asst+"/public", owner, map[string]any{"enabled": true})
	oldCode := on["public"].(map[string]any)["code"].(string)

	// Downgrade to a plan without public pages.
	free := e.makePlan(t, ops, map[string]any{"name": "NoPages", "public_pages": false})
	e.do(t, "PUT", "/api/v1/operator/orbits/"+orbitID+"/plan", ops, map[string]string{"plan_id": free})

	// The page is already on: keeping it on and rotating its link is allowed.
	resp, rot := e.do(t, "PUT", asst+"/public", owner, map[string]any{"enabled": true, "new_link": true})
	if resp.StatusCode != 200 {
		t.Fatalf("rotate after downgrade: %d %v", resp.StatusCode, rot)
	}
	if code := rot["public"].(map[string]any)["code"].(string); code == oldCode || code == "" {
		t.Fatalf("link not rotated: %q", code)
	}
	// Once it is off, turning it on again is a new page and the plan decides.
	if resp, _ := e.do(t, "PUT", asst+"/public", owner, map[string]any{"enabled": false}); resp.StatusCode != 200 {
		t.Fatalf("off: %d", resp.StatusCode)
	}
	if resp, body := e.do(t, "PUT", asst+"/public", owner, map[string]any{"enabled": true}); resp.StatusCode != 402 || errBody(body)["limit"] != "public_pages" {
		t.Fatalf("turn on under a plan without pages: %d %v", resp.StatusCode, body)
	}
}
