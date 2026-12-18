package studio

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"mercury/internal/llm"
)

func TestChatFallsBackWhenPrimaryStalls(t *testing.T) {
	e := setup(t)
	fallback := e.connect(t)
	primaryCanceled := make(chan struct{})
	primary := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\" \"}}]}\n\n")
		w.(http.Flusher).Flush()
		<-r.Context().Done()
		close(primaryCanceled)
	}))
	t.Cleanup(primary.Close)

	ctx, cancel := context.WithTimeout(context.Background(), primaryReplyWait+4*time.Second)
	defer cancel()
	if _, err := e.db.W.ExecContext(ctx, `INSERT INTO provider_credentials(id, orbit_id, kind, name, base_url, enc_key, key_hint, created_by, created_at)
		VALUES ('slow', ?, 'openai_compatible', 'Slow', ?, NULL, '', ?, 0)`, e.orbit, primary.URL, e.owner); err != nil {
		t.Fatal(err)
	}
	assistant, err := e.svc.CreateAssistant(ctx, e.orbit, e.owner, "Assistant")
	if err != nil {
		t.Fatal(err)
	}
	_, err = e.svc.UpdateAssistant(ctx, e.orbit, e.owner, assistant.ID, assistant.Name, Config{
		CredentialID: "slow", Model: "slow", FallbackCredentialID: fallback.ID, FallbackModel: "echo-1",
	})
	if err != nil {
		t.Fatal(err)
	}

	var answer string
	result, err := e.svc.Chat(ctx, e.orbit, e.owner, assistant.ID, ChatInput{Query: "test"},
		func(string, string) error { return nil }, func(delta string) error { answer += delta; return nil })
	if err != nil || result == nil || result.Status != "done" || !result.Fallback || answer != "echo: test" {
		t.Fatalf("expected fallback answer, got %q %+v %v", answer, result, err)
	}
	select {
	case <-primaryCanceled:
	case <-ctx.Done():
		t.Fatal("primary request was not canceled")
	}
}

func TestReplyWaitStopsAfterFirstText(t *testing.T) {
	const wait = 300 * time.Millisecond
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"\\n\"}}]}\n\n")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"First\"}}]}\n\n")
		w.(http.Flusher).Flush()
		pause := time.NewTimer(2 * wait)
		defer pause.Stop()
		select {
		case <-r.Context().Done():
			return
		case <-pause.C:
		}
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\" second\"}}]}\n\ndata: [DONE]\n\n")
	}))
	t.Cleanup(provider.Close)
	p, err := llm.New(llm.Config{Kind: llm.OpenAICompatible, BaseURL: provider.URL}, provider.Client())
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	var answer string
	_, err = streamWithReplyWait(ctx, p, llm.Request{Model: "m"}, wait, func(delta string) error {
		answer += delta
		return nil
	})
	if err != nil || answer != "\nFirst second" {
		t.Fatalf("expected complete stream, got %q %v", answer, err)
	}
}
