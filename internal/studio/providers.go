package studio

import (
	"context"
	"net/url"
	"strings"
	"time"

	"mercury/internal/identity"
	"mercury/internal/llm"
	"mercury/internal/store"
)

// Credential is a connected provider as members see it: never the key itself.
type Credential struct {
	ID        string    `json:"id"`
	Kind      llm.Kind  `json:"kind"`
	Name      string    `json:"name"`
	BaseURL   string    `json:"base_url,omitempty"`
	KeyHint   string    `json:"key_hint,omitempty"`
	CreatedAt time.Time `json:"created_at"`
}

// CredentialInput is what someone types to connect a provider.
type CredentialInput struct {
	Kind    llm.Kind
	Name    string
	BaseURL string
	APIKey  string
}

const modelsTTL = 10 * time.Minute

// ListCredentials returns the orbit's connected providers. Any member may see them.
func (s *Service) ListCredentials(ctx context.Context, orbitID, actor string) ([]Credential, error) {
	if _, err := s.require(ctx, orbitID, actor, identity.RoleViewer); err != nil {
		return nil, err
	}
	rows, err := s.db.R.QueryContext(ctx, `SELECT id, kind, name, base_url, key_hint, created_at
		FROM provider_credentials WHERE orbit_id = ? ORDER BY created_at`, orbitID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Credential{}
	for rows.Next() {
		var c Credential
		var created int64
		if err := rows.Scan(&c.ID, &c.Kind, &c.Name, &c.BaseURL, &c.KeyHint, &created); err != nil {
			return nil, err
		}
		c.CreatedAt = time.UnixMilli(created)
		out = append(out, c)
	}
	return out, rows.Err()
}

// AddCredential checks the key against the provider and stores it encrypted.
// Admins and owners only. It returns the models the key can use.
func (s *Service) AddCredential(ctx context.Context, orbitID, actor string, in CredentialInput) (*Credential, []llm.Model, error) {
	if _, err := s.require(ctx, orbitID, actor, identity.RoleAdmin); err != nil {
		return nil, nil, err
	}
	info, ok := llm.Info(in.Kind)
	if !ok {
		return nil, nil, validation("kind", "invalid", "unknown provider")
	}
	if strings.TrimSpace(in.Name) == "" {
		in.Name = info.Name
	}
	name, err := cleanText("name", in.Name, 1, 80)
	if err != nil {
		return nil, nil, err
	}
	base := strings.TrimRight(strings.TrimSpace(in.BaseURL), "/")
	if base == "" && info.NeedsBaseURL {
		return nil, nil, validation("base_url", "required", "required")
	}
	if base != "" {
		u, err := url.Parse(base)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil {
			return nil, nil, validation("base_url", "invalid", "must be an http(s) URL")
		}
	}
	key := strings.TrimSpace(in.APIKey)
	if key == "" && !info.KeyOptional {
		return nil, nil, validation("api_key", "required", "required")
	}
	if len(key) > 4096 {
		return nil, nil, validation("api_key", "too_long", "too long")
	}

	p, err := llm.New(llm.Config{Kind: in.Kind, APIKey: key, BaseURL: base}, s.client)
	if err != nil {
		return nil, nil, validation("base_url", "invalid", err.Error())
	}
	checkCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	models, err := p.Models(checkCtx)
	if err != nil {
		return nil, nil, classify(err)
	}

	dek, err := s.wrappedDEK(ctx, orbitID)
	if err != nil {
		return nil, nil, err
	}
	c := &Credential{ID: newID(), Kind: in.Kind, Name: name, BaseURL: base, CreatedAt: s.now()}
	var enc []byte
	if key != "" {
		if enc, err = s.keys.Encrypt(dek, []byte(key), credentialAD(c.ID)); err != nil {
			return nil, nil, err
		}
		if len(key) >= 12 {
			c.KeyHint = key[len(key)-4:]
		}
	}
	_, err = s.db.W.ExecContext(ctx, `INSERT INTO provider_credentials(id, orbit_id, kind, name, base_url, enc_key, key_hint, created_by, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`, c.ID, orbitID, c.Kind, c.Name, c.BaseURL, enc, c.KeyHint, actor, c.CreatedAt.UnixMilli())
	if err != nil {
		if store.IsUniqueViolation(err) {
			return nil, nil, validation("name", "taken", "a provider with this name already exists")
		}
		return nil, nil, err
	}
	s.models.Store(c.ID, cachedModels{at: s.now(), models: models})
	s.rememberPrices(ctx, c.ID, models)
	return c, models, nil
}

// DeleteCredential disconnects a provider. Assistants using it stop answering
// until someone picks another model. Admins and owners only.
func (s *Service) DeleteCredential(ctx context.Context, orbitID, actor, credID string) error {
	if _, err := s.require(ctx, orbitID, actor, identity.RoleAdmin); err != nil {
		return err
	}
	res, err := s.db.W.ExecContext(ctx, `DELETE FROM provider_credentials WHERE id = ? AND orbit_id = ?`, credID, orbitID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return identity.ErrNotFound
	}
	s.models.Delete(credID)
	return nil
}

// Models lists the chat models a connected provider offers, cached for a few minutes.
func (s *Service) Models(ctx context.Context, orbitID, actor, credID string, fresh bool) ([]llm.Model, error) {
	if _, err := s.require(ctx, orbitID, actor, identity.RoleViewer); err != nil {
		return nil, err
	}
	if v, ok := s.models.Load(credID); ok && !fresh {
		if c := v.(cachedModels); s.now().Sub(c.at) < modelsTTL {
			// Still confirm the credential belongs to this orbit.
			if _, err := s.credential(ctx, orbitID, credID); err != nil {
				return nil, err
			}
			return c.models, nil
		}
	}
	p, err := s.provider(ctx, orbitID, credID)
	if err != nil {
		return nil, err
	}
	listCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	models, err := p.Models(listCtx)
	if err != nil {
		return nil, classify(err)
	}
	s.models.Store(credID, cachedModels{at: s.now(), models: models})
	s.rememberPrices(ctx, credID, models)
	return models, nil
}

type storedCredential struct {
	Credential
	encKey []byte
}

func (s *Service) credential(ctx context.Context, orbitID, credID string) (*storedCredential, error) {
	var c storedCredential
	var created int64
	err := s.db.R.QueryRowContext(ctx, `SELECT id, kind, name, base_url, key_hint, enc_key, created_at
		FROM provider_credentials WHERE id = ? AND orbit_id = ?`, credID, orbitID).
		Scan(&c.ID, &c.Kind, &c.Name, &c.BaseURL, &c.KeyHint, &c.encKey, &created)
	if err != nil {
		return nil, notFound(err)
	}
	c.CreatedAt = time.UnixMilli(created)
	return &c, nil
}

// provider decrypts a credential and builds a client for it.
func (s *Service) provider(ctx context.Context, orbitID, credID string) (llm.Provider, error) {
	c, err := s.credential(ctx, orbitID, credID)
	if err != nil {
		return nil, err
	}
	var key string
	if len(c.encKey) > 0 {
		dek, err := s.wrappedDEK(ctx, orbitID)
		if err != nil {
			return nil, err
		}
		plain, err := s.keys.Decrypt(dek, c.encKey, credentialAD(c.ID))
		if err != nil {
			return nil, err
		}
		key = string(plain)
	}
	return llm.New(llm.Config{Kind: c.Kind, APIKey: key, BaseURL: c.BaseURL}, s.client)
}

// credentialAD binds a ciphertext to its row, so it cannot be swapped into another.
func credentialAD(id string) []byte { return []byte("provider_credentials:" + id) }
