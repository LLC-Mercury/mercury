// Package egress builds the HTTP client for every outbound call Mercury makes on a
// user's behalf (model providers, later tools and web reading). It replaces a separate
// Squid SSRF proxy: the destination IP is checked after DNS resolution, at connect
// time, so DNS rebinding cannot sneak a private address past the check.
package egress

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"os"
	"syscall"
	"time"
)

// ErrBlocked is returned when a request targets a private or reserved address.
var ErrBlocked = errors.New("egress: destination address is not allowed")

// Options configure the client.
type Options struct {
	// AllowPrivate permits loopback and private networks (needed for a local Ollama).
	AllowPrivate bool
	// RootCAs, when set, replaces the system roots (see ExtraRoots).
	RootCAs *x509.CertPool
}

// ExtraRoots returns the system roots plus the certificates in a PEM file, or
// nil when path is empty. Some Russian providers (GigaChat) use certificates of
// the Russian Trusted Root CA, which operating systems do not trust by default.
func ExtraRoots(path string) (*x509.CertPool, error) {
	if path == "" {
		return nil, nil
	}
	pem, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("extra root certificates: %w", err)
	}
	pool, err := x509.SystemCertPool()
	if err != nil || pool == nil {
		pool = x509.NewCertPool()
	}
	if !pool.AppendCertsFromPEM(pem) {
		return nil, fmt.Errorf("extra root certificates: no PEM certificates in %s", path)
	}
	return pool, nil
}

// NewClient returns a client with SSRF protection and sane timeouts. It has no
// overall timeout, because model responses stream for minutes; callers use contexts.
func NewClient(o Options) *http.Client {
	dialer := &net.Dialer{
		Timeout:   10 * time.Second,
		KeepAlive: 30 * time.Second,
		Control: func(network, address string, _ syscall.RawConn) error {
			ap, err := netip.ParseAddrPort(address)
			if err != nil {
				return fmt.Errorf("%w: %s", ErrBlocked, address)
			}
			if !Allowed(ap.Addr(), o.AllowPrivate) {
				return fmt.Errorf("%w: %s", ErrBlocked, ap.Addr())
			}
			return nil
		},
	}
	tr := &http.Transport{
		Proxy:                 nil, // never route user traffic through an env proxy implicitly
		DialContext:           dialer.DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          64,
		MaxIdleConnsPerHost:   16,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 90 * time.Second,
		ExpectContinueTimeout: time.Second,
	}
	if o.RootCAs != nil {
		tr.TLSClientConfig = &tls.Config{RootCAs: o.RootCAs, MinVersion: tls.VersionTLS12}
	}
	return &http.Client{
		Transport: tr,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return errors.New("egress: too many redirects")
			}
			return nil // each redirect hop dials again and is checked again
		},
	}
}

// Allowed reports whether ip may be contacted.
func Allowed(ip netip.Addr, allowPrivate bool) bool {
	ip = ip.Unmap()
	if !ip.IsValid() || ip.IsUnspecified() || ip.IsMulticast() || ip.IsInterfaceLocalMulticast() {
		return false
	}
	if allowPrivate {
		return true
	}
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() {
		return false
	}
	for _, p := range reserved {
		if p.Contains(ip) {
			return false
		}
	}
	return true
}

// Ranges that are not covered by netip's helpers but must never be reachable.
var reserved = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"), // carrier-grade NAT
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("64:ff9b::/96"), // NAT64 can map to private IPv4
	netip.MustParsePrefix("2001:db8::/32"),
}

// Dial-time errors surface wrapped in *url.Error; IsBlocked unwraps them.
func IsBlocked(err error) bool { return errors.Is(err, ErrBlocked) }
