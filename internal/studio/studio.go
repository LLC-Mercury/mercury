// Package studio owns what people build inside an orbit: connected model
// providers, assistants, and the conversations people have with them.
package studio

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"mercury/internal/blob"
	"mercury/internal/egress"
	"mercury/internal/identity"
	"mercury/internal/llm"
	"mercury/internal/moderation"
	"mercury/internal/secrets"
	"mercury/internal/store"
)

// Roles answers "what is this account's role in this orbit".
type Roles interface {
	Role(ctx context.Context, orbitID, accountID string) (string, error)
}

var rank = map[string]int{identity.RoleViewer: 1, identity.RoleEditor: 2, identity.RoleAdmin: 3, identity.RoleOwner: 4}

// ErrNotConfigured means the assistant has no provider or model chosen yet.
var ErrNotConfigured = errors.New("assistant has no model configured")

// ProviderFailure is a problem talking to a model provider. Code is stable
// (provider_key_invalid, provider_no_funds, provider_rate_limited,
// provider_unreachable, egress_blocked, provider_error);
// Detail is the provider's own message, safe to show to the orbit's members.
type ProviderFailure struct {
	Code   string
	Detail string
}

func (e *ProviderFailure) Error() string { return e.Code + ": " + e.Detail }

// Service is the studio API.
type Service struct {
	db     *store.DB
	keys   *secrets.Keyring
	roles  Roles
	client *http.Client
	now    func() time.Time

	models sync.Map // credential ID -> cachedModels

	retriever Retriever
	toolbox   Toolbox
	annotator Annotator
	blobs     blob.Store
	guard     moderation.Guard

	// Active counts generations in progress (exported as a metric).
	Active atomic.Int64

	// batches tracks the text generators' batch runs that are going on in this process.
	batches batchRegistry
}

type cachedModels struct {
	at     time.Time
	models []llm.Model
}

// New wires the studio service. client must be the egress client; now may be nil.
func New(db *store.DB, keys *secrets.Keyring, roles Roles, client *http.Client, now func() time.Time) *Service {
	if now == nil {
		now = time.Now
	}
	return &Service{db: db, keys: keys, roles: roles, client: client, now: now}
}

// require checks that actor has at least role min in orbitID.
func (s *Service) require(ctx context.Context, orbitID, actor, min string) (string, error) {
	role, err := s.roles.Role(ctx, orbitID, actor)
	if err != nil {
		return "", err
	}
	if rank[role] < rank[min] {
		return "", identity.ErrForbidden
	}
	return role, nil
}

func (s *Service) wrappedDEK(ctx context.Context, orbitID string) ([]byte, error) {
	var dek []byte
	err := s.db.R.QueryRowContext(ctx, `SELECT wrapped_dek FROM secrets_keys WHERE orbit_id = ?`, orbitID).Scan(&dek)
	if err != nil {
		return nil, fmt.Errorf("orbit data key: %w", err)
	}
	return dek, nil
}

// classify turns a provider call error into a ProviderFailure people can act on.
// untrustedCert reports a provider certificate the system does not trust.
func untrustedCert(err error) bool {
	var unknown x509.UnknownAuthorityError
	var verify *tls.CertificateVerificationError
	return errors.As(err, &unknown) || errors.As(err, &verify) ||
		strings.Contains(err.Error(), "certificate signed by unknown authority")
}

func classify(err error) error {
	var pe *llm.ProviderError
	switch {
	case err == nil:
		return nil
	case errors.Is(err, ErrStepLimit), errors.Is(err, ErrSpendLimit):
		return err
	case errors.As(err, &pe) && pe.Unauthorized():
		return &ProviderFailure{Code: "provider_key_invalid", Detail: pe.Message}
	case errors.As(err, &pe) && pe.Status == 402:
		return &ProviderFailure{Code: "provider_no_funds", Detail: pe.Message}
	case errors.As(err, &pe) && pe.Status == 429:
		return &ProviderFailure{Code: "provider_rate_limited", Detail: pe.Message}
	case errors.As(err, &pe):
		return &ProviderFailure{Code: "provider_error", Detail: pe.Message}
	case egress.IsBlocked(err):
		return &ProviderFailure{Code: "egress_blocked", Detail: "the address is in a private network"}
	case untrustedCert(err):
		return &ProviderFailure{Code: "provider_tls_untrusted", Detail: shortErr(err)}
	case errors.Is(err, context.Canceled):
		return err
	default:
		return &ProviderFailure{Code: "provider_unreachable", Detail: shortErr(err)}
	}
}

func shortErr(err error) string {
	msg := err.Error()
	if i := strings.LastIndex(msg, ": "); i > 0 && i < len(msg)-2 {
		msg = msg[i+2:]
	}
	return truncateRunes(msg, 200)
}

func validation(field, reason, msg string) error {
	return &identity.ValidationError{Field: field, Reason: reason, Message: msg}
}

func cleanText(field, v string, min, max int) (string, error) {
	v = strings.TrimSpace(v)
	n := utf8.RuneCountInString(v)
	switch {
	case n < min && n == 0:
		return "", validation(field, "required", "required")
	case n < min:
		return "", validation(field, "too_short", "too short")
	case n > max:
		return "", validation(field, "too_long", fmt.Sprintf("at most %d characters", max))
	}
	return v, nil
}

func truncateRunes(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	return string(r[:n])
}

func newID() string { return uuid.Must(uuid.NewV7()).String() }

func notFound(err error) error {
	if errors.Is(err, sql.ErrNoRows) {
		return identity.ErrNotFound
	}
	return err
}
