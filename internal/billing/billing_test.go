package billing

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"mercury/internal/store"
	"mercury/internal/store/storetest"
)

func newService(t *testing.T, now time.Time) (*Service, *store.DB) {
	t.Helper()
	ctx := context.Background()
	db, err := storetest.Open(ctx, t, "b.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err := db.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	s := New(db, nil, Options{Now: func() time.Time { return now },
		Stripe: StripeOptions{SecretKey: "sk", WebhookSecret: "whsec"}})
	return s, db
}

func TestVerifySignature(t *testing.T) {
	now := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	s, _ := newService(t, now)
	body := []byte(`{"id":"evt_1"}`)
	good := Sign("whsec", now, body)
	v1 := good[strings.Index(good, "v1="):]

	for name, h := range map[string]string{
		"plain":             good,
		"extra scheme":      good + ",v0=deadbeef",
		"second v1 right":   strings.Split(good, ",")[0] + ",v1=00," + v1,
		"spaces":            strings.ReplaceAll(good, ",", ", "),
		"edge of tolerance": Sign("whsec", now.Add(-SignatureTolerance+time.Second), body),
	} {
		if err := s.VerifySignature(h, body); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	for name, h := range map[string]string{
		"empty":        "",
		"no v1":        strings.Split(good, ",")[0],
		"no timestamp": v1,
		"bad hex":      strings.Split(good, ",")[0] + ",v1=zz",
		"other body":   Sign("whsec", now, []byte(`{"id":"evt_2"}`)),
		"other key":    Sign("nope", now, body),
		"too old":      Sign("whsec", now.Add(-SignatureTolerance-time.Second), body),
		"too new":      Sign("whsec", now.Add(SignatureTolerance+time.Second), body),
		"bad time":     "t=abc," + v1,
	} {
		if err := s.VerifySignature(h, body); !errors.Is(err, ErrBadSignature) {
			t.Errorf("%s: got %v", name, err)
		}
	}
}

func TestDefaultPlanAndUnlimited(t *testing.T) {
	ctx := context.Background()
	s, db := newService(t, time.Date(2026, 12, 16, 0, 0, 0, 0, time.UTC))
	// No plans at all: nothing is limited.
	if _, err := db.W.Exec(`INSERT INTO orbits(id, name, created_at) VALUES ('o1', 'One', 1)`); err != nil {
		t.Fatal(err)
	}
	if err := s.Check(ctx, "o1", LimitAssistants, 1000); err != nil {
		t.Fatalf("unlimited: %v", err)
	}
	if e, err := s.PlanOf(ctx, "o1"); err != nil || e.Plan != nil {
		t.Fatalf("plan of %v %v", e, err)
	}
	p, err := s.CreatePlan(ctx, PlanInput{Name: "Tiny", MaxAssistants: 1, PublicPages: true, IsDefault: true})
	if err != nil {
		t.Fatal(err)
	}
	// An orbit with no plan of its own follows the default, including a changed one.
	if e, _ := s.PlanOf(ctx, "o1"); e.Plan == nil || e.Plan.ID != p.ID || e.Own {
		t.Fatalf("default plan: %+v", e)
	}
	if _, err := db.W.Exec(`INSERT INTO assistants(id, orbit_id, name, config_json, created_by, created_at, updated_at) VALUES ('a1', 'o1', 'A', '{}', 'x', 1, 1)`); err != nil {
		t.Fatal(err)
	}
	err = s.Check(ctx, "o1", LimitAssistants, 1)
	var le *LimitError
	ok := errors.As(err, &le)
	if !ok || le.Used != 1 || le.Max != 1 || le.Plan != "Tiny" {
		t.Fatalf("check: %v", err)
	}
	p.MaxAssistants = 2
	if _, err := s.UpdatePlan(ctx, p.ID, *p); err != nil {
		t.Fatal(err)
	}
	if err := s.Check(ctx, "o1", LimitAssistants, 1); err != nil {
		t.Fatalf("after raising the limit: %v", err)
	}
	// The default plan cannot be deleted while orbits follow it.
	if err := s.DeletePlan(ctx, p.ID); !errors.Is(err, ErrInUse) {
		t.Fatalf("delete default: %v", err)
	}
	if _, _, err := s.SetOrbitPlan(ctx, "missing", p.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown orbit: %v", err)
	}
}

func TestMonthResets(t *testing.T) {
	m, resets := Month(time.Date(2026, 12, 31, 23, 59, 0, 0, time.UTC))
	if m != "2026-12" || !resets.Equal(time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("month %s resets %v", m, resets)
	}
}

func TestMonthlyCapsLookAtTheCurrentMonthOnly(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 16, 0, 0, 0, 0, time.UTC)
	s, db := newService(t, now)
	if _, err := db.W.Exec(`INSERT INTO orbits(id, name, created_at) VALUES ('o1', 'One', 1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreatePlan(ctx, PlanInput{Name: "Cap", MaxSpend: 1, MaxRuns: 5, PublicPages: true, IsDefault: true}); err != nil {
		t.Fatal(err)
	}
	add := func(month string, cost, msgs int) {
		if _, err := db.W.Exec(`INSERT INTO orbit_usage(orbit_id, month, assistant_id, source, messages, cost_micros) VALUES ('o1', ?, 'a', 'console', ?, ?)`, month, msgs, cost); err != nil {
			t.Fatal(err)
		}
	}
	add("2026-11", 5_000_000, 50)
	if err := CheckMonthly(ctx, db.R, "o1", now); err != nil {
		t.Fatalf("last month's spend counted: %v", err)
	}
	add("2026-12", 1_000_000, 1)
	var le *LimitError
	if !errors.As(CheckMonthly(ctx, db.R, "o1", now), &le) || le.Limit != LimitSpend || le.Max != 1 || le.Used != 1 {
		t.Fatalf("spend: %v", le)
	}
	// Next month it resets.
	if err := CheckMonthly(ctx, db.R, "o1", now.AddDate(0, 1, 0)); err != nil {
		t.Fatalf("new month: %v", err)
	}
}

func TestHideBrandingIsASwitch(t *testing.T) {
	ctx := context.Background()
	s, db := newService(t, time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC))
	if _, err := db.W.Exec(`INSERT INTO orbits(id, name, created_at) VALUES ('o1', 'O', 0)`); err != nil {
		t.Fatal(err)
	}
	// No plan: nothing is gated.
	if err := s.Check(ctx, "o1", LimitHideBranding, 1); err != nil {
		t.Fatalf("no plan: %v", err)
	}
	free, err := s.CreatePlan(ctx, PlanInput{Name: "Free", PublicPages: true, IsDefault: true})
	if err != nil || free.HideBranding {
		t.Fatalf("free: %+v %v", free, err)
	}
	var le *LimitError
	err = s.Check(ctx, "o1", LimitHideBranding, 1)
	if !errors.As(err, &le) || le.Limit != LimitHideBranding || !strings.Contains(err.Error(), "Mercury label") {
		t.Fatalf("free plan: %v", err)
	}
	paid, err := s.CreatePlan(ctx, PlanInput{Name: "Paid", PublicPages: true, HideBranding: true})
	if err != nil || !paid.HideBranding {
		t.Fatalf("paid: %+v %v", paid, err)
	}
	if _, _, err := s.SetOrbitPlan(ctx, "o1", paid.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.Check(ctx, "o1", LimitHideBranding, 1); err != nil {
		t.Fatalf("paid plan: %v", err)
	}
	list, _ := s.Plans(ctx)
	for _, p := range list {
		if p.ID == paid.ID && !p.HideBranding {
			t.Fatal("the list reads the switch too")
		}
	}
}
