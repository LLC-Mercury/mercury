package billing

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// Usage is what an orbit uses now, counted from Mercury's own tables.
// Spend and Runs are for the current month (UTC).
type Usage struct {
	Members        int64   `json:"members"`
	PendingInvites int64   `json:"pending_invites"`
	Assistants     int64   `json:"assistants"` // assistants and flows
	StorageMB      float64 `json:"storage_mb"`
	Documents      int64   `json:"documents"`
	Spend          float64 `json:"spend"`
	Runs           int64   `json:"runs"`
	APIKeys        int64   `json:"api_keys"`
	PublicPages    int64   `json:"public_pages"`

	storageBytes int64
	spendMicros  int64
}

// Month is the billing month ("2026-12") for a moment, and the moment it resets.
func Month(t time.Time) (month string, resets time.Time) {
	t = t.UTC()
	return t.Format("2006-01"), time.Date(t.Year(), t.Month()+1, 1, 0, 0, 0, 0, time.UTC)
}

type rower interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

// UsageOf counts an orbit's usage.
func (s *Service) UsageOf(ctx context.Context, orbitID string) (Usage, error) {
	return usageOf(ctx, s.db.R, orbitID, s.now())
}

func usageOf(ctx context.Context, q rower, orbitID string, now time.Time) (Usage, error) {
	var u Usage
	mon, _ := Month(now)
	err := q.QueryRowContext(ctx, `SELECT
		(SELECT COUNT(*) FROM orbit_members WHERE orbit_id = ?1),
		(SELECT COUNT(*) FROM orbit_invites WHERE orbit_id = ?1 AND accepted_at IS NULL AND revoked_at IS NULL AND expires_at > ?3),
		(SELECT COUNT(*) FROM assistants WHERE orbit_id = ?1) + (SELECT COUNT(*) FROM flows WHERE orbit_id = ?1),
		(SELECT COALESCE(SUM(size), 0) FROM documents WHERE orbit_id = ?1),
		(SELECT COUNT(*) FROM documents WHERE orbit_id = ?1),
		(SELECT COALESCE(SUM(cost_micros), 0) FROM orbit_usage WHERE orbit_id = ?1 AND month = ?2),
		(SELECT COALESCE(SUM(messages), 0) FROM orbit_usage WHERE orbit_id = ?1 AND month = ?2),
		(SELECT COUNT(*) FROM api_keys WHERE orbit_id = ?1) + (SELECT COUNT(*) FROM flow_api_keys WHERE orbit_id = ?1),
		(SELECT COUNT(*) FROM assistants WHERE orbit_id = ?1 AND public_enabled = 1) + (SELECT COUNT(*) FROM flows WHERE orbit_id = ?1 AND public_enabled = 1)`,
		orbitID, mon, now.UnixMilli()).Scan(&u.Members, &u.PendingInvites, &u.Assistants, &u.storageBytes, &u.Documents,
		&u.spendMicros, &u.Runs, &u.APIKeys, &u.PublicPages)
	u.StorageMB = float64(u.storageBytes) / (1 << 20)
	u.Spend = float64(u.spendMicros) / 1e6
	return u, err
}

// Check says whether an orbit may add `add` more of a limited thing. For
// storage, add is in bytes. It returns a *LimitError when the plan forbids it
// and nil when it is allowed (including when the orbit has no plan).
func (s *Service) Check(ctx context.Context, orbitID, limit string, add int64) error {
	e, err := s.PlanOf(ctx, orbitID)
	if err != nil || e.Plan == nil {
		return err
	}
	p := e.Plan
	if limit == LimitPublicPages {
		if p.PublicPages {
			return nil
		}
		return &LimitError{Limit: limit, Plan: p.Name}
	}
	if limit == LimitHideBranding {
		if p.HideBranding {
			return nil
		}
		return &LimitError{Limit: limit, Plan: p.Name}
	}
	u, err := usageOf(ctx, s.db.R, orbitID, s.now())
	if err != nil {
		return err
	}
	over := func(used, max, add int64) *LimitError {
		if max > 0 && used+add > max {
			return &LimitError{Limit: limit, Used: float64(used), Max: float64(max), Plan: p.Name}
		}
		return nil
	}
	var le *LimitError
	switch limit {
	case LimitMembers:
		// Invitations hold a seat until they are accepted, revoked or expire.
		le = over(u.Members+u.PendingInvites, p.MaxMembers, add)
	case LimitAssistants:
		le = over(u.Assistants, p.MaxAssistants, add)
	case LimitDocuments:
		le = over(u.Documents, p.MaxDocuments, add)
	case LimitAPIKeys:
		le = over(u.APIKeys, p.MaxAPIKeys, add)
	case LimitRuns:
		le = over(u.Runs, p.MaxRuns, add)
	case LimitStorage:
		if p.MaxStorageMB > 0 && u.storageBytes+add > p.MaxStorageMB<<20 {
			le = &LimitError{Limit: limit, Used: u.StorageMB, Max: float64(p.MaxStorageMB), Plan: p.Name}
		}
	default:
		return errors.New("billing: unknown limit " + limit)
	}
	if le != nil {
		return le
	}
	return nil
}

// CheckSeat is Check(members) for someone accepting an invitation: the
// invitation already holds a seat, so only members count.
func (s *Service) CheckSeat(ctx context.Context, orbitID string) error {
	e, err := s.PlanOf(ctx, orbitID)
	if err != nil || e.Plan == nil || e.Plan.MaxMembers == 0 {
		return err
	}
	u, err := usageOf(ctx, s.db.R, orbitID, s.now())
	if err != nil {
		return err
	}
	if u.Members+1 > e.Plan.MaxMembers {
		return &LimitError{Limit: LimitMembers, Used: float64(u.Members), Max: float64(e.Plan.MaxMembers), Plan: e.Plan.Name}
	}
	return nil
}

// CheckMonthly is the check before a model call: the plan's monthly spend cap
// and its cap on answers and runs. It takes the database handle itself so the
// studio can call it without holding a Service.
func CheckMonthly(ctx context.Context, q rower, orbitID string, now time.Time) error {
	e, err := planOf(ctx, q, orbitID)
	if err != nil || e.Plan == nil || (e.Plan.maxSpendMicros == 0 && e.Plan.MaxRuns == 0) {
		return err
	}
	u, err := usageOf(ctx, q, orbitID, now)
	if err != nil {
		return err
	}
	if e.Plan.maxSpendMicros > 0 && u.spendMicros >= e.Plan.maxSpendMicros {
		return &LimitError{Limit: LimitSpend, Used: u.Spend, Max: e.Plan.MaxSpend, Plan: e.Plan.Name}
	}
	if e.Plan.MaxRuns > 0 && u.Runs >= e.Plan.MaxRuns {
		return &LimitError{Limit: LimitRuns, Used: float64(u.Runs), Max: float64(e.Plan.MaxRuns), Plan: e.Plan.Name}
	}
	return nil
}

// Overview is one orbit as the operator sees it.
type Overview struct {
	ID         string    `json:"id"`
	Name       string    `json:"name"`
	Owner      string    `json:"owner"`
	PlanID     string    `json:"plan_id"`   // empty: unlimited
	PlanName   string    `json:"plan_name"` // the plan that applies, own or default
	OwnPlan    bool      `json:"own_plan"`
	Members    int64     `json:"members"`
	Assistants int64     `json:"assistants"`
	StorageMB  float64   `json:"storage_mb"`
	Spend      float64   `json:"spend"`
	Runs       int64     `json:"runs"`
	Stripe     bool      `json:"stripe"` // has a Stripe subscription
	CreatedAt  time.Time `json:"created_at"`
}

// Orbits lists orbits for the operator, newest first. q filters by name or
// owner email.
func (s *Service) Orbits(ctx context.Context, q string, limit, offset int) ([]Overview, int, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	mon, _ := Month(s.now())
	like := "%" + escapeLike(q) + "%"
	var total int
	where := `(o.name LIKE ?1 ESCAPE '\' OR EXISTS (SELECT 1 FROM orbit_members m JOIN accounts a ON a.id = m.account_id
		WHERE m.orbit_id = o.id AND m.role = 'owner' AND a.email LIKE ?1 ESCAPE '\'))`
	if err := s.db.R.QueryRowContext(ctx, `SELECT COUNT(*) FROM orbits o WHERE `+where, like).Scan(&total); err != nil {
		return nil, 0, err
	}
	rows, err := s.db.R.QueryContext(ctx, `SELECT o.id, o.name, o.created_at,
		COALESCE((SELECT a.email FROM orbit_members m JOIN accounts a ON a.id = m.account_id WHERE m.orbit_id = o.id AND m.role = 'owner' ORDER BY m.joined_at LIMIT 1), ''),
		COALESCE(b.plan_id, ''), COALESCE(b.stripe_subscription_id, '') <> '',
		(SELECT COUNT(*) FROM orbit_members WHERE orbit_id = o.id),
		(SELECT COUNT(*) FROM assistants WHERE orbit_id = o.id) + (SELECT COUNT(*) FROM flows WHERE orbit_id = o.id),
		(SELECT COALESCE(SUM(size), 0) FROM documents WHERE orbit_id = o.id),
		(SELECT COALESCE(SUM(cost_micros), 0) FROM orbit_usage WHERE orbit_id = o.id AND month = ?2),
		(SELECT COALESCE(SUM(messages), 0) FROM orbit_usage WHERE orbit_id = o.id AND month = ?2)
		FROM orbits o LEFT JOIN orbit_billing b ON b.orbit_id = o.id
		WHERE `+where+` ORDER BY o.created_at DESC, o.id DESC LIMIT ?3 OFFSET ?4`, like, mon, limit, offset)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = rows.Close() }()
	out := []Overview{}
	for rows.Next() {
		var o Overview
		var created, bytes, spend int64
		if err := rows.Scan(&o.ID, &o.Name, &created, &o.Owner, &o.PlanID, &o.Stripe, &o.Members, &o.Assistants, &bytes, &spend, &o.Runs); err != nil {
			return nil, 0, err
		}
		o.CreatedAt = time.UnixMilli(created)
		o.StorageMB = float64(bytes) / (1 << 20)
		o.Spend = float64(spend) / 1e6
		out = append(out, o)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	_ = rows.Close()
	// Names of the plans that apply (own or default) in one more query.
	plans, err := s.Plans(ctx)
	if err != nil {
		return nil, 0, err
	}
	byID, def := map[string]string{}, ""
	for _, p := range plans {
		byID[p.ID] = p.Name
		if p.IsDefault {
			def = p.Name
		}
	}
	for i := range out {
		if n, ok := byID[out[i].PlanID]; ok && out[i].PlanID != "" {
			out[i].PlanName, out[i].OwnPlan = n, true
		} else {
			out[i].PlanID, out[i].PlanName = "", def
		}
	}
	return out, total, nil
}

func escapeLike(s string) string {
	out := make([]byte, 0, len(s))
	for i := 0; i < len(s); i++ {
		if c := s[i]; c == '\\' || c == '%' || c == '_' {
			out = append(out, '\\')
		}
		out = append(out, s[i])
	}
	return string(out)
}
