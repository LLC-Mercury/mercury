package identity

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
)

// ResetTTL is how long a password reset link stays valid.
const ResetTTL = 30 * time.Minute

// ErrResetInvalid means a reset link is unknown, expired, already used or
// replaced by a newer one. The cases are not told apart.
var ErrResetInvalid = errors.New("reset link is invalid, expired or already used")

// ResetRequest is what a successful RequestPasswordReset hands to the mailer.
// Token is the only copy of the secret; keep it out of logs.
type ResetRequest struct {
	Token       string
	AccountID   string
	Email       string
	Name        string
	Locale      string
	HasPassword bool
}

// RequestPasswordReset makes a reset token for the account with this email and
// ends the older ones. It returns nil, nil when there is no such account, the
// account is disabled or the email is not an address: the caller answers the
// same in every case, so nobody can find out which emails are registered.
func (s *Service) RequestPasswordReset(ctx context.Context, email string) (*ResetRequest, error) {
	email = strings.ToLower(strings.TrimSpace(email))
	var acc Account
	var hash string
	err := s.db.R.QueryRowContext(ctx, `SELECT id, email, name, locale, status, password_hash FROM accounts WHERE email = ?`, email).
		Scan(&acc.ID, &acc.Email, &acc.Name, &acc.Locale, &acc.Status, &hash)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if acc.Status != "active" {
		return nil, nil
	}
	token, tokenHash, err := newOpaqueToken()
	if err != nil {
		return nil, err
	}
	now := s.now()
	err = s.db.Tx(ctx, func(tx *sql.Tx) error {
		ms := now.UnixMilli()
		if _, err := tx.ExecContext(ctx, `UPDATE password_resets SET used_at = ? WHERE account_id = ? AND used_at IS NULL`, ms, acc.ID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO password_resets(id, account_id, token_hash, expires_at, created_at) VALUES (?, ?, ?, ?, ?)`,
			newID(), acc.ID, tokenHash, now.Add(ResetTTL).UnixMilli(), ms); err != nil {
			return err
		}
		return audit(ctx, tx, "", acc.ID, "account.password.reset_request", acc.ID, ms)
	})
	if err != nil {
		return nil, err
	}
	return &ResetRequest{Token: token, AccountID: acc.ID, Email: acc.Email, Name: acc.Name, Locale: acc.Locale, HasPassword: hash != ""}, nil
}

// CheckPasswordReset reports whether a reset link can still be used, without
// using it (the console asks before it shows the new-password form).
func (s *Service) CheckPasswordReset(ctx context.Context, token string) error {
	if token == "" {
		return ErrResetInvalid
	}
	var expires int64
	var used sql.NullInt64
	var status string
	err := s.db.R.QueryRowContext(ctx, `SELECT r.expires_at, r.used_at, a.status FROM password_resets r JOIN accounts a ON a.id = r.account_id
		WHERE r.token_hash = ?`, hashToken(token)).Scan(&expires, &used, &status)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrResetInvalid
	}
	if err != nil {
		return err
	}
	if used.Valid || expires < s.now().UnixMilli() {
		return ErrResetInvalid
	}
	if status != "active" {
		return ErrAccountDisabled
	}
	return nil
}

// ResetPassword sets a new password with a reset link, once. It applies the
// registration password rules, ends every session of the account (each refresh
// token, so open consoles are signed out) and cancels the account's other
// pending links. An account that never had a password (it signs in through
// single sign-on) gets its first one: the same thing ChangePassword allows,
// which is why the caller must have checked that password sign-in is on.
func (s *Service) ResetPassword(ctx context.Context, token, next string) error {
	if token == "" {
		return ErrResetInvalid
	}
	// Check cheaply first, so a wrong link costs no hash, and a password that is
	// too short is refused before the link is spent.
	if err := s.CheckPasswordReset(ctx, token); err != nil {
		return err
	}
	if err := validatePassword(next); err != nil {
		var ve *ValidationError
		if errors.As(err, &ve) {
			return &ValidationError{"new_password", ve.Reason, ve.Message}
		}
		return err
	}
	newHash, err := s.hasher.Hash(ctx, next)
	if err != nil {
		return err
	}
	var ended []string
	err = s.db.Tx(ctx, func(tx *sql.Tx) error {
		ended = nil // the transaction may run again
		ms := s.now().UnixMilli()
		// The conditional update is what makes the link single-use, also for two
		// requests racing with it.
		var accountID string
		err := tx.QueryRowContext(ctx, `SELECT account_id FROM password_resets WHERE token_hash = ?`, hashToken(token)).Scan(&accountID)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrResetInvalid
		}
		if err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, `UPDATE password_resets SET used_at = ? WHERE token_hash = ? AND used_at IS NULL AND expires_at >= ?`, ms, hashToken(token), ms)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrResetInvalid
		}
		var old, status string
		if err := tx.QueryRowContext(ctx, `SELECT password_hash, status FROM accounts WHERE id = ?`, accountID).Scan(&old, &status); err != nil {
			return err
		}
		if status != "active" {
			return ErrAccountDisabled
		}
		if _, err := tx.ExecContext(ctx, `UPDATE accounts SET password_hash = ? WHERE id = ?`, newHash, accountID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE password_resets SET used_at = ? WHERE account_id = ? AND used_at IS NULL`, ms, accountID); err != nil {
			return err
		}
		if ended, err = revokeFamilies(ctx, tx, ms, `account_id = ?`, accountID); err != nil {
			return err
		}
		action := "account.password.reset"
		if old == "" {
			action = "account.password.set"
		}
		return audit(ctx, tx, "", accountID, action, accountID, ms)
	})
	if err == nil {
		s.markRevoked(ended...)
	}
	return err
}
