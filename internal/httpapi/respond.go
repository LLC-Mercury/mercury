package httpapi

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"sync"
	"time"
)

type apiError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Field   string `json:"field,omitempty"`
	Reason  string `json:"reason,omitempty"`
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, code, msg string) {
	writeJSON(w, status, map[string]apiError{"error": {Code: code, Message: msg}})
}

// decodeJSON reads one JSON object, rejecting unknown fields and trailing data.
func decodeJSON(r *http.Request, dst any) error {
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return err
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return errors.New("unexpected data after JSON object")
	}
	return nil
}

// rateLimiter is a per-key token bucket with a bounded map. Keys are hashed
// to a fixed size, so a caller cannot make the map hold what it sends (a 60 KB
// fake API key costs the same as any other), and at the cap the map evicts a
// few entries instead of scanning itself on every call.
type rateLimiter struct {
	mu      sync.Mutex
	buckets map[[16]byte]*bucket
	rate    float64 // tokens per second
	burst   float64
	lastGC  time.Time
	max     int
}

type bucket struct {
	tokens float64
	last   time.Time
}

const maxBuckets = 100_000

// newRateLimiter allows n requests per period with the given burst.
func newRateLimiter(n int, period time.Duration, burst int) *rateLimiter {
	return &rateLimiter{buckets: map[[16]byte]*bucket{}, rate: float64(n) / period.Seconds(), burst: float64(burst), lastGC: time.Now(), max: maxBuckets}
}

func (l *rateLimiter) allow(key string) bool { return l.allowGated(key, nil) }

// allowGated is allow, except that a key the limiter has not seen yet must
// first pass gate (for example a per-IP limit on new keys, which stops one
// caller from filling the map with made-up secrets).
func (l *rateLimiter) allowGated(key string, gate func() bool) bool {
	sum := sha256.Sum256([]byte(key))
	k := [16]byte(sum[:16])
	now := time.Now()
	l.mu.Lock()
	defer l.mu.Unlock()
	if now.Sub(l.lastGC) > 5*time.Minute {
		for k, b := range l.buckets {
			if now.Sub(b.last) > 10*time.Minute {
				delete(l.buckets, k)
			}
		}
		l.lastGC = now
	}
	b, ok := l.buckets[k]
	if !ok {
		if gate != nil && !gate() {
			return false
		}
		if len(l.buckets) >= l.max {
			n := 0
			for old := range l.buckets { // map order is random: drop a few
				delete(l.buckets, old)
				if n++; n >= 16 {
					break
				}
			}
		}
		b = &bucket{tokens: l.burst, last: now}
		l.buckets[k] = b
	}
	b.tokens += now.Sub(b.last).Seconds() * l.rate
	if b.tokens > l.burst {
		b.tokens = l.burst
	}
	b.last = now
	if b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}

// keyAllowed applies the per-key limit to an API key (or webhook token) the
// caller sent. Keys not seen before also count against the caller's IP.
func (s *Server) keyAllowed(l *rateLimiter, r *http.Request, prefix, secret string) bool {
	return l.allowGated(prefix+secret, func() bool { return s.newKeyLimit.allow("ip:" + s.clientIP(r)) })
}
