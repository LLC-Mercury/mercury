package connector

import (
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strings"
)

// A secret can reach an error text through the address: query-string
// authentication puts it into the URL, and net/http prints the URL in every
// transport error. Everything that leaves this package passes through here.

var urlQuery = regexp.MustCompile(`(https?://[^\s"'?#]*)\?[^\s"'#]*`)

// hideSecret replaces the secret, plain and URL-encoded.
// secret may hold several values separated by NUL (an OAuth token set).
func hideSecret(s, secret string) string {
	for _, one := range strings.Split(secret, "\x00") {
		if len(one) < 4 {
			continue
		}
		for _, v := range []string{one, url.QueryEscape(one), url.PathEscape(one)} {
			s = strings.ReplaceAll(s, v, "[secret]")
		}
	}
	return s
}

// scrubText hides the secret and every query string of an address in an error text.
func scrubText(s, secret string) string {
	return urlQuery.ReplaceAllString(hideSecret(s, secret), "$1?[hidden]")
}

// cleanError carries scrubbed text and keeps the original for errors.Is/As.
type cleanError struct {
	msg string
	err error
}

func (e *cleanError) Error() string { return e.msg }
func (e *cleanError) Unwrap() error { return e.err }

// scrubErr returns err with the secret and query strings removed from its
// text. Failures keep their type.
func scrubErr(err error, secret string) error {
	if err == nil {
		return nil
	}
	var f *Failure
	if errors.As(err, &f) {
		d := scrubText(f.Detail, secret)
		if d == f.Detail {
			return err
		}
		return &Failure{Code: f.Code, Detail: d}
	}
	msg := scrubText(err.Error(), secret)
	if msg == err.Error() {
		return err
	}
	return &cleanError{msg: msg, err: err}
}

// clientFor returns the service's client for one connector: when a redirect
// leaves the host the request went to, the connector's credentials are dropped
// from the request that follows.
func (s *Service) clientFor(c *Connector) *http.Client {
	cc := *s.client
	inner := s.client.CheckRedirect
	cc.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) > 0 && req.URL.Host != via[0].URL.Host {
			req.Header.Del("Authorization")
			req.Header.Del("X-Subscription-Token")
			if c.Config.AuthName != "" {
				req.Header.Del(c.Config.AuthName)
				if q := req.URL.Query(); q.Has(c.Config.AuthName) {
					q.Del(c.Config.AuthName)
					req.URL.RawQuery = q.Encode()
				}
			}
		}
		if inner != nil {
			return inner(req, via)
		}
		return nil
	}
	return &cc
}
