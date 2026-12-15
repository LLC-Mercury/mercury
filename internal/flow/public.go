package flow

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"time"

	"mercury/internal/identity"
)

// PublicLink is a flow's public page.
type PublicLink struct {
	Enabled bool   `json:"enabled"`
	Code    string `json:"code,omitempty"`
}

// SetPublicLink turns the public page on or off; a new link replaces the old
// one, so the old address stops working.
func (s *Service) SetPublicLink(ctx context.Context, orbitID, actor, id string, enabled, newCode bool) (*Flow, error) {
	if err := s.require(ctx, orbitID, actor, identity.RoleEditor); err != nil {
		return nil, err
	}
	f, err := s.get(ctx, orbitID, id)
	if err != nil {
		return nil, err
	}
	if enabled && f.Live == nil {
		return nil, ErrNotPublished
	}
	code := f.Public.Code
	if code == "" || newCode {
		b := make([]byte, 12)
		_, _ = rand.Read(b)
		code = base64.RawURLEncoding.EncodeToString(b)
	}
	if _, err := s.db.W.ExecContext(ctx, `UPDATE flows SET public_enabled = ?, public_code = ? WHERE id = ?`, enabled, code, id); err != nil {
		return nil, err
	}
	return s.get(ctx, orbitID, id)
}

// AppForm is what an end user's page needs to know to run a flow.
type AppForm struct {
	Kind   string       `json:"kind"`
	Inputs []InputField `json:"inputs"`
}

// LiveForm returns the input fields of the live version.
func (s *Service) LiveForm(ctx context.Context, orbitID, id string) (*AppForm, error) {
	f, err := s.get(ctx, orbitID, id)
	if err != nil {
		return nil, err
	}
	if f.Live == nil {
		return nil, ErrNotPublished
	}
	var raw string
	if err := s.db.R.QueryRowContext(ctx, `SELECT graph_json FROM flow_versions WHERE id = ?`, f.Live.ID).Scan(&raw); err != nil {
		return nil, err
	}
	g, err := ParseGraph([]byte(raw))
	if err != nil {
		return nil, err
	}
	form := &AppForm{Kind: f.Kind, Inputs: []InputField{}}
	for _, n := range g.Nodes {
		if n.Type != "start" || n.Parent != "" {
			continue
		}
		var st startNode
		if json.Unmarshal(n.Data, &st) == nil && st.Inputs != nil {
			form.Inputs = st.Inputs
		}
	}
	return form, nil
}

// StopAsApp stops a run an end user started.
func (s *Service) StopAsApp(flowID, endUser, runID string) error {
	s.mu.Lock()
	a, ok := s.active[runID]
	s.mu.Unlock()
	if !ok || a.flowID != flowID || a.endUser != endUser {
		return identity.ErrNotFound
	}
	a.cancel()
	return nil
}

// AppConversations lists an end user's conversations with a chat flow.
func (s *Service) AppConversations(ctx context.Context, flowID, endUser string) ([]Conversation, error) {
	rows, err := s.db.R.QueryContext(ctx, `SELECT id, title, created_at, updated_at FROM flow_conversations
		WHERE flow_id = ? AND end_user = ? ORDER BY updated_at DESC LIMIT 100`, flowID, endUser)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Conversation{}
	for rows.Next() {
		var c Conversation
		var created, updated int64
		if err := rows.Scan(&c.ID, &c.Title, &created, &updated); err != nil {
			return nil, err
		}
		c.CreatedAt, c.UpdatedAt = time.UnixMilli(created), time.UnixMilli(updated)
		out = append(out, c)
	}
	return out, rows.Err()
}

// Turn is one question and answer of a chat flow conversation.
type Turn struct {
	ID        string    `json:"id"`
	Query     string    `json:"query"`
	Answer    string    `json:"answer"`
	Status    string    `json:"status"`
	Error     string    `json:"error,omitempty"`
	LatencyMS int64     `json:"latency_ms"`
	Rating    int       `json:"rating,omitempty"`
	CreatedAt time.Time `json:"created_at"`
}

// AppMessages returns the turns of an end user's conversation.
func (s *Service) AppMessages(ctx context.Context, flowID, endUser, convID string) ([]Turn, error) {
	if err := s.ownConversation(ctx, flowID, "", endUser, convID); err != nil {
		return nil, err
	}
	rows, err := s.db.R.QueryContext(ctx, `SELECT r.id, r.query, r.answer, r.status, r.error, r.elapsed_ms, COALESCE(f.rating, 0), r.created_at
		FROM flow_runs r LEFT JOIN feedback f ON f.target_id = r.id WHERE r.conversation_id = ? ORDER BY r.created_at LIMIT 1000`, convID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Turn{}
	for rows.Next() {
		var t Turn
		var at int64
		if err := rows.Scan(&t.ID, &t.Query, &t.Answer, &t.Status, &t.Error, &t.LatencyMS, &t.Rating, &at); err != nil {
			return nil, err
		}
		t.CreatedAt = time.UnixMilli(at)
		out = append(out, t)
	}
	return out, rows.Err()
}

// AppDeleteConversation removes an end user's conversation and its runs.
func (s *Service) AppDeleteConversation(ctx context.Context, flowID, endUser, convID string) error {
	if err := s.ownConversation(ctx, flowID, "", endUser, convID); err != nil {
		return err
	}
	_, err := s.db.W.ExecContext(ctx, `DELETE FROM flow_conversations WHERE id = ?`, convID)
	return err
}

// KeyForm describes the flow behind a Service API key: its name and the
// input fields of its live version.
func (s *Service) KeyForm(ctx context.Context, secret string) (string, *AppForm, error) {
	orbitID, flowID, err := s.keyFlow(ctx, secret)
	if err != nil {
		return "", nil, err
	}
	f, err := s.get(ctx, orbitID, flowID)
	if err != nil {
		return "", nil, err
	}
	form, err := s.LiveForm(ctx, orbitID, flowID)
	return f.Name, form, err
}
