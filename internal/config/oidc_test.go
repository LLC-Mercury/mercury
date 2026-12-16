package config

import "testing"

func TestLoadOIDC(t *testing.T) {
	t.Setenv("MERCURY_OIDC_ISSUER", "")
	if o, err := loadOIDC(); err != nil || o.Enabled() || !o.PasswordLogin {
		t.Fatalf("off: %+v %v", o, err)
	}

	t.Setenv("MERCURY_OIDC_ISSUER", "https://idp.example/realm/")
	if _, err := loadOIDC(); err == nil {
		t.Fatal("client id is required")
	}
	t.Setenv("MERCURY_OIDC_CLIENT_ID", "cid")
	t.Setenv("MERCURY_OIDC_ALLOWED_DOMAINS", " Corp.com, @Example.org ,,")
	t.Setenv("MERCURY_PASSWORD_LOGIN", "false")
	o, err := loadOIDC()
	if err != nil {
		t.Fatal(err)
	}
	if o.Issuer != "https://idp.example/realm" || o.Name != "SSO" || o.PasswordLogin ||
		len(o.AllowedDomains) != 2 || o.AllowedDomains[0] != "corp.com" || o.AllowedDomains[1] != "example.org" {
		t.Fatalf("%+v", o)
	}

	for _, bad := range []string{"ftp://x", "idp.example", "https://u:p@idp.example", "https://idp.example/?a=b"} {
		t.Setenv("MERCURY_OIDC_ISSUER", bad)
		if _, err := loadOIDC(); err == nil {
			t.Errorf("issuer %q accepted", bad)
		}
	}
}
