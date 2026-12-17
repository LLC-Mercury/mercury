package blob

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strings"
	"time"
)

// S3Config is an S3-compatible bucket (AWS S3, MinIO, Yandex Object Storage,
// Cloudflare R2, …). The secret key is never logged or put in errors.
type S3Config struct {
	// Endpoint is the service URL ("http://127.0.0.1:9000"); empty means AWS
	// S3 in Region.
	Endpoint  string
	Bucket    string
	Region    string // default us-east-1
	AccessKey string
	SecretKey string
	// Prefix is put in front of every key ("mercury/").
	Prefix string
	// PathStyle addresses the bucket as endpoint/bucket/key (MinIO) instead
	// of bucket.endpoint/key.
	PathStyle bool
	// Client overrides the HTTP client (tests).
	Client *http.Client
	// Now overrides the clock (tests).
	Now func() time.Time
}

// S3 is a Store on an S3-compatible bucket. The endpoint is chosen by the
// administrator, so private addresses are allowed (MinIO next door).
type S3 struct {
	cfg     S3Config
	base    *url.URL
	hc      *http.Client
	prefix  string
	retries int
	backoff time.Duration
}

// NewS3 checks the settings and builds the client; it makes no request.
func NewS3(cfg S3Config) (*S3, error) {
	if cfg.Bucket == "" || cfg.AccessKey == "" || cfg.SecretKey == "" {
		return nil, errors.New("s3: bucket, access key and secret key are required")
	}
	if cfg.Region == "" {
		cfg.Region = "us-east-1"
	}
	ep := cfg.Endpoint
	if ep == "" {
		ep = "https://s3." + cfg.Region + ".amazonaws.com"
	}
	u, err := url.Parse(ep)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, errors.New("s3: the endpoint must be an http or https URL")
	}
	u.Path = strings.TrimRight(u.Path, "/")
	prefix := strings.Trim(cfg.Prefix, "/")
	if prefix != "" {
		if err := ValidKey(prefix); err != nil {
			return nil, errors.New("s3: invalid prefix")
		}
		prefix += "/"
	}
	hc := cfg.Client
	if hc == nil {
		hc = &http.Client{Transport: &http.Transport{
			Proxy:                 http.ProxyFromEnvironment,
			DialContext:           (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
			TLSHandshakeTimeout:   10 * time.Second,
			ResponseHeaderTimeout: 2 * time.Minute,
			MaxIdleConnsPerHost:   4,
			IdleConnTimeout:       60 * time.Second,
		}}
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	return &S3{cfg: cfg, base: u, hc: hc, prefix: prefix, retries: 3, backoff: 300 * time.Millisecond}, nil
}

func (s *S3) Kind() string { return "s3" }

// target builds the URL for an object key ("" = the bucket) and the encoded
// query. Both are exactly what is signed.
func (s *S3) target(key string, query map[string]string) (*url.URL, string) {
	u := *s.base
	host := u.Host
	p := u.Path
	if s.cfg.PathStyle {
		p += "/" + s.cfg.Bucket
	} else {
		host = s.cfg.Bucket + "." + host
	}
	if key != "" {
		p += "/" + s.prefix + key
	} else if p == "" {
		p = "/"
	}
	if p == "" {
		p = "/"
	}
	u.Host = host
	enc := encodePath(p)
	u.Path = p
	u.RawPath = enc
	var q string
	if len(query) > 0 {
		keys := make([]string, 0, len(query))
		for k := range query {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		parts := make([]string, len(keys))
		for i, k := range keys {
			parts[i] = uriEncode(k, true) + "=" + uriEncode(query[k], true)
		}
		q = strings.Join(parts, "&")
	}
	u.RawQuery = q
	return &u, q
}

// uriEncode is AWS's URI encoding: everything but A-Za-z0-9-_.~ is %XX.
func uriEncode(s string, encodeSlash bool) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'A' && c <= 'Z', c >= 'a' && c <= 'z', c >= '0' && c <= '9', c == '-', c == '_', c == '.', c == '~':
			b.WriteByte(c)
		case c == '/' && !encodeSlash:
			b.WriteByte(c)
		default:
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}

func encodePath(p string) string { return uriEncode(p, false) }

func hmacSHA256(key []byte, data string) []byte {
	m := hmac.New(sha256.New, key)
	m.Write([]byte(data))
	return m.Sum(nil)
}

// sign adds the SigV4 Authorization header (header-based auth). payloadHash
// is the hex SHA-256 of the body or "UNSIGNED-PAYLOAD".
func (s *S3) sign(req *http.Request, payloadHash string) {
	t := s.cfg.Now().UTC()
	amzDate := t.Format("20060102T150405Z")
	date := t.Format("20060102")
	req.Header.Set("x-amz-date", amzDate)
	req.Header.Set("x-amz-content-sha256", payloadHash)
	signed := "host;x-amz-content-sha256;x-amz-date"
	canonical := strings.Join([]string{
		req.Method,
		req.URL.EscapedPath(),
		req.URL.RawQuery,
		"host:" + req.URL.Host + "\n" +
			"x-amz-content-sha256:" + payloadHash + "\n" +
			"x-amz-date:" + amzDate + "\n",
		signed,
		payloadHash,
	}, "\n")
	scope := date + "/" + s.cfg.Region + "/s3/aws4_request"
	sum := sha256.Sum256([]byte(canonical))
	toSign := "AWS4-HMAC-SHA256\n" + amzDate + "\n" + scope + "\n" + hex.EncodeToString(sum[:])
	k := hmacSHA256([]byte("AWS4"+s.cfg.SecretKey), date)
	k = hmacSHA256(k, s.cfg.Region)
	k = hmacSHA256(k, "s3")
	k = hmacSHA256(k, "aws4_request")
	sig := hex.EncodeToString(hmacSHA256(k, toSign))
	req.Header.Set("Authorization", "AWS4-HMAC-SHA256 Credential="+s.cfg.AccessKey+"/"+scope+
		", SignedHeaders="+signed+", Signature="+sig)
}

// s3Error is a non-2xx answer. It carries the S3 error code, never headers.
type s3Error struct {
	Status int
	Code   string
}

func (e *s3Error) Error() string {
	if e.Code != "" {
		return fmt.Sprintf("s3: %s (HTTP %d)", e.Code, e.Status)
	}
	return fmt.Sprintf("s3: HTTP %d", e.Status)
}

func (s *S3) fail(resp *http.Response) error {
	defer func() { _ = resp.Body.Close() }()
	e := &s3Error{Status: resp.StatusCode}
	if resp.Request != nil && resp.Request.Method != http.MethodHead {
		var x struct {
			Code string `xml:"Code"`
		}
		if xml.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&x) == nil {
			e.Code = x.Code
		}
	}
	return e
}

func retryable(err error) bool {
	var se *s3Error
	if errors.As(err, &se) {
		return se.Status >= 500 || se.Status == http.StatusTooManyRequests
	}
	return err != nil && !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded)
}

// do runs one signed request, retrying 5xx answers and network errors. body
// returns a fresh reader for each attempt (nil for none).
func (s *S3) do(ctx context.Context, method, key string, query map[string]string, payloadHash string, size int64, body func() io.Reader) (*http.Response, error) {
	var last error
	for attempt := 0; attempt <= s.retries; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(s.backoff << (attempt - 1)):
			}
		}
		u, _ := s.target(key, query)
		var rd io.Reader
		if body != nil {
			rd = body()
		}
		req, err := http.NewRequestWithContext(ctx, method, u.String(), rd)
		if err != nil {
			return nil, err
		}
		if rd != nil && size > 0 {
			req.ContentLength = size
		} else if method == http.MethodPut {
			req.ContentLength = 0
			req.Body = http.NoBody
		}
		s.sign(req, payloadHash)
		resp, err := s.hc.Do(req)
		if err == nil && resp.StatusCode < 300 {
			return resp, nil
		}
		if err == nil {
			err = s.fail(resp)
		} else {
			// Never let a URL with a query leak into logs: keep only the cause.
			var ue *url.Error
			if errors.As(err, &ue) {
				err = fmt.Errorf("s3: %s: %w", method, ue.Err)
			}
		}
		last = err
		if !retryable(err) {
			return nil, err
		}
	}
	return nil, last
}

func (s *S3) Put(ctx context.Context, key string, r io.Reader, size int64) error {
	if err := ValidKey(key); err != nil {
		return err
	}
	if size < 0 || size > MaxObjectSize {
		return fmt.Errorf("s3: object size %d is out of range (max 5 GB for one upload)", size)
	}
	// A retry needs the bytes again: use the reader if it can seek, else
	// spool it to a temporary file.
	rs, ok := r.(io.ReadSeeker)
	if !ok {
		tmp, err := os.CreateTemp("", "blob-put-*")
		if err != nil {
			return err
		}
		defer func() { _ = os.Remove(tmp.Name()) }()
		defer func() { _ = tmp.Close() }()
		n, err := io.Copy(tmp, io.LimitReader(r, size+1))
		if err != nil {
			return err
		}
		if n != size {
			return fmt.Errorf("s3: expected %d bytes, got %d", size, n)
		}
		if _, err := tmp.Seek(0, io.SeekStart); err != nil {
			return err
		}
		rs = tmp
	}
	start, err := rs.Seek(0, io.SeekCurrent)
	if err != nil {
		return err
	}
	hash := "UNSIGNED-PAYLOAD"
	if s.base.Scheme != "https" {
		// Without TLS the signature should cover the body.
		h := sha256.New()
		n, err := io.Copy(h, io.LimitReader(rs, size+1))
		if err != nil {
			return err
		}
		if n != size {
			return fmt.Errorf("s3: expected %d bytes, got %d", size, n)
		}
		hash = hex.EncodeToString(h.Sum(nil))
	}
	resp, err := s.do(ctx, http.MethodPut, key, nil, hash, size, func() io.Reader {
		_, _ = rs.Seek(start, io.SeekStart)
		return io.NopCloser(io.LimitReader(rs, size))
	})
	if err != nil {
		return err
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
	return resp.Body.Close()
}

const emptyHash = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"

func (s *S3) Get(ctx context.Context, key string) (io.ReadCloser, error) {
	if err := ValidKey(key); err != nil {
		return nil, ErrNotFound
	}
	resp, err := s.do(ctx, http.MethodGet, key, nil, emptyHash, 0, nil)
	if err != nil {
		return nil, notFound(err)
	}
	return resp.Body, nil
}

func (s *S3) Stat(ctx context.Context, key string) (Info, error) {
	if err := ValidKey(key); err != nil {
		return Info{}, ErrNotFound
	}
	resp, err := s.do(ctx, http.MethodHead, key, nil, emptyHash, 0, nil)
	if err != nil {
		return Info{}, notFound(err)
	}
	_ = resp.Body.Close()
	return Info{Size: resp.ContentLength}, nil
}

func notFound(err error) error {
	var se *s3Error
	if errors.As(err, &se) && se.Status == http.StatusNotFound {
		return ErrNotFound
	}
	return err
}

func (s *S3) Delete(ctx context.Context, key string) error {
	if err := ValidKey(key); err != nil {
		return err
	}
	resp, err := s.do(ctx, http.MethodDelete, key, nil, emptyHash, 0, nil)
	if err != nil {
		if errors.Is(notFound(err), ErrNotFound) {
			return nil
		}
		return err
	}
	return resp.Body.Close()
}

type listResult struct {
	IsTruncated bool   `xml:"IsTruncated"`
	NextToken   string `xml:"NextContinuationToken"`
	Contents    []struct {
		Key string `xml:"Key"`
	} `xml:"Contents"`
}

func (s *S3) List(ctx context.Context, prefix string, fn func(string) error) error {
	if err := validPrefix(prefix); err != nil {
		return err
	}
	token := ""
	for {
		q := map[string]string{"list-type": "2", "prefix": s.prefix + prefix}
		if token != "" {
			q["continuation-token"] = token
		}
		resp, err := s.do(ctx, http.MethodGet, "", q, emptyHash, 0, nil)
		if err != nil {
			return err
		}
		var res listResult
		err = xml.NewDecoder(io.LimitReader(resp.Body, 64<<20)).Decode(&res)
		_ = resp.Body.Close()
		if err != nil {
			return fmt.Errorf("s3: reading a listing: %w", err)
		}
		for _, c := range res.Contents {
			if err := fn(strings.TrimPrefix(c.Key, s.prefix)); err != nil {
				return err
			}
		}
		if !res.IsTruncated || res.NextToken == "" {
			return nil
		}
		token = res.NextToken
	}
}

func (s *S3) Ping(ctx context.Context) error {
	resp, err := s.do(ctx, http.MethodGet, "", map[string]string{"list-type": "2", "max-keys": "1", "prefix": s.prefix}, emptyHash, 0, nil)
	if err != nil {
		return err
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
	return resp.Body.Close()
}
