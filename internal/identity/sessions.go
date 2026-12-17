package identity

import (
	"context"
	"database/sql"
	"errors"
	"sync"
	"time"
)

// Access tokens are stateless JWTs, but they carry the session (refresh-token
// family) they were issued for in the sid claim. CheckAccess adds the state:
// a token whose session was revoked (logout, refresh reuse, "sign out this
// device", a password change, an SSO link) or whose account is disabled is
// refused at once, not when it expires.
//
// Cost: the revoking code path records the family in an in-process set, so
// the process that handled the revocation refuses the token immediately. Other
// processes sharing the database (MERCURY_MODE=api / worker replicas) look the
// session up in the database, and remember the answer for SessionCacheTTL, so
// they see a revocation within a few seconds and the database is asked at most
// once per session per interval.
//
// Tokens issued before the sid claim existed carry no session; they stay valid
// until they expire (at most AccessTTL), apart from the disabled-account check.

// DefaultSessionCacheTTL is how long a database answer about a session is reused.
const DefaultSessionCacheTTL = 3 * time.Second

// ErrSessionRevoked means the access token is well-formed but its session was ended.
var ErrSessionRevoked = errors.New("session revoked")

type liveEntry struct {
	err   error // nil: live
	until time.Time
}

type sessionState struct {
	mu      sync.Mutex
	revoked map[string]time.Time // family id -> when we learned of it
	live    map[string]liveEntry // cache key -> last database answer
	ttl     time.Duration
}

// SetSessionCacheTTL changes how long database answers about sessions are
// cached (0 asks the database every time). For tests and tuning.
func (s *Service) SetSessionCacheTTL(d time.Duration) {
	s.sess.mu.Lock()
	s.sess.ttl = d
	s.sess.mu.Unlock()
}

// markRevoked records ended sessions in this process.
func (s *Service) markRevoked(families ...string) {
	if len(families) == 0 {
		return
	}
	now := s.now()
	s.sess.mu.Lock()
	defer s.sess.mu.Unlock()
	if s.sess.revoked == nil {
		s.sess.revoked = map[string]time.Time{}
	}
	// An entry is only needed while tokens of the session can still be alive.
	for f, at := range s.sess.revoked {
		if now.Sub(at) > AccessTTL+time.Minute {
			delete(s.sess.revoked, f)
		}
	}
	for _, f := range families {
		s.sess.revoked[f] = now
	}
}

// revokeFamilies ends the active sessions matched by where (a condition on
// refresh_tokens) inside tx and returns their ids, which the caller passes to
// markRevoked once the transaction has committed.
func revokeFamilies(ctx context.Context, tx *sql.Tx, ms int64, where string, args ...any) ([]string, error) {
	rows, err := tx.QueryContext(ctx, `SELECT DISTINCT family_id FROM refresh_tokens WHERE revoked_at IS NULL AND `+where, args...) //nolint:gosec // only placeholders and fixed identifiers are concatenated; values are bound arguments
	if err != nil {
		return nil, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close() //nolint:sqlclosecheck // closed eagerly: the connection is needed again below
			return nil, err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, err
	}
	_ = rows.Close()
	if len(ids) == 0 {
		return nil, nil
	}
	_, err = tx.ExecContext(ctx, `UPDATE refresh_tokens SET revoked_at = ? WHERE revoked_at IS NULL AND `+where, append([]any{ms}, args...)...) //nolint:gosec // only placeholders and fixed identifiers are concatenated; values are bound arguments
	return ids, err
}

// CheckAccess verifies an access token and that its session and account are
// still good. It returns ErrInvalidToken (bad token), ErrSessionRevoked or
// ErrAccountDisabled.
func (s *Service) CheckAccess(ctx context.Context, token string) (account, session string, err error) {
	account, session, err = s.tokens.VerifySession(token)
	if err != nil {
		return "", "", err
	}
	if err := s.checkLive(ctx, account, session); err != nil {
		return "", "", err
	}
	return account, session, nil
}

// SessionLive re-checks a session for a long-lived connection.
func (s *Service) SessionLive(ctx context.Context, account, session string) error {
	return s.checkLive(ctx, account, session)
}

func (s *Service) checkLive(ctx context.Context, account, session string) error {
	now := s.now()
	key := account + "|" + session
	s.sess.mu.Lock()
	if session != "" {
		if _, ok := s.sess.revoked[session]; ok {
			s.sess.mu.Unlock()
			return ErrSessionRevoked
		}
	}
	if e, ok := s.sess.live[key]; ok && now.Before(e.until) {
		s.sess.mu.Unlock()
		return e.err
	}
	ttl := s.sess.ttl
	s.sess.mu.Unlock()

	var revokedRows int
	var status string
	err := s.db.R.QueryRowContext(ctx, `SELECT
		(SELECT COUNT(*) FROM refresh_tokens WHERE family_id = ?1 AND revoked_at IS NOT NULL AND ?1 <> ''),
		COALESCE((SELECT status FROM accounts WHERE id = ?2), '')`, session, account).Scan(&revokedRows, &status)
	if err != nil {
		return err // fail closed on a database error, without caching it
	}
	var verdict error
	switch {
	case revokedRows > 0:
		verdict = ErrSessionRevoked
		s.markRevoked(session)
	case status != "active":
		verdict = ErrAccountDisabled
	}
	s.sess.mu.Lock()
	if s.sess.live == nil || len(s.sess.live) > 10000 {
		s.sess.live = map[string]liveEntry{}
	}
	s.sess.live[key] = liveEntry{err: verdict, until: now.Add(ttl)}
	s.sess.mu.Unlock()
	return verdict
}
