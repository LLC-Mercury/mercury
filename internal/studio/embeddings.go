package studio

import (
	"context"
	"database/sql"
	"errors"

	"mercury/internal/llm"
)

// Embedder returns the embedding client of an orbit's provider key. It obeys
// local-only mode like chat does.
func (s *Service) Embedder(ctx context.Context, orbitID, credID string) (llm.Embedder, error) {
	p, err := s.provider(ctx, orbitID, credID)
	if err != nil {
		return nil, err
	}
	return llm.EmbedderOf(p)
}

// CheckBudget refuses paid work once the orbit's monthly limit is spent.
func (s *Service) CheckBudget(ctx context.Context, orbitID string) error {
	return s.checkBudget(ctx, orbitID)
}

// ChargeEmbedding adds embedding tokens to the orbit's spend, under the
// library that used them.
func (s *Service) ChargeEmbedding(ctx context.Context, orbitID, libraryID, credID, model string, tokens int) error {
	if tokens <= 0 {
		return nil
	}
	u := llm.Usage{InputTokens: tokens}
	cost, priced := s.costOf(ctx, credID, model, u)
	return s.db.TxCommitted(ctx, func(tx *sql.Tx) error {
		return recordUsage(ctx, tx, orbitID, month(s.now()), libraryID, "library", u, cost, priced)
	})
}

// Provider returns the client of an orbit's provider key for work a library
// does with a chat or rerank model. It obeys local-only mode like chat does.
func (s *Service) Provider(ctx context.Context, orbitID, credID string) (llm.Provider, error) {
	return s.provider(ctx, orbitID, credID)
}

// ChargeLibrary adds model usage a library caused (reranking, generated
// questions) to the orbit's spend, under that library.
func (s *Service) ChargeLibrary(ctx context.Context, orbitID, libraryID, credID, model string, u llm.Usage) error {
	if u.InputTokens <= 0 && u.OutputTokens <= 0 {
		return nil
	}
	cost, priced := s.costOf(ctx, credID, model, u)
	return s.db.TxCommitted(ctx, func(tx *sql.Tx) error {
		return recordUsage(ctx, tx, orbitID, month(s.now()), libraryID, "library", u, cost, priced)
	})
}

// Classify turns a provider error into a ProviderFailure with a stable code.
func Classify(err error) error {
	var pf *ProviderFailure
	if errors.As(err, &pf) {
		return err
	}
	if errors.Is(err, llm.ErrNoEmbeddings) {
		return &ProviderFailure{Code: "provider_no_embeddings", Detail: err.Error()}
	}
	return classify(err)
}
