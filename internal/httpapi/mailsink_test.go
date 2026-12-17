package httpapi

import (
	"bufio"
	"io"
	"mime"
	"mime/multipart"
	"net"
	"net/mail"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"mercury/internal/notify"
)

// mailSink is a tiny SMTP server that keeps what it is sent.
type mailSink struct {
	t    *testing.T
	ln   net.Listener
	mu   sync.Mutex
	got  []sinkMail
	fail bool // answer every MAIL with a 554
}

type sinkMail struct {
	To   string
	Raw  string
	Head mail.Header
	Text string // the text/plain part
	HTML string // the text/html part
}

func newMailSink(t *testing.T) *mailSink {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	m := &mailSink{t: t, ln: ln}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go m.serve(c)
		}
	}()
	return m
}

func (m *mailSink) serve(c net.Conn) {
	defer c.Close()
	r := bufio.NewReader(c)
	say := func(s string) { io.WriteString(c, s+"\r\n") }
	say("220 sink ready")
	var to string
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return
		}
		cmd := strings.ToUpper(strings.TrimSpace(line))
		switch {
		case strings.HasPrefix(cmd, "EHLO"), strings.HasPrefix(cmd, "HELO"):
			say("250 sink")
		case strings.HasPrefix(cmd, "MAIL"):
			m.mu.Lock()
			fail := m.fail
			m.mu.Unlock()
			if fail {
				say("554 no")
				continue
			}
			say("250 ok")
		case strings.HasPrefix(cmd, "RCPT"):
			to = strings.Trim(strings.TrimSpace(line[strings.Index(line, ":")+1:]), "<>")
			say("250 ok")
		case cmd == "DATA":
			say("354 go")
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
			m.mu.Lock()
			m.got = append(m.got, parseSinkMail(m.t, to, b.String()))
			m.mu.Unlock()
			say("250 queued")
		case cmd == "QUIT":
			say("221 bye")
			return
		default:
			say("250 ok")
		}
	}
}

func parseSinkMail(t *testing.T, to, raw string) sinkMail {
	t.Helper()
	msg, err := mail.ReadMessage(strings.NewReader(raw))
	if err != nil {
		t.Fatalf("sink: bad message: %v", err)
	}
	out := sinkMail{To: to, Raw: raw, Head: msg.Header}
	_, params, err := mime.ParseMediaType(msg.Header.Get("Content-Type"))
	if err != nil {
		t.Fatalf("sink: content type: %v", err)
	}
	mr := multipart.NewReader(msg.Body, params["boundary"])
	for {
		p, err := mr.NextPart()
		if err != nil {
			break
		}
		body, _ := io.ReadAll(p) // multipart already decodes quoted-printable
		ct, _, _ := mime.ParseMediaType(p.Header.Get("Content-Type"))
		if ct == "text/plain" {
			out.Text = string(body)
		} else if ct == "text/html" {
			out.HTML = string(body)
		}
	}
	return out
}

func (m *mailSink) count() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.got)
}

func (m *mailSink) all() []sinkMail {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]sinkMail(nil), m.got...)
}

// wait blocks until n emails have arrived.
func (m *mailSink) wait(n int) []sinkMail {
	m.t.Helper()
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		if m.count() >= n {
			return m.all()
		}
	}
	m.t.Fatalf("waited for %d emails, got %d", n, m.count())
	return nil
}

func (m *mailSink) smtp() notify.SMTP {
	a := m.ln.Addr().(*net.TCPAddr)
	return notify.SMTP{Host: "127.0.0.1", Port: a.Port, From: "Mercury <mercury@example.test>", TLS: notify.TLSNone}
}

var linkRe = regexp.MustCompile(`https?://[^\s"<>]+`)

// link is the first URL in the plain-text part.
func (e sinkMail) link(t *testing.T) string {
	t.Helper()
	l := linkRe.FindString(e.Text)
	if l == "" {
		t.Fatalf("no link in %q", e.Text)
	}
	return l
}

// withMail gives the server this sink as its mail server.
func withMail(m *mailSink) func(*Deps) {
	return func(d *Deps) {
		d.Notify = notify.New(d.DB, testKeyring, d.Identity, notify.Options{SMTP: m.smtp()})
	}
}
