package library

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

	"github.com/google/uuid"

	"mercury/internal/identity"
)

// Knowledge API keys (mkb-...) let outside systems search an orbit's knowledge
// bases, and manage the documents of internal ones, without the console. A
// key belongs to an orbit, sees all of its bases or a chosen list, and is
// read-only or read-write. Only the SHA-256 hash of the secret is stored.

const (
	// KeyPrefix starts every knowledge API key.
	KeyPrefix = "mkb-"
	// MaxKeys is how many keys an orbit may have.
	MaxKeys = 20

	AccessRead  = "read"  // search and list
	AccessWrite = "write" // also documents

	maxKeyNameRunes = 60
	keyActorPrefix  = "knowledge-key:"
)

var (
	// ErrTooManyKeys means the orbit already has MaxKeys keys.
	ErrTooManyKeys = errors.New("an orbit can have at most 20 knowledge API keys")
	// ErrBadKey means the key is unknown (or revoked).
	ErrBadKey = errors.New("invalid knowledge API key")
	// ErrKeyExpired means the key's expiry has passed.
	ErrKeyExpired = errors.New("knowledge API key has expired")
)

func isKeyActor(actor string) bool { return strings.HasPrefix(actor, keyActorPrefix) }

// Key is a knowledge API key as the console lists it. The secret is not part
// of it: it is shown once, when the key is created.
type Key struct {
	ID         string     `json:"id"`
	Name       string     `json:"name"`
	Prefix     string     `json:"prefix"`
	Access     string     `json:"access"`
	AllBases   bool       `json:"all_bases"`
	LibraryIDs []string   `json:"library_ids"`
	ExpiresAt  *time.Time `json:"expires_at,omitempty"`
	Expired    bool       `json:"expired"`
	Calls      int64      `json:"calls"`
	CreatedAt  time.Time  `json:"created_at"`
	LastUsedAt *time.Time `json:"last_used_at,omitempty"`
}

// KeyInput creates a key or changes one (nil fields stay as they are).
type KeyInput struct {
	Name     *string `json:"name"`
	Access   *string `json:"access"`
	AllBases *bool   `json:"all_bases"`
	// LibraryIDs are the bases of a key that is not for all of them.
	LibraryIDs *[]string `json:"library_ids"`
	// ExpiresAt is an RFC 3339 time in the future; on a change an empty
	// string removes the expiry.
	ExpiresAt *string `json:"expires_at"`
}

func (s *Service) newKeyID() string { return uuid.Must(uuid.NewV7()).String() }

func randomKeyToken(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

func parseExpiry(now time.Time, v *string) (*int64, bool, error) {
	if v == nil {
		return nil, false, nil
	}
	if strings.TrimSpace(*v) == "" {
		return nil, true, nil
	}
	t, err := time.Parse(time.RFC3339, strings.TrimSpace(*v))
	if err != nil {
		return nil, false, validation("expires_at", "invalid", "expires_at is a time like 2030-01-31T00:00:00Z")
	}
	if !t.After(now) {
		return nil, false, validation("expires_at", "past", "the expiry must be in the future")
	}
	ms := t.UnixMilli()
	return &ms, true, nil
}

func cleanKeyName(v string) (string, error) {
	v = strings.TrimSpace(v)
	switch n := utf8.RuneCountInString(v); {
	case n == 0:
		return "", validation("name", "required", "name is required")
	case n > maxKeyNameRunes:
		return "", validation("name", "too_long", "name is longer than 60 characters")
	}
	return v, nil
}

func validAccess(v string) error {
	if v != AccessRead && v != AccessWrite {
		return validation("access", "invalid", "access is read or write")
	}
	return nil
}

// checkBases makes sure every ID is a base of the orbit.
func checkBases(ctx context.Context, tx *sql.Tx, orbitID string, ids []string) ([]string, error) {
	seen := map[string]bool{}
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		if seen[id] {
			continue
		}
		seen[id] = true
		var one int
		err := tx.QueryRowContext(ctx, `SELECT 1 FROM libraries WHERE id = ? AND orbit_id = ?`, id, orbitID).Scan(&one)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, validation("library_ids", "invalid", "unknown knowledge base")
		}
		if err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	if len(out) == 0 {
		return nil, validation("library_ids", "required", "choose at least one knowledge base, or all of them")
	}
	return out, nil
}

func setKeyBases(ctx context.Context, tx *sql.Tx, keyID string, ids []string) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM knowledge_key_bases WHERE key_id = ?`, keyID); err != nil {
		return err
	}
	for _, id := range ids {
		if _, err := tx.ExecContext(ctx, `INSERT INTO knowledge_key_bases(key_id, library_id) VALUES (?, ?)`, keyID, id); err != nil {
			return err
		}
	}
	return nil
}

// CreateKey issues a key; the secret is returned only here. Admins only.
func (s *Service) CreateKey(ctx context.Context, orbitID, actor string, in KeyInput) (*Key, string, error) {
	if err := s.require(ctx, orbitID, actor, identity.RoleAdmin); err != nil {
		return nil, "", err
	}
	name := ""
	if in.Name != nil {
		name = *in.Name
	}
	name, err := cleanKeyName(name)
	if err != nil {
		return nil, "", err
	}
	access := AccessRead
	if in.Access != nil {
		access = *in.Access
	}
	if err := validAccess(access); err != nil {
		return nil, "", err
	}
	all := in.AllBases == nil || *in.AllBases
	now := s.opt.Now()
	expires, _, err := parseExpiry(now, in.ExpiresAt)
	if err != nil {
		return nil, "", err
	}
	secret := KeyPrefix + randomKeyToken(32)
	h := sha256.Sum256([]byte(secret))
	id := s.newKeyID()
	err = s.db.Tx(ctx, func(tx *sql.Tx) error {
		var n int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM knowledge_keys WHERE orbit_id = ?`, orbitID).Scan(&n); err != nil {
			return err
		}
		if n >= MaxKeys {
			return ErrTooManyKeys
		}
		var ids []string
		if !all {
			if in.LibraryIDs == nil {
				return validation("library_ids", "required", "choose at least one knowledge base, or all of them")
			}
			var err error
			if ids, err = checkBases(ctx, tx, orbitID, *in.LibraryIDs); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO knowledge_keys(id, orbit_id, name, prefix, key_hash, access, all_bases, expires_at, created_by, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, id, orbitID, name, secret[:len(KeyPrefix)+6], h[:], access, all, expires, actor, now.UnixMilli(), now.UnixMilli()); err != nil {
			return err
		}
		return setKeyBases(ctx, tx, id, ids)
	})
	if err != nil {
		return nil, "", err
	}
	k, err := s.key(ctx, orbitID, id)
	return k, secret, err
}

const keySelect = `SELECT id, name, prefix, access, all_bases, expires_at, calls, created_at, last_used_at FROM knowledge_keys`

func (s *Service) scanKeys(ctx context.Context, rows *sql.Rows) ([]Key, error) {
	defer func() { _ = rows.Close() }()
	out := []Key{}
	now := s.opt.Now()
	for rows.Next() {
		var k Key
		var created int64
		var exp, used sql.NullInt64
		if err := rows.Scan(&k.ID, &k.Name, &k.Prefix, &k.Access, &k.AllBases, &exp, &k.Calls, &created, &used); err != nil {
			return nil, err
		}
		k.CreatedAt = time.UnixMilli(created)
		k.LibraryIDs = []string{}
		if exp.Valid {
			t := time.UnixMilli(exp.Int64)
			k.ExpiresAt, k.Expired = &t, !t.After(now)
		}
		if used.Valid {
			t := time.UnixMilli(used.Int64)
			k.LastUsedAt = &t
		}
		out = append(out, k)
	}
	return out, rows.Err()
}

func (s *Service) attachKeyBases(ctx context.Context, orbitID string, keys []Key) error {
	idx := map[string]int{}
	for i, k := range keys {
		idx[k.ID] = i
	}
	rows, err := s.db.R.QueryContext(ctx, `SELECT b.key_id, b.library_id FROM knowledge_key_bases b JOIN knowledge_keys k ON k.id = b.key_id
		WHERE k.orbit_id = ? ORDER BY b.library_id`, orbitID)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var kid, lid string
		if err := rows.Scan(&kid, &lid); err != nil {
			return err
		}
		if i, ok := idx[kid]; ok {
			keys[i].LibraryIDs = append(keys[i].LibraryIDs, lid)
		}
	}
	return rows.Err()
}

func (s *Service) key(ctx context.Context, orbitID, id string) (*Key, error) {
	rows, err := s.db.R.QueryContext(ctx, keySelect+` WHERE id = ? AND orbit_id = ?`, id, orbitID)
	if err != nil {
		return nil, err
	}
	keys, err := s.scanKeys(ctx, rows)
	if err != nil {
		return nil, err
	}
	if len(keys) == 0 {
		return nil, identity.ErrNotFound
	}
	if err := s.attachKeyBases(ctx, orbitID, keys); err != nil {
		return nil, err
	}
	return &keys[0], nil
}

// ListKeys returns the orbit's keys, oldest first. Admins only.
func (s *Service) ListKeys(ctx context.Context, orbitID, actor string) ([]Key, error) {
	if err := s.require(ctx, orbitID, actor, identity.RoleAdmin); err != nil {
		return nil, err
	}
	rows, err := s.db.R.QueryContext(ctx, keySelect+` WHERE orbit_id = ? ORDER BY created_at, id`, orbitID)
	if err != nil {
		return nil, err
	}
	keys, err := s.scanKeys(ctx, rows)
	if err != nil {
		return nil, err
	}
	return keys, s.attachKeyBases(ctx, orbitID, keys)
}

// GetKey returns one key. Admins only.
func (s *Service) GetKey(ctx context.Context, orbitID, actor, id string) (*Key, error) {
	if err := s.require(ctx, orbitID, actor, identity.RoleAdmin); err != nil {
		return nil, err
	}
	return s.key(ctx, orbitID, id)
}

// UpdateKey renames a key or changes its access, scope or expiry. Admins only.
func (s *Service) UpdateKey(ctx context.Context, orbitID, actor, id string, in KeyInput) (*Key, error) {
	if err := s.require(ctx, orbitID, actor, identity.RoleAdmin); err != nil {
		return nil, err
	}
	var name string
	if in.Name != nil {
		var err error
		if name, err = cleanKeyName(*in.Name); err != nil {
			return nil, err
		}
	}
	if in.Access != nil {
		if err := validAccess(*in.Access); err != nil {
			return nil, err
		}
	}
	now := s.opt.Now()
	expires, setExpiry, err := parseExpiry(now, in.ExpiresAt)
	if err != nil {
		return nil, err
	}
	err = s.db.Tx(ctx, func(tx *sql.Tx) error {
		var all bool
		if err := tx.QueryRowContext(ctx, `SELECT all_bases FROM knowledge_keys WHERE id = ? AND orbit_id = ?`, id, orbitID).Scan(&all); errors.Is(err, sql.ErrNoRows) {
			return identity.ErrNotFound
		} else if err != nil {
			return err
		}
		if in.AllBases != nil {
			all = *in.AllBases
		}
		var ids []string
		touchBases := in.AllBases != nil || in.LibraryIDs != nil
		if touchBases && !all {
			if in.LibraryIDs == nil {
				// scope narrowed without a list: keep the bases it already has
				rows, err := tx.QueryContext(ctx, `SELECT library_id FROM knowledge_key_bases WHERE key_id = ?`, id)
				if err != nil {
					return err
				}
				defer func() { _ = rows.Close() }()
				for rows.Next() {
					var l string
					if err := rows.Scan(&l); err != nil {
						return err
					}
					ids = append(ids, l)
				}
				if err := rows.Err(); err != nil {
					return err
				}
			} else {
				ids = *in.LibraryIDs
			}
			var err error
			if ids, err = checkBases(ctx, tx, orbitID, ids); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, `UPDATE knowledge_keys SET updated_at = ?, all_bases = ? WHERE id = ?`, now.UnixMilli(), all, id); err != nil {
			return err
		}
		if in.Name != nil {
			if _, err := tx.ExecContext(ctx, `UPDATE knowledge_keys SET name = ? WHERE id = ?`, name, id); err != nil {
				return err
			}
		}
		if in.Access != nil {
			if _, err := tx.ExecContext(ctx, `UPDATE knowledge_keys SET access = ? WHERE id = ?`, *in.Access, id); err != nil {
				return err
			}
		}
		if setExpiry {
			if _, err := tx.ExecContext(ctx, `UPDATE knowledge_keys SET expires_at = ? WHERE id = ?`, expires, id); err != nil {
				return err
			}
		}
		if touchBases {
			return setKeyBases(ctx, tx, id, ids) // empty when the key now sees all bases
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return s.key(ctx, orbitID, id)
}

// DeleteKey revokes a key at once. Admins only. The IP policies on it go too.
func (s *Service) DeleteKey(ctx context.Context, orbitID, actor, id string) error {
	if err := s.require(ctx, orbitID, actor, identity.RoleAdmin); err != nil {
		return err
	}
	return s.db.Tx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `DELETE FROM knowledge_keys WHERE id = ? AND orbit_id = ?`, id, orbitID)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return identity.ErrNotFound
		}
		_, err = tx.ExecContext(ctx, `DELETE FROM ip_policy_apps WHERE app_id = ? AND orbit_id = ? AND access_point = 'knowledge'`, id, orbitID)
		return err
	})
}

// KeyAccess is what a verified key may reach.
type KeyAccess struct {
	KeyID   string
	OrbitID string
	Write   bool
	All     bool
	bases   map[string]bool
}

// Actor is the name the key acts under in the service's own checks, uploads
// and the file scan log.
func (a *KeyAccess) Actor() string { return keyActorPrefix + a.KeyID }

// Allows reports whether the key's scope includes the base.
func (a *KeyAccess) Allows(libraryID string) bool { return a.All || a.bases[libraryID] }

// VerifyKey finds the key for a secret and counts the call. It returns
// ErrBadKey for an unknown or revoked key and ErrKeyExpired past the expiry.
func (s *Service) VerifyKey(ctx context.Context, secret string) (*KeyAccess, error) {
	if !strings.HasPrefix(secret, KeyPrefix) {
		return nil, ErrBadKey
	}
	h := sha256.Sum256([]byte(secret))
	var a KeyAccess
	var access string
	var exp sql.NullInt64
	err := s.db.R.QueryRowContext(ctx, `SELECT id, orbit_id, access, all_bases, expires_at FROM knowledge_keys WHERE key_hash = ?`, h[:]).
		Scan(&a.KeyID, &a.OrbitID, &access, &a.All, &exp)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrBadKey
	}
	if err != nil {
		return nil, err
	}
	now := s.opt.Now()
	if exp.Valid && exp.Int64 <= now.UnixMilli() {
		return nil, ErrKeyExpired
	}
	a.Write = access == AccessWrite
	if !a.All {
		a.bases = map[string]bool{}
		rows, err := s.db.R.QueryContext(ctx, `SELECT library_id FROM knowledge_key_bases WHERE key_id = ?`, a.KeyID)
		if err != nil {
			return nil, err
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var l string
			if err := rows.Scan(&l); err != nil {
				return nil, err
			}
			a.bases[l] = true
		}
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	// A single atomic increment: no transaction, so nothing to retry.
	if _, err := s.db.W.ExecContext(ctx, `UPDATE knowledge_keys SET calls = calls + 1, last_used_at = ? WHERE id = ?`, now.UnixMilli(), a.KeyID); err != nil {
		s.opt.Log.Warn("library: counting a knowledge key call", "err", err)
	}
	return &a, nil
}

// KeyBases lists the bases a key can see.
func (s *Service) KeyBases(ctx context.Context, a *KeyAccess) ([]Library, error) {
	all, err := s.ListLibraries(ctx, a.OrbitID, a.Actor())
	if err != nil {
		return nil, err
	}
	out := make([]Library, 0, len(all))
	for _, l := range all {
		if a.Allows(l.ID) {
			out = append(out, l)
		}
	}
	return out, nil
}
