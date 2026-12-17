package billing

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// StripeOptions turn Stripe on. Both secrets are needed; they come from the
// environment only and are never logged.
type StripeOptions struct {
	SecretKey     string
	WebhookSecret string
	// APIURL is the Stripe API base; empty means https://api.stripe.com.
	APIURL string
	// PublicURL is where Checkout and the portal send people back to.
	PublicURL string
}

// SignatureTolerance is how far a webhook's timestamp may be from now.
const SignatureTolerance = 5 * time.Minute

var (
	// ErrStripeOff means Stripe is not configured.
	ErrStripeOff = errors.New("stripe is not configured")
	// ErrNoPrice means the plan has no Stripe price.
	ErrNoPrice = errors.New("the plan has no Stripe price")
	// ErrNoCustomer means the orbit has never paid, so it has no portal.
	ErrNoCustomer = errors.New("the orbit has no Stripe customer")
	// ErrBadSignature means a webhook was not signed by Stripe.
	ErrBadSignature = errors.New("invalid Stripe signature")
	// ErrBadEvent means a correctly signed webhook body was not a usable event.
	// Retrying cannot help, so the handler answers 400.
	ErrBadEvent = errors.New("unreadable Stripe event")
	// ErrStripe is a failed Stripe call.
	ErrStripe = errors.New("stripe request failed")
)

// StripeEnabled reports whether checkout and the webhook work.
func (s *Service) StripeEnabled() bool {
	return s.stripe.SecretKey != "" && s.stripe.WebhookSecret != ""
}

func (s *Service) stripeBase() string {
	if s.stripe.APIURL != "" {
		return strings.TrimRight(s.stripe.APIURL, "/")
	}
	return "https://api.stripe.com"
}

// stripePost makes one form POST and returns the decoded JSON object.
func (s *Service) stripePost(ctx context.Context, path string, form url.Values) (map[string]any, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.stripeBase()+path, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Authorization", "Bearer "+s.stripe.SecretKey)
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	resp, err := s.client.Do(req.WithContext(ctx))
	if err != nil {
		return nil, fmt.Errorf("%w: unreachable", ErrStripe)
	}
	defer func() { _ = resp.Body.Close() }()
	var out map[string]any
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&out); err != nil || resp.StatusCode/100 != 2 {
		return nil, fmt.Errorf("%w: status %d", ErrStripe, resp.StatusCode)
	}
	return out, nil
}

// Checkout starts a subscription Checkout for the plan and returns the page to send the owner to.
func (s *Service) Checkout(ctx context.Context, orbitID, planID string) (string, error) {
	if !s.StripeEnabled() {
		return "", ErrStripeOff
	}
	p, err := s.Plan(ctx, planID)
	if err != nil {
		return "", err
	}
	if p.StripePriceID == "" {
		return "", ErrNoPrice
	}
	var customer string
	err = s.db.R.QueryRowContext(ctx, `SELECT stripe_customer_id FROM orbit_billing WHERE orbit_id = ?`, orbitID).Scan(&customer)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	base := strings.TrimRight(s.stripe.PublicURL, "/")
	f := url.Values{
		"mode":                                  {"subscription"},
		"line_items[0][price]":                  {p.StripePriceID},
		"line_items[0][quantity]":               {"1"},
		"success_url":                           {base + "/?billing=success"},
		"cancel_url":                            {base + "/?billing=cancel"},
		"client_reference_id":                   {orbitID},
		"metadata[orbit_id]":                    {orbitID},
		"metadata[plan_id]":                     {p.ID},
		"subscription_data[metadata][orbit_id]": {orbitID},
		"subscription_data[metadata][plan_id]":  {p.ID},
	}
	if customer != "" {
		f.Set("customer", customer)
	}
	out, err := s.stripePost(ctx, "/v1/checkout/sessions", f)
	if err != nil {
		return "", err
	}
	u, _ := out["url"].(string)
	if !strings.HasPrefix(u, "https://") && !strings.HasPrefix(u, "http://") {
		return "", fmt.Errorf("%w: no checkout url", ErrStripe)
	}
	return u, nil
}

// Portal opens Stripe's billing portal for an orbit that has a customer.
func (s *Service) Portal(ctx context.Context, orbitID string) (string, error) {
	if !s.StripeEnabled() {
		return "", ErrStripeOff
	}
	var customer string
	err := s.db.R.QueryRowContext(ctx, `SELECT stripe_customer_id FROM orbit_billing WHERE orbit_id = ?`, orbitID).Scan(&customer)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && customer == "") {
		return "", ErrNoCustomer
	}
	if err != nil {
		return "", err
	}
	out, err := s.stripePost(ctx, "/v1/billing_portal/sessions", url.Values{
		"customer": {customer}, "return_url": {strings.TrimRight(s.stripe.PublicURL, "/") + "/"}})
	if err != nil {
		return "", err
	}
	u, _ := out["url"].(string)
	if !strings.HasPrefix(u, "https://") && !strings.HasPrefix(u, "http://") {
		return "", fmt.Errorf("%w: no portal url", ErrStripe)
	}
	return u, nil
}

// Sign computes a Stripe-Signature header value; the webhook tests and tools use it too.
func Sign(secret string, t time.Time, body []byte) string {
	ts := strconv.FormatInt(t.Unix(), 10)
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(ts + "."))
	mac.Write(body)
	return "t=" + ts + ",v1=" + hex.EncodeToString(mac.Sum(nil))
}

// VerifySignature checks a Stripe-Signature header against the raw body: the
// HMAC-SHA256 of "<timestamp>.<body>" under the webhook secret, any of the
// header's v1 values, with a timestamp within SignatureTolerance of now.
func (s *Service) VerifySignature(header string, body []byte) error {
	if s.stripe.WebhookSecret == "" {
		return ErrStripeOff
	}
	var ts string
	var sigs []string
	for _, part := range strings.Split(header, ",") {
		k, v, ok := strings.Cut(strings.TrimSpace(part), "=")
		switch {
		case !ok:
		case k == "t":
			ts = v
		case k == "v1":
			sigs = append(sigs, v)
		}
	}
	n, err := strconv.ParseInt(ts, 10, 64)
	if err != nil || len(sigs) == 0 {
		return ErrBadSignature
	}
	if d := s.now().Sub(time.Unix(n, 0)); d > SignatureTolerance || d < -SignatureTolerance {
		return ErrBadSignature
	}
	mac := hmac.New(sha256.New, []byte(s.stripe.WebhookSecret))
	mac.Write([]byte(ts + "."))
	mac.Write(body)
	want := mac.Sum(nil)
	for _, sig := range sigs {
		if got, err := hex.DecodeString(sig); err == nil && subtle.ConstantTimeCompare(got, want) == 1 {
			return nil
		}
	}
	return ErrBadSignature
}

// Change is a plan change a webhook made, for the audit log.
type Change struct {
	OrbitID  string
	From, To string
	Event    string
}

type stripeEvent struct {
	ID   string `json:"id"`
	Type string `json:"type"`
	Data struct {
		Object json.RawMessage `json:"object"`
	} `json:"data"`
}

type stripeObject struct {
	ID                string            `json:"id"`
	Customer          string            `json:"customer"`
	Subscription      string            `json:"subscription"`
	ClientReferenceID string            `json:"client_reference_id"`
	Status            string            `json:"status"`
	PaymentStatus     string            `json:"payment_status"`
	Metadata          map[string]string `json:"metadata"`
	Items             struct {
		Data []struct {
			Price struct {
				ID string `json:"id"`
			} `json:"price"`
		} `json:"data"`
	} `json:"items"`
}

// HandleWebhook verifies and applies one Stripe event. An event id already
// handled changes nothing and returns a nil Change, like events of other types
// (those are recorded and ignored).
func (s *Service) HandleWebhook(ctx context.Context, header string, body []byte) (*Change, error) {
	if err := s.VerifySignature(header, body); err != nil {
		return nil, err
	}
	var ev stripeEvent
	if err := json.Unmarshal(body, &ev); err != nil || ev.ID == "" || len(ev.ID) > 255 {
		return nil, ErrBadEvent
	}
	var obj stripeObject
	_ = json.Unmarshal(ev.Data.Object, &obj)
	var change *Change
	err := s.db.Tx(ctx, func(tx *sql.Tx) error {
		change = nil // the transaction may run again
		res, err := tx.ExecContext(ctx, `INSERT INTO stripe_events(id, type, created_at) VALUES (?, ?, ?) ON CONFLICT (id) DO NOTHING`,
			ev.ID, ev.Type, s.now().UnixMilli())
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return nil // already handled
		}
		change, err = s.applyEvent(ctx, tx, ev.Type, obj)
		return err
	})
	if err != nil {
		return nil, err
	}
	return change, nil
}

func (s *Service) applyEvent(ctx context.Context, tx *sql.Tx, typ string, o stripeObject) (*Change, error) {
	switch typ {
	case "checkout.session.completed", "checkout.session.async_payment_succeeded":
		// A session completes before a delayed payment (bank debit, voucher) is
		// paid: the plan moves only once it is, on this event or on the later async one.
		if o.PaymentStatus != "paid" && o.PaymentStatus != "no_payment_required" {
			return nil, nil
		}
		orbitID := firstNonEmpty(o.ClientReferenceID, o.Metadata["orbit_id"])
		if orbitID == "" || o.Metadata["plan_id"] == "" {
			return nil, nil
		}
		return s.moveOrbit(ctx, tx, typ, orbitID, o.Metadata["plan_id"], o.Customer, o.Subscription, true)
	case "customer.subscription.updated":
		orbitID, err := s.orbitOf(ctx, tx, o)
		if err != nil || orbitID == "" {
			return nil, err
		}
		switch o.Status {
		case "canceled", "unpaid", "incomplete_expired":
			return s.moveOrbit(ctx, tx, typ, orbitID, "", o.Customer, "", false)
		}
		for _, it := range o.Items.Data {
			var planID string
			err := tx.QueryRowContext(ctx, `SELECT id FROM plans WHERE stripe_price_id = ? AND stripe_price_id <> ''`, it.Price.ID).Scan(&planID)
			if err == nil {
				return s.moveOrbit(ctx, tx, typ, orbitID, planID, o.Customer, o.ID, true)
			}
			if !errors.Is(err, sql.ErrNoRows) {
				return nil, err
			}
		}
	case "customer.subscription.deleted":
		orbitID, err := s.orbitOf(ctx, tx, o)
		if err != nil || orbitID == "" {
			return nil, err
		}
		return s.moveOrbit(ctx, tx, typ, orbitID, "", o.Customer, "", false)
	}
	return nil, nil
}

// orbitOf finds the orbit a subscription belongs to: by the subscription id
// we stored, else by the metadata Checkout put on it.
func (s *Service) orbitOf(ctx context.Context, tx *sql.Tx, o stripeObject) (string, error) {
	var id string
	err := tx.QueryRowContext(ctx, `SELECT orbit_id FROM orbit_billing WHERE stripe_subscription_id = ? AND ? <> ''`, o.ID, o.ID).Scan(&id)
	if err == nil {
		return id, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	if m := o.Metadata["orbit_id"]; m != "" {
		err = tx.QueryRowContext(ctx, `SELECT id FROM orbits WHERE id = ?`, m).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			return "", nil
		}
		return id, err
	}
	return "", nil
}

// moveOrbit sets the orbit's plan ("" = back to the default) and remembers
// the Stripe ids. With keepSub false the subscription id is cleared.
func (s *Service) moveOrbit(ctx context.Context, tx *sql.Tx, event, orbitID, planID, customer, sub string, keepSub bool) (*Change, error) {
	var one int
	if err := tx.QueryRowContext(ctx, `SELECT 1 FROM orbits WHERE id = ?`, orbitID).Scan(&one); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	if planID != "" {
		if err := tx.QueryRowContext(ctx, `SELECT 1 FROM plans WHERE id = ?`, planID).Scan(&one); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return nil, nil
			}
			return nil, err
		}
	}
	before, err := planOf(ctx, tx, orbitID)
	if err != nil {
		return nil, err
	}
	if !keepSub {
		sub = ""
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO orbit_billing(orbit_id, plan_id, stripe_customer_id, stripe_subscription_id, updated_at)
		VALUES (?, NULLIF(?, ''), ?, ?, ?)
		ON CONFLICT (orbit_id) DO UPDATE SET plan_id = excluded.plan_id,
			stripe_customer_id = CASE WHEN excluded.stripe_customer_id <> '' THEN excluded.stripe_customer_id ELSE orbit_billing.stripe_customer_id END,
			stripe_subscription_id = excluded.stripe_subscription_id, updated_at = excluded.updated_at`,
		orbitID, planID, customer, sub, s.now().UnixMilli())
	if err != nil {
		return nil, err
	}
	after, err := planOf(ctx, tx, orbitID)
	if err != nil {
		return nil, err
	}
	c := &Change{OrbitID: orbitID, Event: event}
	if before.Plan != nil {
		c.From = before.Plan.Name
	}
	if after.Plan != nil {
		c.To = after.Plan.Name
	}
	return c, nil
}

func firstNonEmpty(v ...string) string {
	for _, s := range v {
		if s != "" {
			return s
		}
	}
	return ""
}

// HasSubscription reports whether the orbit has a Stripe customer to manage.
func (s *Service) HasSubscription(ctx context.Context, orbitID string) (bool, error) {
	var c string
	err := s.db.R.QueryRowContext(ctx, `SELECT stripe_customer_id FROM orbit_billing WHERE orbit_id = ?`, orbitID).Scan(&c)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return c != "", err
}
