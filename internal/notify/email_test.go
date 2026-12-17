package notify

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"errors"
	"io"
	"math/big"
	"mime"
	"mime/multipart"
	"net"
	"net/mail"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeSMTP is a tiny SMTP server: enough of RFC 5321 for net/smtp.
type fakeSMTP struct {
	t        *testing.T
	ln       net.Listener
	startTLS *tls.Config // offer STARTTLS with this config
	user     string
	pass     string

	mu   sync.Mutex
	mail []fakeMail
	auth []string
}

type fakeMail struct {
	From, To string
	Data     string
	TLS      bool
}

// newFakeSMTP starts the server. The options configure it before the accept
// loop starts, so serve never reads a field a test writes later (the fields
// are read without a lock).
func newFakeSMTP(t *testing.T, ln net.Listener, opts ...func(*fakeSMTP)) *fakeSMTP {
	t.Helper()
	if ln == nil {
		var err error
		ln, err = net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
	}
	f := &fakeSMTP{t: t, ln: ln}
	for _, o := range opts {
		o(f)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go f.serve(c)
		}
	}()
	return f
}

// withAuth makes the server require AUTH PLAIN with this login.
func withAuth(user, pass string) func(*fakeSMTP) {
	return func(f *fakeSMTP) { f.user, f.pass = user, pass }
}

func (f *fakeSMTP) port() int { return f.ln.Addr().(*net.TCPAddr).Port }

func (f *fakeSMTP) serve(c net.Conn) {
	defer c.Close()
	_, secure := c.(*tls.Conn)
	r := bufio.NewReader(c)
	say := func(s string) { io.WriteString(c, s+"\r\n") }
	say("220 fake ESMTP")
	var from string
	var to []string
	authed := f.user == ""
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return
		}
		line = strings.TrimRight(line, "\r\n")
		verb := strings.ToUpper(strings.SplitN(line, " ", 2)[0])
		switch verb {
		case "EHLO", "HELO":
			say("250-fake")
			if f.startTLS != nil && !secure {
				say("250-STARTTLS")
			}
			if f.user != "" {
				say("250-AUTH PLAIN LOGIN")
			}
			say("250 8BITMIME")
		case "STARTTLS":
			say("220 go ahead")
			tc := tls.Server(c, f.startTLS)
			if err := tc.Handshake(); err != nil {
				return
			}
			c, secure = tc, true
			r = bufio.NewReader(c)
		case "AUTH":
			parts := strings.Fields(line)
			if len(parts) < 3 || parts[1] != "PLAIN" {
				say("504 only PLAIN here")
				continue
			}
			b, _ := base64.StdEncoding.DecodeString(parts[2])
			f.mu.Lock()
			f.auth = append(f.auth, string(b))
			f.mu.Unlock()
			if string(b) == "\x00"+f.user+"\x00"+f.pass {
				authed = true
				say("235 ok")
			} else {
				say("535 bad credentials")
			}
		case "MAIL":
			if !authed {
				say("530 auth required")
				continue
			}
			from = strings.TrimSuffix(strings.TrimPrefix(line[len("MAIL FROM:"):], "<"), ">")
			if i := strings.Index(from, ">"); i >= 0 {
				from = from[:i]
			}
			say("250 ok")
		case "RCPT":
			addr := strings.Trim(line[len("RCPT TO:"):], "<> ")
			if strings.HasPrefix(addr, "reject") {
				say("550 no such user")
				continue
			}
			to = append(to, addr)
			say("250 ok")
		case "DATA":
			say("354 go on")
			var b strings.Builder
			for {
				l, err := r.ReadString('\n')
				if err != nil {
					return
				}
				if l == ".\r\n" {
					break
				}
				b.WriteString(strings.TrimPrefix(l, "."))
			}
			f.mu.Lock()
			for _, rc := range to {
				f.mail = append(f.mail, fakeMail{From: from, To: rc, Data: b.String(), TLS: secure})
			}
			f.mu.Unlock()
			from, to = "", nil
			say("250 queued")
		case "RSET":
			from, to = "", nil
			say("250 ok")
		case "NOOP":
			say("250 ok")
		case "QUIT":
			say("221 bye")
			return
		default:
			say("502 not implemented")
		}
	}
}

func (f *fakeSMTP) logins() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.auth)
}

func (f *fakeSMTP) sent() []fakeMail {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]fakeMail(nil), f.mail...)
}

// selfSigned makes a certificate for 127.0.0.1 and a pool that trusts it.
func selfSigned(t *testing.T) (tls.Certificate, *x509.CertPool) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "fake smtp"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IPAddresses: []net.IP{net.ParseIP("127.0.0.1")}, DNSNames: []string{"localhost"},
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true, IsCA: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, _ := x509.ParseCertificate(der)
	pool := x509.NewCertPool()
	pool.AddCert(cert)
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, pool
}

func emailService(cfg SMTP) *Service {
	return New(nil, nil, nil, Options{SMTP: cfg})
}

func code(err error) string {
	var e *Error
	if errors.As(err, &e) {
		return e.Code
	}
	if err == nil {
		return ""
	}
	return "other: " + err.Error()
}

func TestEmailPlainOnLoopbackWithAuth(t *testing.T) {
	f := newFakeSMTP(t, nil, withAuth("bot", "s3cret"))
	s := emailService(SMTP{Host: "127.0.0.1", Port: f.port(), User: "bot", Password: "s3cret", From: "Mercury <bot@example.com>", TLS: TLSNone})
	now := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	res := s.Send(context.Background(), Message{
		Email:   []string{"ann@example.com", "Bob <bob@example.com>", "ANN@example.com"},
		Subject: "Нужно ваше решение: заявка №42",
		Text:    "Процесс «Закупки» ждёт.\n.dot line\nВторая строка",
		Link:    "https://mercury.example.com/w/abc?x=1&y=2",
		Button:  "Открыть форму",
	})
	if res.Email != nil || res.Telegram != nil {
		t.Fatalf("send: %v", res)
	}
	got := f.sent()
	if len(got) != 2 {
		t.Fatalf("want 2 messages (one per recipient, deduplicated), got %d", len(got))
	}
	if got[0].To != "ann@example.com" || got[1].To != "bob@example.com" || got[0].From != "bot@example.com" {
		t.Fatalf("envelope: %+v", got)
	}
	msg, err := mail.ReadMessage(strings.NewReader(got[1].Data))
	if err != nil {
		t.Fatal(err)
	}
	h := msg.Header
	subj, err := new(mime.WordDecoder).DecodeHeader(h.Get("Subject"))
	if err != nil || subj != "Нужно ваше решение: заявка №42" {
		t.Fatalf("subject %q (%v), raw %q", subj, err, h.Get("Subject"))
	}
	if h.Get("To") != "<bob@example.com>" || h.Get("From") != `"Mercury" <bot@example.com>` {
		t.Fatalf("to/from: %q %q", h.Get("To"), h.Get("From"))
	}
	if d, err := h.Date(); err != nil || !d.Equal(now) {
		t.Fatalf("date: %v %v", d, err)
	}
	if id := h.Get("Message-Id"); !strings.HasSuffix(id, "@example.com>") || !strings.HasPrefix(id, "<") {
		t.Fatalf("message id %q", id)
	}
	if h.Get("Mime-Version") != "1.0" || h.Get("Auto-Submitted") != "auto-generated" {
		t.Fatalf("headers: %v", h)
	}
	mt, params, err := mime.ParseMediaType(h.Get("Content-Type"))
	if err != nil || mt != "multipart/alternative" {
		t.Fatalf("content type %q", h.Get("Content-Type"))
	}
	mr := multipart.NewReader(msg.Body, params["boundary"])
	var parts []string
	for {
		p, err := mr.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(p) // NextPart decodes quoted-printable
		parts = append(parts, p.Header.Get("Content-Type")+"\n"+string(b))
	}
	if len(parts) != 2 || !strings.HasPrefix(parts[0], "text/plain; charset=utf-8") || !strings.HasPrefix(parts[1], "text/html; charset=utf-8") {
		t.Fatalf("parts: %q", parts)
	}
	for _, want := range []string{"Процесс «Закупки» ждёт.", ".dot line", "Открыть форму: https://mercury.example.com/w/abc?x=1&y=2", "— Mercury"} {
		if !strings.Contains(parts[0], want) {
			t.Errorf("plain part has no %q:\n%s", want, parts[0])
		}
	}
	if !strings.Contains(parts[1], `href="https://mercury.example.com/w/abc?x=1&amp;y=2"`) || !strings.Contains(parts[1], "«Закупки»") {
		t.Errorf("html part:\n%s", parts[1])
	}
}

func TestEmailWrongPassword(t *testing.T) {
	f := newFakeSMTP(t, nil, withAuth("bot", "right"))
	s := emailService(SMTP{Host: "127.0.0.1", Port: f.port(), User: "bot", Password: "wrong", From: "bot@example.com", TLS: TLSNone})
	err := s.Send(context.Background(), Message{Email: []string{"a@example.com"}, Subject: "x"}).Email
	if code(err) != CodeEmailAuth {
		t.Fatalf("want auth error, got %v", err)
	}
	if strings.Contains(err.Error(), "wrong") {
		t.Fatalf("password in the error: %v", err)
	}
}

func TestEmailStartTLS(t *testing.T) {
	cert, pool := selfSigned(t)
	f := newFakeSMTP(t, nil, withAuth("bot", "pw"), func(f *fakeSMTP) {
		f.startTLS = &tls.Config{Certificates: []tls.Certificate{cert}}
	})
	cfg := SMTP{Host: "127.0.0.1", Port: f.port(), User: "bot", Password: "pw", From: "bot@example.com", TLS: TLSStartTLS, RootCAs: pool}
	if err := emailService(cfg).Send(context.Background(), Message{Email: []string{"a@example.com"}, Subject: "hi"}).Email; err != nil {
		t.Fatal(err)
	}
	if got := f.sent(); len(got) != 1 || !got[0].TLS {
		t.Fatalf("want one message over TLS: %+v", got)
	}

	// An untrusted certificate fails before the password is sent.
	cfg.RootCAs = x509.NewCertPool()
	before := f.logins()
	err := emailService(cfg).Send(context.Background(), Message{Email: []string{"a@example.com"}, Subject: "hi"}).Email
	if code(err) != CodeEmailUnreachable || f.logins() != before {
		t.Fatalf("untrusted cert: %v", err)
	}

	// A server without STARTTLS is refused in starttls mode, and the
	// password is not sent in the clear.
	plain := newFakeSMTP(t, nil, withAuth("bot", "pw"))
	cfg = SMTP{Host: "127.0.0.1", Port: plain.port(), User: "bot", Password: "pw", From: "bot@example.com", TLS: TLSStartTLS}
	err = emailService(cfg).Send(context.Background(), Message{Email: []string{"a@example.com"}, Subject: "hi"}).Email
	if code(err) != CodeEmailUnreachable || plain.logins() != 0 {
		t.Fatalf("no STARTTLS: %v", err)
	}
}

func TestEmailImplicitTLS(t *testing.T) {
	cert, pool := selfSigned(t)
	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: []tls.Certificate{cert}})
	if err != nil {
		t.Fatal(err)
	}
	f := newFakeSMTP(t, ln)
	cfg := SMTP{Host: "127.0.0.1", Port: f.port(), From: "bot@example.com", TLS: TLSImplicit, RootCAs: pool}
	if err := emailService(cfg).Send(context.Background(), Message{Email: []string{"a@example.com"}, Text: "hi"}).Email; err != nil {
		t.Fatal(err)
	}
	if got := f.sent(); len(got) != 1 || !got[0].TLS {
		t.Fatalf("want one message over TLS: %+v", got)
	}
}

func TestEmailRejectedRecipient(t *testing.T) {
	f := newFakeSMTP(t, nil)
	s := emailService(SMTP{Host: "127.0.0.1", Port: f.port(), From: "bot@example.com", TLS: TLSNone})
	err := s.Send(context.Background(), Message{Email: []string{"reject@example.com", "ok@example.com"}, Subject: "x"}).Email
	if code(err) != CodeEmailRejected || !strings.Contains(err.Error(), "reject@example.com") || !strings.Contains(err.Error(), "1 of 2") {
		t.Fatalf("got %v", err)
	}
	if got := f.sent(); len(got) != 1 || got[0].To != "ok@example.com" {
		t.Fatalf("the good recipient must still get it: %+v", got)
	}
}

func TestEmailRejectsInjectionAndLimits(t *testing.T) {
	f := newFakeSMTP(t, nil)
	s := emailService(SMTP{Host: "127.0.0.1", Port: f.port(), From: "bot@example.com", TLS: TLSNone})
	many := make([]string, MaxRecipients+1)
	for i := range many {
		many[i] = "p" + strconv.Itoa(i) + "@example.com"
	}
	cases := map[string]Message{
		"subject CRLF":   {Email: []string{"a@example.com"}, Subject: "Hi\r\nBcc: victim@example.com"},
		"subject LF":     {Email: []string{"a@example.com"}, Subject: "Hi\nBcc: victim@example.com"},
		"address CRLF":   {Email: []string{"a@example.com\r\nBcc: victim@example.com"}, Subject: "x"},
		"not an address": {Email: []string{"just text"}, Subject: "x"},
		"too many":       {Email: many, Subject: "x"},
		"no one":         {Email: []string{" "}, Subject: "x"},
		"bad link":       {Email: []string{"a@example.com"}, Subject: "x", Link: "javascript:alert(1)"},
		"link CRLF":      {Email: []string{"a@example.com"}, Subject: "x", Link: "https://a.example/\r\nX: y"},
		"empty":          {Email: []string{"a@example.com"}},
	}
	for name, m := range cases {
		if err := s.Send(context.Background(), m).Email; code(err) != CodeInvalid {
			t.Errorf("%s: want invalid, got %v", name, err)
		}
	}
	if n := len(f.sent()); n != 0 {
		t.Fatalf("%d messages went out", n)
	}
	exactly := many[:MaxRecipients]
	if err := s.Send(context.Background(), Message{Email: exactly, Subject: "x"}).Email; err != nil {
		t.Fatalf("%d recipients: %v", MaxRecipients, err)
	}
}

func TestEmailNotConfiguredAndUnreachable(t *testing.T) {
	err := emailService(SMTP{}).Send(context.Background(), Message{Email: []string{"a@example.com"}, Subject: "x"}).Email
	if code(err) != CodeEmailNotConfigured {
		t.Fatalf("got %v", err)
	}
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	port := ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	err = emailService(SMTP{Host: "127.0.0.1", Port: port, From: "bot@example.com", TLS: TLSNone}).
		Send(context.Background(), Message{Email: []string{"a@example.com"}, Subject: "x"}).Email
	if code(err) != CodeEmailUnreachable {
		t.Fatalf("got %v", err)
	}
}

func TestEmailTimeout(t *testing.T) {
	// A server that accepts and never greets.
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			defer c.Close()
		}
	}()
	s := emailService(SMTP{Host: "127.0.0.1", Port: ln.Addr().(*net.TCPAddr).Port, From: "bot@example.com", TLS: TLSNone, Timeout: 300 * time.Millisecond})
	start := time.Now()
	err := s.Send(context.Background(), Message{Email: []string{"a@example.com"}, Subject: "x"}).Email
	if code(err) != CodeEmailUnreachable || time.Since(start) > 5*time.Second {
		t.Fatalf("got %v after %v", err, time.Since(start))
	}
}

func TestPrivateConn(t *testing.T) {
	for addr, want := range map[string]bool{"127.0.0.1:25": true, "10.1.2.3:25": true, "192.168.0.2:25": true, "8.8.8.8:25": false, "[::1]:25": true} {
		c := fakeConn{remote: net.TCPAddrFromAddrPort(netip.MustParseAddrPort(addr))}
		if privateConn(c) != want {
			t.Errorf("%s: want %v", addr, want)
		}
	}
}

type fakeConn struct {
	net.Conn
	remote net.Addr
}

func (c fakeConn) RemoteAddr() net.Addr { return c.remote }

// A long non-ASCII subject is folded into encoded-words on several lines:
// RFC 5322 caps a line at 998 characters, and a whole rune stays in one word.
func TestEmailLongSubjectFolded(t *testing.T) {
	from, to := &mail.Address{Name: "Mercury", Address: "bot@example.com"}, &mail.Address{Address: "a@example.com"}
	for _, subject := range []string{
		strings.Repeat("Ж", maxSubjectRunes),
		strings.Repeat("ok 😀 Привет, ", 20)[:maxSubjectRunes],
		"plain ascii subject",
	} {
		subject = strings.ToValidUTF8(subject, "")
		raw, err := buildEmail(from, to, Message{Subject: subject, Text: "x", Button: "Open"}, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		head, _, _ := strings.Cut(string(raw), "\r\n\r\n")
		for _, line := range strings.Split(head, "\r\n") {
			if len(line) > 998 {
				t.Fatalf("header line of %d characters", len(line))
			}
			if strings.HasPrefix(line, " ") && len(line) > 78 {
				t.Fatalf("folded line of %d characters: %q", len(line), line)
			}
		}
		msg, err := mail.ReadMessage(strings.NewReader(string(raw)))
		if err != nil {
			t.Fatal(err)
		}
		for _, w := range strings.Fields(msg.Header.Get("Subject")) {
			if strings.HasPrefix(w, "=?") && len(w) > 75 {
				t.Fatalf("encoded-word of %d characters", len(w))
			}
		}
		got, err := new(mime.WordDecoder).DecodeHeader(msg.Header.Get("Subject"))
		if err != nil || got != subject {
			t.Fatalf("decoded %q (%v), want %q", got, err, subject)
		}
	}
}
