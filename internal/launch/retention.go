package launch

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"mercury/internal/identity"
)

// RetentionDays are the choices for how long logs are kept; 0 is forever.
var RetentionDays = []int{0, 7, 30, 90, 180, 365}

// Retention returns how many days the orbit keeps conversations and runs.
func (s *Service) Retention(ctx context.Context, orbitID, actor string) (int, error) {
	if err := s.require(ctx, orbitID, actor, identity.RoleViewer); err != nil {
		return 0, err
	}
	var days int
	err := s.db.R.QueryRowContext(ctx, `SELECT log_days FROM orbit_retention WHERE orbit_id = ?`, orbitID).Scan(&days)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return days, err
}

// SetRetention changes how long logs are kept. Older ones go at the next
// hourly cleanup.
func (s *Service) SetRetention(ctx context.Context, orbitID, actor string, days int) error {
	if err := s.require(ctx, orbitID, actor, identity.RoleAdmin); err != nil {
		return err
	}
	ok := false
	for _, d := range RetentionDays {
		ok = ok || d == days
	}
	if !ok {
		return validation("days", "invalid", "0, 7, 30, 90, 180 or 365")
	}
	_, err := s.db.W.ExecContext(ctx, `INSERT INTO orbit_retention(orbit_id, log_days, updated_by, updated_at) VALUES (?, ?, ?, ?)
		ON CONFLICT(orbit_id) DO UPDATE SET log_days = excluded.log_days, updated_by = excluded.updated_by, updated_at = excluded.updated_at`,
		orbitID, days, actor, s.now().UnixMilli())
	return err
}

// ApplyRetention deletes logs older than each orbit keeps them. Orbits that
// archive their logs (package logarchive) are skipped: the archive job moves
// those logs to files instead of deleting them. It works in
// small batches so chats are never held up by the write lock for long.
func (s *Service) ApplyRetention(ctx context.Context) (int64, error) {
	rows, err := s.db.R.QueryContext(ctx, `SELECT orbit_id, log_days FROM orbit_retention WHERE log_days > 0
		AND orbit_id NOT IN (SELECT orbit_id FROM orbit_log_archive WHERE live_days > 0)`)
	if err != nil {
		return 0, err
	}
	type rule struct {
		orbit string
		days  int
	}
	var rules []rule
	for rows.Next() {
		var r rule
		if err := rows.Scan(&r.orbit, &r.days); err != nil {
			_ = rows.Close() //nolint:sqlclosecheck // closed eagerly: the connection is needed again below
			return 0, err
		}
		rules = append(rules, r)
	}
	_ = rows.Close()
	var total int64
	for _, r := range rules {
		cutoff := s.now().Add(-time.Duration(r.days) * 24 * time.Hour).UnixMilli()
		for _, q := range []string{
			`DELETE FROM messages WHERE id IN (SELECT m.id FROM messages m JOIN conversations c ON c.id = m.conversation_id
				JOIN assistants a ON a.id = c.assistant_id WHERE a.orbit_id = ?1 AND m.created_at < ?2 LIMIT 2000)`,
			`DELETE FROM conversations WHERE id IN (SELECT c.id FROM conversations c JOIN assistants a ON a.id = c.assistant_id
				WHERE a.orbit_id = ?1 AND c.updated_at < ?2 AND NOT EXISTS (SELECT 1 FROM messages m WHERE m.conversation_id = c.id) LIMIT 2000)`,
			`DELETE FROM flow_runs WHERE id IN (SELECT id FROM flow_runs WHERE orbit_id = ?1 AND created_at < ?2 AND status NOT IN ('running', 'waiting') LIMIT 500)`,
			`DELETE FROM flow_conversations WHERE id IN (SELECT fc.id FROM flow_conversations fc JOIN flows f ON f.id = fc.flow_id
				WHERE f.orbit_id = ?1 AND fc.updated_at < ?2 AND NOT EXISTS (SELECT 1 FROM flow_runs r WHERE r.conversation_id = fc.id) LIMIT 2000)`,
			`DELETE FROM feedback WHERE target_id IN (SELECT target_id FROM feedback WHERE orbit_id = ?1 AND created_at < ?2 LIMIT 2000)`,
		} {
			for {
				if err := ctx.Err(); err != nil {
					return total, err
				}
				res, err := s.db.W.ExecContext(ctx, q, r.orbit, cutoff)
				if err != nil {
					return total, err
				}
				n, _ := res.RowsAffected()
				total += n
				if n == 0 {
					break
				}
			}
		}
	}
	return total, nil
}
