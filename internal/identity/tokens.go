package identity

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
)

const (
	AccessTTL  = 15 * time.Minute
	RefreshTTL = 30 * 24 * time.Hour

	tokenIssuer   = "mercury"
	tokenAudience = "mercury-console"
)

// ErrInvalidToken covers expired, malformed and forged access tokens.
var ErrInvalidToken = errors.New("invalid access token")

// TokenIssuer signs and verifies short-lived access tokens (HS256).
type TokenIssuer struct {
	key []byte
	now func() time.Time
}

// NewTokenIssuer uses a 32-byte key derived from the master key.
func NewTokenIssuer(key []byte, now func() time.Time) *TokenIssuer {
	return &TokenIssuer{key: key, now: now}
}

// accessClaims are the registered claims plus the session (refresh-token
// family) the token belongs to, so "which session is this" has an answer.
type accessClaims struct {
	jwt.RegisteredClaims
	Session string `json:"sid,omitempty"`
}

// Issue returns a signed access token for accountID, tied to a session.
func (t *TokenIssuer) Issue(accountID, session string) (string, time.Time, error) {
	now := t.now()
	exp := now.Add(AccessTTL)
	claims := accessClaims{RegisteredClaims: jwt.RegisteredClaims{
		Issuer:    tokenIssuer,
		Subject:   accountID,
		Audience:  jwt.ClaimStrings{tokenAudience},
		IssuedAt:  jwt.NewNumericDate(now),
		NotBefore: jwt.NewNumericDate(now.Add(-30 * time.Second)),
		ExpiresAt: jwt.NewNumericDate(exp),
		ID:        uuid.NewString(),
	}, Session: session}
	s, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString(t.key)
	return s, exp, err
}

// Verify returns the account ID from a valid token.
func (t *TokenIssuer) Verify(token string) (string, error) {
	id, _, err := t.VerifySession(token)
	return id, err
}

// VerifySession returns the account ID and the session of a valid token (the
// session is empty on a token issued before sessions were recorded in it).
func (t *TokenIssuer) VerifySession(token string) (string, string, error) {
	var claims accessClaims
	_, err := jwt.ParseWithClaims(token, &claims,
		func(*jwt.Token) (any, error) { return t.key, nil },
		jwt.WithValidMethods([]string{jwt.SigningMethodHS256.Alg()}),
		jwt.WithIssuer(tokenIssuer),
		jwt.WithAudience(tokenAudience),
		jwt.WithExpirationRequired(),
		jwt.WithIssuedAt(),
		jwt.WithTimeFunc(t.now),
	)
	if err != nil || claims.Subject == "" {
		return "", "", ErrInvalidToken
	}
	return claims.Subject, claims.Session, nil
}

// newOpaqueToken returns a random refresh token and its SHA-256 hash (only the hash is stored).
func newOpaqueToken() (token string, hash []byte, err error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", nil, err
	}
	token = base64.RawURLEncoding.EncodeToString(b)
	return token, hashToken(token), nil
}

func hashToken(token string) []byte {
	h := sha256.Sum256([]byte(token))
	return h[:]
}
