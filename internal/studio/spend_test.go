package studio

import (
	"context"
	"errors"
	"testing"
	"time"

	"mercury/internal/llm"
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
