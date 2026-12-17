package blueprint

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// Remote is an optional extra catalog of templates: a JSON index
//
//	{"templates": [{"id": "x", "url": "x.yaml"}, ...]}
//
// whose entries point at template files (relative addresses are resolved
// against the index). Everything fetched is validated like a built-in
// template; what fails is skipped and counted. The result is cached.
type Remote struct {
	URL    string
	Client *http.Client
	// Validate runs the checks only the caller can (the flow checker). It may be nil.
	Validate func(*Template) error
	// TTL is how long a fetch is kept; an hour by default.
	TTL time.Duration
	Now func() time.Time
	// Taken are ids that remote templates may not use (the built-in ones).
	Taken map[string]bool

	mu      sync.Mutex
	fetched time.Time
	list    []*Template
	skipped int
	lastErr error
}

const (
	maxRemoteTemplates = 100
	remoteTimeout      = 20 * time.Second
	remoteTTL          = time.Hour
)

func (r *Remote) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

// Result is the remote templates and how the last fetch went.
type Result struct {
	Templates []*Template
	// Skipped counts index entries that were broken or failed validation.
	Skipped int
	// Err is the error of the last fetch; Templates then hold the previous
	// successful result, if any.
	Err error
}

// List returns the cached catalog, fetching it when the cache is older than the TTL.
func (r *Remote) List(ctx context.Context) Result {
	r.mu.Lock()
	defer r.mu.Unlock()
	ttl := r.TTL
	if ttl <= 0 {
		ttl = remoteTTL
	}
	if !r.fetched.IsZero() && r.now().Sub(r.fetched) < ttl {
		return Result{Templates: r.list, Skipped: r.skipped, Err: r.lastErr}
	}
	list, skipped, err := r.fetch(ctx)
	r.fetched = r.now()
	r.lastErr = err
	if err == nil {
		r.list, r.skipped = list, skipped
	}
	return Result{Templates: r.list, Skipped: r.skipped, Err: err}
}

// Get finds one remote template.
func (r *Remote) Get(ctx context.Context, id string) *Template {
	for _, t := range r.List(ctx).Templates {
		if t.ID == id {
			return t
		}
	}
	return nil
}

func (r *Remote) get(ctx context.Context, u string, limit int64) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, remoteTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json, application/yaml, text/plain")
	req.Header.Set("User-Agent", "Mercury-templates")
	resp, err := r.Client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("status %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, errors.New("too large")
	}
	return data, nil
}

func (r *Remote) fetch(ctx context.Context) ([]*Template, int, error) {
	base, err := url.Parse(r.URL)
	if err != nil || (base.Scheme != "http" && base.Scheme != "https") || base.Host == "" {
		return nil, 0, errors.New("the catalog address is not an http(s) URL")
	}
	data, err := r.get(ctx, r.URL, MaxIndexBytes)
	if err != nil {
		return nil, 0, fmt.Errorf("index: %w", err)
	}
	var index struct {
		Templates []struct {
			ID  string `json:"id"`
			URL string `json:"url"`
		} `json:"templates"`
	}
	if err := json.Unmarshal(data, &index); err != nil {
		return nil, 0, errors.New("index: not valid JSON")
	}
	var out []*Template
	skipped := 0
	seen := map[string]bool{}
	for i, e := range index.Templates {
		if i >= maxRemoteTemplates {
			skipped += len(index.Templates) - i
			break
		}
		ref, err := url.Parse(strings.TrimSpace(e.URL))
		if err != nil || e.URL == "" {
			skipped++
			continue
		}
		abs := base.ResolveReference(ref)
		if abs.Scheme != "http" && abs.Scheme != "https" {
			skipped++
			continue
		}
		body, err := r.get(ctx, abs.String(), MaxTemplateBytes)
		if err != nil {
			skipped++
			continue
		}
		t, err := ParseTemplate(body, "remote")
		if err != nil || (e.ID != "" && e.ID != t.ID) || r.Taken[t.ID] || seen[t.ID] {
			skipped++
			continue
		}
		if r.Validate != nil && r.Validate(t) != nil {
			skipped++
			continue
		}
		seen[t.ID] = true
		out = append(out, t)
	}
	return out, skipped, nil
}
