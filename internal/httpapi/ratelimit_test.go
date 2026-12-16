package httpapi

import (
	"net/http/httptest"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestRateLimiterKeysAreFixedSize(t *testing.T) {
	l := newRateLimiter(60, time.Minute, 10)
	var m0, m1 runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&m0)
	huge := strings.Repeat("A", 60<<10)
	for i := 0; i < 2000; i++ {
		l.allow(huge + string(rune('a'+i%26)) + strings.Repeat("x", i))
	}
	runtime.GC()
	runtime.ReadMemStats(&m1)
	if grown := int64(m1.HeapAlloc) - int64(m0.HeapAlloc); grown > 5<<20 {
		t.Fatalf("2000 fake keys of 60 KB hold %d MB", grown>>20)
	}
}

func TestRateLimiterMapStaysBounded(t *testing.T) {
	l := newRateLimiter(60, time.Minute, 10)
	l.max = 1000
	for i := 0; i < 20000; i++ {
		l.allow("k" + time.Duration(i).String())
	}
	if n := len(l.buckets); n > 1000 {
		t.Fatalf("%d buckets, cap 1000", n)
	}
	if !l.allow("one-more") {
		t.Fatal("a new key is refused at the cap")
	}
}

func TestRateLimiterStillLimits(t *testing.T) {
	l := newRateLimiter(60, time.Minute, 3)
	got := 0
	for i := 0; i < 10; i++ {
		if l.allow("same") {
			got++
		}
	}
	if got != 3 {
		t.Fatalf("burst allowed %d, want 3", got)
	}
}

func TestNewKeysAreLimitedPerIP(t *testing.T) {
	s := &Server{newKeyLimit: newRateLimiter(60, time.Minute, 5)}
	l := newRateLimiter(600, time.Minute, 120)
	r := httptest.NewRequest("POST", "/", nil)
	r.RemoteAddr = "203.0.113.5:4000"
	ok := 0
	for i := 0; i < 50; i++ {
		if s.keyAllowed(l, r, "key:", "fake-"+time.Duration(i).String()) {
			ok++
		}
	}
	if ok != 5 || len(l.buckets) != 5 {
		t.Fatalf("ok=%d buckets=%d, want 5/5", ok, len(l.buckets))
	}
	// A known key keeps working, and another IP has its own allowance.
	if !s.keyAllowed(l, r, "key:", "fake-0s") {
		t.Fatal("known key refused")
	}
	r2 := httptest.NewRequest("POST", "/", nil)
	r2.RemoteAddr = "203.0.113.6:4000"
	if !s.keyAllowed(l, r2, "key:", "other") {
		t.Fatal("other IP refused")
	}
}
