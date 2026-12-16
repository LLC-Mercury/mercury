package config

import (
	"fmt"
	"net/url"
	"os"
	"strings"
)

// OIDC is single sign-on through an OpenID Connect issuer, from MERCURY_OIDC_*
// only (no flags, so the secret never shows in the process list). Empty Issuer
// turns SSO off. Never logged.
type OIDC struct {
	Issuer       string
	ClientID     string
	ClientSecret string
	// Name labels the sign-in button ("Google", "Keycloak").
	Name string
	// AllowedDomains limits SSO to these email domains (lower case); empty allows all.
	AllowedDomains []string
	// PasswordLogin keeps the email-and-password form next to SSO; it has no
	// effect while SSO is off.
	PasswordLogin bool
}

// Enabled reports whether SSO is configured.
func (o OIDC) Enabled() bool { return o.Issuer != "" }

func loadOIDC() (OIDC, error) {
	o := OIDC{
		Issuer:        strings.TrimRight(strings.TrimSpace(os.Getenv("MERCURY_OIDC_ISSUER")), "/"),
		ClientID:      strings.TrimSpace(os.Getenv("MERCURY_OIDC_CLIENT_ID")),
		ClientSecret:  os.Getenv("MERCURY_OIDC_CLIENT_SECRET"),
		Name:          strings.TrimSpace(os.Getenv("MERCURY_OIDC_NAME")),
		PasswordLogin: envBool("MERCURY_PASSWORD_LOGIN", true),
	}
	if o.Issuer == "" {
		return OIDC{PasswordLogin: true}, nil
	}
	u, err := url.Parse(o.Issuer)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return OIDC{}, fmt.Errorf("invalid MERCURY_OIDC_ISSUER %q", o.Issuer)
	}
	if o.ClientID == "" {
		return OIDC{}, fmt.Errorf("MERCURY_OIDC_CLIENT_ID is required when MERCURY_OIDC_ISSUER is set")
	}
	if o.Name == "" {
		o.Name = "SSO"
	}
	if len([]rune(o.Name)) > 40 {
		return OIDC{}, fmt.Errorf("MERCURY_OIDC_NAME is longer than 40 characters")
	}
	for _, d := range strings.Split(os.Getenv("MERCURY_OIDC_ALLOWED_DOMAINS"), ",") {
		d = strings.ToLower(strings.TrimPrefix(strings.TrimSpace(d), "@"))
		if d == "" {
			continue
		}
		if strings.ContainsAny(d, " /@") {
			return OIDC{}, fmt.Errorf("invalid domain %q in MERCURY_OIDC_ALLOWED_DOMAINS", d)
		}
		o.AllowedDomains = append(o.AllowedDomains, d)
	}
	return o, nil
}
