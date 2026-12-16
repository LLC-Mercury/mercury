package studio

import (
	"context"
	"database/sql"
	"strings"
	"time"

	"mercury/internal/llm"
	"mercury/internal/moderation"
)

// SetModerator connects content moderation: every turn of an app that
// switched it on is checked before the model runs and again on the answer.
func (s *Service) SetModerator(g moderation.Guard) { s.guard = g }

// Moderate runs a /moderations call through one of the orbit's providers. It
// is what the "model" moderation provider uses (see moderation.Models).
func (s *Service) Moderate(ctx context.Context, orbitID, credID, model, text string) (bool, string, error) {
	p, err := s.provider(ctx, orbitID, credID)
	if err != nil {
		return false, "", err
	}
	m, err := llm.ModeratorOf(p)
	if err != nil {
		return false, "", err
	}
	return m.Moderate(ctx, model, text)
}

// noteOf joins the notes of the checks of one turn.
func noteOf(parts ...string) string {
	var out []string
	for _, p := range parts {
		if p != "" {
			out = append(out, p)
		}
	}
	return strings.Join(out, "; ")
}

func labelled(point string, v moderation.Verdict) string {
	if n := v.Note(); n != "" {
		return point + ": " + n
	}
	return ""
}

// answerModerated ends a turn whose question was flagged: the end user gets
// the app's preset reply and the turn is recorded as moderated, with no model
// call and no cost.
func (s *Service) answerModerated(ctx context.Context, rt runtime, o owner, convID, query string, res *ChatResult,
	v moderation.Verdict, onDelta func(string) error) (*ChatResult, error) {
	started := s.now()
	res.Status, res.Answer, res.Moderated = "done", v.Reply, moderation.PointInput
	err := onDelta(v.Reply)
	if err != nil && ctx.Err() != nil {
		res.Status, err = "stopped", nil
	}
	res.LatencyMS = s.now().Sub(started).Milliseconds()
	saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	at := s.now()
	c := 0.0
	res.Cost = &c
	saveErr := s.db.TxCommitted(saveCtx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(saveCtx, `INSERT INTO messages(id, conversation_id, query, answer, status, error, model, tokens_in, tokens_out,
			latency_ms, cost_micros, moderated, moderation_note, created_at) VALUES (?, ?, ?, ?, ?, '', '', 0, 0, ?, 0, 'input', ?, ?)`,
			res.MessageID, convID, query, res.Answer, res.Status, res.LatencyMS, v.Note(), at.UnixMilli()); err != nil {
			return err
		}
		if _, err := tx.ExecContext(saveCtx, `UPDATE conversations SET updated_at = ? WHERE id = ?`, at.UnixMilli(), convID); err != nil {
			return err
		}
		return recordUsage(saveCtx, tx, rt.orbitID, month(at), rt.assistantID, o.source, llm.Usage{}, 0, true)
	})
	if saveErr != nil {
		return res, saveErr
	}
	return res, err
}
