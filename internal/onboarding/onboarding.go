// Package onboarding computes the "Get started" checklist of an orbit from real
// data and remembers, per person and orbit, whether the card is collapsed or
// dismissed. The four tasks are never stored: they are one cheap query, so
// the card is right on every device.
package onboarding

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"mercury/internal/identity"
	"mercury/internal/store"
)

// Task ids, in the order the card shows them.
const (
	TaskProvider  = "provider"  // a model provider is connected
	TaskApp       = "app"       // an assistant, agent or flow exists
	TaskKnowledge = "knowledge" // a knowledge base exists
	TaskPublish   = "publish"   // an app is published or an API key exists
)

// Card states a person can choose.
const (
	StateOpen      = ""
	StateCollapsed = "collapsed"
	StateDismissed = "dismissed"
)

// Task is one step of the checklist.
type Task struct {
	ID   string `json:"id"`
	Done bool   `json:"done"`
}

// Checklist is the answer of the endpoint.
type Checklist struct {
	Tasks []Task `json:"tasks"`
	Done  int    `json:"done"`
	Total int    `json:"total"`
	// State is the person's choice for this orbit: "", "collapsed" or "dismissed".
	State string `json:"state"`
	// Visible is false once everything is done or the person dismissed the card.
	Visible bool `json:"visible"`
}

// Service computes checklists.
type Service struct {
	db  *store.DB
	ids *identity.Service
	now func() time.Time
}

// New builds the service.
func New(db *store.DB, ids *identity.Service) *Service {
	return &Service{db: db, ids: ids, now: time.Now}
}

// Get returns the checklist for a member of the orbit.
func (s *Service) Get(ctx context.Context, orbitID, actor string) (Checklist, error) {
	if _, err := s.ids.Role(ctx, orbitID, actor); err != nil {
		return Checklist{}, err
	}
	var prov, app, kb, pub int
	err := s.db.R.QueryRowContext(ctx, `SELECT
		CASE WHEN EXISTS (SELECT 1 FROM provider_credentials WHERE orbit_id = ?1) THEN 1 ELSE 0 END,
		CASE WHEN EXISTS (SELECT 1 FROM assistants WHERE orbit_id = ?1) OR EXISTS (SELECT 1 FROM flows WHERE orbit_id = ?1) THEN 1 ELSE 0 END,
		CASE WHEN EXISTS (SELECT 1 FROM libraries WHERE orbit_id = ?1) THEN 1 ELSE 0 END,
		CASE WHEN EXISTS (SELECT 1 FROM assistants WHERE orbit_id = ?1 AND public_enabled = 1)
		       OR EXISTS (SELECT 1 FROM flows WHERE orbit_id = ?1 AND public_enabled = 1)
		       OR EXISTS (SELECT 1 FROM api_keys WHERE orbit_id = ?1)
		       OR EXISTS (SELECT 1 FROM flow_api_keys WHERE orbit_id = ?1) THEN 1 ELSE 0 END`, orbitID).Scan(&prov, &app, &kb, &pub)
	if err != nil {
		return Checklist{}, err
	}
	c := Checklist{Tasks: []Task{{TaskProvider, prov == 1}, {TaskApp, app == 1}, {TaskKnowledge, kb == 1}, {TaskPublish, pub == 1}}}
	c.Total = len(c.Tasks)
	for _, t := range c.Tasks {
		if t.Done {
			c.Done++
		}
	}
	err = s.db.R.QueryRowContext(ctx, `SELECT state FROM onboarding_state WHERE orbit_id = ? AND account_id = ?`, orbitID, actor).Scan(&c.State)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return Checklist{}, err
	}
	c.Visible = c.Done < c.Total && c.State != StateDismissed
	return c, nil
}

// Set stores the person's choice. "" opens the card again.
func (s *Service) Set(ctx context.Context, orbitID, actor, state string) error {
	if _, err := s.ids.Role(ctx, orbitID, actor); err != nil {
		return err
	}
	switch state {
	case StateOpen:
		_, err := s.db.W.ExecContext(ctx, `DELETE FROM onboarding_state WHERE orbit_id = ? AND account_id = ?`, orbitID, actor)
		return err
	case StateCollapsed, StateDismissed:
		_, err := s.db.W.ExecContext(ctx, `INSERT INTO onboarding_state(orbit_id, account_id, state, updated_at) VALUES (?, ?, ?, ?)
			ON CONFLICT(orbit_id, account_id) DO UPDATE SET state = excluded.state, updated_at = excluded.updated_at`,
			orbitID, actor, state, s.now().UnixMilli())
		return err
	}
	return &identity.ValidationError{Field: "state", Reason: "invalid", Message: "state must be empty, collapsed or dismissed"}
}
