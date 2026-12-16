package identity

import (
	"context"
	"database/sql"
	"errors"
	"time"
	"unicode/utf8"
)

// maxUserAgent caps the user agent kept with a session.
const maxUserAgent = 200

// ErrPasswordLoginOff means a first password cannot be set because password
// sign-in is switched off on this server.
var ErrPasswordLoginOff = errors.New("password sign-in is disabled")

// HasPassword tells whether the person chose a password. Accounts created by
// single sign-on have none until they set one.
func (s *Service) HasPassword(ctx context.Context, accountID string) (bool, error) {
	var set sql.NullInt64
	err := s.db.R.QueryRowContext(ctx, `SELECT password_set_at FROM accounts WHERE id = ?`, accountID).Scan(&set)
	if errors.Is(err, sql.ErrNoRows) {
		return false, ErrNotFound
	}
	return set.Valid, err
}

// ChangePassword sets a new password and ends every other session of the
// account, keeping keepSession (the caller's own). An account that has a
// password must give the current one; a single-sign-on account with none sets
// its first, and only when passwordLogin is on.
func (s *Service) ChangePassword(ctx context.Context, accountID, keepSession, current, next string, passwordLogin bool) error {
	var hash string
	var set sql.NullInt64
	err := s.db.R.QueryRowContext(ctx, `SELECT password_hash, password_set_at FROM accounts WHERE id = ?`, accountID).Scan(&hash, &set)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if set.Valid {
		if current == "" {
			return &ValidationError{"current_password", "required", "required"}
		}
		ok, err := s.hasher.Verify(ctx, current, hash)
		if err != nil {
			return err
		}
		if !ok {
			return &ValidationError{"current_password", "wrong", "the current password is wrong"}
		}
	} else if !passwordLogin {
		return ErrPasswordLoginOff
	}
	if err := validatePassword(next); err != nil {
		return &ValidationError{"new_password", err.(*ValidationError).Reason, err.(*ValidationError).Message}
	}
	newHash, err := s.hasher.Hash(ctx, next)
	if err != nil {
		return err
	}
	return s.db.Tx(ctx, func(tx *sql.Tx) error {
		ms := s.now().UnixMilli()
		if _, err := tx.ExecContext(ctx, `UPDATE accounts SET password_hash = ?, password_set_at = ? WHERE id = ?`, newHash, ms, accountID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE refresh_tokens SET revoked_at = ?
			WHERE account_id = ? AND revoked_at IS NULL AND family_id <> ?`, ms, accountID, keepSession); err != nil {
			return err
		}
		action := "account.password"
		if !set.Valid {
			action = "account.password.set"
		}
		return audit(ctx, tx, "", accountID, action, accountID, ms)
	})
}

// SessionInfo is one signed-in browser or device: a refresh-token family.
type SessionInfo struct {
	ID         string    `json:"id"`
	CreatedAt  time.Time `json:"created_at"`
	LastUsedAt time.Time `json:"last_used_at"`
	UserAgent  string    `json:"user_agent,omitempty"`
	IP         string    `json:"ip,omitempty"`
	Current    bool      `json:"current"`
}

// Sessions lists the account's active sessions, newest use first. current is
// the caller's own session.
func (s *Service) Sessions(ctx context.Context, accountID, current string) ([]SessionInfo, error) {
	now := s.now().UnixMilli()
	// A family is active while its newest token is unspent, unrevoked and unexpired.
	rows, err := s.db.R.QueryContext(ctx, `SELECT f.family_id, f.first, t.created_at, COALESCE(t.user_agent, ''), COALESCE(t.ip, '')
		FROM (SELECT family_id, MIN(created_at) AS first, MAX(created_at) AS last FROM refresh_tokens WHERE account_id = ? GROUP BY family_id) f
		JOIN refresh_tokens t ON t.family_id = f.family_id AND t.created_at = f.last AND t.account_id = ?
		WHERE t.used_at IS NULL AND t.revoked_at IS NULL AND t.expires_at > ?
		GROUP BY f.family_id ORDER BY t.created_at DESC`, accountID, accountID, now)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []SessionInfo{}
	for rows.Next() {
		var si SessionInfo
		var first, last int64
		if err := rows.Scan(&si.ID, &first, &last, &si.UserAgent, &si.IP); err != nil {
			return nil, err
		}
		si.CreatedAt, si.LastUsedAt = time.UnixMilli(first), time.UnixMilli(last)
		si.UserAgent = capRunes(si.UserAgent, maxUserAgent)
		si.Current = si.ID == current
		out = append(out, si)
	}
	return out, rows.Err()
}

// RevokeSession ends one session of the account; ErrNotFound when it is not
// an active session of theirs.
func (s *Service) RevokeSession(ctx context.Context, accountID, sessionID string) error {
	return s.db.Tx(ctx, func(tx *sql.Tx) error {
		ms := s.now().UnixMilli()
		res, err := tx.ExecContext(ctx, `UPDATE refresh_tokens SET revoked_at = ?
			WHERE account_id = ? AND family_id = ? AND revoked_at IS NULL`, ms, accountID, sessionID)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrNotFound
		}
		return audit(ctx, tx, "", accountID, "session.revoke", sessionID, ms)
	})
}

// RevokeOtherSessions ends every session except keep, and returns how many.
func (s *Service) RevokeOtherSessions(ctx context.Context, accountID, keep string) (int, error) {
	var n int
	err := s.db.Tx(ctx, func(tx *sql.Tx) error {
		ms := s.now().UnixMilli()
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(DISTINCT family_id) FROM refresh_tokens
			WHERE account_id = ? AND revoked_at IS NULL AND used_at IS NULL AND expires_at > ? AND family_id <> ?`, accountID, ms, keep).Scan(&n); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE refresh_tokens SET revoked_at = ?
			WHERE account_id = ? AND revoked_at IS NULL AND family_id <> ?`, ms, accountID, keep); err != nil {
			return err
		}
		if n == 0 {
			return nil
		}
		return audit(ctx, tx, "", accountID, "session.revoke_others", keep, ms)
	})
	return n, err
}

func capRunes(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	return string(r[:n])
}
