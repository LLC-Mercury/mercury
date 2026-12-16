package netpolicy

import (
	"net/netip"
	"testing"
)

func TestParseEntry(t *testing.T) {
	ok := map[string]string{
		"203.0.113.7":             "203.0.113.7/32",
		"10.0.0.0/8":              "10.0.0.0/8",
		"10.1.2.3/8":              "10.0.0.0/8", // host bits cleared
		"  192.168.1.0/24 ":       "192.168.1.0/24",
		"2001:db8::/32":           "2001:db8::/32",
		"2001:DB8::1":             "2001:db8::1/128",
		"::1":                     "::1/128",
		"0.0.0.0/0":               "0.0.0.0/0",
		"::ffff:203.0.113.9":      "203.0.113.9/32", // mapped address is the IPv4 one
		"::ffff:10.0.0.0/104":     "10.0.0.0/8",     // mapped range is the IPv4 range
		"::ffff:0:0/96":           "0.0.0.0/0",      // all of IPv4 in mapped form
		"2001:db8:0:0:0:0:0:0/32": "2001:db8::/32",
	}
	for in, want := range ok {
		p, err := ParseEntry(in)
		if err != nil || p.String() != want {
			t.Errorf("ParseEntry(%q) = %v, %v; want %s", in, p, err, want)
		}
	}
	for _, in := range []string{"", " ", "abc", "10.0.0.256", "10.0.0.0/33", "2001:db8::/129", "10.0.0.0/", "/8", "1.2.3.4 5.6.7.8", "1.2.3.4,5.6.7.8", "fe80::1%eth0", "10.0.0", "1.2.3.4:80", "[::1]"} {
		if p, err := ParseEntry(in); err == nil {
			t.Errorf("ParseEntry(%q) = %v, want an error", in, p)
		}
	}
}

func TestParseIP(t *testing.T) {
	ok := map[string]string{
		"203.0.113.9":        "203.0.113.9",
		"203.0.113.9:5555":   "203.0.113.9",
		"[2001:db8::5]:443":  "2001:db8::5",
		"2001:db8::5":        "2001:db8::5",
		"[2001:db8::5]":      "2001:db8::5",
		"::ffff:203.0.113.9": "203.0.113.9",
		"fe80::1%eth0":       "fe80::1",
		" 10.0.0.1 ":         "10.0.0.1",
	}
	for in, want := range ok {
		a, good := ParseIP(in)
		if !good || a.String() != want {
			t.Errorf("ParseIP(%q) = %v, %v; want %s", in, a, good, want)
		}
	}
	for _, in := range []string{"", "unknown", "example.com", "1.2.3", "@"} {
		if a, good := ParseIP(in); good {
			t.Errorf("ParseIP(%q) = %v, want failure", in, a)
		}
	}
}

func TestMatch(t *testing.T) {
	ranges := []netip.Prefix{}
	for _, e := range []string{"10.0.0.0/8", "203.0.113.7", "2001:db8::/32", "::ffff:198.51.100.0/120"} {
		p, err := ParseEntry(e)
		if err != nil {
			t.Fatal(err)
		}
		ranges = append(ranges, p)
	}
	yes := []string{"10.255.0.1", "203.0.113.7", "2001:db8:ffff::1", "198.51.100.200", "::ffff:10.1.1.1", "::ffff:203.0.113.7", "[2001:db8::1]:80"}
	no := []string{"11.0.0.1", "203.0.113.8", "2001:db9::1", "198.51.101.1", "::1", "::ffff:11.0.0.1"}
	for _, s := range yes {
		a, _ := ParseIP(s)
		if !Match(ranges, a) {
			t.Errorf("%s should match", s)
		}
	}
	for _, s := range no {
		a, _ := ParseIP(s)
		if Match(ranges, a) {
			t.Errorf("%s should not match", s)
		}
	}
	// An IPv4 range never matches IPv6 addresses outside the mapped form, and the reverse.
	v6, _ := ParseIP("2001:db8::1")
	v4only, _ := ParseEntry("0.0.0.0/0")
	if Match([]netip.Prefix{v4only}, v6) {
		t.Error("0.0.0.0/0 must not match an IPv6 address")
	}
	if Match(nil, v6) {
		t.Error("an empty list matches nothing")
	}
}
