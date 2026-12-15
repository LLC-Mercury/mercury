package flow

import (
	"context"
	"errors"
	"testing"

	"mercury/internal/identity"
)

func TestServiceKeys(t *testing.T) {
	s, _, db := setup(t)
	ctx := context.Background()
	chat := create(t, s, "chat", &Graph{
		Nodes: []Node{
			node("start", "start", startNode{}),
			node("llm", "llm", llmNode{CredentialID: "c", Model: "m", Prompt: "{{sys.query}}", Memory: true, Output: "text"}),
			node("answer", "answer", answerNode{Text: "{{llm.text}}"}),
		},
		Edges: []Edge{edge("start", "", "llm"), edge("llm", "", "answer")},
	})

	// Viewers cannot issue keys; editors can, and the secret is shown once.
	if _, _, err := s.CreateKey(ctx, "o1", "vw", chat, "bot"); !errors.Is(err, identity.ErrForbidden) {
		t.Fatalf("viewer made a key: %v", err)
	}
	k, secret, err := s.CreateKey(ctx, "o1", "ed", chat, "Telegram bot")
	if err != nil || len(secret) < 40 || secret[:3] != KeyPrefix || k.Prefix != secret[:9] {
		t.Fatalf("key %+v %v", k, err)
	}
	list, _ := s.Keys(ctx, "o1", "vw", chat)
	if len(list) != 1 || list[0].Name != "Telegram bot" {
		t.Fatalf("keys %+v", list)
	}

	// Only the live version runs, and a chat flow needs the end user.
	if _, err := s.RunWithKey(ctx, secret, "u1", RunInput{Query: "hi"}, nil, nil); !errors.Is(err, ErrNotPublished) {
		t.Fatalf("draft ran: %v", err)
	}
	if _, err := s.Publish(ctx, "o1", "ed", chat, ""); err != nil {
		t.Fatal(err)
	}
	var ve *identity.ValidationError
	if _, err := s.RunWithKey(ctx, secret, "", RunInput{Query: "hi"}, nil, nil); !errors.As(err, &ve) || ve.Field != "user" {
		t.Fatalf("no user: %v", err)
	}
	res, err := s.RunWithKey(ctx, secret, "u1", RunInput{Query: "hi"}, nil, nil)
	if err != nil || res.Status != "succeeded" || res.Answer != "reply: hi" {
		t.Fatalf("run %+v %v", res, err)
	}
	// Another end user cannot continue u1's conversation, nor can the console.
	if _, err := s.RunWithKey(ctx, secret, "u2", RunInput{Query: "and?", ConversationID: res.ConversationID}, nil, nil); !errors.Is(err, identity.ErrNotFound) {
		t.Fatalf("u2 joined u1's conversation: %v", err)
	}
	if _, err := s.RunWithKey(ctx, secret, "u1", RunInput{Query: "and?", ConversationID: res.ConversationID}, nil, nil); err != nil {
		t.Fatal(err)
	}
	var source string
	db.R.QueryRow(`SELECT source FROM flow_runs WHERE id = ?`, res.RunID).Scan(&source)
	if source != "api" {
		t.Fatalf("source %q", source)
	}

	// A key of one flow cannot stop another flow's runs; unknown keys fail.
	if err := s.StopWithKey(ctx, secret, "no-such-run"); !errors.Is(err, identity.ErrNotFound) {
		t.Fatalf("stop: %v", err)
	}
	if _, err := s.RunWithKey(ctx, KeyPrefix+"nope", "u1", RunInput{Query: "hi"}, nil, nil); !errors.Is(err, ErrBadAPIKey) {
		t.Fatalf("bad key: %v", err)
	}

	// Revoked keys stop working at once; deleting the flow removes its keys.
	if err := s.DeleteKey(ctx, "o1", "ed", chat, k.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RunWithKey(ctx, secret, "u1", RunInput{Query: "hi"}, nil, nil); !errors.Is(err, ErrBadAPIKey) {
		t.Fatalf("revoked key ran: %v", err)
	}
	_, secret2, _ := s.CreateKey(ctx, "o1", "ed", chat, "second")
	if err := s.Delete(ctx, "o1", "ed", chat); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RunWithKey(ctx, secret2, "u1", RunInput{Query: "hi"}, nil, nil); !errors.Is(err, ErrBadAPIKey) {
		t.Fatalf("key of a deleted flow ran: %v", err)
	}
}
