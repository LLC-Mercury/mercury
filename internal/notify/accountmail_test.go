package notify

import (
	"strings"
	"testing"
	"time"
)

func TestLang(t *testing.T) {
	for in, want := range map[string]string{"ru": LangRU, "EN": LangEN, " en ": LangEN, "": LangBoth, "de": LangBoth} {
		if got := Lang(in); got != want {
			t.Errorf("Lang(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestAccountEmailsByLanguage(t *testing.T) {
	link := "https://mercury.example.com/reset?token=abc"
	ru := ResetEmail(LangRU, "Mercury", "ann@example.com", link, true)
	en := ResetEmail(LangEN, "Mercury", "ann@example.com", link, true)
	both := ResetEmail(LangBoth, "Mercury", "ann@example.com", link, true)
	if !strings.Contains(ru.Text, "30 минут") || strings.Contains(ru.Text, "30 minutes") {
		t.Errorf("ru: %q", ru.Text)
	}
	if !strings.Contains(en.Text, "30 minutes") || strings.Contains(en.Text, "минут") {
		t.Errorf("en: %q", en.Text)
	}
	if !strings.Contains(both.Text, "30 минут") || !strings.Contains(both.Text, "30 minutes") || !strings.Contains(both.Subject, " / ") {
		t.Errorf("both: %q / %q", both.Subject, both.Text)
	}
	for _, m := range []Message{ru, en, both} {
		if m.Link != link {
			t.Errorf("link %q", m.Link)
		}
	}
	if sso := ResetEmail(LangEN, "Mercury", "ann@example.com", link, false); !strings.Contains(sso.Text, "SSO") {
		t.Errorf("no word about SSO: %q", sso.Text)
	}
	if strings.Contains(en.Text, "SSO") {
		t.Errorf("SSO mentioned to an account with a password: %q", en.Text)
	}
}

func TestInviteEmailUsesProductAndSurvivesOddNames(t *testing.T) {
	m := InviteEmail(LangEN, "Acme\r\nStudio", "Ann\nBcc: x@y.z", "Team <b>one</b>", "editor", "bob@example.com", "https://m.example.com/invite/t")
	if m.Footer != "— Acme Studio" {
		t.Fatalf("footer %q", m.Footer)
	}
	if strings.ContainsAny(m.Subject, "\r\n") {
		t.Fatalf("subject %q", m.Subject)
	}
	if !strings.Contains(m.Text, "Editor") || !strings.Contains(m.Text, "7 days") {
		t.Fatalf("text %q", m.Text)
	}
	// It goes through the real mail path, which escapes HTML and has no images.
	f := newFakeSMTP(t, nil)
	svc := emailService(SMTP{Host: "127.0.0.1", Port: f.port(), From: "m@example.com", TLS: TLSNone})
	if !svc.EmailConfigured() {
		t.Fatal("not configured")
	}
	svc.now = time.Now
	if err := svc.SendEmail(t.Context(), "bob@example.com", m); err != nil {
		t.Fatal(err)
	}
	raw := f.sent()[0].Data
	head, body, _ := strings.Cut(strings.ReplaceAll(raw, "\r\n", "\n"), "\n\n")
	if strings.Contains(strings.ToLower(head), "\nbcc:") {
		t.Fatalf("header injection:\n%s", head)
	}
	_, body, _ = strings.Cut(body, "text/html") // the HTML part only: the text part is not markup
	if strings.Contains(strings.ToLower(body), "<img") || strings.Contains(body, "<b>one</b>") {
		t.Fatalf("html not escaped or has images:\n%s", raw)
	}
	var nilSvc *Service
	if nilSvc.EmailConfigured() {
		t.Fatal("a nil service sends email")
	}
}
