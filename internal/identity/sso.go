package identity

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"unicode/utf8"

	"mercury/internal/store"
)

var (
	// ErrSSOSignupClosed: the email has no account, signup is off and no invite is waiting.
	ErrSSOSignupClosed = errors.New("sign-up is closed and there is no invite for this email")
	// ErrSSODomain: the email's domain is not on the allowed list.
	ErrSSODomain = errors.New("email domain is not allowed")
)

// SSOProfile is what the identity provider vouched for. The caller has already
// checked that the email is verified.
type SSOProfile struct {
	Issuer  string
	Subject string
	Email   string
	Name    string
	Locale  string
}

// SSOPolicy is the instance's rules for who may sign in through SSO.
type SSOPolicy struct {
	AllowSignup    bool
	AllowedDomains []string // lower case; empty allows any domain
}

// DeriveKey returns a key bound to label, derived from the master key.
func (s *Service) DeriveKey(label string) []byte { return s.keys.DeriveKey(label) }

// EmailAllowed reports whether the email's domain passes the list.
func (p SSOPolicy) EmailAllowed(email string) bool {
	if len(p.AllowedDomains) == 0 {
		return true
	}
	at := strings.LastIndexByte(email, '@')
	if at < 0 {
		return false
	}
	domain := strings.ToLower(email[at+1:])
	for _, d := range p.AllowedDomains {
		if domain == d {
			return true
		}
	}
	return false
}

// LoginSSO signs in the person behind an ID token and opens a session, as
// Login does. The identity (issuer + subject) wins; else an account with the
// same email is linked to it; else a new account is created when signup is
// open or an invite for that email is waiting.
func (s *Service) LoginSSO(ctx context.Context, p SSOProfile, pol SSOPolicy, meta ClientMeta) (*Session, error) {
	email, err := normalizeEmail(p.Email)
	if err != nil {
		return nil, err
	}
	if !pol.EmailAllowed(email) {
		return nil, ErrSSODomain
	}
	if p.Subject == "" || p.Issuer == "" {
		return nil, ErrInvalidCredentials
	}

	var sess *Session
	var linkEnded []string
	defer func() { s.markRevoked(linkEnded...) }()
	for attempt := 0; attempt < 2; attempt++ {
		var accID string
		var status string
		var orbitID, dek = newID(), []byte(nil)
		err = s.db.R.QueryRowContext(ctx, `SELECT a.id, a.status FROM account_identities i JOIN accounts a ON a.id = i.account_id
			WHERE i.issuer = ? AND i.subject = ?`, p.Issuer, p.Subject).Scan(&accID, &status)
		known := err == nil
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
		if !known {
			err = s.db.R.QueryRowContext(ctx, `SELECT id, status FROM accounts WHERE email = ?`, email).Scan(&accID, &status)
			if errors.Is(err, sql.ErrNoRows) {
				accID = ""
			} else if err != nil {
				return nil, err
			}
			if accID == "" {
				if dek, err = s.keys.NewWrappedDEK(); err != nil {
					return nil, err
				}
			}
		}
		err = s.db.Tx(ctx, func(tx *sql.Tx) error {
			// An attempt may be repeated: start from what the lookup found and
			// leave nothing of an earlier attempt behind.
			accID := accID
			linkEnded = nil
			now := s.now()
			ms := now.UnixMilli()
			if known {
				if status != "active" {
					return ErrAccountDisabled
				}
				if _, err := tx.ExecContext(ctx, `UPDATE account_identities SET last_login_at = ?, email = ? WHERE issuer = ? AND subject = ?`,
					ms, email, p.Issuer, p.Subject); err != nil {
					return err
				}
			} else if accID != "" {
				if status != "active" {
					return ErrAccountDisabled
				}
				if _, err := tx.ExecContext(ctx, `INSERT INTO account_identities(issuer, subject, account_id, email, created_at, last_login_at) VALUES (?, ?, ?, ?, ?, ?)`,
					p.Issuer, p.Subject, accID, email, ms, ms); err != nil {
					return err
				}
				if err := audit(ctx, tx, "", accID, "account.sso.link", p.Issuer, ms); err != nil {
					return err
				}
				// Emails are not verified at registration, so a password set before the
				// real owner arrived may belong to someone else: turn it off and sign
				// every refresh session out. The account continues through SSO.
				var hash string
				if err := tx.QueryRowContext(ctx, `SELECT password_hash FROM accounts WHERE id = ?`, accID).Scan(&hash); err != nil {
					return err
				}
				if hash != "" {
					if _, err := tx.ExecContext(ctx, `UPDATE accounts SET password_hash = '' WHERE id = ?`, accID); err != nil {
						return err
					}
					ended, err := revokeFamilies(ctx, tx, ms, `account_id = ?`, accID)
					if err != nil {
						return err
					}
					linkEnded = ended
					if err := audit(ctx, tx, "", accID, "account.password.disabled", "sso_link:"+p.Issuer, ms); err != nil {
						return err
					}
				}
			} else {
				if !pol.AllowSignup {
					var invites int
					if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM orbit_invites
						WHERE email = ? AND accepted_at IS NULL AND revoked_at IS NULL AND expires_at > ?`, email, ms).Scan(&invites); err != nil {
						return err
					}
					if invites == 0 {
						return ErrSSOSignupClosed
					}
				}
				name := cleanSSOName(p.Name, email)
				locale := "ru"
				if strings.HasPrefix(strings.ToLower(p.Locale), "en") {
					locale = "en"
				}
				accID = newID()
				if _, err := tx.ExecContext(ctx, `INSERT INTO accounts(id, email, password_hash, name, locale, created_at) VALUES (?, ?, ?, ?, ?, ?)`,
					accID, email, "", name, locale, ms); err != nil {
					return err // a concurrent signup of the same email: retry resolves it as a link
				}
				if err := insertOrbit(ctx, tx, orbitID, name, accID, dek, ms); err != nil {
					return err
				}
				if _, err := tx.ExecContext(ctx, `INSERT INTO account_identities(issuer, subject, account_id, email, created_at, last_login_at) VALUES (?, ?, ?, ?, ?, ?)`,
					p.Issuer, p.Subject, accID, email, ms, ms); err != nil {
					return err
				}
				if err := audit(ctx, tx, orbitID, accID, "account.register", accID, ms); err != nil {
					return err
				}
			}
			if err := audit(ctx, tx, "", accID, "account.login.sso", accID, ms); err != nil {
				return err
			}
			acc, err := accountTx(ctx, tx, accID)
			if err != nil {
				return err
			}
			sess, err = s.issueSession(ctx, tx, *acc, newID(), meta)
			return err
		})
		if err == nil || attempt == 1 || !isRace(err) {
			break
		}
	}
	return sess, err
}

func isRace(err error) bool { return store.IsUniqueViolation(err) }

func cleanSSOName(name, email string) string {
	name = strings.TrimSpace(name)
	if name == "" {
		name = email
		if at := strings.IndexByte(email, '@'); at > 0 {
			name = email[:at]
		}
	}
	if utf8.RuneCountInString(name) > 100 {
		name = string([]rune(name)[:100])
	}
	return name
}

// SSOIdentityCount is how many identities an account has linked (tests, the profile page).
func (s *Service) SSOIdentityCount(ctx context.Context, accountID string) (int, error) {
	var n int
	err := s.db.R.QueryRowContext(ctx, `SELECT COUNT(*) FROM account_identities WHERE account_id = ?`, accountID).Scan(&n)
	return n, err
}
