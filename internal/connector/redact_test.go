package connector

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"mercury/internal/identity"
)

func TestQuerySecretNeverInErrors(t *testing.T) {
	s, _ := setup(t, true)
	ctx := context.Background()
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, _, _ := w.(http.Hijacker).Hijack()
		conn.Close() // reset: the client reports a *url.Error with the full URL
	}))
	defer api.Close()
	secret := "q-secret-value-98765"
	c, err := s.Create(ctx, "o1", "admin", Input{Kind: KindOpenAPI, Name: "Pets", Spec: petSpec, Secret: &secret,
		Config: Config{URL: api.URL + "/v1", Auth: "query", AuthName: "api_key"}})
	if err != nil {
		t.Fatal(err)
	}
	out, err := s.Try(ctx, "o1", "editor", c.ID, "listPets", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	if !out.IsError || strings.Contains(out.Text, secret) || strings.Contains(out.Text, "api_key=") {
		t.Fatalf("error text: %q", out.Text)
	}
	tools, _ := s.Bind(ctx, "o1", []Ref{{Connector: c.ID}})
	_, rerr := tools[0].Run(ctx, json.RawMessage(`{}`))
	if rerr == nil || strings.Contains(rerr.Error(), secret) || strings.Contains(Describe(rerr), secret) {
		t.Fatalf("raw error: %v", rerr)
	}
}

func TestSecretHeaderNotSentOnCrossHostRedirect(t *testing.T) {
	s, _ := setup(t, true)
	s.client = &http.Client{} // plain client: only clientFor's own rule is under test
	ctx := context.Background()
	var leaked atomic.Value
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		leaked.Store(r.Header.Get("X-Api-Key") + r.URL.Query().Get("api_key"))
		w.Write([]byte("{}"))
	}))
	defer other.Close()
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// 127.0.0.1 and localhost are different hosts for the redirect.
		http.Redirect(w, r, strings.Replace(other.URL, "127.0.0.1", "localhost", 1)+"/x", http.StatusTemporaryRedirect)
	}))
	defer api.Close()
	secret := "hdr-secret-value-5555"
	c, err := s.Create(ctx, "o1", "admin", Input{Kind: KindOpenAPI, Name: "Pets", Spec: petSpec, Secret: &secret,
		Config: Config{URL: api.URL + "/v1", Auth: "header", AuthName: "X-Api-Key"}})
	if err != nil {
		t.Fatal(err)
	}
	s.Try(ctx, "o1", "editor", c.ID, "listPets", json.RawMessage(`{}`))
	if leaked.Load() == nil {
		t.Fatal("the redirect was not followed")
	}
	if v, _ := leaked.Load().(string); v != "" {
		t.Fatalf("secret reached the other host: %q", v)
	}
}

func TestScrubText(t *testing.T) {
	got := scrubText(`Get "https://api.example.com/v1/pets?api_key=abc&x=1": EOF`, "")
	if strings.Contains(got, "abc") || !strings.Contains(got, "EOF") {
		t.Fatal(got)
	}
	if got := scrubText("token abcd1234 failed", "abcd1234"); strings.Contains(got, "abcd1234") {
		t.Fatal(got)
	}
}

func TestSecretDoesNotFollowANewAddress(t *testing.T) {
	s, _ := setup(t, true)
	ctx := context.Background()
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer api.Close()
	secret := "stays-with-the-old-address"
	c, err := s.Create(ctx, "o1", "admin", Input{Kind: KindOpenAPI, Name: "Pets", Spec: petSpec, Secret: &secret,
		Config: Config{URL: api.URL + "/v1", Auth: "header", AuthName: "X-Api-Key"}})
	if err != nil {
		t.Fatal(err)
	}
	for name, cfg := range map[string]Config{
		"url":       {URL: "http://127.0.0.1:1/v1", Auth: "header", AuthName: "X-Api-Key"},
		"auth name": {URL: api.URL + "/v1", Auth: "header", AuthName: "X-Other"},
		"auth type": {URL: api.URL + "/v1", Auth: "query", AuthName: "key"},
	} {
		_, err := s.Update(ctx, "o1", "admin", c.ID, Input{Name: "Pets", Config: cfg})
		var ve *identity.ValidationError
		if !errors.As(err, &ve) || ve.Field != "secret" {
			t.Errorf("%s: err = %v", name, err)
		}
	}
	// Same address, or a new secret together with the change, is fine.
	if _, err := s.Update(ctx, "o1", "admin", c.ID, Input{Name: "Pets 2", Config: c.Config}); err != nil {
		t.Fatalf("rename: %v", err)
	}
	fresh := "a-new-secret-value"
	if _, err := s.Update(ctx, "o1", "admin", c.ID, Input{Name: "Pets", Secret: &fresh,
		Config: Config{URL: api.URL + "/v2", Auth: "header", AuthName: "X-Api-Key"}}); err != nil {
		t.Fatalf("new secret: %v", err)
	}
}
