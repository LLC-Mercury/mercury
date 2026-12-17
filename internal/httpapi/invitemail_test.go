package httpapi

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"mercury/internal/branding"
)

func (e *env) invite(t *testing.T, token, orbit, email string) (*http.Response, map[string]any) {
	t.Helper()
	return e.do(t, "POST", "/api/v1/orbits/"+orbit+"/invites", token, map[string]string{"email": email, "role": "editor"})
}

func inviteID(body map[string]any) string { return body["invite"].(map[string]any)["id"].(string) }

func TestInviteWithoutMailKeepsTheCopyLinkFlow(t *testing.T) {
	e := newEnv(t)
	tok, _ := registerAs(t, e, "ann@example.com", "Ann")
	orbit := firstOrbit(t, e, tok)
	resp, body := e.invite(t, tok, orbit, "bob@example.com")
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("invite: %d %v", resp.StatusCode, body)
	}
	if body["emailed"] != false || body["email_error"] != nil {
		t.Fatalf("no SMTP should mean no email and no error: %v", body)
	}
	if u, _ := body["url"].(string); !strings.HasPrefix(u, "http://localhost/invite/") {
		t.Fatalf("url %v", body["url"])
	}
	resp, body = e.do(t, "POST", "/api/v1/orbits/"+orbit+"/invites/"+inviteID(body)+"/resend", tok, nil)
	wantCode(t, resp, body, http.StatusConflict, "email_not_configured")
	// The invite is still there, still the same one.
	_, list := e.do(t, "GET", "/api/v1/orbits/"+orbit+"/invites", tok, nil)
	if len(list["data"].([]any)) != 1 {
		t.Fatalf("invites: %v", list)
	}
}

func TestInviteEmailIsSentAndTheLinkWorks(t *testing.T) {
	sink := newMailSink(t)
	e := newEnv(t, withMail(sink))
	tok, _ := registerAs(t, e, "ann@example.com", "Ann")
	orbit := firstOrbit(t, e, tok)
	resp, body := e.invite(t, tok, orbit, "bob@example.com")
	if resp.StatusCode != http.StatusCreated || body["emailed"] != true || body["email_error"] != nil {
		t.Fatalf("invite: %d %v", resp.StatusCode, body)
	}
	m := sink.wait(1)[0]
	if m.To != "bob@example.com" {
		t.Fatalf("sent to %q", m.To)
	}
	if m.link(t) != body["url"] {
		t.Fatalf("the email carries %q, the answer %v", m.link(t), body["url"])
	}
	// Who invited, which orbit, the link: in both parts, with no pictures.
	for name, part := range map[string]string{"text": m.Text, "html": m.HTML} {
		for _, want := range []string{"Ann", body["url"].(string)} {
			if !strings.Contains(part, want) {
				t.Fatalf("%s part lacks %q:\n%s", name, want, part)
			}
		}
	}
	_, o := e.do(t, "GET", "/api/v1/orbits/"+orbit, tok, nil)
	if !strings.Contains(m.Text, o["name"].(string)) || strings.Contains(strings.ToLower(m.HTML), "<img") {
		t.Fatalf("text %q", m.Text)
	}
	// Bob follows it.
	bob, _ := registerAs(t, e, "bob@example.com", "Bob")
	token := m.link(t)[strings.LastIndex(m.link(t), "/")+1:]
	if resp, b := e.do(t, "POST", "/api/v1/invites/"+token+"/accept", bob, nil); resp.StatusCode != http.StatusOK {
		t.Fatalf("accept: %d %v", resp.StatusCode, b)
	}
}

func TestInviteEmailLanguage(t *testing.T) {
	cases := []struct {
		locale string
		want   []string
		not    []string
	}{
		{"ru", []string{"приглашает вас"}, []string{"invites you"}},
		{"en", []string{"invites you"}, []string{"приглашает"}},
		{"", []string{"приглашает вас", "invites you"}, nil}, // unknown: both in one email
	}
	for _, c := range cases {
		sink := newMailSink(t)
		e := newEnv(t, withMail(sink))
		tok, _ := registerAs(t, e, "ann@example.com", "Ann")
		if _, err := e.db.W.Exec(`UPDATE accounts SET locale = ?`, c.locale); err != nil {
			t.Fatal(err)
		}
		e.invite(t, tok, firstOrbit(t, e, tok), "bob@example.com")
		m := sink.wait(1)[0]
		for _, w := range c.want {
			if !strings.Contains(m.Text, w) {
				t.Fatalf("locale %q: %q lacks %q", c.locale, m.Text, w)
			}
		}
		for _, w := range c.not {
			if strings.Contains(m.Text, w) {
				t.Fatalf("locale %q: %q has %q", c.locale, m.Text, w)
			}
		}
	}
}

func TestInviteEmailUsesTheBrandName(t *testing.T) {
	sink := newMailSink(t)
	e := newEnv(t, withMail(sink))
	tok, id := registerAs(t, e, "ann@example.com", "Ann")
	orbit := firstOrbit(t, e, tok)
	if _, err := e.s.d.Branding.Save(context.Background(), orbit, id, branding.Input{Name: "Acme Studio", AccentHex: "#112233"}); err != nil {
		t.Fatal(err)
	}
	e.invite(t, tok, orbit, "bob@example.com")
	m := sink.wait(1)[0]
	if !strings.Contains(m.Text, "Acme Studio") || !strings.Contains(m.HTML, "Acme Studio") || !strings.Contains(m.Text, "— Acme Studio") {
		t.Fatalf("brand name missing:\n%s", m.Text)
	}
}

func TestResendInviteSendsANewLinkAndKillsTheOld(t *testing.T) {
	sink := newMailSink(t)
	e := newEnv(t, withMail(sink))
	tok, _ := registerAs(t, e, "ann@example.com", "Ann")
	orbit := firstOrbit(t, e, tok)
	_, first := e.invite(t, tok, orbit, "bob@example.com")
	resp, second := e.do(t, "POST", "/api/v1/orbits/"+orbit+"/invites/"+inviteID(first)+"/resend", tok, nil)
	if resp.StatusCode != http.StatusOK || second["emailed"] != true {
		t.Fatalf("resend: %d %v", resp.StatusCode, second)
	}
	mails := sink.wait(2)
	if mails[1].To != "bob@example.com" || mails[1].link(t) != second["url"] || first["url"] == second["url"] {
		t.Fatalf("resend mail: %q %q", mails[1].link(t), second["url"])
	}
	oldTok := first["url"].(string)[strings.LastIndex(first["url"].(string), "/")+1:]
	if resp, _ := e.do(t, "GET", "/api/v1/invites/"+oldTok, "", nil); resp.StatusCode != http.StatusGone {
		t.Fatalf("old link: %d", resp.StatusCode)
	}
	newTok := second["url"].(string)[strings.LastIndex(second["url"].(string), "/")+1:]
	if resp, _ := e.do(t, "GET", "/api/v1/invites/"+newTok, "", nil); resp.StatusCode != http.StatusOK {
		t.Fatalf("new link: %d", resp.StatusCode)
	}
	_, list := e.do(t, "GET", "/api/v1/orbits/"+orbit+"/invites", tok, nil)
	if len(list["data"].([]any)) != 1 {
		t.Fatalf("one pending invite expected: %v", list)
	}
	// Recorded in the orbit's audit log.
	_, au := e.do(t, "GET", "/api/v1/orbits/"+orbit+"/audit?action=invite.resend", tok, nil)
	if len(au["data"].([]any)) != 1 {
		t.Fatalf("audit: %v", au)
	}
}

func TestResendIsRateLimited(t *testing.T) {
	sink := newMailSink(t)
	e := newEnv(t, withMail(sink))
	tok, _ := registerAs(t, e, "ann@example.com", "Ann")
	orbit := firstOrbit(t, e, tok)
	_, inv := e.invite(t, tok, orbit, "bob@example.com") // spends one of the recipient's two
	id := inviteID(inv)
	resp, body := e.do(t, "POST", "/api/v1/orbits/"+orbit+"/invites/"+id+"/resend", tok, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("first resend: %d %v", resp.StatusCode, body)
	}
	id = inviteID(body)
	resp, body = e.do(t, "POST", "/api/v1/orbits/"+orbit+"/invites/"+id+"/resend", tok, nil)
	wantCode(t, resp, body, http.StatusTooManyRequests, "rate_limited")
	if sink.count() != 2 {
		t.Fatalf("%d emails, want 2", sink.count())
	}
	// A refused resend changes nothing: the invite and its link are as before.
	_, list := e.do(t, "GET", "/api/v1/orbits/"+orbit+"/invites", tok, nil)
	if d := list["data"].([]any); len(d) != 1 || d[0].(map[string]any)["id"] != id {
		t.Fatalf("invites after a refused resend: %v", list)
	}
	// Inviting the same address again counts against the same budget: the invite is made, no email goes.
	resp, body = e.invite(t, tok, orbit, "bob@example.com")
	if resp.StatusCode != http.StatusCreated || body["emailed"] != false || body["email_error"] != "rate_limited" || body["url"] == "" {
		t.Fatalf("re-invite: %d %v", resp.StatusCode, body)
	}
	if sink.count() != 2 {
		t.Fatalf("%d emails after the limited invite", sink.count())
	}
}

func TestOrbitWideInviteMailBudget(t *testing.T) {
	sink := newMailSink(t)
	e := newEnv(t, withMail(sink))
	tok, _ := registerAs(t, e, "ann@example.com", "Ann")
	orbit := firstOrbit(t, e, tok)
	sent, limited := 0, 0
	for i := 0; i < 25; i++ {
		_, body := e.invite(t, tok, orbit, "person"+string(rune('a'+i))+"@example.com")
		if body["emailed"] == true {
			sent++
		} else if body["email_error"] == "rate_limited" {
			limited++
		} else {
			t.Fatalf("invite %d: %v", i, body)
		}
	}
	if sent != 20 || limited != 5 {
		t.Fatalf("sent %d, limited %d; want 20 and 5", sent, limited)
	}
}

func TestInviteMailFailureFallsBackToTheLink(t *testing.T) {
	sink := newMailSink(t)
	sink.fail = true
	e := newEnv(t, withMail(sink))
	tok, _ := registerAs(t, e, "ann@example.com", "Ann")
	orbit := firstOrbit(t, e, tok)
	resp, body := e.invite(t, tok, orbit, "bob@example.com")
	if resp.StatusCode != http.StatusCreated || body["emailed"] != false || body["email_error"] != "email_rejected" {
		t.Fatalf("invite: %d %v", resp.StatusCode, body)
	}
	if u, _ := body["url"].(string); !strings.Contains(u, "/invite/") {
		t.Fatalf("no link to copy: %v", body)
	}
	// Resend fails the same way, but still hands over the working new link.
	resp, body = e.do(t, "POST", "/api/v1/orbits/"+orbit+"/invites/"+inviteID(body)+"/resend", tok, nil)
	if resp.StatusCode != http.StatusOK || body["emailed"] != false || body["email_error"] != "email_rejected" {
		t.Fatalf("resend: %d %v", resp.StatusCode, body)
	}
	tokn := body["url"].(string)[strings.LastIndex(body["url"].(string), "/")+1:]
	if resp, _ := e.do(t, "GET", "/api/v1/invites/"+tokn, "", nil); resp.StatusCode != http.StatusOK {
		t.Fatalf("the link in the answer does not work: %d", resp.StatusCode)
	}
}

func TestResendNeedsAnAdminAndAPendingInvite(t *testing.T) {
	sink := newMailSink(t)
	e := newEnv(t, withMail(sink))
	tok, _ := registerAs(t, e, "ann@example.com", "Ann")
	orbit := firstOrbit(t, e, tok)
	_, inv := e.invite(t, tok, orbit, "bob@example.com")
	bobTok, bobID := registerAs(t, e, "bob@example.com", "Bob")
	_ = bobID
	// Bob is no member yet: nothing to see.
	resp, _ := e.do(t, "POST", "/api/v1/orbits/"+orbit+"/invites/"+inviteID(inv)+"/resend", bobTok, nil)
	if resp.StatusCode != http.StatusForbidden && resp.StatusCode != http.StatusNotFound {
		t.Fatalf("outsider: %d", resp.StatusCode)
	}
	// Unknown id.
	resp, body := e.do(t, "POST", "/api/v1/orbits/"+orbit+"/invites/nope/resend", tok, nil)
	wantCode(t, resp, body, http.StatusNotFound, "not_found")
	// A revoked invite cannot be resent.
	e.do(t, "DELETE", "/api/v1/orbits/"+orbit+"/invites/"+inviteID(inv), tok, nil)
	resp, body = e.do(t, "POST", "/api/v1/orbits/"+orbit+"/invites/"+inviteID(inv)+"/resend", tok, nil)
	wantCode(t, resp, body, http.StatusNotFound, "not_found")
	if sink.count() != 1 {
		t.Fatalf("%d emails", sink.count())
	}
}
