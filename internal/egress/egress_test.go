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
