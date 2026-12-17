// Package identity owns accounts, sessions, orbits (workspaces) and membership.
package identity

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/mail"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"mercury/internal/secrets"
	"mercury/internal/store"
)

// Roles inside an orbit, from most to least privileged.
const (
	RoleOwner  = "owner"
	RoleAdmin  = "admin"
	RoleEditor = "editor"
	RoleViewer = "viewer"
)

var (
	ErrEmailTaken         = errors.New("email already registered")
	ErrInvalidCredentials = errors.New("invalid email or password")
	ErrAccountDisabled    = errors.New("account disabled")
	ErrRefreshInvalid     = errors.New("refresh token invalid or expired")
	ErrRefreshReused      = errors.New("refresh token reuse detected")
	ErrNotFound           = errors.New("not found")
	ErrForbidden          = errors.New("forbidden")
)

// ValidationError describes a bad input field. Reason is a stable code the
// console translates (invalid, required, too_short, too_long).
type ValidationError struct {
	Field   string
	Reason  string
	Message string
}

func (e *ValidationError) Error() string { return e.Field + ": " + e.Message }

type Account struct {
	ID        string    `json:"id"`
	Email     string    `json:"email"`
	Name      string    `json:"name"`
	Locale    string    `json:"locale"`
	Status    string    `json:"-"`
	CreatedAt time.Time `json:"created_at"`
}

type Orbit struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	Plan      string    `json:"plan"`
	Role      string    `json:"role,omitempty"`
	CreatedAt time.Time `json:"created_at"`
}

type Member struct {
	AccountID string    `json:"account_id"`
	Email     string    `json:"email"`
	Name      string    `json:"name"`
	Role      string    `json:"role"`
	JoinedAt  time.Time `json:"joined_at"`
	// CustomRole is the member's custom role ({id, name}), or null; Role is
	// then its base role. CustomRoleID repeats its ID for older consoles.
	CustomRoleID string   `json:"custom_role_id,omitempty"`
	CustomRole   *RoleRef `json:"custom_role"`
}

// RoleRef names a custom role.
type RoleRef struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// Session is what a successful login, registration or refresh returns.
type Session struct {
	Account          Account
	AccessToken      string
	AccessExpiresAt  time.Time
	RefreshToken     string
	RefreshExpiresAt time.Time
}

// ClientMeta is recorded with refresh tokens for the "active sessions" view.
type ClientMeta struct {
	UserAgent string
	IP        string
}

type RegisterInput struct {
	Email     string
	Password  string
	Name      string
	Locale    string
	OrbitName string
}

// Service implements identity use cases.
type Service struct {
	db        *store.DB
	keys      *secrets.Keyring
	hasher    *PasswordHasher
	tokens    *TokenIssuer
	now       func() time.Time
	dummyOnce sync.Once
	dummyHash string
	rolesVer  versions
	sess      sessionState
}

// NewService wires the identity service. now may be nil (time.Now).
func NewService(db *store.DB, keys *secrets.Keyring, hasher *PasswordHasher, now func() time.Time) (*Service, error) {
	if now == nil {
		now = time.Now
	}
	s := &Service{
		db:     db,
		keys:   keys,
		hasher: hasher,
		tokens: NewTokenIssuer(keys.DeriveKey("jwt-signing-v1"), now),
		now:    now,
	}
	s.sess.ttl = DefaultSessionCacheTTL
	return s, nil
}

// dummy returns a throwaway hash, built on first use rather than at startup
// (one Argon2 run costs ~19 MiB, which would inflate idle memory).
func (s *Service) dummy(ctx context.Context) string {
	s.dummyOnce.Do(func() {
		s.dummyHash, _ = s.hasher.Hash(ctx, "mercury-dummy-password")
	})
	return s.dummyHash
}

// VerifyAccess validates an access token and returns the account ID.
func (s *Service) VerifyAccess(token string) (string, error) { return s.tokens.Verify(token) }

// VerifyAccessSession is VerifyAccess that also returns the session (the
// refresh-token family) the token was issued for.
func (s *Service) VerifyAccessSession(token string) (account, session string, err error) {
	return s.tokens.VerifySession(token)
}

func normalizeEmail(email string) (string, error) {
	email = strings.TrimSpace(email)
	addr, err := mail.ParseAddress(email)
	if err != nil || addr.Address != email || len(email) > 254 {
		return "", &ValidationError{"email", "invalid", "invalid email"}
	}
	return strings.ToLower(email), nil
}

func validatePassword(p string) error {
	n := utf8.RuneCountInString(p)
	if n < 8 {
		return &ValidationError{"password", "too_short", "must be at least 8 characters"}
	}
	if len(p) > 1024 {
		return &ValidationError{"password", "too_long", "too long"}
	}
	return nil
}

func cleanName(field, v string, max int) (string, error) {
	v = strings.TrimSpace(v)
	if v == "" {
		return "", &ValidationError{field, "required", "required"}
	}
	if utf8.RuneCountInString(v) > max {
		return "", &ValidationError{field, "too_long", fmt.Sprintf("at most %d characters", max)}
	}
	return v, nil
}

// Register creates an account, its first orbit (owner) and the orbit's data key.
func (s *Service) Register(ctx context.Context, in RegisterInput, meta ClientMeta) (*Session, error) {
	email, err := normalizeEmail(in.Email)
	if err != nil {
		return nil, err
	}
	if err := validatePassword(in.Password); err != nil {
		return nil, err
	}
	name, err := cleanName("name", in.Name, 100)
	if err != nil {
		return nil, err
	}
	orbitName := strings.TrimSpace(in.OrbitName)
	if orbitName == "" {
		orbitName = name
	}
	if orbitName, err = cleanName("orbit_name", orbitName, 100); err != nil {
		return nil, err
	}
	locale := in.Locale
	if locale != "en" {
		locale = "ru"
	}

	hash, err := s.hasher.Hash(ctx, in.Password)
	if err != nil {
		return nil, err
	}
	dek, err := s.keys.NewWrappedDEK()
	if err != nil {
		return nil, err
	}

	now := s.now()
	acc := Account{ID: newID(), Email: email, Name: name, Locale: locale, Status: "active", CreatedAt: now.Truncate(time.Millisecond)}
	orbitID := newID()
	var sess *Session
	err = s.db.Tx(ctx, func(tx *sql.Tx) error {
		ms := now.UnixMilli()
		if _, err := tx.ExecContext(ctx, `INSERT INTO accounts(id, email, password_hash, name, locale, created_at) VALUES (?, ?, ?, ?, ?, ?)`,
			acc.ID, acc.Email, hash, acc.Name, acc.Locale, ms); err != nil {
			if store.IsUniqueViolation(err) {
				return ErrEmailTaken
			}
			return err
		}
		if err := insertOrbit(ctx, tx, orbitID, orbitName, acc.ID, dek, ms); err != nil {
			return err
		}
		if err := audit(ctx, tx, orbitID, acc.ID, "account.register", acc.ID, ms); err != nil {
			return err
		}
		sess, err = s.issueSession(ctx, tx, acc, newID(), meta)
		return err
	})
	if err != nil {
		return nil, err
	}
	return sess, nil
}

func insertOrbit(ctx context.Context, tx *sql.Tx, id, name, ownerID string, dek []byte, ms int64) error {
	if _, err := tx.ExecContext(ctx, `INSERT INTO orbits(id, name, created_at) VALUES (?, ?, ?)`, id, name, ms); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO orbit_members(orbit_id, account_id, role, joined_at) VALUES (?, ?, ?, ?)`,
		id, ownerID, RoleOwner, ms); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO secrets_keys(orbit_id, wrapped_dek, created_at) VALUES (?, ?, ?)`, id, dek, ms)
	return err
}

// Login checks credentials and opens a new session (new refresh-token family).
func (s *Service) Login(ctx context.Context, email, password string, meta ClientMeta) (*Session, error) {
	email = strings.ToLower(strings.TrimSpace(email))
	var acc Account
	var hash string
	var created int64
	err := s.db.R.QueryRowContext(ctx, `SELECT id, email, password_hash, name, locale, status, created_at FROM accounts WHERE email = ?`, email).
		Scan(&acc.ID, &acc.Email, &hash, &acc.Name, &acc.Locale, &acc.Status, &created)
	if errors.Is(err, sql.ErrNoRows) {
		// Run one Argon2 verify anyway, so timing does not reveal whether the email exists.
		_, _ = s.hasher.Verify(ctx, password, s.dummy(ctx))
		return nil, ErrInvalidCredentials
	}
	if err != nil {
		return nil, err
	}
	ok, err := s.hasher.Verify(ctx, password, hash)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, ErrInvalidCredentials
	}
	if acc.Status != "active" {
		return nil, ErrAccountDisabled
	}
	acc.CreatedAt = time.UnixMilli(created)
	var sess *Session
	err = s.db.Tx(ctx, func(tx *sql.Tx) error {
		if err := audit(ctx, tx, "", acc.ID, "account.login", acc.ID, s.now().UnixMilli()); err != nil {
			return err
		}
		sess, err = s.issueSession(ctx, tx, acc, newID(), meta)
		return err
	})
	return sess, err
}

// Refresh rotates a refresh token. Presenting an already-used token revokes the
// whole family: it means the token was stolen or replayed.
func (s *Service) Refresh(ctx context.Context, refreshToken string, meta ClientMeta) (*Session, error) {
	if refreshToken == "" {
		return nil, ErrRefreshInvalid
	}
	var sess *Session
	reused := false
	var ended []string
	err := s.db.Tx(ctx, func(tx *sql.Tx) error {
		reused, ended, sess = false, nil, nil // the transaction may run again
		var id, accountID, family string
		var expires int64
		var used, revoked sql.NullInt64
		err := tx.QueryRowContext(ctx, `SELECT id, account_id, family_id, expires_at, used_at, revoked_at FROM refresh_tokens WHERE token_hash = ?`,
			hashToken(refreshToken)).Scan(&id, &accountID, &family, &expires, &used, &revoked)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrRefreshInvalid
		}
		if err != nil {
			return err
		}
		now := s.now().UnixMilli()
		if revoked.Valid {
			return ErrRefreshInvalid
		}
		if used.Valid {
			reused = true
			var err error
			ended, err = revokeFamilies(ctx, tx, now, `family_id = ?`, family)
			if err == nil {
				err = audit(ctx, tx, "", accountID, "session.refresh_reuse", family, now)
			}
			return err // commit the revocation
		}
		if expires < now {
			return ErrRefreshInvalid
		}
		if _, err := tx.ExecContext(ctx, `UPDATE refresh_tokens SET used_at = ? WHERE id = ?`, now, id); err != nil {
			return err
		}
		acc, err := accountTx(ctx, tx, accountID)
		if err != nil {
			return err
		}
		if acc.Status != "active" {
			return ErrAccountDisabled
		}
		sess, err = s.issueSession(ctx, tx, *acc, family, meta)
		return err
	})
	s.markRevoked(ended...)
	if err != nil {
		return nil, err
	}
	if reused {
		return nil, ErrRefreshReused
	}
	return sess, nil
}

// Logout revokes the refresh-token family of the given token. Unknown tokens are ignored.
func (s *Service) Logout(ctx context.Context, refreshToken string) error {
	if refreshToken == "" {
		return nil
	}
	var ids []string
	err := s.db.Tx(ctx, func(tx *sql.Tx) (err error) {
		ids, err = revokeFamilies(ctx, tx, s.now().UnixMilli(),
			`family_id = (SELECT family_id FROM refresh_tokens WHERE token_hash = ?)`, hashToken(refreshToken))
		return err
	})
	if err == nil {
		s.markRevoked(ids...)
	}
	return err
}

func (s *Service) issueSession(ctx context.Context, tx *sql.Tx, acc Account, family string, meta ClientMeta) (*Session, error) {
	access, accessExp, err := s.tokens.Issue(acc.ID, family)
	if err != nil {
		return nil, err
	}
	refresh, hash, err := newOpaqueToken()
	if err != nil {
		return nil, err
	}
	now := s.now()
	refreshExp := now.Add(RefreshTTL)
	if _, err := tx.ExecContext(ctx, `INSERT INTO refresh_tokens(id, account_id, family_id, token_hash, expires_at, user_agent, ip, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		newID(), acc.ID, family, hash, refreshExp.UnixMilli(), capRunes(meta.UserAgent, maxUserAgent), truncate(meta.IP, 64), now.UnixMilli()); err != nil {
		return nil, err
	}
	return &Session{Account: acc, AccessToken: access, AccessExpiresAt: accessExp, RefreshToken: refresh, RefreshExpiresAt: refreshExp}, nil
}

// Account returns an account by ID.
func (s *Service) Account(ctx context.Context, id string) (*Account, error) {
	var acc Account
	var created int64
	err := s.db.R.QueryRowContext(ctx, `SELECT id, email, name, locale, status, created_at FROM accounts WHERE id = ?`, id).
		Scan(&acc.ID, &acc.Email, &acc.Name, &acc.Locale, &acc.Status, &created)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	acc.CreatedAt = time.UnixMilli(created)
	return &acc, nil
}

func accountTx(ctx context.Context, tx *sql.Tx, id string) (*Account, error) {
	var acc Account
	var created int64
	err := tx.QueryRowContext(ctx, `SELECT id, email, name, locale, status, created_at FROM accounts WHERE id = ?`, id).
		Scan(&acc.ID, &acc.Email, &acc.Name, &acc.Locale, &acc.Status, &created)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrRefreshInvalid
	}
	acc.CreatedAt = time.UnixMilli(created)
	return &acc, err
}

// ListOrbits returns the orbits accountID belongs to, with its role in each.
func (s *Service) ListOrbits(ctx context.Context, accountID string) ([]Orbit, error) {
	rows, err := s.db.R.QueryContext(ctx, `SELECT o.id, o.name, o.plan, m.role, o.created_at
		FROM orbits o JOIN orbit_members m ON m.orbit_id = o.id
		WHERE m.account_id = ? ORDER BY o.created_at`, accountID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []Orbit{}
	for rows.Next() {
		var o Orbit
		var created int64
		if err := rows.Scan(&o.ID, &o.Name, &o.Plan, &o.Role, &created); err != nil {
			return nil, err
		}
		o.CreatedAt = time.UnixMilli(created)
		out = append(out, o)
	}
	return out, rows.Err()
}

// CreateOrbit creates a new orbit owned by accountID.
func (s *Service) CreateOrbit(ctx context.Context, accountID, name string) (*Orbit, error) {
	name, err := cleanName("name", name, 100)
	if err != nil {
		return nil, err
	}
	dek, err := s.keys.NewWrappedDEK()
	if err != nil {
		return nil, err
	}
	now := s.now()
	o := &Orbit{ID: newID(), Name: name, Plan: "free", Role: RoleOwner, CreatedAt: now.Truncate(time.Millisecond)}
	err = s.db.Tx(ctx, func(tx *sql.Tx) error {
		if err := insertOrbit(ctx, tx, o.ID, o.Name, accountID, dek, now.UnixMilli()); err != nil {
			return err
		}
		return audit(ctx, tx, o.ID, accountID, "orbit.create", o.ID, now.UnixMilli())
	})
	if err != nil {
		return nil, err
	}
	return o, nil
}

// Role returns accountID's role in orbitID, or ErrForbidden if it is not a member.
// Non-members get ErrForbidden rather than ErrNotFound, so orbit IDs cannot be probed.
func (s *Service) Role(ctx context.Context, orbitID, accountID string) (string, error) {
	var role string
	err := s.db.R.QueryRowContext(ctx, `SELECT role FROM orbit_members WHERE orbit_id = ? AND account_id = ?`, orbitID, accountID).Scan(&role)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrForbidden
	}
	return role, err
}

// GetOrbit returns an orbit visible to accountID.
func (s *Service) GetOrbit(ctx context.Context, orbitID, accountID string) (*Orbit, error) {
	var o Orbit
	var created int64
	err := s.db.R.QueryRowContext(ctx, `SELECT o.id, o.name, o.plan, m.role, o.created_at
		FROM orbits o JOIN orbit_members m ON m.orbit_id = o.id
		WHERE o.id = ? AND m.account_id = ?`, orbitID, accountID).Scan(&o.ID, &o.Name, &o.Plan, &o.Role, &created)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrForbidden
	}
	if err != nil {
		return nil, err
	}
	o.CreatedAt = time.UnixMilli(created)
	return &o, nil
}

// ListMembers returns members of an orbit the caller belongs to.
func (s *Service) ListMembers(ctx context.Context, orbitID, accountID string) ([]Member, error) {
	if _, err := s.Role(ctx, orbitID, accountID); err != nil {
		return nil, err
	}
	rows, err := s.db.R.QueryContext(ctx, `SELECT a.id, a.email, a.name, m.role, m.joined_at, COALESCE(m.custom_role_id, ''), COALESCE(cr.name, '')
		FROM orbit_members m JOIN accounts a ON a.id = m.account_id
		LEFT JOIN orbit_roles cr ON cr.id = m.custom_role_id
		WHERE m.orbit_id = ? ORDER BY m.joined_at`, orbitID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []Member{}
	for rows.Next() {
		var m Member
		var joined int64
		var roleName string
		if err := rows.Scan(&m.AccountID, &m.Email, &m.Name, &m.Role, &joined, &m.CustomRoleID, &roleName); err != nil {
			return nil, err
		}
		if m.CustomRoleID != "" {
			m.CustomRole = &RoleRef{ID: m.CustomRoleID, Name: roleName}
		}
		m.JoinedAt = time.UnixMilli(joined)
		out = append(out, m)
	}
	return out, rows.Err()
}

// CleanupExpiredSessions deletes refresh tokens and password reset links that
// expired more than a day ago.
func (s *Service) CleanupExpiredSessions(ctx context.Context) (int64, error) {
	cutoff := s.now().Add(-24 * time.Hour).UnixMilli()
	if _, err := s.db.W.ExecContext(ctx, `DELETE FROM password_resets WHERE expires_at < ?`, cutoff); err != nil {
		return 0, err
	}
	res, err := s.db.W.ExecContext(ctx, `DELETE FROM refresh_tokens WHERE expires_at < ?`, cutoff)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

func audit(ctx context.Context, tx *sql.Tx, orbitID, actorID, action, target string, ms int64) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO audit_log(id, orbit_id, actor_id, action, target, created_at) VALUES (?, NULLIF(?, ''), ?, ?, ?, ?)`,
		newID(), orbitID, actorID, action, target, ms)
	return err
}

func newID() string { return uuid.Must(uuid.NewV7()).String() }

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}
