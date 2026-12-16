package studio

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
	"time"

	"mercury/internal/llm"
)

// Annotator finds a ready answer for a question (Launchpad annotations).
type Annotator interface {
	Annotated(ctx context.Context, appID, query string) (id, answer string, ok bool)
}

// SetAnnotator turns ready answers on.
func (s *Service) SetAnnotator(a Annotator) { s.annotator = a }

type readyAnswer struct{ id, answer string }

// answerReady gives a ready answer: no model call, no tokens, no cost.
func (s *Service) answerReady(ctx context.Context, rt runtime, o owner, convID, query string, res *ChatResult,
	ready *readyAnswer, onDelta func(string) error) (*ChatResult, error) {
	started := s.now()
	res.Status, res.Answer, res.Annotated = "done", ready.answer, true
	err := onDelta(ready.answer)
	if err != nil && ctx.Err() != nil {
		res.Status, err = "stopped", nil
	}
	res.LatencyMS = s.now().Sub(started).Milliseconds()
	saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	at := s.now()
	zero := int64(0)
	c := 0.0
	res.Cost = &c
	saveErr := s.db.TxCommitted(saveCtx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(saveCtx, `INSERT INTO messages(id, conversation_id, query, answer, status, error, model, tokens_in, tokens_out,
			latency_ms, cost_micros, annotation_id, created_at) VALUES (?, ?, ?, ?, ?, '', '', 0, 0, ?, ?, ?, ?)`,
			res.MessageID, convID, query, res.Answer, res.Status, res.LatencyMS, zero, ready.id, at.UnixMilli()); err != nil {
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

const followUpPrompt = `Suggest exactly three short questions the user might ask next, following the conversation below.
Write them in the language of the user's question, each under 80 characters, without numbering.
Reply with a JSON array of three strings and nothing else.`

// FollowUps suggests three next questions after one of the end user's answers.
func (s *Service) FollowUps(ctx context.Context, v Visitor, messageID string) ([]string, error) {
	rt, err := s.endUser(ctx, v)
	if err != nil {
		return nil, err
	}
	var query, answer string
	err = s.db.R.QueryRowContext(ctx, `SELECT m.query, m.answer FROM messages m JOIN conversations c ON c.id = m.conversation_id
		WHERE m.id = ? AND c.assistant_id = ? AND c.end_user = ? AND m.status = 'done'`, messageID, rt.assistantID, v.user).Scan(&query, &answer)
	if err != nil {
		return nil, notFound(err)
	}
	source := "web"
	if v.code == "" {
		source = "api"
	}
	req := llm.Request{
		Model:  rt.config.Model,
		System: followUpPrompt,
		Messages: []llm.Message{{Role: "user", Content: "User asked: " + truncateRunes(query, 2000) +
			"\n\nAssistant answered: " + truncateRunes(answer, 4000)}},
		Params: llm.Params{Temperature: ptr(0.7), MaxTokens: 300},
	}
	g, err := s.Generate(ctx, rt.orbitID, rt.assistantID, source, rt.config.CredentialID, req, nil)
	if err != nil {
		return nil, err
	}
	return parseFollowUps(g.Text), nil
}

func ptr[T any](v T) *T { return &v }

// parseFollowUps reads the model's JSON array, or failing that its lines.
func parseFollowUps(text string) []string {
	text = strings.TrimSpace(text)
	if i, j := strings.Index(text, "["), strings.LastIndex(text, "]"); i >= 0 && j > i {
		var list []string
		if json.Unmarshal([]byte(text[i:j+1]), &list) == nil {
			return cleanFollowUps(list)
		}
	}
	return cleanFollowUps(strings.Split(text, "\n"))
}

func cleanFollowUps(list []string) []string {
	out := []string{}
	for _, q := range list {
		q = strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(q), "-•*0123456789.) \""))
		q = strings.TrimRight(q, "\",")
		if q == "" || len([]rune(q)) > 160 {
			continue
		}
		out = append(out, q)
		if len(out) == 3 {
			break
		}
	}
	return out
}
