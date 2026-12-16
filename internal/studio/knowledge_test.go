package studio

import (
	"context"
	"errors"
	"strings"
	"testing"

	"mercury/internal/identity"
	"mercury/internal/library/meta"
	"mercury/internal/llm"
)

func TestAnswersWithLibraryPassages(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	cred := e.connect(t)
	if _, err := e.db.W.Exec(`INSERT INTO libraries(id, orbit_id, name, created_by, created_at, updated_at) VALUES ('lib1', ?, 'Справка', ?, 0, 0)`,
		e.orbit, e.owner); err != nil {
		t.Fatal(err)
	}
	var searched []string
	e.svc.SetRetriever(func(_ context.Context, orbitID string, o RetrieveOptions) ([]Citation, error) {
		query := o.Query
		searched = append(searched, query)
		if strings.Contains(query, "пингвин") {
			return nil, nil
		}
		return []Citation{{DocumentID: "d1", DocumentName: "delivery.pdf", LibraryID: "lib1", Page: 3, Score: 0.82,
			Content: "Курьер привозит заказ за два дня."}}, nil
	})
	a, _ := e.svc.CreateAssistant(ctx, e.orbit, e.owner, "Bot")
	if _, err := e.svc.UpdateAssistant(ctx, e.orbit, e.owner, a.ID, "Bot",
		Config{CredentialID: cred.ID, Model: "echo-1", Knowledge: Knowledge{Libraries: []string{"nope"}}}); err == nil {
		t.Fatal("unknown library accepted")
	}
	if _, err := e.svc.UpdateAssistant(ctx, e.orbit, e.owner, a.ID, "Bot",
		Config{CredentialID: cred.ID, Model: "echo-1", HistoryTokens: 2000, Knowledge: Knowledge{Libraries: []string{"lib1", "lib1"}, Strict: true}}); err != nil {
		t.Fatal(err)
	}
	ok := func(string, string) error { return nil }
	res, err := e.svc.Chat(ctx, e.orbit, e.owner, a.ID, ChatInput{Query: "Сколько идёт доставка заказа по городу?"}, ok, func(string) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Citations) != 1 || res.Citations[0].N != 1 || res.Citations[0].Page != 3 {
		t.Fatalf("citations: %+v", res.Citations)
	}
	system := lastSystem(e)
	for _, want := range []string{"[1] delivery.pdf, page 3", "Курьер привозит заказ за два дня.", "Answer only from these passages"} {
		if !strings.Contains(system, want) {
			t.Fatalf("system prompt lacks %q:\n%s", want, system)
		}
	}
	msgs, _ := e.svc.Messages(ctx, e.orbit, e.owner, a.ID, res.ConversationID)
	if len(msgs) != 1 || len(msgs[0].Citations) != 1 || msgs[0].Citations[0].DocumentName != "delivery.pdf" {
		t.Fatalf("stored citations: %+v", msgs)
	}

	// A short follow-up is searched together with the previous question.
	if _, err := e.svc.Chat(ctx, e.orbit, e.owner, a.ID, ChatInput{ConversationID: res.ConversationID, Query: "а в выходные?"}, ok, func(string) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if last := searched[len(searched)-1]; !strings.Contains(last, "доставка") || !strings.Contains(last, "выходные") {
		t.Fatalf("follow-up searched as %q", last)
	}

	// Nothing found in strict mode: the model is told so instead of guessing.
	res, _ = e.svc.Chat(ctx, e.orbit, e.owner, a.ID, ChatInput{Query: "Где живут пингвины на самом деле?"}, ok, func(string) error { return nil })
	if len(res.Citations) != 0 || !strings.Contains(lastSystem(e), "No relevant passages were found") {
		t.Fatalf("empty strict search: %+v\n%s", res.Citations, lastSystem(e))
	}
}

func lastSystem(e *env) string {
	e.llm.mu.Lock()
	defer e.llm.mu.Unlock()
	for _, m := range e.llm.last["messages"].([]any) {
		msg := m.(map[string]any)
		if msg["role"] == "system" || msg["role"] == "developer" {
			return msg["content"].(string)
		}
	}
	return ""
}

func TestKnowledgeFilter(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	cred := e.connect(t)
	e.db.W.Exec(`INSERT INTO libraries(id, orbit_id, name, created_by, created_at, updated_at) VALUES ('lib1', ?, 'Справка', ?, 0, 0)`, e.orbit, e.owner)
	var got RetrieveOptions
	e.svc.SetRetriever(func(_ context.Context, _ string, o RetrieveOptions) ([]Citation, error) {
		got = o
		return []Citation{{DocumentID: "d1", DocumentName: "hr.pdf", LibraryID: "lib1", Content: "Отпуск 28 дней."}}, nil
	})
	a, _ := e.svc.CreateAssistant(ctx, e.orbit, e.owner, "Bot")
	bad := Knowledge{Libraries: []string{"lib1"}, Filter: &meta.Filter{All: []meta.Cond{{Key: "Dept", Op: "eq", Value: "hr"}}}}
	_, err := e.svc.UpdateAssistant(ctx, e.orbit, e.owner, a.ID, "Bot", Config{CredentialID: cred.ID, Model: "echo-1", Knowledge: bad})
	var ve *identity.ValidationError
	if !errors.As(err, &ve) || ve.Field != "filter.all.0.key" {
		t.Fatalf("bad filter: %v", err)
	}
	k := Knowledge{Libraries: []string{"lib1"}, TopK: 3, Filter: &meta.Filter{Any: []meta.Cond{{Key: "dept", Op: "in", Value: []any{"hr", "legal"}}}}}
	if _, err := e.svc.UpdateAssistant(ctx, e.orbit, e.owner, a.ID, "Bot", Config{CredentialID: cred.ID, Model: "echo-1", Knowledge: k}); err != nil {
		t.Fatal(err)
	}
	ok := func(string, string) error { return nil }
	if _, err := e.svc.Chat(ctx, e.orbit, e.owner, a.ID, ChatInput{Query: "Сколько дней длится ежегодный отпуск у сотрудников?"}, ok, func(string) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if got.TopK != 3 || got.Filter == nil || len(got.Filter.Any) != 1 || got.Filter.Any[0].Key != "dept" || len(got.Libraries) != 1 {
		t.Fatalf("searched with %+v", got)
	}
	// An empty filter is stored as none.
	k.Filter = &meta.Filter{}
	saved, err := e.svc.UpdateAssistant(ctx, e.orbit, e.owner, a.ID, "Bot", Config{CredentialID: cred.ID, Model: "echo-1", Knowledge: k})
	if err != nil || saved.Config.Knowledge.Filter != nil {
		t.Fatalf("empty filter: %+v %v", saved.Config.Knowledge, err)
	}
}

// A short follow-up after a long message is still in its own search: the
// library keeps only the first 2000 characters of a query.
func TestKnowledgeFollowUpKeepsQuestion(t *testing.T) {
	e := setup(t)
	var got string
	e.svc.SetRetriever(func(_ context.Context, _ string, o RetrieveOptions) ([]Citation, error) {
		got = o.Query
		return nil, nil
	})
	hist := []llm.Message{{Role: "user", Content: strings.Repeat("длинное письмо ", 300)}, {Role: "assistant", Content: "Понял."}}
	e.svc.knowledge(context.Background(), e.orbit, Knowledge{Libraries: []string{"lib1"}}, "а сколько стоит доставка?", hist)
	if r := []rune(got); len(r) > maxSearchQuery || !strings.HasPrefix(got, "а сколько стоит доставка?") ||
		!strings.Contains(got, "длинное письмо") {
		t.Fatalf("searched with %d chars: %.80q...", len(r), got)
	}
}
