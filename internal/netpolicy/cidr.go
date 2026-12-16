// Package netpolicy keeps IP policies: named allowlists of addresses and
// ranges that an orbit's admins attach to the access points of an app (its
// public page, Service API, MCP endpoints and webhooks).
package netpolicy

import (
	"errors"
	"fmt"
	"net/netip"
	"strings"
)

// ParseEntry reads one allowlist entry: an address ("203.0.113.7",
// "2001:db8::1") or a range in CIDR form ("10.0.0.0/8", "2001:db8::/32").
// A bare address is a range of one. Host bits are cleared, so "10.0.0.5/24"
// means 10.0.0.0/24. IPv4-mapped IPv6 ("::ffff:10.0.0.0/104") is read as the
// IPv4 range it stands for, which is how a dual-stack listener reports IPv4
// clients.
func ParseEntry(s string) (netip.Prefix, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return netip.Prefix{}, errors.New("empty")
	}
	if strings.ContainsAny(s, " \t\r\n,;") {
		return netip.Prefix{}, errors.New("one address or range per entry")
	}
	var p netip.Prefix
	if strings.Contains(s, "/") {
		var err error
		if p, err = netip.ParsePrefix(s); err != nil {
			return netip.Prefix{}, fmt.Errorf("not a valid CIDR range")
		}
	} else {
		a, err := netip.ParseAddr(s)
		if err != nil {
			return netip.Prefix{}, fmt.Errorf("not a valid IP address")
		}
		if a.Zone() != "" {
			return netip.Prefix{}, errors.New("zones are not allowed")
		}
		p = netip.PrefixFrom(a, a.BitLen())
	}
	if a := p.Addr(); a.Is4In6() && p.Bits() >= 96 {
		p = netip.PrefixFrom(a.Unmap(), p.Bits()-96)
	}
	return p.Masked(), nil
}

// ParseIP reads an address as a server sees it: a bare address, an address
// with a port ("1.2.3.4:80", "[::1]:80") or a bracketed IPv6 address. A
// mapped IPv4 address comes back as plain IPv4.
func ParseIP(s string) (netip.Addr, bool) {
	s = strings.TrimSpace(s)
	if a, err := netip.ParseAddr(s); err == nil {
		return a.WithZone("").Unmap(), true
	}
	if ap, err := netip.ParseAddrPort(s); err == nil {
		return ap.Addr().WithZone("").Unmap(), true
	}
	if t := strings.Trim(s, "[]"); t != s {
		if a, err := netip.ParseAddr(t); err == nil {
			return a.WithZone("").Unmap(), true
		}
	}
	return netip.Addr{}, false
}

// Match reports whether ip is inside any of the ranges.
func Match(ranges []netip.Prefix, ip netip.Addr) bool {
	ip = ip.WithZone("").Unmap()
	for _, p := range ranges {
		if p.Contains(ip) {
			return true
		}
	}
	return false
}
