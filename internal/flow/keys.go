package flow

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"mercury/internal/identity"
)

// KeyPrefix starts every flow Service API key.
const KeyPrefix = "mf-"

// ErrBadAPIKey means the key is unknown or revoked.
var ErrBadAPIKey = errors.New("invalid API key")

// APIKey is a key for running a flow from other programs; the secret itself
// is shown only once, when the key is made.
type APIKey struct {
	ID         string     `json:"id"`
	Name       string     `json:"name"`
	Prefix     string     `json:"prefix"`
	CreatedAt  time.Time  `json:"created_at"`
	LastUsedAt *time.Time `json:"last_used_at,omitempty"`
}

// CreateKey issues a key for the flow.
func (s *Service) CreateKey(ctx context.Context, orbitID, actor, flowID, name string) (*APIKey, string, error) {
	if err := s.require(ctx, orbitID, actor, identity.RoleEditor); err != nil {
		return nil, "", err
	}
	if _, err := s.get(ctx, orbitID, flowID); err != nil {
		return nil, "", err
	}
	name = strings.TrimSpace(name)
	if n := utf8.RuneCountInString(name); n == 0 || n > 60 {
		return nil, "", &identity.ValidationError{Field: "name", Reason: "length", Message: "give the key a name of up to 60 characters"}
	}
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	secret := KeyPrefix + base64.RawURLEncoding.EncodeToString(b)
	h := sha256.Sum256([]byte(secret))
	k := &APIKey{ID: newID(), Name: name, Prefix: secret[:len(KeyPrefix)+6], CreatedAt: s.now()}
	_, err := s.db.W.ExecContext(ctx, `INSERT INTO flow_api_keys(id, orbit_id, flow_id, name, prefix, key_hash, created_by, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`, k.ID, orbitID, flowID, k.Name, k.Prefix, h[:], actor, k.CreatedAt.UnixMilli())
	if err != nil {
		return nil, "", err
	}
	return k, secret, nil
}

// Keys lists the flow's keys without their secrets.
func (s *Service) Keys(ctx context.Context, orbitID, actor, flowID string) ([]APIKey, error) {
	if err := s.require(ctx, orbitID, actor, identity.RoleViewer); err != nil {
		return nil, err
	}
	if _, err := s.get(ctx, orbitID, flowID); err != nil {
		return nil, err
	}
	rows, err := s.db.R.QueryContext(ctx, `SELECT id, name, prefix, created_at, last_used_at FROM flow_api_keys
		WHERE flow_id = ? ORDER BY created_at LIMIT 100`, flowID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []APIKey{}
	for rows.Next() {
		var k APIKey
		var created int64
		var used sql.NullInt64
		if err := rows.Scan(&k.ID, &k.Name, &k.Prefix, &created, &used); err != nil {
			return nil, err
		}
		k.CreatedAt = time.UnixMilli(created)
		if used.Valid {
			t := time.UnixMilli(used.Int64)
			k.LastUsedAt = &t
		}
		out = append(out, k)
	}
	return out, rows.Err()
}

// DeleteKey revokes a key at once.
func (s *Service) DeleteKey(ctx context.Context, orbitID, actor, flowID, keyID string) error {
	if err := s.require(ctx, orbitID, actor, identity.RoleEditor); err != nil {
		return err
	}
	res, err := s.db.W.ExecContext(ctx, `DELETE FROM flow_api_keys WHERE id = ? AND flow_id = ? AND orbit_id = ?`, keyID, flowID, orbitID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return identity.ErrNotFound
	}
	return nil
}

// keyFlow finds the flow a key belongs to and notes that the key was used.
func (s *Service) keyFlow(ctx context.Context, secret string) (orbitID, flowID string, err error) {
	if !strings.HasPrefix(secret, KeyPrefix) {
		return "", "", ErrBadAPIKey
	}
	h := sha256.Sum256([]byte(secret))
	var id string
	err = s.db.R.QueryRowContext(ctx, `SELECT id, orbit_id, flow_id FROM flow_api_keys WHERE key_hash = ?`, h[:]).
		Scan(&id, &orbitID, &flowID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", ErrBadAPIKey
	}
	if err != nil {
		return "", "", err
	}
	// At most once a minute per key: the write lock is shared by everything.
	now := s.now().UnixMilli()
	_, _ = s.db.W.ExecContext(ctx, `UPDATE flow_api_keys SET last_used_at = ? WHERE id = ? AND (last_used_at IS NULL OR last_used_at < ?)`,
		now, id, now-60_000)
	return orbitID, flowID, nil
}

// RunWithKey runs the live version of the key's flow for an end user of the
// calling program. Chat flows keep each end user's conversations apart.
func (s *Service) RunWithKey(ctx context.Context, secret, endUser string, in RunInput,
	onStart func(runID, conversationID string) error, onEvent func(Event)) (*RunResult, error) {
	orbitID, flowID, err := s.keyFlow(ctx, secret)
	if err != nil {
		return nil, err
	}
	endUser = strings.TrimSpace(endUser)
	if utf8.RuneCountInString(endUser) > 120 {
		return nil, &identity.ValidationError{Field: "user", Reason: "length", Message: "user is longer than 120 characters"}
	}
	if endUser == "" {
		f, err := s.get(ctx, orbitID, flowID)
		if err != nil {
			return nil, err
		}
		if f.Kind == "chat" {
			return nil, &identity.ValidationError{Field: "user", Reason: "required", Message: "a chat flow needs user: who is talking, so conversations stay apart"}
		}
		endUser = "api"
	}
	return s.RunAsApp(ctx, orbitID, flowID, "api", endUser, in, onStart, onEvent)
}

// StopWithKey stops a run that the key's flow is doing.
func (s *Service) StopWithKey(ctx context.Context, secret, runID string) error {
	_, flowID, err := s.keyFlow(ctx, secret)
	if err != nil {
		return err
	}
	s.mu.Lock()
	a, ok := s.active[runID]
	s.mu.Unlock()
	if !ok || a.flowID != flowID {
		return identity.ErrNotFound
	}
	a.cancel()
	return nil
}
