package library

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"mercury/internal/egress"
	"mercury/internal/llm"
	"mercury/internal/studio"
)

// EmbeddingFallback is a second embedding provider and model of a library.
// It embeds only while the primary provider is down. Vectors of different
// models cannot be compared, so a fallback is allowed only when the person
// confirms that both serve the same model (Compatible): an OpenAI-compatible
// mirror of the same model, Azure and OpenAI, and the like.
type EmbeddingFallback struct {
	CredentialID string `json:"credential_id"`
	Model        string `json:"model"`
	Compatible   bool   `json:"compatible"`
}

func (f *EmbeddingFallback) empty() bool {
	return f == nil || (strings.TrimSpace(f.CredentialID) == "" && strings.TrimSpace(f.Model) == "")
}

func fallbackJSON(f *EmbeddingFallback) string {
	if f.empty() {
		return ""
	}
	b, _ := json.Marshal(EmbeddingFallback{CredentialID: f.CredentialID, Model: strings.TrimSpace(f.Model), Compatible: f.Compatible})
	return string(b)
}

// checkFallback validates the fallback of a library input.
func (s *Service) checkFallback(ctx context.Context, orbitID string, in *LibraryInput) error {
	f := in.EmbeddingFallback
	if f.empty() {
		return nil
	}
	f.Model = strings.TrimSpace(f.Model)
	switch {
	case f.CredentialID == "" || f.Model == "":
		return validation("embedding_fallback", "required", "choose both a provider and an embedding model for the fallback")
	case len(f.Model) > 200:
		return validation("embedding_fallback", "too_long", "model name is too long")
	case in.CredentialID == "":
		return validation("embedding_fallback", "no_primary", "a fallback needs a primary embedding provider")
	case !f.Compatible:
		return validation("embedding_fallback", "not_confirmed", "confirm that the fallback serves the same embedding model as the primary one")
	case f.CredentialID == in.CredentialID && f.Model == in.EmbeddingModel:
		return validation("embedding_fallback", "same_as_primary", "the fallback is the same as the primary provider and model")
	}
	var n int
	if err := s.db.R.QueryRowContext(ctx, `SELECT COUNT(*) FROM provider_credentials WHERE id = ? AND orbit_id = ?`,
		f.CredentialID, orbitID).Scan(&n); err != nil {
		return err
	}
	if n == 0 {
		return validation("embedding_fallback", "not_found", "fallback provider not found")
	}
	return nil
}

// isOutage tells a provider that is down or busy from a request that is
// wrong: only the first is worth retrying on another provider.
func isOutage(err error) bool {
	var pe *llm.ProviderError
	switch {
	case err == nil, errors.Is(err, context.Canceled), egress.IsBlocked(err):
		return false
	case errors.As(err, &pe):
		return pe.Status >= 500 || pe.Status == 429
	case errors.Is(err, llm.ErrNoEmbeddings), errors.Is(err, studio.ErrLocalOnly):
		return false
	}
	return true // timeout, refused connection, DNS, broken stream
}

// embedTexts embeds texts with the library's provider. If it is down and a
// fallback is set, the fallback embeds instead and its credential pays. The
// fallback's vectors must have the dimensions the library already uses
// (wantDims; 0 means the library has no vectors yet, and then there is
// nothing to compare against, so the fallback is not used). On any problem
// with the fallback the primary's error is returned. key names the model
// whose vectors came back, for the embedding cache.
func (s *Service) embedTexts(ctx context.Context, lib *Library, texts []string, purpose llm.Purpose, wantDims int) (vecs [][]float32, usage llm.Usage, key string, err error) {
	emb, err := s.models.Embedder(ctx, lib.orbitID, lib.CredentialID)
	if err != nil {
		return nil, llm.Usage{}, "", err
	}
	vecs, usage, err = emb.Embed(ctx, lib.EmbeddingModel, texts, purpose)
	if err == nil {
		if cerr := s.models.ChargeEmbedding(context.WithoutCancel(ctx), lib.orbitID, lib.ID, lib.CredentialID, lib.EmbeddingModel, usage.InputTokens); cerr != nil {
			s.opt.Log.Error("charge embeddings", "library", lib.ID, "err", cerr)
		}
		return vecs, usage, modelKey(lib), nil
	}
	fb := lib.EmbeddingFallback
	if fb == nil || !fb.Compatible || !isOutage(err) || ctx.Err() != nil {
		return nil, usage, "", err
	}
	primary := err
	if wantDims <= 0 {
		s.opt.Log.Warn("embedding fallback skipped: the library has no vectors yet to compare dimensions with", "library", lib.ID)
		return nil, usage, "", primary
	}
	fe, ferr := s.models.Embedder(ctx, lib.orbitID, fb.CredentialID)
	if ferr != nil {
		s.opt.Log.Warn("embedding fallback unavailable", "library", lib.ID, "err", ferr)
		return nil, usage, "", primary
	}
	fvecs, fusage, ferr := fe.Embed(ctx, fb.Model, texts, purpose)
	if ferr != nil {
		s.opt.Log.Warn("embedding fallback failed", "library", lib.ID, "err", ferr)
		return nil, usage, "", primary
	}
	if len(fvecs) != len(texts) {
		return nil, usage, "", primary
	}
	for _, v := range fvecs {
		if len(v) != wantDims {
			s.opt.Log.Warn("embedding fallback disabled: dimensions differ from the library's", "library", lib.ID, "want", wantDims, "got", len(v))
			return nil, usage, "", primary
		}
	}
	if cerr := s.models.ChargeEmbedding(context.WithoutCancel(ctx), lib.orbitID, lib.ID, fb.CredentialID, fb.Model, fusage.InputTokens); cerr != nil {
		s.opt.Log.Error("charge embeddings", "library", lib.ID, "err", cerr)
	}
	s.opt.Log.Warn("embedding fallback used", "library", lib.ID, "primary_err", primary.Error())
	return fvecs, fusage, fb.CredentialID + "|" + fb.Model, nil
}
