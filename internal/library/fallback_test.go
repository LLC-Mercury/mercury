package library

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"mercury/internal/identity"
	"mercury/internal/llm"
)

// scriptedEmbedder wraps the fake embedder with a switchable provider error.
type scriptedEmbedder struct {
	inner *fakeEmbedder
	err   atomic.Pointer[llm.ProviderError]
	netEr atomic.Bool
	calls atomic.Int64
}

func (e *scriptedEmbedder) Embed(ctx context.Context, model string, texts []string, p llm.Purpose) ([][]float32, llm.Usage, error) {
	e.calls.Add(1)
	if pe := e.err.Load(); pe != nil {
		return nil, llm.Usage{}, pe
	}
	if e.netEr.Load() {
		return nil, llm.Usage{}, errors.New("dial tcp: connection refused")
	}
	return e.inner.Embed(ctx, model, texts, p)
}

func fallbackEnv(t *testing.T, fbDims int) (*env, *scriptedEmbedder, *scriptedEmbedder, *Library) {
	t.Helper()
	e := setup(t)
	e.db.W.Exec(`INSERT INTO provider_credentials(id, orbit_id, kind, name, created_by, created_at) VALUES ('c2', 'o1', 'openai_compatible', 'Mirror', 'u', 0)`)
	primary := &scriptedEmbedder{inner: &fakeEmbedder{dims: 96}}
	mirror := &scriptedEmbedder{inner: &fakeEmbedder{dims: fbDims}}
	e.models.byCred = map[string]llm.Embedder{"c1": primary, "c2": mirror}
	lib, err := e.s.CreateLibrary(context.Background(), e.orbit, "owner", LibraryInput{Name: "L", CredentialID: "c1", EmbeddingModel: "emb",
		EmbeddingFallback: &EmbeddingFallback{CredentialID: "c2", Model: "emb-mirror", Compatible: true}})
	if err != nil {
		t.Fatal(err)
	}
	if lib.EmbeddingFallback == nil || lib.EmbeddingFallback.CredentialID != "c2" {
		t.Fatalf("fallback not stored: %+v", lib.EmbeddingFallback)
	}
	return e, primary, mirror, lib
}

func TestEmbeddingFallbackOnOutage(t *testing.T) {
	e, primary, mirror, lib := fallbackEnv(t, 96)
	ctx := context.Background()
	e.upload(t, lib.ID, "a.md", delivery)
	e.wait(t, lib.ID)
	if mirror.calls.Load() != 0 || e.models.chargedBy["c1"] == 0 {
		t.Fatalf("healthy primary: mirror calls %d, charged %v", mirror.calls.Load(), e.models.chargedBy)
	}
	chargedPrimary := e.models.chargedBy["c1"]

	// A 503 from the primary: indexing and queries go to the mirror, which pays.
	primary.err.Store(&llm.ProviderError{Status: 503, Message: "overloaded"})
	e.upload(t, lib.ID, "b.md", returns)
	for _, d := range e.wait(t, lib.ID) {
		if d.Status != "ready" {
			t.Fatalf("%s: %s %s", d.Name, d.Status, d.Error)
		}
	}
	if e.models.chargedBy["c2"] == 0 || e.models.chargedBy["c1"] != chargedPrimary {
		t.Fatalf("usage not charged to the fallback: %v", e.models.chargedBy)
	}
	res, err := e.s.Search(ctx, e.orbit, "viewer", []string{lib.ID}, Query{Text: "вернуть товар чек", Mode: "vector", MinScore: 0.1})
	if err != nil || len(res.Hits) == 0 || res.Hits[0].DocumentName != "b.md" {
		t.Fatalf("query under outage: %+v %v", res, err)
	}

	// An unreachable primary (timeout, refused connection) counts as an outage too.
	primary.err.Store(nil)
	primary.netEr.Store(true)
	before := mirror.calls.Load()
	if _, err := e.s.Search(ctx, e.orbit, "viewer", []string{lib.ID}, Query{Text: "совсем другой вопрос про парковку", Mode: "vector", MinScore: 0.1}); err != nil {
		t.Fatal(err)
	}
	if mirror.calls.Load() == before {
		t.Fatal("unreachable primary did not use the fallback")
	}
}

func TestEmbeddingFallbackNotForBadKeyOrRequest(t *testing.T) {
	for _, status := range []int{401, 400, 404} {
		e, primary, mirror, lib := fallbackEnv(t, 96)
		e.upload(t, lib.ID, "a.md", delivery)
		e.wait(t, lib.ID)
		primary.err.Store(&llm.ProviderError{Status: status, Message: "no"})
		e.upload(t, lib.ID, "b.md", returns)
		docs := e.wait(t, lib.ID)
		failed := 0
		for _, d := range docs {
			if d.Status == "error" {
				failed++
			}
		}
		if failed != 1 || mirror.calls.Load() != 0 {
			t.Fatalf("status %d: %d failed documents, mirror called %d times", status, failed, mirror.calls.Load())
		}
	}
}

func TestEmbeddingFallbackDimsMismatchReturnsOriginalError(t *testing.T) {
	e, primary, mirror, lib := fallbackEnv(t, 64)
	e.upload(t, lib.ID, "a.md", delivery)
	e.wait(t, lib.ID)
	primary.err.Store(&llm.ProviderError{Status: 502, Message: "bad gateway"})
	e.upload(t, lib.ID, "b.md", returns)
	var bad *Document
	for _, d := range e.wait(t, lib.ID) {
		if d.Name == "b.md" {
			d := d
			bad = &d
		}
	}
	if bad == nil || bad.Status != "error" || mirror.calls.Load() == 0 {
		t.Fatalf("mismatching fallback: %+v, mirror calls %d", bad, mirror.calls.Load())
	}
	if e.models.chargedBy["c2"] != 0 {
		t.Fatalf("a rejected fallback was charged: %v", e.models.chargedBy)
	}
	// The same on the query side: the primary's error comes back, search by words still works.
	if _, _, err := e.s.queryVector(context.Background(), mustLibrary(t, e, lib.ID), "новый запрос"); err == nil {
		t.Fatal("query with a mismatching fallback succeeded")
	} else {
		var pe *llm.ProviderError
		if !errors.As(err, &pe) || pe.Status != 502 {
			t.Fatalf("want the primary's error, got %v", err)
		}
	}
}

func TestEmbeddingFallbackNeedsKnownDims(t *testing.T) {
	e, primary, mirror, lib := fallbackEnv(t, 96)
	primary.err.Store(&llm.ProviderError{Status: 500, Message: "down"})
	e.upload(t, lib.ID, "a.md", delivery) // nothing indexed yet: no dimensions to compare with
	for _, d := range e.wait(t, lib.ID) {
		if d.Status != "error" {
			t.Fatalf("%s: %s", d.Name, d.Status)
		}
	}
	if mirror.calls.Load() != 0 {
		t.Fatal("fallback used before the library has vectors")
	}
}

func mustLibrary(t *testing.T, e *env, id string) *Library {
	t.Helper()
	l, err := e.s.library(context.Background(), e.orbit, id)
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func TestEmbeddingFallbackValidation(t *testing.T) {
	e := setup(t)
	e.db.W.Exec(`INSERT INTO provider_credentials(id, orbit_id, kind, name, created_by, created_at) VALUES ('c2', 'o1', 'openai', 'B', 'u', 0)`)
	ctx := context.Background()
	mk := func(fb *EmbeddingFallback) error {
		_, err := e.s.CreateLibrary(ctx, e.orbit, "owner", LibraryInput{Name: "L", CredentialID: "c1", EmbeddingModel: "emb", EmbeddingFallback: fb})
		return err
	}
	for name, fb := range map[string]*EmbeddingFallback{
		"unconfirmed": {CredentialID: "c2", Model: "m", Compatible: false},
		"same":        {CredentialID: "c1", Model: "emb", Compatible: true},
		"no model":    {CredentialID: "c2", Compatible: true},
		"foreign":     {CredentialID: "nope", Model: "m", Compatible: true},
	} {
		var ve *identity.ValidationError
		if err := mk(fb); !errors.As(err, &ve) {
			t.Fatalf("%s: want a validation error, got %v", name, err)
		}
	}
	if err := mk(&EmbeddingFallback{}); err != nil {
		t.Fatalf("empty fallback: %v", err)
	}
	// Update: nil keeps, empty removes, a new primary model drops it.
	lib, err := e.s.CreateLibrary(ctx, e.orbit, "owner", LibraryInput{Name: "L", CredentialID: "c1", EmbeddingModel: "emb",
		EmbeddingFallback: &EmbeddingFallback{CredentialID: "c2", Model: "m", Compatible: true}})
	if err != nil {
		t.Fatal(err)
	}
	in := LibraryInput{Name: "L2", CredentialID: "c1", EmbeddingModel: "emb"}
	if got, err := e.s.UpdateLibrary(ctx, e.orbit, lib.ID, "owner", in); err != nil || got.EmbeddingFallback == nil {
		t.Fatalf("nil must keep the fallback: %+v %v", got, err)
	}
	in.EmbeddingModel = "other"
	if got, err := e.s.UpdateLibrary(ctx, e.orbit, lib.ID, "owner", in); err != nil || got.EmbeddingFallback != nil {
		t.Fatalf("a new primary model must drop the fallback: %+v %v", got, err)
	}
	in.EmbeddingFallback = &EmbeddingFallback{CredentialID: "c2", Model: "m", Compatible: true}
	if got, err := e.s.UpdateLibrary(ctx, e.orbit, lib.ID, "owner", in); err != nil || got.EmbeddingFallback == nil {
		t.Fatalf("set: %+v %v", got, err)
	}
	in.EmbeddingFallback = &EmbeddingFallback{}
	if got, err := e.s.UpdateLibrary(ctx, e.orbit, lib.ID, "owner", in); err != nil || got.EmbeddingFallback != nil {
		t.Fatalf("empty must remove: %+v %v", got, err)
	}
}
