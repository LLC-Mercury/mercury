package studio

import (
	"context"
	"errors"
	"strings"
	"testing"

	"mercury/internal/identity"
)

func TestPublishVersionsAndPublicLink(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	cred := e.connect(t)
	noop := func(string, string) error { return nil }
	collect := func(b *strings.Builder) func(string) error {
		return func(s string) error { b.WriteString(s); return nil }
	}

	a, _ := e.svc.CreateAssistant(ctx, e.orbit, e.owner, "Bot")
	if _, err := e.svc.Publish(ctx, e.orbit, e.owner, a.ID, ""); !errors.Is(err, ErrNotConfigured) {
		t.Fatalf("publishing an unconfigured assistant: %v", err)
	}
	if _, err := e.svc.SetPublicLink(ctx, e.orbit, e.owner, a.ID, true, false); !errors.Is(err, ErrNotPublished) {
		t.Fatalf("a link needs a published version: %v", err)
	}
	cfg := Config{Prompt: "v1 for {{who}}", CredentialID: cred.ID, Model: "echo-1", HistoryTokens: 1000}
	a, _ = e.svc.UpdateAssistant(ctx, e.orbit, e.owner, a.ID, "Bot", cfg)
	a, err := e.svc.Publish(ctx, e.orbit, e.owner, a.ID, "first")
	if err != nil || a.Live == nil || a.Live.Number != 1 || a.Changed {
		t.Fatalf("publish: %+v %v", a, err)
	}
	a, _ = e.svc.Publish(ctx, e.orbit, e.owner, a.ID, "")
	if a.Live.Number != 1 {
		t.Fatal("publishing with no changes must not add a version")
	}

	// Draft edits stay private until published.
	cfg.Prompt = "v2 for {{who}}"
	a, _ = e.svc.UpdateAssistant(ctx, e.orbit, e.owner, a.ID, "Bot 2", cfg)
	if !a.Changed {
		t.Fatal("draft edit must show as unpublished")
	}
	a, err = e.svc.SetPublicLink(ctx, e.orbit, e.owner, a.ID, true, false)
	if err != nil || !a.Public.Enabled || len(a.Public.Code) < 16 {
		t.Fatalf("link: %+v %v", a.Public, err)
	}
	visitor := PublicVisitor(a.Public.Code, "visitor-1")
	info, err := e.svc.AppInfo(ctx, visitor)
	if err != nil || info.Name != "Bot" || strings.Join(info.Variables, ",") != "who" {
		t.Fatalf("info serves the live version: %+v %v", info, err)
	}
	var text strings.Builder
	var conv string
	_, err = e.svc.AppChat(ctx, visitor, ChatInput{Query: "hello", Inputs: map[string]string{"who": "Kim"}},
		func(c, m string) error { conv = c; return nil }, collect(&text))
	if err != nil || text.String() != "echo: hello" {
		t.Fatalf("public chat: %q %v", text.String(), err)
	}
	if sys := e.llm.last["messages"].([]any)[0].(map[string]any)["content"]; sys != "v1 for Kim" {
		t.Fatalf("public chat must use the live version, got %q", sys)
	}

	// Visitors see only their own conversations; console members do not see them either.
	if list, _ := e.svc.AppConversations(ctx, visitor); len(list) != 1 {
		t.Fatalf("visitor conversations %+v", list)
	}
	other := PublicVisitor(a.Public.Code, "visitor-2")
	if list, _ := e.svc.AppConversations(ctx, other); len(list) != 0 {
		t.Fatal("another visitor must not see the conversation")
	}
	if _, err := e.svc.AppMessages(ctx, other, conv); !errors.Is(err, identity.ErrNotFound) {
		t.Fatalf("another visitor reading messages: %v", err)
	}
	if list, _ := e.svc.ListConversations(ctx, e.orbit, e.owner, a.ID); len(list) != 0 {
		t.Fatal("console preview list must not include visitors")
	}

	// Publish v2, restore v1 into the draft.
	a, _ = e.svc.Publish(ctx, e.orbit, e.owner, a.ID, "second")
	e.svc.AppChat(ctx, visitor, ChatInput{ConversationID: conv, Query: "again"}, noop, collect(&strings.Builder{}))
	if sys := e.llm.last["messages"].([]any)[0].(map[string]any)["content"]; sys != "v2 for Kim" {
		t.Fatalf("after publishing v2: %q", sys)
	}
	versions, _ := e.svc.ListVersions(ctx, e.orbit, e.owner, a.ID)
	if len(versions) != 2 || !versions[0].Live || versions[0].Number != 2 || versions[1].Notes != "first" || versions[0].PublishedBy != "Ann" {
		t.Fatalf("versions %+v", versions)
	}
	a, err = e.svc.RestoreVersion(ctx, e.orbit, e.owner, a.ID, versions[1].ID)
	if err != nil || a.Config.Prompt != "v1 for {{who}}" || a.Name != "Bot" || !a.Changed || a.Live.Number != 2 {
		t.Fatalf("restore: %+v %v", a, err)
	}

	// A new link cuts off the old one; turning it off cuts off everyone.
	old := a.Public.Code
	a, _ = e.svc.SetPublicLink(ctx, e.orbit, e.owner, a.ID, true, true)
	if a.Public.Code == old {
		t.Fatal("expected a new code")
	}
	if _, err := e.svc.AppInfo(ctx, PublicVisitor(old, "x")); !errors.Is(err, identity.ErrNotFound) {
		t.Fatalf("old link: %v", err)
	}
	e.svc.SetPublicLink(ctx, e.orbit, e.owner, a.ID, false, false)
	if _, err := e.svc.AppInfo(ctx, PublicVisitor(a.Public.Code, "x")); !errors.Is(err, identity.ErrNotFound) {
		t.Fatalf("disabled link: %v", err)
	}
}

func TestServiceAPIKeys(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	cred := e.connect(t)
	a, _ := e.svc.CreateAssistant(ctx, e.orbit, e.owner, "Bot")
	a, _ = e.svc.UpdateAssistant(ctx, e.orbit, e.owner, a.ID, "Bot", Config{Prompt: "p", CredentialID: cred.ID, Model: "echo-1"})

	k, secret, err := e.svc.CreateAPIKey(ctx, e.orbit, e.owner, a.ID, "Website")
	if err != nil || !strings.HasPrefix(secret, "mk-") || !strings.HasPrefix(secret, k.Prefix) || len(secret) < 40 {
		t.Fatalf("create key: %+v %v", k, err)
	}
	var stored []byte
	e.db.R.QueryRow(`SELECT key_hash FROM api_keys WHERE id = ?`, k.ID).Scan(&stored)
	if len(stored) != 32 || strings.Contains(string(stored), secret[3:]) {
		t.Fatal("only a hash of the key may be stored")
	}
	noop := func(string, string) error { return nil }
	drop := func(string) error { return nil }
	if _, err := e.svc.AppChat(ctx, APIVisitor(secret, "u1"), ChatInput{Query: "hi"}, noop, drop); !errors.Is(err, ErrNotPublished) {
		t.Fatalf("unpublished: %v", err)
	}
	e.svc.Publish(ctx, e.orbit, e.owner, a.ID, "")
	if _, err := e.svc.AppChat(ctx, APIVisitor(secret, ""), ChatInput{Query: "hi"}, noop, drop); err == nil {
		t.Fatal("the end user must be named")
	}
	res, err := e.svc.AppChat(ctx, APIVisitor(secret, "u1"), ChatInput{Query: "hi"}, noop, drop)
	if err != nil || res.Answer != "echo: hi" {
		t.Fatalf("api chat: %+v %v", res, err)
	}
	if list, _ := e.svc.AppConversations(ctx, APIVisitor(secret, "u2")); len(list) != 0 {
		t.Fatal("end users are kept apart")
	}
	if _, err := e.svc.AppInfo(ctx, APIVisitor("mk-wrong", "u1")); !errors.Is(err, ErrBadAPIKey) {
		t.Fatalf("wrong key: %v", err)
	}
	keys, _ := e.svc.ListAPIKeys(ctx, e.orbit, e.owner, a.ID)
	if len(keys) != 1 || keys[0].LastUsedAt == nil {
		t.Fatalf("keys %+v", keys)
	}
	e.svc.DeleteAPIKey(ctx, e.orbit, e.owner, a.ID, k.ID)
	if _, err := e.svc.AppInfo(ctx, APIVisitor(secret, "u1")); !errors.Is(err, ErrBadAPIKey) {
		t.Fatalf("revoked key: %v", err)
	}
	// Deleting the assistant takes its versions and keys with it.
	if err := e.svc.DeleteAssistant(ctx, e.orbit, e.owner, a.ID); err != nil {
		t.Fatal(err)
	}
}
