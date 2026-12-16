package studio

import (
	"context"
	"database/sql"
	"errors"
	"sync"
	"testing"
	"time"

	"mercury/internal/llm"
	"mercury/internal/store"
)

func TestPricesCostAndMonthlyLimit(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	e.svc.now = func() time.Time { return now }
	cred := e.connect(t)
	a, _ := e.svc.CreateAssistant(ctx, e.orbit, e.owner, "Bot")
	a, _ = e.svc.UpdateAssistant(ctx, e.orbit, e.owner, a.ID, "Bot", Config{CredentialID: cred.ID, Model: "echo-1"})
	noop := func(string, string) error { return nil }
	drop := func(string) error { return nil }
	turn := func() (*ChatResult, error) {
		return e.svc.Chat(ctx, e.orbit, e.owner, a.ID, ChatInput{Query: "hi"}, noop, drop)
	}

	// No price yet: the answer is counted, but not in money.
	res, err := turn()
	if err != nil || res.Cost != nil {
		t.Fatalf("unpriced turn: %+v %v", res, err)
	}
	prices, _ := e.svc.ListPrices(ctx, e.orbit, e.owner)
	if len(prices) != 1 || prices[0].Model != "echo-1" || prices[0].Input != nil || prices[0].Provider != "Local" {
		t.Fatalf("prices %+v", prices)
	}

	// $10 / $40 per million tokens; the fake reports 10 tokens in, 3 out.
	in, out := 10.0, 40.0
	if err := e.svc.SetPrice(ctx, e.orbit, e.owner, cred.ID, "echo-1", &in, &out); err != nil {
		t.Fatal(err)
	}
	res, _ = turn()
	if res.Cost == nil || *res.Cost != 0.00022 {
		t.Fatalf("cost %v", res.Cost)
	}
	u, _ := e.svc.GetUsage(ctx, e.orbit, e.owner, "")
	if u.Month != "2026-12" || u.Total.Messages != 2 || u.Total.Unpriced != 1 || u.Total.Cost != 0.00022 ||
		u.Total.TokensIn != 20 || len(u.ByApp) != 1 || u.ByApp[0].Name != "Bot" || u.ByApp[0].BySource["console"].Messages != 2 {
		t.Fatalf("usage %+v", u)
	}

	// A limit already reached stops new answers, for everyone.
	if err := e.svc.SetBudget(ctx, e.orbit, e.owner, 0.0003); err != nil {
		t.Fatal(err)
	}
	if _, err := turn(); err != nil {
		t.Fatalf("under the limit: %v", err)
	}
	if _, err := turn(); !errors.Is(err, ErrSpendLimit) {
		t.Fatalf("over the limit: %v", err)
	}
	u, _ = e.svc.GetUsage(ctx, e.orbit, e.owner, "")
	if u.Limit == nil || *u.Limit != 0.0003 || u.Total.Messages != 3 {
		t.Fatalf("usage after limit %+v", u)
	}

	// A new month starts from zero.
	now = time.Date(2027, 1, 1, 0, 0, 1, 0, time.UTC)
	if _, err := turn(); err != nil {
		t.Fatalf("new month: %v", err)
	}
	old, _ := e.svc.GetUsage(ctx, e.orbit, e.owner, "2026-12")
	if old.Total.Messages != 3 {
		t.Fatalf("december kept: %+v", old.Total)
	}

	// Removing the hand-entered price; removing the limit.
	e.svc.SetPrice(ctx, e.orbit, e.owner, cred.ID, "echo-1", nil, nil)
	if prices, _ := e.svc.ListPrices(ctx, e.orbit, e.owner); prices[0].Input != nil {
		t.Fatal("price should be gone")
	}
	e.svc.SetBudget(ctx, e.orbit, e.owner, 0)
	if u, _ := e.svc.GetUsage(ctx, e.orbit, e.owner, ""); u.Limit != nil {
		t.Fatal("limit should be gone")
	}
	// The history survives deleting the assistant.
	e.svc.DeleteAssistant(ctx, e.orbit, e.owner, a.ID)
	if old, _ := e.svc.GetUsage(ctx, e.orbit, e.owner, "2026-12"); old.Total.Messages != 3 || old.ByApp[0].Name != "" {
		t.Fatalf("after delete %+v", old)
	}
}

func TestProviderPricesDoNotOverrideManual(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	cred := e.connect(t)
	in, out := 1.0, 2.0
	e.svc.SetPrice(ctx, e.orbit, e.owner, cred.ID, "echo-1", &in, &out)
	e.svc.rememberPrices(ctx, cred.ID, []llmModel{{ID: "echo-1", Price: &llmPrice{Input: 9, Output: 9}}})
	var got float64
	e.db.R.QueryRow(`SELECT input_per_m FROM model_prices WHERE credential_id = ? AND model = 'echo-1'`, cred.ID).Scan(&got)
	if got != 1 {
		t.Fatalf("manual price overwritten: %v", got)
	}
}

type (
	llmModel = llm.Model
	llmPrice = llm.Price
)

func TestListPricesIncludesFlowModels(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	cred := e.connect(t)
	draft := `{"nodes":[{"id":"a","type":"llm","data":{"credential_id":"` + cred.ID + `","model":"draft-model"}},
		{"id":"loop","type":"loop","data":{"graph":{"nodes":[{"id":"b","type":"llm","data":{"credential_id":"` + cred.ID + `","model":"nested-model"}}]}}},
		{"id":"k","type":"knowledge","data":{"rerank":{"mode":"llm","credential_id":"` + cred.ID + `","model":"rerank-model"}}},
		{"id":"x","type":"llm","data":{"credential_id":"` + cred.ID + `","model":""}},
		{"id":"y","type":"llm","data":{"credential_id":"someone-elses","model":"foreign-model"}}]}`
	live := `{"nodes":[{"id":"a","type":"llm","data":{"credential_id":"` + cred.ID + `","model":"live-model"}}]}`
	for _, q := range []string{
		`INSERT INTO flows(id, orbit_id, kind, name, graph_json, live_version_id, created_by, created_at, updated_by, updated_at) VALUES ('f1', '` + e.orbit + `', 'flow', 'F', '` + draft + `', 'v1', 'u', 0, 'u', 0)`,
		`INSERT INTO flow_versions(id, flow_id, number, graph_json, published_by, published_at) VALUES ('v1', 'f1', 1, '` + live + `', 'u', 0)`,
	} {
		if _, err := e.db.W.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	prices, err := e.svc.ListPrices(ctx, e.orbit, e.owner)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, p := range prices {
		got[p.Model] = true
	}
	for _, m := range []string{"draft-model", "nested-model", "rerank-model", "live-model"} {
		if !got[m] {
			t.Errorf("model %s of a flow is not listed: %+v", m, prices)
		}
	}
	if got["foreign-model"] || got[""] {
		t.Errorf("listed what is not this orbit's: %+v", prices)
	}
}

// Many answers and embedding charges land on one usage row at once. With the
// default SERIALIZABLE isolation on PostgreSQL a plain Tx would fail some of
// them with 40001 after the model answered; none may fail or be lost.
func TestConcurrentChatsAndChargesLoseNothing(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	cred := e.connect(t)
	a, err := e.svc.CreateAssistant(ctx, e.orbit, e.owner, "Busy")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.UpdateAssistant(ctx, e.orbit, e.owner, a.ID, "Busy", Config{CredentialID: cred.ID, Model: "echo-1"}); err != nil {
		t.Fatal(err)
	}
	const n = 96
	var wg sync.WaitGroup
	errs := make(chan error, 2*n)
	for i := 0; i < n; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			_, err := e.svc.Chat(ctx, e.orbit, e.owner, a.ID, ChatInput{Query: "hi"},
				func(string, string) error { return nil }, func(string) error { return nil })
			errs <- err
		}()
		go func() {
			defer wg.Done()
			errs <- e.svc.ChargeEmbedding(ctx, e.orbit, "lib-1", cred.ID, "emb", 5)
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	var msgs int
	if err := e.db.R.QueryRow(`SELECT COUNT(*) FROM messages`).Scan(&msgs); err != nil || msgs != n {
		t.Fatalf("saved %d of %d messages: %v", msgs, n, err)
	}
	totals := func(assistant string) (m, in, out int64) {
		t.Helper()
		if err := e.db.R.QueryRow(`SELECT messages, tokens_in, tokens_out FROM orbit_usage WHERE orbit_id = ? AND assistant_id = ?`,
			e.orbit, assistant).Scan(&m, &in, &out); err != nil {
			t.Fatal(err)
		}
		return
	}
	if m, in, out := totals(a.ID); m != n || in != 10*n || out != 3*n {
		t.Fatalf("chat usage: %d messages, %d in, %d out; want %d, %d, %d", m, in, out, n, 10*n, 3*n)
	}
	if m, in, _ := totals("lib-1"); m != n || in != 5*n {
		t.Fatalf("embedding usage: %d charges, %d tokens; want %d, %d", m, in, n, 5*n)
	}
	if g := e.db.TxGaveUp.Load(); g != 0 {
		t.Fatalf("%d transactions gave up", g)
	}
}

// A usage increment that another transaction commits after ours has started
// must not make ours fail or run again: this is what TxCommitted is for, and
// what Tx under SERIALIZABLE cannot do.
func TestUsageIncrementDoesNotConflictWithConcurrentCommit(t *testing.T) {
	e := setup(t)
	if !e.db.PG() {
		t.Skip("SQLite has one writer: transactions never overlap")
	}
	defer store.SetRetryDrill(store.SetRetryDrill(false)) // the drill would double the attempts counted here
	ctx := context.Background()
	add := func(tx *sql.Tx) error {
		return recordUsage(ctx, tx, e.orbit, "2026-12", "a1", "api", llm.Usage{InputTokens: 1}, 0, true)
	}
	if err := e.db.Tx(ctx, add); err != nil { // the row exists
		t.Fatal(err)
	}
	attemptsOf := func(run func(context.Context, func(*sql.Tx) error) error) int {
		t.Helper()
		attempts := 0
		err := run(ctx, func(tx *sql.Tx) error {
			attempts++
			var one int
			if err := tx.QueryRowContext(ctx, `SELECT 1`).Scan(&one); err != nil { // takes the snapshot
				return err
			}
			if attempts == 1 {
				if err := e.db.Tx(ctx, add); err != nil { // commits after our snapshot
					return err
				}
			}
			return add(tx)
		})
		if err != nil {
			t.Fatal(err)
		}
		return attempts
	}
	if n := attemptsOf(e.db.TxCommitted); n != 1 {
		t.Fatalf("TxCommitted ran %d times, want 1", n)
	}
	if n := attemptsOf(e.db.Tx); n != 2 { // the premise: SERIALIZABLE does conflict here
		t.Fatalf("Tx ran %d times, want 2", n)
	}
	var in int64
	if err := e.db.R.QueryRow(`SELECT tokens_in FROM orbit_usage WHERE orbit_id = ? AND assistant_id = 'a1'`, e.orbit).Scan(&in); err != nil || in != 5 {
		t.Fatalf("tokens_in %d (%v), want 5", in, err)
	}
}
