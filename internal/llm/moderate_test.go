package llm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestModerate(t *testing.T) {
	var got map[string]any
	var path, auth string
	status, reply := 200, ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path, auth = r.URL.Path, r.Header.Get("Authorization")
		got = nil
		json.NewDecoder(r.Body).Decode(&got)
		w.WriteHeader(status)
		fmt.Fprint(w, reply)
	}))
	defer srv.Close()
	ctx := context.Background()
	p, _ := New(Config{Kind: OpenAICompatible, APIKey: "k", BaseURL: srv.URL + "/v1"}, srv.Client())
	m, err := ModeratorOf(p)
	if err != nil {
		t.Fatal(err)
	}

	reply = `{"results":[{"flagged":true,"categories":{"violence":true,"hate":false,"harassment":true}}]}`
	flagged, reason, err := m.Moderate(ctx, "omni-moderation-latest", "text")
	if err != nil || !flagged || reason != "harassment, violence" {
		t.Fatalf("%v %q %v", flagged, reason, err)
	}
	if path != "/v1/moderations" || auth != "Bearer k" || got["model"] != "omni-moderation-latest" || got["input"] != "text" {
		t.Fatalf("request %s %s %v", path, auth, got)
	}
	reply = `{"results":[{"flagged":false,"categories":{"violence":false}}]}`
	if flagged, reason, err = m.Moderate(ctx, "", "fine"); err != nil || flagged || reason != "" {
		t.Fatalf("%v %q %v", flagged, reason, err)
	}
	if _, has := got["model"]; has {
		t.Fatalf("an empty model was sent: %v", got)
	}
	// Errors: a refusing server and an empty answer.
	status, reply = 400, `{"error":{"message":"bad"}}`
	if _, _, err = m.Moderate(ctx, "m", "x"); err == nil {
		t.Fatal("a 400 was accepted")
	}
	status, reply = 200, `{"results":[]}`
	if _, _, err = m.Moderate(ctx, "m", "x"); err == nil {
		t.Fatal("an empty answer was accepted")
	}
}

func TestModerationSupport(t *testing.T) {
	for _, k := range []Kind{OpenAI, OpenAICompatible} {
		if !CanModerate(k) {
			t.Errorf("%s cannot moderate", k)
		}
	}
	if CanModerate(Anthropic) {
		t.Error("anthropic has no moderation endpoint")
	}
	p, err := New(Config{Kind: Anthropic, APIKey: "k"}, http.DefaultClient)
	if err == nil {
		if _, err := ModeratorOf(p); !errors.Is(err, ErrNoModeration) {
			t.Fatalf("anthropic: %v", err)
		}
	}
}
