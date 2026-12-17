package identity

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// AuditEntry is one row of an orbit's audit log, with the actor's name and a
// readable form of the target where one is known.
type AuditEntry struct {
	ID          string          `json:"id"`
	ActorID     string          `json:"actor_id,omitempty"`
	ActorName   string          `json:"actor_name,omitempty"`
	ActorEmail  string          `json:"actor_email,omitempty"`
	Action      string          `json:"action"`
	Target      string          `json:"target,omitempty"`
	TargetLabel string          `json:"target_label,omitempty"`
	Meta        json.RawMessage `json:"meta,omitempty"`
	CreatedAt   time.Time       `json:"created_at"`
}

// AuditQuery narrows and pages a listing. Action is an exact action, or a
// prefix ending in ".*" (for example "invite.*").
type AuditQuery struct {
	Action string
	Before string // cursor from a previous page
	Limit  int
}

const (
	auditDefaultLimit = 50
	auditMaxLimit     = 200
	// AuditExportMax caps one CSV export.
	AuditExportMax = 10000
)

// Audit records an event for an orbit outside any transaction. It is best
// effort for callers that already did the work: the error is returned so they
// can log it, and nothing is rolled back.
func (s *Service) Audit(ctx context.Context, orbitID, actorID, action, target string, meta map[string]any) error {
	var mj any
	if len(meta) > 0 {
		b, err := json.Marshal(meta)
		if err != nil {
			return err
		}
		mj = string(b)
	}
	_, err := s.db.W.ExecContext(ctx, `INSERT INTO audit_log(id, orbit_id, actor_id, action, target, meta_json, created_at) VALUES (?, NULLIF(?, ''), NULLIF(?, ''), ?, ?, ?, ?)`,
		newID(), orbitID, actorID, truncate(action, 80), truncate(target, 300), mj, s.now().UnixMilli())
	return err
}

// ListAudit returns a page of the orbit's audit log, newest first, and the
// cursor for the next page ("" when there is none). Admins and owners only.
func (s *Service) ListAudit(ctx context.Context, orbitID, actorID string, q AuditQuery) ([]AuditEntry, string, error) {
	role, err := s.Role(ctx, orbitID, actorID)
	if err != nil {
		return nil, "", err
	}
	if rank[role] < rank[RoleAdmin] {
		return nil, "", ErrForbidden
	}
	limit := q.Limit
	if limit <= 0 {
		limit = auditDefaultLimit
	}
	if limit > AuditExportMax {
		limit = AuditExportMax
	}
	where := []string{"l.orbit_id = ?"}
	args := []any{orbitID}
	if a := strings.TrimSpace(q.Action); a != "" {
		if p, ok := strings.CutSuffix(a, ".*"); ok {
			where = append(where, `l.action LIKE ? ESCAPE '\'`)
			args = append(args, escapeLike(p)+".%")
		} else {
			where = append(where, "l.action = ?")
			args = append(args, a)
		}
	}
	if q.Before != "" {
		ms, id, ok := parseCursor(q.Before)
		if !ok {
			return nil, "", &ValidationError{"before", "invalid", "invalid cursor"}
		}
		where = append(where, "(l.created_at < ? OR (l.created_at = ? AND l.id < ?))")
		args = append(args, ms, ms, id)
	}
	args = append(args, limit+1)
	//nolint:gosec // only placeholders and fixed identifiers are concatenated; values are bound arguments
	rows, err := s.db.R.QueryContext(ctx, `SELECT l.id, COALESCE(l.actor_id, ''), COALESCE(a.name, ''), COALESCE(a.email, ''),
			l.action, COALESCE(l.target, ''), COALESCE(l.meta_json, ''), l.created_at
		FROM audit_log l LEFT JOIN accounts a ON a.id = l.actor_id
		WHERE `+strings.Join(where, " AND ")+` ORDER BY l.created_at DESC, l.id DESC LIMIT ?`, args...)
	if err != nil {
		return nil, "", err
	}
	defer func() { _ = rows.Close() }()
	out := []AuditEntry{}
	var stamps []int64
	for rows.Next() {
		var e AuditEntry
		var meta string
		var ms int64
		if err := rows.Scan(&e.ID, &e.ActorID, &e.ActorName, &e.ActorEmail, &e.Action, &e.Target, &meta, &ms); err != nil {
			return nil, "", err
		}
		if json.Valid([]byte(meta)) {
			e.Meta = json.RawMessage(meta)
		}
		e.CreatedAt = time.UnixMilli(ms)
		out = append(out, e)
		stamps = append(stamps, ms)
	}
	if err := rows.Err(); err != nil {
		return nil, "", err
	}
	next := ""
	if len(out) > limit {
		out, stamps = out[:limit], stamps[:limit]
		next = fmt.Sprintf("%d_%s", stamps[limit-1], out[limit-1].ID)
	}
	s.labelTargets(ctx, out)
	return out, next, nil
}

// labelTargets turns account IDs in member.* targets into emails.
func (s *Service) labelTargets(ctx context.Context, es []AuditEntry) {
	ids := map[string]bool{}
	for _, e := range es {
		if strings.HasPrefix(e.Action, "member.") || e.Action == "role.assign" {
			ids[strings.SplitN(e.Target, ":", 2)[0]] = true
		}
	}
	if len(ids) == 0 {
		return
	}
	args := make([]any, 0, len(ids))
	marks := make([]string, 0, len(ids))
	for id := range ids {
		args = append(args, id)
		marks = append(marks, "?")
	}
	rows, err := s.db.R.QueryContext(ctx, `SELECT id, email FROM accounts WHERE id IN (`+strings.Join(marks, ",")+`)`, args...) //nolint:gosec // only placeholders and fixed identifiers are concatenated; values are bound arguments
	if err != nil {
		return
	}
	defer func() { _ = rows.Close() }()
	emails := map[string]string{}
	for rows.Next() {
		var id, email string
		if rows.Scan(&id, &email) == nil {
			emails[id] = email
		}
	}
	for i := range es {
		if !strings.HasPrefix(es[i].Action, "member.") && es[i].Action != "role.assign" {
			continue
		}
		id, role, hasRole := strings.Cut(es[i].Target, ":")
		if email := emails[id]; email != "" {
			es[i].TargetLabel = email
			if hasRole {
				es[i].TargetLabel += " → " + role
			}
		}
	}
}

func escapeLike(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return r.Replace(s)
}

func parseCursor(c string) (int64, string, bool) {
	ms, id, ok := strings.Cut(c, "_")
	n, err := strconv.ParseInt(ms, 10, 64)
	if !ok || err != nil || id == "" || len(id) > 64 {
		return 0, "", false
	}
	return n, id, true
}
