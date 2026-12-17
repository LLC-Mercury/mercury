// Package billing is for operators who host Mercury for other people: plans
// with limits, usage counted from the tables Mercury already keeps, and
// optional Stripe subscriptions. Without plans nothing is limited.
package billing

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"

	"mercury/internal/store"
)

// Limit names, as they appear in errors and usage lines.
const (
	LimitMembers     = "members"
	LimitAssistants  = "assistants" // assistants and flows together
	LimitStorage     = "storage_mb"
	LimitDocuments   = "documents"
	LimitSpend       = "spend" // US dollars per month
	LimitRuns        = "runs"  // model answers and runs per month
	LimitAPIKeys     = "api_keys"
	LimitPublicPages = "public_pages"
	// LimitHideBranding is a switch like public pages: may the orbit hide the
	// "Made with Mercury" label on what it publishes.
	LimitHideBranding = "hide_branding"
)

var (
	// ErrNotFound means no such plan or orbit.
	ErrNotFound = errors.New("not found")
	// ErrInUse means the plan still has orbits.
	ErrInUse = errors.New("plan is in use")
	// ErrNameTaken means another plan has this name.
	ErrNameTaken = errors.New("plan name is taken")
)

// ValidationError is a refused input.
type ValidationError struct{ Field, Reason, Message string }

func (e *ValidationError) Error() string { return e.Message }

// LimitError says which limit stopped an action and the numbers behind it.
// For storage_mb the numbers are megabytes, for spend US dollars.
type LimitError struct {
	Limit string  `json:"limit"`
	Used  float64 `json:"used"`
	Max   float64 `json:"max"`
	Plan  string  `json:"plan,omitempty"`
}

func (e *LimitError) Error() string {
	if e.Limit == LimitPublicPages {
		return "the plan does not include public pages"
	}
	if e.Limit == LimitHideBranding {
		return "the plan does not include hiding the Mercury label"
	}
	return fmt.Sprintf("plan limit reached: %s (%s of %s)", e.Limit, trim(e.Used), trim(e.Max))
}

func trim(f float64) string {
	if f == math.Trunc(f) {
		return fmt.Sprintf("%d", int64(f))
	}
	return fmt.Sprintf("%.2f", f)
}

// Plan is a set of limits. 0 means no limit, except PublicPages, a switch.
type Plan struct {
	ID             string    `json:"id"`
	Name           string    `json:"name"`
	Description    string    `json:"description"`
	MaxMembers     int64     `json:"max_members"`
	MaxAssistants  int64     `json:"max_assistants"`
	MaxStorageMB   int64     `json:"max_storage_mb"`
	MaxDocuments   int64     `json:"max_documents"`
	MaxSpend       float64   `json:"max_spend"` // US dollars per month
	MaxRuns        int64     `json:"max_runs"`
	MaxAPIKeys     int64     `json:"max_api_keys"`
	PublicPages    bool      `json:"public_pages"`
	HideBranding   bool      `json:"hide_branding"`
	StripePriceID  string    `json:"stripe_price_id"`
	IsDefault      bool      `json:"is_default"`
	Orbits         int       `json:"orbits,omitempty"` // filled in the operator's list
	CreatedAt      time.Time `json:"created_at"`
	maxSpendMicros int64
}

// Options configure the service. Zero values are fine for a deployment
// without Stripe.
type Options struct {
	// OperatorEmails are the accounts that run this instance.
	OperatorEmails []string
	Stripe         StripeOptions
	Now            func() time.Time
}

// Service keeps plans and checks limits.
type Service struct {
	db        *store.DB
	operators map[string]bool
	stripe    StripeOptions
	client    *http.Client
	now       func() time.Time
}

// New builds the service. client is used for Stripe calls only.
func New(db *store.DB, client *http.Client, o Options) *Service {
	s := &Service{db: db, operators: map[string]bool{}, stripe: o.Stripe, client: client, now: o.Now}
	if s.now == nil {
		s.now = time.Now
	}
	for _, e := range o.OperatorEmails {
		if e = strings.ToLower(strings.TrimSpace(e)); e != "" {
			s.operators[e] = true
		}
	}
	if s.client == nil {
		s.client = http.DefaultClient
	}
	return s
}

// IsOperator reports whether the account is one of the instance's operators.
func (s *Service) IsOperator(ctx context.Context, accountID string) bool {
	if len(s.operators) == 0 || accountID == "" {
		return false
	}
	var email, status string
	err := s.db.R.QueryRowContext(ctx, `SELECT email, status FROM accounts WHERE id = ?`, accountID).Scan(&email, &status)
	return err == nil && status == "active" && s.operators[strings.ToLower(email)]
}

func micros(usd float64) int64 { return int64(math.Round(usd * 1e6)) }

const planCols = `id, name, description, max_members, max_assistants, max_storage_mb, max_documents, max_spend_micros,
	max_runs, max_api_keys, public_pages, hide_branding, stripe_price_id, is_default, created_at`

type rowScanner interface{ Scan(dest ...any) error }

func scanPlan(r rowScanner) (*Plan, error) {
	var p Plan
	var pub, hide, def int
	var created int64
	if err := r.Scan(&p.ID, &p.Name, &p.Description, &p.MaxMembers, &p.MaxAssistants, &p.MaxStorageMB, &p.MaxDocuments,
		&p.maxSpendMicros, &p.MaxRuns, &p.MaxAPIKeys, &pub, &hide, &p.StripePriceID, &def, &created); err != nil {
		return nil, err
	}
	p.MaxSpend = float64(p.maxSpendMicros) / 1e6
	p.PublicPages, p.HideBranding, p.IsDefault = pub == 1, hide == 1, def == 1
	p.CreatedAt = time.UnixMilli(created)
	return &p, nil
}

// Plans lists every plan, the default first, with how many orbits use each
// (orbits without a plan of their own count for the default).
func (s *Service) Plans(ctx context.Context) ([]Plan, error) {
	rows, err := s.db.R.QueryContext(ctx, `SELECT `+planCols+`,
		(SELECT COUNT(*) FROM orbits o LEFT JOIN orbit_billing b ON b.orbit_id = o.id
		   WHERE b.plan_id = plans.id OR (b.plan_id IS NULL AND plans.is_default = 1))
		FROM plans ORDER BY is_default DESC, max_spend_micros, name`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []Plan{}
	for rows.Next() {
		var p Plan
		var pub, hide, def int
		var created int64
		if err := rows.Scan(&p.ID, &p.Name, &p.Description, &p.MaxMembers, &p.MaxAssistants, &p.MaxStorageMB, &p.MaxDocuments,
			&p.maxSpendMicros, &p.MaxRuns, &p.MaxAPIKeys, &pub, &hide, &p.StripePriceID, &def, &created, &p.Orbits); err != nil {
			return nil, err
		}
		p.MaxSpend = float64(p.maxSpendMicros) / 1e6
		p.PublicPages, p.HideBranding, p.IsDefault = pub == 1, hide == 1, def == 1
		p.CreatedAt = time.UnixMilli(created)
		out = append(out, p)
	}
	return out, rows.Err()
}

func (s *Service) plan(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, id string) (*Plan, error) {
	p, err := scanPlan(q.QueryRowContext(ctx, `SELECT `+planCols+` FROM plans WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return p, err
}

// Plan returns one plan.
func (s *Service) Plan(ctx context.Context, id string) (*Plan, error) { return s.plan(ctx, s.db.R, id) }

// PlanInput is what an operator may set.
type PlanInput = Plan

func (in *PlanInput) check() error {
	in.Name = strings.TrimSpace(in.Name)
	in.Description = strings.TrimSpace(in.Description)
	in.StripePriceID = strings.TrimSpace(in.StripePriceID)
	switch {
	case in.Name == "" || len([]rune(in.Name)) > 60:
		return &ValidationError{"name", "invalid", "name must be 1-60 characters"}
	case len([]rune(in.Description)) > 500:
		return &ValidationError{"description", "too_long", "description is at most 500 characters"}
	case len(in.StripePriceID) > 100 || strings.ContainsAny(in.StripePriceID, " \r\n\t"):
		return &ValidationError{"stripe_price_id", "invalid", "invalid Stripe price id"}
	case in.MaxSpend < 0 || in.MaxSpend > 1e7 || math.IsNaN(in.MaxSpend):
		return &ValidationError{"max_spend", "invalid", "spend cap must be between 0 and 10 000 000 dollars"}
	}
	for field, v := range map[string]int64{"max_members": in.MaxMembers, "max_assistants": in.MaxAssistants,
		"max_storage_mb": in.MaxStorageMB, "max_documents": in.MaxDocuments, "max_runs": in.MaxRuns, "max_api_keys": in.MaxAPIKeys} {
		if v < 0 || v > 1_000_000_000 {
			return &ValidationError{field, "invalid", "limit must be 0 (no limit) or a positive number"}
		}
	}
	return nil
}

// CreatePlan adds a plan.
func (s *Service) CreatePlan(ctx context.Context, in PlanInput) (*Plan, error) {
	if err := in.check(); err != nil {
		return nil, err
	}
	id := uuid.Must(uuid.NewV7()).String()
	now := s.now().UnixMilli()
	err := s.db.Tx(ctx, func(tx *sql.Tx) error {
		if in.IsDefault {
			if _, err := tx.ExecContext(ctx, `UPDATE plans SET is_default = 0 WHERE is_default = 1`); err != nil {
				return err
			}
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO plans(id, name, description, max_members, max_assistants, max_storage_mb, max_documents,
			max_spend_micros, max_runs, max_api_keys, public_pages, hide_branding, stripe_price_id, is_default, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			id, in.Name, in.Description, in.MaxMembers, in.MaxAssistants, in.MaxStorageMB, in.MaxDocuments, micros(in.MaxSpend),
			in.MaxRuns, in.MaxAPIKeys, b2i(in.PublicPages), b2i(in.HideBranding), in.StripePriceID, b2i(in.IsDefault), now, now)
		return err
	})
	if store.IsUniqueViolation(err) {
		return nil, ErrNameTaken
	}
	if err != nil {
		return nil, err
	}
	return s.Plan(ctx, id)
}

// UpdatePlan replaces a plan's settings.
func (s *Service) UpdatePlan(ctx context.Context, id string, in PlanInput) (*Plan, error) {
	if err := in.check(); err != nil {
		return nil, err
	}
	err := s.db.Tx(ctx, func(tx *sql.Tx) error {
		if _, err := s.plan(ctx, tx, id); err != nil {
			return err
		}
		if in.IsDefault {
			if _, err := tx.ExecContext(ctx, `UPDATE plans SET is_default = 0 WHERE is_default = 1 AND id <> ?`, id); err != nil {
				return err
			}
		}
		_, err := tx.ExecContext(ctx, `UPDATE plans SET name = ?, description = ?, max_members = ?, max_assistants = ?, max_storage_mb = ?,
			max_documents = ?, max_spend_micros = ?, max_runs = ?, max_api_keys = ?, public_pages = ?, hide_branding = ?, stripe_price_id = ?,
			is_default = ?, updated_at = ? WHERE id = ?`,
			in.Name, in.Description, in.MaxMembers, in.MaxAssistants, in.MaxStorageMB, in.MaxDocuments, micros(in.MaxSpend),
			in.MaxRuns, in.MaxAPIKeys, b2i(in.PublicPages), b2i(in.HideBranding), in.StripePriceID, b2i(in.IsDefault), s.now().UnixMilli(), id)
		return err
	})
	if store.IsUniqueViolation(err) {
		return nil, ErrNameTaken
	}
	if err != nil {
		return nil, err
	}
	return s.Plan(ctx, id)
}

// DeletePlan removes a plan nobody uses. The default plan counts as used by
// every orbit without a plan of its own.
func (s *Service) DeletePlan(ctx context.Context, id string) error {
	return s.db.Tx(ctx, func(tx *sql.Tx) error {
		p, err := s.plan(ctx, tx, id)
		if err != nil {
			return err
		}
		var n int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM orbit_billing WHERE plan_id = ?`, id).Scan(&n); err != nil {
			return err
		}
		if n > 0 {
			return ErrInUse
		}
		if p.IsDefault {
			if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM orbits`).Scan(&n); err != nil {
				return err
			}
			if n > 0 {
				return ErrInUse
			}
		}
		_, err = tx.ExecContext(ctx, `DELETE FROM plans WHERE id = ?`, id)
		return err
	})
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

// Effective is the plan an orbit lives under right now. Plan is nil when the
// orbit is unlimited (no plan of its own and no default plan).
type Effective struct {
	Plan *Plan
	// Own is true when the plan was set for this orbit; false when the orbit
	// follows the default plan.
	Own bool
}

// PlanOf returns the plan that applies to an orbit.
func (s *Service) PlanOf(ctx context.Context, orbitID string) (Effective, error) {
	return planOf(ctx, s.db.R, orbitID)
}

type queryer interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func planOf(ctx context.Context, q queryer, orbitID string) (Effective, error) {
	p, err := scanPlan(q.QueryRowContext(ctx, `SELECT `+planCols+` FROM plans WHERE id = (SELECT plan_id FROM orbit_billing WHERE orbit_id = ?)`, orbitID))
	if err == nil {
		return Effective{Plan: p, Own: true}, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return Effective{}, err
	}
	p, err = scanPlan(q.QueryRowContext(ctx, `SELECT `+planCols+` FROM plans WHERE is_default = 1`))
	if errors.Is(err, sql.ErrNoRows) {
		return Effective{}, nil
	}
	if err != nil {
		return Effective{}, err
	}
	return Effective{Plan: p}, nil
}

// SetOrbitPlan moves an orbit to a plan; an empty planID puts it back on the
// default. It returns the previous and the new plan names for the audit log.
func (s *Service) SetOrbitPlan(ctx context.Context, orbitID, planID string) (from, to string, err error) {
	err = s.db.Tx(ctx, func(tx *sql.Tx) error {
		from, to = "", "" // the transaction may run again
		var one int
		if err := tx.QueryRowContext(ctx, `SELECT 1 FROM orbits WHERE id = ?`, orbitID).Scan(&one); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ErrNotFound
			}
			return err
		}
		if planID != "" {
			if _, err := s.plan(ctx, tx, planID); err != nil {
				return err
			}
		}
		if e, err := planOf(ctx, tx, orbitID); err != nil {
			return err
		} else if e.Plan != nil {
			from = e.Plan.Name
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO orbit_billing(orbit_id, plan_id, updated_at) VALUES (?, NULLIF(?, ''), ?)
			ON CONFLICT (orbit_id) DO UPDATE SET plan_id = excluded.plan_id, updated_at = excluded.updated_at`,
			orbitID, planID, s.now().UnixMilli())
		if err != nil {
			return err
		}
		e, err := planOf(ctx, tx, orbitID)
		if e.Plan != nil {
			to = e.Plan.Name
		}
		return err
	})
	return
}

// Now is the service's clock.
func (s *Service) Now() time.Time { return s.now() }
