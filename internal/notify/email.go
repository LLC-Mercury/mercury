package notify

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"fmt"
	"html"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net"
	"net/mail"
	"net/netip"
	"net/smtp"
	"net/textproto"
	"strconv"
	"strings"
	"time"
)

// TLS modes of the SMTP connection.
const (
	TLSStartTLS = "starttls" // plain connection upgraded with STARTTLS (port 587)
	TLSImplicit = "tls"      // TLS from the first byte (port 465)
	TLSNone     = "none"     // no encryption; only for loopback and private networks
)

// SMTP is the instance-wide mail server.
type SMTP struct {
	Host     string
	Port     int
	User     string
	Password string
	From     string
	TLS      string
	// RootCAs, when set, replaces the system roots for the server certificate.
	RootCAs *x509.CertPool
	// Timeout bounds one send, from dialing to QUIT; 0 means 30 s.
	Timeout time.Duration
}

// Configured reports whether email can be sent.
func (c SMTP) Configured() bool { return c.Host != "" && c.From != "" }

func (c SMTP) timeout() time.Duration {
	if c.Timeout > 0 {
		return c.Timeout
	}
	return 30 * time.Second
}

// sendEmail sends m to every address in m.Email over one SMTP session, one
// transaction per recipient so people do not see each other's addresses.
func (s *Service) sendEmail(ctx context.Context, m Message) error {
	if !s.smtp.Configured() {
		return emailErr(CodeEmailNotConfigured, "email is not set up on this server (MERCURY_SMTP_HOST, MERCURY_SMTP_FROM)")
	}
	if err := clean("email", &m); err != nil {
		return err
	}
	to, err := recipients(m.Email)
	if err != nil {
		return err
	}
	from, err := mail.ParseAddress(s.smtp.From)
	if err != nil {
		return emailErr(CodeEmailNotConfigured, "MERCURY_SMTP_FROM is not a valid address")
	}
	m.Text = cutRunes(m.Text, maxEmailRunes)

	ctx, cancel := context.WithTimeout(ctx, s.smtp.timeout())
	defer cancel()
	c, err := s.dialSMTP(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = c.Close() }()
	stop := context.AfterFunc(ctx, func() { _ = c.Close() })
	defer stop()

	var failed []string
	for _, rcpt := range to {
		msg, err := buildEmail(from, rcpt, m, s.now())
		if err != nil {
			return emailErr(CodeInvalid, "%v", err)
		}
		if err := transaction(c, from.Address, rcpt.Address, msg); err != nil {
			if ctx.Err() != nil {
				return emailErr(CodeEmailUnreachable, "the mail server did not answer in time")
			}
			var tp *textproto.Error
			if !errors.As(err, &tp) {
				return emailErr(CodeEmailUnreachable, "the connection to the mail server broke: %v", err)
			}
			failed = append(failed, fmt.Sprintf("%s (%d %s)", rcpt.Address, tp.Code, oneLine(tp.Msg)))
			_ = c.Reset()
		}
	}
	_ = c.Quit()
	if len(failed) > 0 {
		return emailErr(CodeEmailRejected, "the mail server refused %d of %d: %s", len(failed), len(to), strings.Join(failed, "; "))
	}
	return nil
}

func transaction(c *smtp.Client, from, to string, msg []byte) error {
	if err := c.Mail(from); err != nil {
		return err
	}
	if err := c.Rcpt(to); err != nil {
		return err
	}
	w, err := c.Data()
	if err != nil {
		return err
	}
	if _, err := w.Write(msg); err != nil {
		return err
	}
	return w.Close()
}

// recipients validates and de-duplicates addresses.
func recipients(list []string) ([]*mail.Address, error) {
	bad := func(format string, a ...any) error { return emailErr(CodeInvalid, format, a...) }
	var out []*mail.Address
	seen := map[string]bool{}
	for _, raw := range list {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		if strings.ContainsAny(raw, "\r\n") {
			return nil, bad("an address must be one line")
		}
		a, err := mail.ParseAddress(raw)
		if err != nil || !strings.Contains(a.Address, "@") || strings.ContainsAny(a.Address, "\r\n<>") {
			return nil, bad("%q is not an email address", cutRunes(raw, 80))
		}
		key := strings.ToLower(a.Address)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, &mail.Address{Address: a.Address})
	}
	if len(out) == 0 {
		return nil, bad("no recipients")
	}
	if len(out) > MaxRecipients {
		return nil, bad("at most %d recipients", MaxRecipients)
	}
	return out, nil
}

// dialSMTP connects, upgrades to TLS as configured and logs in.
func (s *Service) dialSMTP(ctx context.Context) (*smtp.Client, error) {
	cfg := s.smtp
	port := cfg.Port
	if port == 0 {
		port = 587
		if cfg.TLS == TLSImplicit {
			port = 465
		}
	}
	addr := net.JoinHostPort(cfg.Host, strconv.Itoa(port))
	tlsConf := &tls.Config{ServerName: cfg.Host, RootCAs: cfg.RootCAs, MinVersion: tls.VersionTLS12}
	d := &net.Dialer{Timeout: 10 * time.Second}

	var conn net.Conn
	var err error
	if cfg.TLS == TLSImplicit {
		conn, err = (&tls.Dialer{NetDialer: d, Config: tlsConf}).DialContext(ctx, "tcp", addr)
	} else {
		conn, err = d.DialContext(ctx, "tcp", addr)
	}
	if err != nil {
		return nil, emailErr(CodeEmailUnreachable, "cannot connect to the mail server %s: %v", addr, unwrapNet(err))
	}
	if cfg.TLS == TLSNone && !privateConn(conn) {
		_ = conn.Close()
		return nil, emailErr(CodeEmailUnreachable, "MERCURY_SMTP_TLS=none is allowed only for servers in a private network or on this machine")
	}
	if dl, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(dl)
	}
	c, err := smtp.NewClient(conn, cfg.Host)
	if err != nil {
		_ = conn.Close()
		return nil, emailErr(CodeEmailUnreachable, "the mail server did not greet: %v", err)
	}
	fail := func(code, format string, a ...any) (*smtp.Client, error) {
		_ = c.Close()
		return nil, emailErr(code, format, a...)
	}
	if cfg.TLS == TLSStartTLS || cfg.TLS == "" {
		if ok, _ := c.Extension("STARTTLS"); !ok {
			return fail(CodeEmailUnreachable, "the mail server does not offer STARTTLS; set MERCURY_SMTP_TLS=tls for port 465")
		}
		if err := c.StartTLS(tlsConf); err != nil {
			return fail(CodeEmailUnreachable, "TLS with the mail server failed: %v", err)
		}
	}
	if cfg.User != "" {
		if ok, _ := c.Extension("AUTH"); !ok {
			return fail(CodeEmailAuth, "the mail server does not accept a login (no AUTH); remove MERCURY_SMTP_USER or check the port")
		}
		if err := c.Auth(&loginAuth{user: cfg.User, pass: cfg.Password, host: cfg.Host, plainOK: cfg.TLS == TLSNone}); err != nil {
			return fail(CodeEmailAuth, "the mail server rejected the login: %s", oneLine(err.Error()))
		}
	}
	return c, nil
}

// privateConn reports whether the peer is on loopback or a private network.
func privateConn(conn net.Conn) bool {
	ap, err := netip.ParseAddrPort(conn.RemoteAddr().String())
	if err != nil {
		return false
	}
	ip := ap.Addr().Unmap()
	return ip.IsLoopback() || ip.IsPrivate()
}

// loginAuth speaks AUTH PLAIN, or AUTH LOGIN when the server offers only
// that. Unlike smtp.PlainAuth it allows an unencrypted connection when the
// operator chose TLS "none" for a private server (checked at dial time).
type loginAuth struct {
	user, pass, host string
	plainOK          bool
	login            bool
	step             int
}

func (a *loginAuth) Start(server *smtp.ServerInfo) (string, []byte, error) {
	if !server.TLS && !a.plainOK {
		return "", nil, errors.New("refusing to send the password over an unencrypted connection")
	}
	if server.Name != a.host {
		return "", nil, errors.New("wrong host name")
	}
	has := func(m string) bool {
		for _, x := range server.Auth {
			if strings.EqualFold(x, m) {
				return true
			}
		}
		return false
	}
	if !has("PLAIN") && has("LOGIN") {
		a.login = true
		return "LOGIN", nil, nil
	}
	return "PLAIN", []byte("\x00" + a.user + "\x00" + a.pass), nil
}

func (a *loginAuth) Next(fromServer []byte, more bool) ([]byte, error) {
	if !more {
		return nil, nil
	}
	if !a.login {
		return nil, errors.New("unexpected server challenge")
	}
	a.step++
	switch a.step {
	case 1:
		return []byte(a.user), nil
	case 2:
		return []byte(a.pass), nil
	}
	return nil, errors.New("unexpected server challenge")
}

// buildEmail renders one message: a plain-text and an HTML part.
func buildEmail(from, to *mail.Address, m Message, now time.Time) ([]byte, error) {
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	part := func(ctype, content string) error {
		w, err := mw.CreatePart(textproto.MIMEHeader{
			"Content-Type":              {ctype + "; charset=utf-8"},
			"Content-Transfer-Encoding": {"quoted-printable"},
		})
		if err != nil {
			return err
		}
		qp := quotedprintable.NewWriter(w)
		if _, err := qp.Write([]byte(content)); err != nil {
			return err
		}
		return qp.Close()
	}
	if err := part("text/plain", plainBody(m)); err != nil {
		return nil, err
	}
	if err := part("text/html", htmlBody(m)); err != nil {
		return nil, err
	}
	if err := mw.Close(); err != nil {
		return nil, err
	}

	subject := m.Subject
	if subject == "" {
		subject = "Mercury"
	}
	var id [12]byte
	_, _ = rand.Read(id[:])
	domain := "mercury.local"
	if i := strings.LastIndexByte(from.Address, '@'); i >= 0 {
		domain = from.Address[i+1:]
	}
	var h bytes.Buffer
	header := func(k, v string) { h.WriteString(k + ": " + v + "\r\n") }
	header("From", from.String())
	header("To", to.String())
	// Encode splits a long subject into encoded-words of at most 75
	// characters, whole runes each, but keeps them on one line; a line break
	// between them keeps the header under RFC 5322's 998 characters a line.
	header("Subject", strings.ReplaceAll(mime.QEncoding.Encode("utf-8", subject), "?= =?", "?=\r\n =?"))
	header("Date", now.Format(time.RFC1123Z))
	header("Message-ID", "<"+hex.EncodeToString(id[:])+"@"+domain+">")
	header("MIME-Version", "1.0")
	header("Content-Type", "multipart/alternative; boundary=\""+mw.Boundary()+"\"")
	header("Auto-Submitted", "auto-generated")
	h.WriteString("\r\n")
	h.Write(body.Bytes())
	return h.Bytes(), nil
}

func plainBody(m Message) string {
	var b strings.Builder
	if m.Subject != "" {
		b.WriteString(m.Subject + "\n\n")
	}
	if m.Text != "" {
		b.WriteString(m.Text + "\n\n")
	}
	if m.Link != "" {
		b.WriteString(m.Button + ": " + m.Link + "\n\n")
	}
	b.WriteString(m.footer() + "\n")
	return strings.ReplaceAll(b.String(), "\n", "\r\n")
}

func htmlBody(m Message) string {
	var b strings.Builder
	b.WriteString(`<!DOCTYPE html><html><body style="font-family:-apple-system,Segoe UI,Roboto,Arial,sans-serif;font-size:15px;line-height:1.5;color:#1d1d1f">`)
	if m.Subject != "" {
		b.WriteString(`<p style="font-size:17px;font-weight:600;margin:0 0 12px">` + html.EscapeString(m.Subject) + `</p>`)
	}
	if m.Text != "" {
		b.WriteString(`<p style="margin:0 0 16px">` + strings.ReplaceAll(html.EscapeString(m.Text), "\n", "<br>") + `</p>`)
	}
	if m.Link != "" {
		link := html.EscapeString(m.Link)
		b.WriteString(`<p style="margin:0 0 16px"><a href="` + link + `" style="display:inline-block;padding:10px 18px;border-radius:8px;background:#1d1d1f;color:#ffffff;text-decoration:none">` +
			html.EscapeString(m.Button) + `</a></p>`)
		b.WriteString(`<p style="margin:0 0 16px;font-size:13px;color:#6e6e73">` + link + `</p>`)
	}
	b.WriteString(`<p style="margin:24px 0 0;font-size:13px;color:#6e6e73">` + html.EscapeString(m.footer()) + `</p></body></html>`)
	return b.String()
}

func (m Message) footer() string {
	if m.Footer != "" {
		return m.Footer
	}
	return footer
}

func oneLine(s string) string {
	return cutRunes(strings.Join(strings.Fields(s), " "), 300)
}

// unwrapNet drops the noisy "dial tcp …:" prefix chain down to the cause.
func unwrapNet(err error) error {
	var op *net.OpError
	if errors.As(err, &op) && op.Err != nil {
		return op.Err
	}
	return err
}
