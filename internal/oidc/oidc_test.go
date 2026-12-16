package oidc_test

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"mercury/internal/oidc"
	"mercury/internal/oidc/oidctest"
)

const redirect = "http://mercury.test/cb"

func setup(t *testing.T) (*oidctest.IdP, *oidc.Provider) {
	t.Helper()
	idp := oidctest.New("cid", "secret")
	t.Cleanup(idp.Close)
	p := oidc.New(oidc.Config{Issuer: idp.URL(), ClientID: "cid", ClientSecret: "secret", RedirectURL: redirect}, http.DefaultClient, nil)
	return idp, p
}

// login walks the provider like a browser would and returns the Exchange result.
func login(t *testing.T, idp *oidctest.IdP, p *oidc.Provider, nonce string) (*oidc.Claims, error) {
	t.Helper()
	ctx := context.Background()
	verifier, challenge := oidc.PKCE(func(int) string { return strings.Repeat("v", 43) })
	au, err := p.AuthURL(ctx, "st", "n-1", challenge)
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Get(au)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	loc, err := url.Parse(resp.Header.Get("Location"))
	if err != nil || loc.Query().Get("state") != "st" {
		t.Fatalf("authorization did not redirect back: %v %q", err, resp.Header.Get("Location"))
	}
	return p.Exchange(ctx, loc.Query().Get("code"), verifier, nonce)
}

func TestLoginRS256AndES256(t *testing.T) {
	for _, ec := range []bool{false, true} {
		idp, p := setup(t)
		idp.EC = ec
		c, err := login(t, idp, p, "n-1")
		if err != nil {
			t.Fatalf("ec=%v: %v", ec, err)
		}
		if c.Subject != "sub-1" || c.Email != "ann@example.com" || !c.EmailVerified || c.Name != "Ann" {
			t.Fatalf("ec=%v: claims %+v", ec, c)
		}
	}
}

func TestRejections(t *testing.T) {
	cases := map[string]func(*oidctest.IdP){
		"bad signature":    func(i *oidctest.IdP) { i.Wrong = true },
		"bad EC signature": func(i *oidctest.IdP) { i.EC, i.Wrong = true, true },
		"wrong audience":   func(i *oidctest.IdP) { i.Edit = func(c map[string]any) { c["aud"] = "someone-else" } },
		"wrong issuer":     func(i *oidctest.IdP) { i.Edit = func(c map[string]any) { c["iss"] = "https://evil.example" } },
		"expired": func(i *oidctest.IdP) {
			i.Edit = func(c map[string]any) { c["exp"] = time.Now().Add(-time.Hour).Unix() }
		},
		"no expiry":   func(i *oidctest.IdP) { i.Edit = func(c map[string]any) { delete(c, "exp") } },
		"wrong nonce": func(i *oidctest.IdP) { i.Edit = func(c map[string]any) { c["nonce"] = "other" } },
		"two audiences without azp": func(i *oidctest.IdP) {
			i.Edit = func(c map[string]any) { c["aud"] = []string{"cid", "other"} }
		},
	}
	for name, mod := range cases {
		t.Run(name, func(t *testing.T) {
			idp, p := setup(t)
			mod(idp)
			if _, err := login(t, idp, p, "n-1"); !errors.Is(err, oidc.ErrToken) {
				t.Fatalf("want ErrToken, got %v", err)
			}
		})
	}
}

func TestNonceMismatchOnOurSide(t *testing.T) {
	idp, p := setup(t)
	if _, err := login(t, idp, p, "not-the-nonce"); !errors.Is(err, oidc.ErrToken) {
		t.Fatalf("want ErrToken, got %v", err)
	}
}

func TestAudienceListWithAZPAndStringVerified(t *testing.T) {
	idp, p := setup(t)
	idp.Edit = func(c map[string]any) {
		c["aud"] = []string{"cid", "other"}
		c["azp"] = "cid"
		c["email_verified"] = "true"
	}
	c, err := login(t, idp, p, "n-1")
	if err != nil || !c.EmailVerified {
		t.Fatalf("%+v %v", c, err)
	}
}

func TestAlgNoneAndHS256Refused(t *testing.T) {
	idp, p := setup(t)
	if _, err := login(t, idp, p, "n-1"); err != nil {
		t.Fatal(err)
	}
	for _, tok := range []string{
		"eyJhbGciOiJub25lIiwidHlwIjoiSldUIn0.e30.",
		"eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.e30.AAAA",
		"garbage",
	} {
		if _, err := p.Verify(context.Background(), tok, "n-1"); !errors.Is(err, oidc.ErrToken) {
			t.Fatalf("%q: want ErrToken, got %v", tok, err)
		}
	}
}

func TestWrongSecretIsExchangeError(t *testing.T) {
	idp, _ := setup(t)
	p := oidc.New(oidc.Config{Issuer: idp.URL(), ClientID: "cid", ClientSecret: "nope", RedirectURL: redirect}, http.DefaultClient, nil)
	if _, err := login(t, idp, p, "n-1"); !errors.Is(err, oidc.ErrExchange) {
		t.Fatalf("want ErrExchange, got %v", err)
	}
}

func TestIssuerMismatchInDiscovery(t *testing.T) {
	idp, _ := setup(t)
	p := oidc.New(oidc.Config{Issuer: idp.URL() + "/other", ClientID: "cid", RedirectURL: redirect}, http.DefaultClient, nil)
	if _, err := p.AuthURL(context.Background(), "s", "n", "c"); err == nil {
		t.Fatal("expected a discovery error")
	}
}
