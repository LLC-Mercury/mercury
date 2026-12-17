package studio

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/url"
	"slices"
	"strings"
	"time"

	"mercury/internal/identity"
	"mercury/internal/llm"
	"mercury/internal/store"
)

// Credential is a connected provider as members see it: never the key itself.
type Credential struct {
	ID      string   `json:"id"`
	Kind    llm.Kind `json:"kind"`
	Name    string   `json:"name"`
	BaseURL string   `json:"base_url,omitempty"`
	KeyHint string   `json:"key_hint,omitempty"`
	// Options are the provider's extra settings, such as the Yandex Cloud folder.
	Options map[string]string `json:"options,omitempty"`
	// Local is true when the provider runs on this machine or in the local
	// network, so prompts sent to it never leave it.
	Local     bool      `json:"local"`
	CreatedAt time.Time `json:"created_at"`
}

func (c *Credential) fill(optionsJSON string) {
	_ = json.Unmarshal([]byte(optionsJSON), &c.Options)
	base := c.BaseURL
	if info, ok := llm.Info(c.Kind); ok && base == "" {
		base = info.DefaultBaseURL
	}
	c.Local = llm.IsLocal(base)
}

// CredentialInput is what someone types to connect a provider.
type CredentialInput struct {
	Kind    llm.Kind
	Name    string
	BaseURL string
	APIKey  string
	Options map[string]string
}

// cleanOptions keeps the settings the provider declares, with defaults filled in.
func cleanOptions(info llm.ProviderInfo, in map[string]string) (map[string]string, error) {
	out := map[string]string{}
	for _, o := range info.Options {
		v := strings.TrimSpace(in[o.Key])
		if v == "" {
			v = o.Default
		}
		switch {
		case v == "" && o.Required:
			return nil, validation(o.Key, "required", "required")
		case v == "":
			continue
		case len(v) > 200:
			return nil, validation(o.Key, "too_long", "too long")
		case len(o.Choices) > 0 && !slices.Contains(o.Choices, v):
			return nil, validation(o.Key, "invalid", "not one of the allowed values")
		}
		out[o.Key] = v
	}
	return out, nil
}

const modelsTTL = 10 * time.Minute

// ListCredentials returns the orbit's connected providers. Any member may see them.
func (s *Service) ListCredentials(ctx context.Context, orbitID, actor string) ([]Credential, error) {
	if _, err := s.require(ctx, orbitID, actor, identity.RoleViewer); err != nil {
		return nil, err
	}
	rows, err := s.db.R.QueryContext(ctx, `SELECT id, kind, name, base_url, key_hint, options_json, created_at
		FROM provider_credentials WHERE orbit_id = ? ORDER BY created_at`, orbitID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []Credential{}
	for rows.Next() {
		var c Credential
		var created int64
		var opts string
		if err := rows.Scan(&c.ID, &c.Kind, &c.Name, &c.BaseURL, &c.KeyHint, &opts, &created); err != nil {
			return nil, err
		}
		c.CreatedAt = time.UnixMilli(created)
		c.fill(opts)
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
		// A self-hosted server is better known by its address than by "OpenAI-compatible".
		if u, err := url.Parse(strings.TrimSpace(in.BaseURL)); err == nil && info.NeedsBaseURL && u.Host != "" {
			in.Name = u.Host
		}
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
	opts, err := cleanOptions(info, in.Options)
	if err != nil {
		return nil, nil, err
	}
	c := &Credential{ID: newID(), Kind: in.Kind, Name: name, BaseURL: base, Options: opts, CreatedAt: s.now()}
	optsJSON, _ := json.Marshal(opts)
	c.fill(string(optsJSON))
	if !c.Local {
		// Checking the key would already send it to the cloud.
		if local, err := s.localOnly(ctx, orbitID); err != nil {
			return nil, nil, err
		} else if local {
			return nil, nil, ErrLocalOnly
		}
	}

	p, err := llm.New(llm.Config{Kind: in.Kind, APIKey: key, BaseURL: base, Options: opts}, s.client)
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
	var enc []byte
	if key != "" {
		if enc, err = s.keys.Encrypt(dek, []byte(key), credentialAD(c.ID)); err != nil {
			return nil, nil, err
		}
		if len(key) >= 12 {
			c.KeyHint = key[len(key)-4:]
		}
	}
	_, err = s.db.W.ExecContext(ctx, `INSERT INTO provider_credentials(id, orbit_id, kind, name, base_url, enc_key, key_hint, options_json, created_by, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, c.ID, orbitID, c.Kind, c.Name, c.BaseURL, enc, c.KeyHint, string(optsJSON), actor, c.CreatedAt.UnixMilli())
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
	err := s.db.Tx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `DELETE FROM provider_credentials WHERE id = ? AND orbit_id = ?`, credID, orbitID)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return identity.ErrNotFound
		}
		// A library keeps its provider in its own settings too: a rerank model
		// and an embedding fallback. They go with the provider, so that saving
		// the library again does not fail on an id that no longer exists.
		dropRerank := `json_remove(search_json, '$.rerank')`
		if s.db.PG() {
			dropRerank = `(mercury_json(search_json) - 'rerank')::text`
		}
		if _, err := tx.ExecContext(ctx, `UPDATE libraries SET search_json = `+dropRerank+`
			WHERE orbit_id = ? AND json_valid(search_json) AND json_extract(search_json, '$.rerank.credential_id') = ?`, orbitID, credID); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE libraries SET embedding_fallback_json = ''
			WHERE orbit_id = ? AND embedding_fallback_json != '' AND json_valid(embedding_fallback_json)
			AND json_extract(embedding_fallback_json, '$.credential_id') = ?`, orbitID, credID)
		return err
	})
	if err != nil {
		return err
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
	var opts string
	err := s.db.R.QueryRowContext(ctx, `SELECT id, kind, name, base_url, key_hint, enc_key, options_json, created_at
		FROM provider_credentials WHERE id = ? AND orbit_id = ?`, credID, orbitID).
		Scan(&c.ID, &c.Kind, &c.Name, &c.BaseURL, &c.KeyHint, &c.encKey, &opts, &created)
	if err != nil {
		return nil, notFound(err)
	}
	c.CreatedAt = time.UnixMilli(created)
	c.fill(opts)
	return &c, nil
}

// provider decrypts a credential and builds a client for it. In a local-only
// orbit, cloud providers are refused before anything is sent.
func (s *Service) provider(ctx context.Context, orbitID, credID string) (llm.Provider, error) {
	c, err := s.credential(ctx, orbitID, credID)
	if err != nil {
		return nil, err
	}
	if !c.Local {
		if local, err := s.localOnly(ctx, orbitID); err != nil {
			return nil, err
		} else if local {
			return nil, ErrLocalOnly
		}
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
	return llm.New(llm.Config{Kind: c.Kind, APIKey: key, BaseURL: c.BaseURL, Options: c.Options}, s.client)
}

// credentialAD binds a ciphertext to its row, so it cannot be swapped into another.
func credentialAD(id string) []byte { return []byte("provider_credentials:" + id) }
