// Package blobtest has a small fake S3 server for tests. It checks every
// request's AWS Signature Version 4 on its own (it shares no code with the
// client), so a wrong signature is a failed request, as at a real service.
package blobtest

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
)

// FakeS3 is an in-memory bucket.
type FakeS3 struct {
	*httptest.Server
	Access, Secret, Region, Bucket string
	// PathStyle: the bucket is the first path segment; else the host's first label.
	PathStyle bool

	mu      sync.Mutex
	objects map[string][]byte
	// FailNext makes the next n requests answer 503 before anything else.
	failNext int
	// Requests counts requests by "METHOD" (after signature checks passed).
	requests map[string]int
	// SawUnsigned counts uploads sent with UNSIGNED-PAYLOAD.
	sawUnsigned int
	// BadSignatures counts requests refused for a wrong signature.
	badSig int
}

// New starts the server; Close it with the embedded Server.Close.
func New(access, secret, region, bucket string, pathStyle bool) *FakeS3 {
	f := &FakeS3{Access: access, Secret: secret, Region: region, Bucket: bucket, PathStyle: pathStyle,
		objects: map[string][]byte{}, requests: map[string]int{}}
	f.Server = httptest.NewServer(http.HandlerFunc(f.serve))
	return f
}

// FailNext makes the next n requests answer 503.
func (f *FakeS3) FailNext(n int) { f.mu.Lock(); f.failNext = n; f.mu.Unlock() }

// Keys lists the stored object keys (with any prefix) sorted.
func (f *FakeS3) Keys() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var ks []string
	for k := range f.objects {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	return ks
}

// Object returns an object's bytes.
func (f *FakeS3) Object(key string) ([]byte, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	b, ok := f.objects[key]
	return b, ok
}

// Count is the number of accepted requests with this method.
func (f *FakeS3) Count(method string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.requests[method]
}

// BadSignatures is how many requests failed signature checks.
func (f *FakeS3) BadSignatures() int { f.mu.Lock(); defer f.mu.Unlock(); return f.badSig }

// Unsigned is how many uploads used UNSIGNED-PAYLOAD.
func (f *FakeS3) Unsigned() int { f.mu.Lock(); defer f.mu.Unlock(); return f.sawUnsigned }

func h(key []byte, data string) []byte {
	m := hmac.New(sha256.New, key)
	m.Write([]byte(data))
	return m.Sum(nil)
}

func s3err(w http.ResponseWriter, status int, code string) {
	w.Header().Set("Content-Type", "application/xml")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, `<?xml version="1.0" encoding="UTF-8"?><Error><Code>`+code+`</Code><Message>`+code+`</Message></Error>`)
}

func (f *FakeS3) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	if f.failNext > 0 {
		f.failNext--
		f.mu.Unlock()
		_, _ = io.Copy(io.Discard, r.Body)
		s3err(w, 503, "SlowDown")
		return
	}
	f.mu.Unlock()
	body, _ := io.ReadAll(r.Body)
	if !f.verify(r, body) {
		f.mu.Lock()
		f.badSig++
		f.mu.Unlock()
		s3err(w, 403, "SignatureDoesNotMatch")
		return
	}
	// Which bucket and key?
	path := r.URL.EscapedPath()
	raw, _ := url.PathUnescape(path)
	bucket := ""
	key := strings.TrimPrefix(raw, "/")
	if f.PathStyle {
		bucket, key, _ = strings.Cut(key, "/")
	} else {
		bucket, _, _ = strings.Cut(r.Host, ".")
	}
	if bucket != f.Bucket {
		s3err(w, 404, "NoSuchBucket")
		return
	}
	f.mu.Lock()
	f.requests[r.Method]++
	f.mu.Unlock()
	switch {
	case key == "" && r.Method == http.MethodGet:
		f.list(w, r)
	case r.Method == http.MethodPut:
		f.mu.Lock()
		f.objects[key] = body
		f.mu.Unlock()
		w.WriteHeader(200)
	case r.Method == http.MethodGet || r.Method == http.MethodHead:
		f.mu.Lock()
		b, ok := f.objects[key]
		f.mu.Unlock()
		if !ok {
			if r.Method == http.MethodHead {
				w.WriteHeader(404)
				return
			}
			s3err(w, 404, "NoSuchKey")
			return
		}
		w.Header().Set("Content-Length", strconv.Itoa(len(b)))
		w.WriteHeader(200)
		if r.Method == http.MethodGet {
			_, _ = w.Write(b)
		}
	case r.Method == http.MethodDelete:
		f.mu.Lock()
		delete(f.objects, key)
		f.mu.Unlock()
		w.WriteHeader(204)
	default:
		s3err(w, 405, "MethodNotAllowed")
	}
}

// list answers ListObjectsV2 with a page size of 2, so paging is exercised.
func (f *FakeS3) list(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	prefix := q.Get("prefix")
	after := q.Get("continuation-token")
	max := 2
	var keys []string
	f.mu.Lock()
	for k := range f.objects {
		if strings.HasPrefix(k, prefix) && k > after {
			keys = append(keys, k)
		}
	}
	f.mu.Unlock()
	sort.Strings(keys)
	type content struct {
		Key string `xml:"Key"`
	}
	var out struct {
		XMLName     xml.Name  `xml:"ListBucketResult"`
		IsTruncated bool      `xml:"IsTruncated"`
		NextToken   string    `xml:"NextContinuationToken,omitempty"`
		Contents    []content `xml:"Contents"`
	}
	if mk := q.Get("max-keys"); mk == "1" {
		max = 1
	}
	if len(keys) > max {
		out.IsTruncated = true
		keys = keys[:max]
		out.NextToken = keys[len(keys)-1]
	}
	for _, k := range keys {
		out.Contents = append(out.Contents, content{Key: k})
	}
	w.Header().Set("Content-Type", "application/xml")
	_, _ = io.WriteString(w, xml.Header)
	_ = xml.NewEncoder(w).Encode(out)
}

// verify recomputes the SigV4 signature from what arrived.
func (f *FakeS3) verify(r *http.Request, body []byte) bool {
	auth := r.Header.Get("Authorization")
	const alg = "AWS4-HMAC-SHA256 "
	if !strings.HasPrefix(auth, alg) {
		return false
	}
	parts := map[string]string{}
	for _, p := range strings.Split(strings.TrimPrefix(auth, alg), ",") {
		k, v, _ := strings.Cut(strings.TrimSpace(p), "=")
		parts[k] = v
	}
	cred := strings.Split(parts["Credential"], "/")
	if len(cred) != 5 || cred[0] != f.Access || cred[2] != f.Region || cred[3] != "s3" || cred[4] != "aws4_request" {
		return false
	}
	date := cred[1]
	amzDate := r.Header.Get("x-amz-date")
	if !strings.HasPrefix(amzDate, date) {
		return false
	}
	payload := r.Header.Get("x-amz-content-sha256")
	if payload == "UNSIGNED-PAYLOAD" {
		if r.Method == http.MethodPut {
			f.mu.Lock()
			f.sawUnsigned++
			f.mu.Unlock()
		}
	} else {
		sum := sha256.Sum256(body)
		if payload != hex.EncodeToString(sum[:]) {
			return false
		}
	}
	signed := strings.Split(parts["SignedHeaders"], ";")
	var ch strings.Builder
	for _, name := range signed {
		v := r.Header.Get(name)
		if name == "host" {
			v = r.Host
		}
		ch.WriteString(name + ":" + strings.TrimSpace(v) + "\n")
	}
	// Canonical query: every pair, sorted, encoded.
	q := r.URL.Query()
	var qk []string
	for k := range q {
		qk = append(qk, k)
	}
	sort.Strings(qk)
	var qp []string
	for _, k := range qk {
		vs := q[k]
		sort.Strings(vs)
		for _, v := range vs {
			qp = append(qp, enc(k)+"="+enc(v))
		}
	}
	canonical := strings.Join([]string{r.Method, enc2(r.URL.Path), strings.Join(qp, "&"), ch.String(), parts["SignedHeaders"], payload}, "\n")
	cs := sha256.Sum256([]byte(canonical))
	scope := strings.Join(cred[1:], "/")
	toSign := alg[:len(alg)-1] + "\n" + amzDate + "\n" + scope + "\n" + hex.EncodeToString(cs[:])
	k := h([]byte("AWS4"+f.Secret), date)
	k = h(k, f.Region)
	k = h(k, "s3")
	k = h(k, "aws4_request")
	return hmac.Equal([]byte(hex.EncodeToString(h(k, toSign))), []byte(parts["Signature"]))
}

func enc(s string) string { return awsEscape(s, true) }

// enc2 encodes a decoded path once (S3 does not double-encode).
func enc2(p string) string { return awsEscape(p, false) }

func awsEscape(s string, slash bool) string {
	const hexd = "0123456789ABCDEF"
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' || c == '_' || c == '.' || c == '~' || (c == '/' && !slash) {
			b.WriteByte(c)
		} else {
			b.WriteByte('%')
			b.WriteByte(hexd[c>>4])
			b.WriteByte(hexd[c&15])
		}
	}
	return b.String()
}
