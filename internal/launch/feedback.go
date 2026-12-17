package launch

import (
	"context"

	"mercury/internal/identity"
)

// Rate records an end user's like (1) or dislike (-1) of one of their own
// answers; 0 takes the rating back. endUser is stored exactly as the
// conversation or run keeps it ("v:…", "api:…").
func (s *Service) Rate(ctx context.Context, p *Page, endUser, targetID string, rating int, comment string) error {
	if !p.Site.Feedback {
		return identity.ErrForbidden
	}
	var q string
	switch p.Kind {
	case KindAssistant:
		q = `SELECT 1 FROM messages m JOIN conversations c ON c.id = m.conversation_id WHERE m.id = ? AND c.assistant_id = ? AND c.end_user = ?`
	default:
		q = `SELECT 1 FROM flow_runs WHERE id = ? AND flow_id = ? AND end_user = ?`
	}
	var one int
	if err := s.db.R.QueryRowContext(ctx, q, targetID, p.ID, endUser).Scan(&one); err != nil {
		return notFound(err)
	}
	return s.rate(ctx, p.OrbitID, p.ID, endUser, targetID, rating, comment)
}

// RateAsMember lets someone in the console rate an answer while reviewing logs.
func (s *Service) RateAsMember(ctx context.Context, orbitID, actor, appID, targetID string, rating int, comment string) error {
	if err := s.require(ctx, orbitID, actor, identity.RoleViewer); err != nil {
		return err
	}
	a, err := s.app(ctx, orbitID, appID)
	if err != nil {
		return err
	}
	q := `SELECT 1 FROM messages m JOIN conversations c ON c.id = m.conversation_id WHERE m.id = ? AND c.assistant_id = ?`
	if a.Kind != KindAssistant {
		q = `SELECT 1 FROM flow_runs WHERE id = ? AND flow_id = ?`
	}
	var one int
	if err := s.db.R.QueryRowContext(ctx, q, targetID, appID).Scan(&one); err != nil {
		return notFound(err)
	}
	return s.rate(ctx, orbitID, appID, actor, targetID, rating, comment)
}

func (s *Service) rate(ctx context.Context, orbitID, appID, author, targetID string, rating int, comment string) error {
	comment, err := cleanText("comment", comment, 0, 1000)
	if err != nil {
		return err
	}
	switch rating {
	case 0:
		_, err = s.db.W.ExecContext(ctx, `DELETE FROM feedback WHERE target_id = ?`, targetID)
	case 1, -1:
		_, err = s.db.W.ExecContext(ctx, `INSERT INTO feedback(target_id, app_id, orbit_id, rating, comment, author, created_at) VALUES (?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(target_id) DO UPDATE SET rating = excluded.rating, comment = excluded.comment, author = excluded.author, created_at = excluded.created_at`,
			targetID, appID, orbitID, rating, comment, author, s.now().UnixMilli())
	default:
		return validation("rating", "invalid", "1, -1 or 0")
	}
	return err
}

// Ratings returns the ratings of the given answers, for showing them again.
func (s *Service) Ratings(ctx context.Context, ids []string) map[string]int {
	out := map[string]int{}
	for start := 0; start < len(ids); start += 400 {
		part := ids[start:min(start+400, len(ids))]
		args := make([]any, len(part))
		marks := make([]byte, 0, len(part)*2)
		for i, id := range part {
			args[i] = id
			if i > 0 {
				marks = append(marks, ',')
			}
			marks = append(marks, '?')
		}
		rows, err := s.db.R.QueryContext(ctx, `SELECT target_id, rating FROM feedback WHERE target_id IN (`+string(marks)+`)`, args...) //nolint:gosec // only placeholders and fixed identifiers are concatenated; values are bound arguments
		if err != nil {
			return out
		}
		for rows.Next() {
			var id string
			var r int
			if rows.Scan(&id, &r) == nil {
				out[id] = r
			}
		}
		_ = rows.Close() //nolint:sqlclosecheck // closed eagerly: the connection is needed again below
	}
	return out
}
