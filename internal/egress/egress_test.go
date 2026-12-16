package egress

import (
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"
)

func TestAllowed(t *testing.T) {
	cases := map[string]bool{
		"8.8.8.8":         true,
		"2606:4700::1111": true,
		"127.0.0.1":       false,
		"10.1.2.3":        false,
		"172.16.0.1":      false,
		"192.168.1.1":     false,
		"169.254.169.254": false, // cloud metadata
		"100.64.0.1":      false,
		"0.0.0.0":         false,
		"::1":             false,
		"fd00::1":         false,
		"::ffff:10.0.0.1": false, // IPv4-mapped private
	}
	for ip, want := range cases {
		if got := Allowed(netip.MustParseAddr(ip), false); got != want {
			t.Errorf("%s: got %v want %v", ip, got, want)
		}
	}
	if !Allowed(netip.MustParseAddr("127.0.0.1"), true) {
		t.Error("AllowPrivate must permit loopback")
	}
}

func TestClientBlocksLoopback(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer srv.Close()
	_, err := NewClient(Options{}).Get(srv.URL)
	if !IsBlocked(err) {
		t.Fatalf("want blocked, got %v", err)
	}
	resp, err := NewClient(Options{AllowPrivate: true}).Get(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
}

func TestPrivateStillBlocksMetadata(t *testing.T) {
	for _, a := range []string{"169.254.169.254", "169.254.1.1", "fe80::1", "fd00:ec2::254", "100.100.100.200",
		"::ffff:169.254.169.254", "::169.254.169.254", "64:ff9b::a9fe:a9fe", "2002:a9fe:a9fe::1"} {
		if Allowed(netip.MustParseAddr(a), true) {
			t.Errorf("%s allowed with AllowPrivate", a)
		}
	}
	for _, a := range []string{"127.0.0.1", "::1", "10.0.0.5", "192.168.1.9", "fd12::1"} {
		if !Allowed(netip.MustParseAddr(a), true) {
			t.Errorf("%s must stay allowed with AllowPrivate", a)
		}
	}
}

func TestMoreReservedRanges(t *testing.T) {
	for _, a := range []string{"fec0::1", "64:ff9b:1::1", "2002:808:808::1", "::8.8.8.8", "::1"} {
		if Allowed(netip.MustParseAddr(a), false) {
			t.Errorf("%s allowed", a)
		}
	}
}

func TestPrivateClientKeepsRedirectsOnItsHost(t *testing.T) {
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("secret")) }))
	defer other.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/same" {
			w.Write([]byte("ok"))
			return
		}
		http.Redirect(w, r, other.URL, http.StatusFound)
	}))
	defer srv.Close()
	c := NewClient(Options{AllowPrivate: true})
	if _, err := c.Get(srv.URL + "/away"); !IsBlocked(err) {
		t.Fatalf("redirect to another private host followed: %v", err)
	}
	if resp, err := c.Get(srv.URL + "/same"); err != nil {
		t.Fatal(err)
	} else {
		resp.Body.Close()
	}
}
