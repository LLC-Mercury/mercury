package library

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"golang.org/x/net/html"

	"mercury/internal/egress"
	"mercury/internal/library/extract"
)

// Crawl limits. A page is at most 5 MB and 15 s; a source asks a site at
// most twice a second, or slower if its robots.txt says so.
const (
	crawlAgent       = "Mercury/1.0 (knowledge base crawler)"
	robotsToken      = "mercury"
	pageMaxBytes     = 5 << 20
	pageTimeout      = 15 * time.Second
	defaultInterval  = 500 * time.Millisecond
	maxCrawlDelay    = 10 * time.Second
	maxSitemapFiles  = 10
	maxSitemapURLs   = 5000
	maxRobotsRules   = 2000
	maxFilterPattern = 20
)

// WebConfig is a website source: where to start and how far to go.
type WebConfig struct {
	URL      string `json:"url"`
	MaxPages int    `json:"max_pages"`
	MaxDepth int    `json:"max_depth"`
	// SamePath keeps the crawl under the start URL's path.
	SamePath bool `json:"same_path"`
	// Include and Exclude are globs over the URL path (and query); a
	// pattern starting with http matches the whole URL.
	Include    []string `json:"include"`
	Exclude    []string `json:"exclude"`
	UseSitemap bool     `json:"use_sitemap"`
}

type webInput struct {
	URL        string   `json:"url"`
	MaxPages   *int     `json:"max_pages"`
	MaxDepth   *int     `json:"max_depth"`
	SamePath   *bool    `json:"same_path"`
	Include    []string `json:"include"`
	Exclude    []string `json:"exclude"`
	UseSitemap *bool    `json:"use_sitemap"`
}

// parseWebConfig checks a website config and fills in the defaults.
func parseWebConfig(raw json.RawMessage) (WebConfig, error) {
	var in webInput
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &in); err != nil {
			return WebConfig{}, validation("config", "invalid", "config is not valid JSON")
		}
	}
	c := WebConfig{MaxPages: 50, MaxDepth: 2, SamePath: true, UseSitemap: true}
	in.URL = strings.TrimSpace(in.URL)
	if in.URL == "" {
		return c, validation("url", "required", "the site address is required")
	}
	if !strings.Contains(in.URL, "://") {
		in.URL = "https://" + in.URL
	}
	u, err := url.Parse(in.URL)
	if err != nil || u.Host == "" {
		return c, validation("url", "invalid", "this is not a web address")
	}
	if s := strings.ToLower(u.Scheme); s != "http" && s != "https" {
		return c, validation("url", "scheme", "only http and https addresses can be crawled")
	}
	if u.User != nil {
		return c, validation("url", "invalid", "the address must not contain a login or password")
	}
	cu, ok := canonicalURL(nil, u.String())
	if !ok || len(cu.String()) > 2000 {
		return c, validation("url", "invalid", "this is not a web address")
	}
	c.URL = cu.String()
	if in.MaxPages != nil {
		if *in.MaxPages < 1 || *in.MaxPages > 500 {
			return c, validation("max_pages", "range", "max pages must be between 1 and 500")
		}
		c.MaxPages = *in.MaxPages
	}
	if in.MaxDepth != nil {
		if *in.MaxDepth < 0 || *in.MaxDepth > 5 {
			return c, validation("max_depth", "range", "depth must be between 0 and 5")
		}
		c.MaxDepth = *in.MaxDepth
	}
	if in.SamePath != nil {
		c.SamePath = *in.SamePath
	}
	if in.UseSitemap != nil {
		c.UseSitemap = *in.UseSitemap
	}
	for field, list := range map[string][]string{"include": in.Include, "exclude": in.Exclude} {
		clean := []string{}
		for _, p := range list {
			if p = strings.TrimSpace(p); p == "" {
				continue
			}
			if len(p) > 200 {
				return c, validation(field, "too_long", "a pattern is longer than 200 characters")
			}
			clean = append(clean, p)
		}
		if len(clean) > maxFilterPattern {
			return c, validation(field, "too_many", fmt.Sprintf("at most %d patterns", maxFilterPattern))
		}
		if field == "include" {
			c.Include = clean
		} else {
			c.Exclude = clean
		}
	}
	return c, nil
}

// --- URLs ---

// trackingParams are dropped from URLs, so one page is fetched once.
var trackingParams = map[string]bool{"fbclid": true, "gclid": true, "yclid": true, "msclkid": true, "_openstat": true,
	"mc_cid": true, "mc_eid": true, "_ga": true, "_gl": true}

// canonicalURL resolves ref against base and normalizes it: http(s) only,
// lower-case host without the default port, no fragment, tracking
// parameters (utm_* and friends) removed, the rest of the query sorted.
func canonicalURL(base *url.URL, ref string) (*url.URL, bool) {
	ref = strings.TrimSpace(ref)
	var u *url.URL
	var err error
	if base != nil {
		u, err = base.Parse(ref)
	} else {
		u, err = url.Parse(ref)
	}
	if err != nil || u.Opaque != "" || u.User != nil {
		return nil, false
	}
	u.Scheme = strings.ToLower(u.Scheme)
	if u.Scheme != "http" && u.Scheme != "https" {
		return nil, false
	}
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	if host == "" {
		return nil, false
	}
	port := u.Port()
	if (u.Scheme == "http" && port == "80") || (u.Scheme == "https" && port == "443") {
		port = ""
	}
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	if port != "" {
		host += ":" + port
	}
	u.Host = host
	u.Fragment, u.RawFragment = "", ""
	if u.Path == "" {
		u.Path, u.RawPath = "/", ""
	}
	if u.RawQuery != "" {
		q, err := url.ParseQuery(u.RawQuery)
		if err != nil {
			q = url.Values{}
		}
		for k := range q {
			lk := strings.ToLower(k)
			if strings.HasPrefix(lk, "utm_") || trackingParams[lk] {
				delete(q, k)
			}
		}
		u.RawQuery = q.Encode()
	}
	u.ForceQuery = false
	return u, true
}

// bareHost is the host without "www.", so www.example.com and
// example.com count as one site.
func bareHost(u *url.URL) string { return strings.TrimPrefix(u.Host, "www.") }

// pageKey identifies a page regardless of scheme and "www.".
func pageKey(u *url.URL) string {
	k := bareHost(u) + u.EscapedPath()
	if u.RawQuery != "" {
		k += "?" + u.RawQuery
	}
	return k
}

var (
	binaryExt = regexp.MustCompile(`(?i)\.(jpe?g|png|gif|webp|svg|ico|bmp|tiff?|avif|heic|mp3|mp4|m4a|m4v|wav|ogg|oga|webm|avi|mov|mkv|flv|wmv|zip|rar|7z|tar|gz|tgz|bz2|xz|zst|exe|msi|dmg|pkg|deb|rpm|apk|ipa|iso|img|bin|pdf|docx?|xlsx?|pptx?|odt|ods|odp|rtf|csv|json|xml|rss|atom|css|js|mjs|wasm|woff2?|ttf|eot|otf|map|swf|psd|ai|eps)$`)
	authPath  = regexp.MustCompile(`(?i)(^|/)(log-?in|log-?out|sign-?in|sign-?out|sign-?up|register|registration|auth|oauth2?|sso|password|reset-password|wp-login\.php|wp-admin|admin|my-?account|cart|basket|checkout)(/|$|\.)`)
	authQuery = regexp.MustCompile(`(?i)(^|&)(action|do|mode)=(log-?in|log-?out|sign-?in|sign-?out|register|edit)(&|$)`)
)

// skipLink reports links that are files, or log in, log out and the like.
func skipLink(u *url.URL) bool {
	p := u.Path
	return binaryExt.MatchString(p) || authPath.MatchString(p) || authQuery.MatchString(u.RawQuery)
}

// globMatch matches s against a pattern where * is any run of characters
// (slashes included) and ? is one character.
func globMatch(pattern, s string) bool {
	p, t := []rune(pattern), []rune(s)
	pi, ti, star, mark := 0, 0, -1, 0
	for ti < len(t) {
		switch {
		case pi < len(p) && (p[pi] == '?' || p[pi] == t[ti]):
			pi++
			ti++
		case pi < len(p) && p[pi] == '*':
			star, mark = pi, ti
			pi++
		case star >= 0:
			pi = star + 1
			mark++
			ti = mark
		default:
			return false
		}
	}
	for pi < len(p) && p[pi] == '*' {
		pi++
	}
	return pi == len(p)
}

func filterMatch(pattern string, u *url.URL) bool {
	if strings.HasPrefix(pattern, "http://") || strings.HasPrefix(pattern, "https://") {
		return globMatch(pattern, u.String())
	}
	if !strings.HasPrefix(pattern, "/") && !strings.HasPrefix(pattern, "*") {
		pattern = "/" + pattern
	}
	s := u.EscapedPath()
	if u.RawQuery != "" {
		s += "?" + u.RawQuery
	}
	// a pattern without a query part still matches a URL with one
	return globMatch(pattern, s) || globMatch(pattern, u.EscapedPath())
}

// --- robots.txt ---

type robotsRule struct {
	allow  bool
	re     *regexp.Regexp
	length int
}

type robotsRules struct {
	rules    []robotsRule
	delay    time.Duration
	sitemaps []string
	all      bool // disallow everything (robots.txt failed with 5xx)
}

func (r *robotsRules) allowed(u *url.URL) bool {
	if r == nil {
		return true
	}
	if r.all {
		return false
	}
	p := u.EscapedPath()
	if u.RawQuery != "" {
		p += "?" + u.RawQuery
	}
	best, allow := -1, true
	for _, rule := range r.rules {
		if rule.re.MatchString(p) && (rule.length > best || (rule.length == best && rule.allow)) {
			best, allow = rule.length, rule.allow
		}
	}
	return allow
}

func robotsPattern(p string) *regexp.Regexp {
	anchored := strings.HasSuffix(p, "$")
	p = strings.TrimSuffix(p, "$")
	parts := strings.Split(p, "*")
	for i := range parts {
		parts[i] = regexp.QuoteMeta(parts[i])
	}
	expr := "^" + strings.Join(parts, ".*")
	if anchored {
		expr += "$"
	}
	re, err := regexp.Compile(expr)
	if err != nil {
		return nil
	}
	return re
}

// parseRobots reads the groups for our token, or for * when none names us.
func parseRobots(body string) *robotsRules {
	type group struct {
		agents []string
		rules  []robotsRule
		delay  time.Duration
	}
	var groups []*group
	var cur *group
	inAgents := false
	out := &robotsRules{}
	count := 0
	for _, line := range strings.Split(body, "\n") {
		if i := strings.IndexByte(line, '#'); i >= 0 {
			line = line[:i]
		}
		key, val, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		key = strings.ToLower(strings.TrimSpace(key))
		val = strings.TrimSpace(val)
		switch key {
		case "user-agent":
			if !inAgents || cur == nil {
				cur = &group{}
				groups = append(groups, cur)
			}
			cur.agents = append(cur.agents, strings.ToLower(val))
			inAgents = true
		case "allow", "disallow":
			inAgents = false
			if cur == nil || val == "" || count >= maxRobotsRules {
				continue
			}
			if re := robotsPattern(val); re != nil {
				cur.rules = append(cur.rules, robotsRule{allow: key == "allow", re: re, length: len(val)})
				count++
			}
		case "crawl-delay":
			inAgents = false
			if cur != nil {
				if f, err := strconv.ParseFloat(val, 64); err == nil && f > 0 {
					cur.delay = time.Duration(f * float64(time.Second))
				}
			}
		case "sitemap":
			if len(out.sitemaps) < maxSitemapFiles {
				out.sitemaps = append(out.sitemaps, val)
			}
		default:
			inAgents = false
		}
	}
	pick := func(match func(string) bool) bool {
		found := false
		for _, g := range groups {
			if slices.ContainsFunc(g.agents, match) {
				out.rules = append(out.rules, g.rules...)
				out.delay = max(out.delay, g.delay)
				found = true
			}
		}
		return found
	}
	ours := func(a string) bool {
		a, _, _ = strings.Cut(strings.TrimSuffix(a, "*"), "/")
		return a == robotsToken
	}
	if !pick(ours) {
		pick(func(a string) bool { return a == "*" })
	}
	out.delay = min(out.delay, maxCrawlDelay)
	return out
}

// --- fetching ---

// pacer spaces requests of one source.
type pacer struct {
	mu       sync.Mutex
	next     time.Time
	interval time.Duration
}

func (p *pacer) wait(ctx context.Context) error {
	p.mu.Lock()
	now := time.Now()
	at := p.next
	if at.Before(now) {
		at = now
	}
	p.next = at.Add(p.interval)
	p.mu.Unlock()
	if d := time.Until(at); d > 0 {
		t := time.NewTimer(d)
		defer t.Stop()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-t.C:
		}
	}
	return nil
}

func (p *pacer) slowTo(d time.Duration) {
	p.mu.Lock()
	p.interval = max(p.interval, d)
	p.mu.Unlock()
}

type fetched struct {
	url         *url.URL // after redirects
	status      int
	location    string // of a redirect not followed
	contentType string
	body        []byte
	tooLarge    bool
}

type crawler struct {
	cfg    WebConfig
	client *http.Client
	// pages does not follow redirects: the crawl checks each target first
	pages  *http.Client
	pace   *pacer
	start  *url.URL
	host   string
	prefix string
	robots map[string]*robotsRules
}

func newCrawler(cfg WebConfig, client *http.Client, interval time.Duration) (*crawler, error) {
	start, ok := canonicalURL(nil, cfg.URL)
	if !ok {
		return nil, validation("url", "invalid", "this is not a web address")
	}
	pages := *client
	pages.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	c := &crawler{cfg: cfg, client: client, pages: &pages, pace: &pacer{interval: interval}, start: start, host: bareHost(start),
		robots: map[string]*robotsRules{}}
	if cfg.SamePath {
		p := strings.TrimSuffix(start.Path, "/")
		if i := strings.LastIndexByte(p, '/'); i >= 0 && strings.Contains(p[i:], ".") {
			p = p[:i]
		}
		c.prefix = p
	}
	return c, nil
}

func (c *crawler) sameSite(u *url.URL) bool { return bareHost(u) == c.host }

func (c *crawler) underPath(u *url.URL) bool {
	return c.prefix == "" || u.Path == c.prefix || strings.HasPrefix(u.Path, c.prefix+"/")
}

func (c *crawler) passesFilters(u *url.URL) bool {
	for _, p := range c.cfg.Exclude {
		if filterMatch(p, u) {
			return false
		}
	}
	if len(c.cfg.Include) == 0 {
		return true
	}
	for _, p := range c.cfg.Include {
		if filterMatch(p, u) {
			return true
		}
	}
	return false
}

// inScope reports whether a found link may be crawled.
func (c *crawler) inScope(u *url.URL) bool {
	return c.sameSite(u) && c.underPath(u) && !skipLink(u) && c.passesFilters(u)
}

var errBlockedPrivate = &SourceError{Code: "egress_blocked",
	Message: "the address is in a private network: local addresses are open only when the instance sets MERCURY_ALLOW_PRIVATE_EGRESS, and link-local and cloud-metadata addresses are always blocked"}

// get fetches one URL within the page limits. Pages (accept set) do not
// follow redirects; robots.txt and sitemaps do.
func (c *crawler) get(ctx context.Context, u *url.URL, accept func(string) bool) (*fetched, error) {
	if err := c.pace.wait(ctx); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, pageTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", crawlAgent)
	req.Header.Set("Accept", "text/html,application/xhtml+xml,text/plain;q=0.9,text/markdown;q=0.9,*/*;q=0.1")
	client := c.client
	if accept != nil {
		client = c.pages
	}
	resp, err := client.Do(req)
	if err != nil {
		if egress.IsBlocked(err) {
			return nil, errBlockedPrivate
		}
		return nil, err
	}
	defer resp.Body.Close()
	f := &fetched{url: resp.Request.URL, status: resp.StatusCode, location: resp.Header.Get("Location")}
	f.contentType, _, _ = mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if resp.StatusCode != http.StatusOK || (accept != nil && !accept(f.contentType)) {
		return f, nil
	}
	if resp.ContentLength > pageMaxBytes {
		f.tooLarge = true
		return f, nil
	}
	f.body, err = io.ReadAll(io.LimitReader(resp.Body, pageMaxBytes+1))
	if err != nil {
		return nil, err
	}
	if len(f.body) > pageMaxBytes {
		f.body, f.tooLarge = nil, true
	}
	return f, nil
}

func pageType(ct string) bool {
	switch ct {
	case "text/html", "application/xhtml+xml", "text/plain", "text/markdown", "text/x-markdown", "":
		return true
	}
	return false
}

// robotsFor loads robots.txt of a host once. A missing file allows
// everything; a server error forbids everything, as search engines do.
func (c *crawler) robotsFor(ctx context.Context, u *url.URL) (*robotsRules, error) {
	if r, ok := c.robots[u.Host]; ok {
		return r, nil
	}
	ru := &url.URL{Scheme: u.Scheme, Host: u.Host, Path: "/robots.txt"}
	f, err := c.get(ctx, ru, nil)
	var r *robotsRules
	switch {
	case err != nil:
		var se *SourceError
		if errors.As(err, &se) || ctx.Err() != nil {
			return nil, err
		}
		r = &robotsRules{} // unreachable robots.txt: the page fetch will tell
	case f.status == http.StatusOK && !f.tooLarge:
		r = parseRobots(extract.Decode(f.body))
	case f.status >= 500:
		r = &robotsRules{all: true}
	default:
		r = &robotsRules{}
	}
	c.robots[u.Host] = r
	if r.delay > 0 {
		c.pace.slowTo(r.delay)
	}
	return r, nil
}

// sitemapURLs reads the sitemaps named in robots.txt (or /sitemap.xml),
// following sitemap indexes one level down.
func (c *crawler) sitemapURLs(ctx context.Context, rob *robotsRules) []*url.URL {
	var queue []*url.URL
	for _, s := range rob.sitemaps {
		if u, ok := canonicalURL(c.start, s); ok && c.sameSite(u) {
			queue = append(queue, u)
		}
	}
	if len(queue) == 0 {
		queue = append(queue, &url.URL{Scheme: c.start.Scheme, Host: c.start.Host, Path: "/sitemap.xml"})
	}
	var out []*url.URL
	seen := map[string]bool{}
	for files := 0; len(queue) > 0 && files < maxSitemapFiles && len(out) < maxSitemapURLs; files++ {
		su := queue[0]
		queue = queue[1:]
		if seen[su.String()] {
			continue
		}
		seen[su.String()] = true
		f, err := c.get(ctx, su, nil)
		if err != nil || f.status != http.StatusOK || f.tooLarge {
			continue
		}
		index, locs := parseSitemap(f.body)
		for _, l := range locs {
			u, ok := canonicalURL(c.start, l)
			if !ok || !c.sameSite(u) {
				continue
			}
			if index {
				queue = append(queue, u)
			} else if len(out) < maxSitemapURLs {
				out = append(out, u)
			}
		}
	}
	return out
}

// parseSitemap returns the <loc> values and whether the file is an index.
func parseSitemap(body []byte) (bool, []string) {
	if len(body) > 2 && body[0] == 0x1f && body[1] == 0x8b {
		zr, err := gzip.NewReader(bytes.NewReader(body))
		if err != nil {
			return false, nil
		}
		body, err = io.ReadAll(io.LimitReader(zr, pageMaxBytes))
		if err != nil {
			return false, nil
		}
	}
	dec := xml.NewDecoder(bytes.NewReader(body))
	dec.Strict = false
	index := false
	inLoc := false
	var locs []string
	var cur strings.Builder
	for depth := 0; ; {
		tok, err := dec.Token()
		if err != nil {
			break
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if depth == 0 && t.Name.Local == "sitemapindex" {
				index = true
			}
			depth++
			if t.Name.Local == "loc" {
				inLoc = true
				cur.Reset()
			}
		case xml.EndElement:
			depth--
			if t.Name.Local == "loc" && inLoc {
				inLoc = false
				if s := strings.TrimSpace(cur.String()); s != "" && len(locs) < maxSitemapURLs {
					locs = append(locs, s)
				}
			}
		case xml.CharData:
			if inLoc {
				cur.Write(t)
			}
		}
	}
	return index, locs
}

// --- the crawl ---

// crawlSink receives what a crawl finds.
type crawlSink interface {
	page(ctx context.Context, p fetchedPage) error
	// failed keeps the page's document: it may be back next time
	failed(ref string)
	skipped()
	// heartbeat is called for every URL taken off the queue
	heartbeat(ctx context.Context) error
}

type crawlItem struct {
	u     *url.URL
	depth int
	hops  int // redirects followed to get here
}

func isRedirect(status int) bool {
	switch status {
	case http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther, http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
		return true
	}
	return false
}

// crawl walks the site breadth-first from the start URL. Only an
// unreachable start page fails the crawl; other pages are skipped or
// counted as failed.
func (c *crawler) crawl(ctx context.Context, sink crawlSink) error {
	rob, err := c.robotsFor(ctx, c.start)
	if err != nil {
		return err
	}
	if !rob.allowed(c.start) {
		return &SourceError{Code: "robots_disallowed", Message: "the site's robots.txt does not allow crawling this address"}
	}
	queue := []crawlItem{{u: c.start}}
	seen := map[string]bool{pageKey(c.start): true}
	if c.cfg.UseSitemap && c.cfg.MaxDepth > 0 {
		for _, u := range c.sitemapURLs(ctx, rob) {
			if k := pageKey(u); !seen[k] && c.inScope(u) {
				seen[k] = true
				queue = append(queue, crawlItem{u: u, depth: 1})
			}
		}
	}
	saved := map[string]bool{}
	for fetchedPages := 0; len(queue) > 0 && fetchedPages < c.cfg.MaxPages; {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := sink.heartbeat(ctx); err != nil {
			return err
		}
		it := queue[0]
		queue = queue[1:]
		isStart := it.depth == 0
		r, err := c.robotsFor(ctx, it.u)
		if err != nil {
			return err
		}
		if !r.allowed(it.u) {
			sink.skipped()
			continue
		}
		fetchedPages++
		f, err := c.get(ctx, it.u, pageType)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if isStart {
				var se *SourceError
				if errors.As(err, &se) {
					return se
				}
				return &SourceError{Code: "fetch_failed", Message: "could not open the start page: " + err.Error()}
			}
			sink.failed(it.u.String())
			continue
		}
		if isRedirect(f.status) && f.location != "" {
			// the target is crawled in place of this URL, if it may be
			if to, ok := canonicalURL(f.url, f.location); ok && c.sameSite(to) && it.hops < 5 {
				if k := pageKey(to); !seen[k] && (isStart || c.inScope(to)) {
					seen[k] = true
					queue = append([]crawlItem{{u: to, depth: it.depth, hops: it.hops + 1}}, queue...)
				}
				continue
			}
			if isStart {
				return &SourceError{Code: "fetch_failed", Message: "the start page redirects to another site"}
			}
			sink.skipped()
			continue
		}
		if f.status != http.StatusOK {
			switch {
			case isStart:
				return &SourceError{Code: "fetch_failed", Message: fmt.Sprintf("the start page answered %d", f.status)}
			case f.status == http.StatusNotFound || f.status == http.StatusGone:
				// gone: its document is removed at the end
			case f.status >= 500 || f.status == http.StatusTooManyRequests:
				sink.failed(it.u.String())
			default:
				sink.skipped()
			}
			continue
		}
		final, ok := canonicalURL(nil, f.url.String())
		if !ok || !c.sameSite(final) {
			sink.skipped()
			continue
		}
		fk := pageKey(final)
		if fk != pageKey(it.u) {
			if saved[fk] || (seen[fk] && !isStart) {
				continue // a redirect to a page we have or will have
			}
			seen[fk] = true
		}
		if !pageType(f.contentType) || f.tooLarge {
			if isStart && f.tooLarge {
				return &SourceError{Code: "page_too_large", Message: "the start page is larger than 5 MB"}
			}
			sink.skipped()
			continue
		}
		p := readPage(f.contentType, f.body, final)
		if !p.nofollow && it.depth < c.cfg.MaxDepth {
			for _, l := range p.links {
				if k := pageKey(l); !seen[k] && c.inScope(l) {
					seen[k] = true
					queue = append(queue, crawlItem{u: l, depth: it.depth + 1})
				}
			}
		}
		if p.noindex || strings.TrimSpace(p.text) == "" || (isStart && !c.passesFilters(final)) || saved[fk] {
			sink.skipped()
			continue
		}
		saved[fk] = true
		title := p.title
		if title == "" {
			title = urlTitle(final)
		}
		if err := sink.page(ctx, fetchedPage{Ref: final.String(), URL: final.String(), Title: title, Text: p.text}); err != nil {
			return err
		}
	}
	return nil
}

// plan fetches robots.txt, the sitemap and the start page and returns the
// first URLs a crawl would visit, without visiting them.
func (c *crawler) plan(ctx context.Context, limit int) (string, []string, error) {
	rob, err := c.robotsFor(ctx, c.start)
	if err != nil {
		return "", nil, err
	}
	if !rob.allowed(c.start) {
		return "", nil, &SourceError{Code: "robots_disallowed", Message: "the site's robots.txt does not allow crawling this address"}
	}
	f, err := c.get(ctx, c.start, pageType)
	for hops := 0; err == nil && isRedirect(f.status) && f.location != "" && hops < 5; hops++ {
		to, ok := canonicalURL(f.url, f.location)
		if !ok || !c.sameSite(to) {
			return "", nil, &SourceError{Code: "fetch_failed", Message: "the start page redirects to another site"}
		}
		f, err = c.get(ctx, to, pageType)
	}
	if err != nil {
		var se *SourceError
		if errors.As(err, &se) {
			return "", nil, se
		}
		return "", nil, &SourceError{Code: "fetch_failed", Message: "could not open the start page: " + err.Error()}
	}
	if f.status != http.StatusOK {
		return "", nil, &SourceError{Code: "fetch_failed", Message: fmt.Sprintf("the start page answered %d", f.status)}
	}
	if f.tooLarge {
		return "", nil, &SourceError{Code: "page_too_large", Message: "the start page is larger than 5 MB"}
	}
	if !pageType(f.contentType) {
		return "", nil, &SourceError{Code: "not_html", Message: "the start page is not a web page (" + f.contentType + ")"}
	}
	final, _ := canonicalURL(nil, f.url.String())
	if final == nil {
		final = c.start
	}
	p := readPage(f.contentType, f.body, final)
	out := []string{final.String()}
	seen := map[string]bool{pageKey(c.start): true, pageKey(final): true}
	add := func(u *url.URL) {
		if k := pageKey(u); len(out) < limit && !seen[k] && c.inScope(u) && rob.allowed(u) {
			seen[k] = true
			out = append(out, u.String())
		}
	}
	if c.cfg.MaxDepth > 0 {
		if c.cfg.UseSitemap {
			for _, u := range c.sitemapURLs(ctx, rob) {
				add(u)
			}
		}
		if !p.nofollow {
			for _, u := range p.links {
				add(u)
			}
		}
	}
	title := p.title
	if title == "" {
		title = urlTitle(final)
	}
	return title, out, nil
}

func urlTitle(u *url.URL) string {
	p := strings.Trim(u.Path, "/")
	if p == "" {
		return u.Host
	}
	if s, err := url.PathUnescape(p); err == nil {
		p = s
	}
	return u.Host + "/" + p
}

// --- page content ---

type webPage struct {
	title             string
	text              string
	links             []*url.URL
	noindex, nofollow bool
}

func readPage(contentType string, body []byte, u *url.URL) webPage {
	text := extract.Decode(body)
	switch contentType {
	case "text/plain", "text/markdown", "text/x-markdown":
		return webPage{title: markdownTitle(text), text: strings.TrimSpace(text)}
	}
	return parseHTML(text, u)
}

func markdownTitle(text string) string {
	for _, line := range strings.SplitN(text, "\n", 30) {
		if t, ok := strings.CutPrefix(strings.TrimSpace(line), "# "); ok {
			return clipTitle(t)
		}
	}
	return ""
}

func clipTitle(t string) string {
	t = strings.Join(strings.Fields(t), " ")
	if utf8.RuneCountInString(t) > 200 {
		t = string([]rune(t)[:200])
	}
	return t
}

// Chrome around the content: menus, headers, footers, sidebars, forms.
var dropTags = map[string]bool{"nav": true, "header": true, "footer": true, "aside": true, "script": true, "style": true,
	"noscript": true, "template": true, "svg": true, "iframe": true, "form": true, "button": true, "select": true,
	"input": true, "textarea": true, "canvas": true, "object": true, "embed": true, "dialog": true, "head": true, "menu": true}

var dropRoles = map[string]bool{"navigation": true, "banner": true, "contentinfo": true, "complementary": true,
	"search": true, "dialog": true, "alertdialog": true, "menu": true, "menubar": true}

var blockTags = map[string]bool{"p": true, "div": true, "section": true, "article": true, "main": true, "ul": true,
	"ol": true, "table": true, "blockquote": true, "figure": true, "figcaption": true, "dl": true, "dd": true, "dt": true,
	"address": true, "details": true, "summary": true, "hr": true, "center": true}

func attr(n *html.Node, key string) string {
	for _, a := range n.Attr {
		if a.Key == key {
			return a.Val
		}
	}
	return ""
}

func hasAttr(n *html.Node, key string) bool {
	return slices.ContainsFunc(n.Attr, func(a html.Attribute) bool { return a.Key == key })
}

func dropped(n *html.Node) bool {
	if n.Type != html.ElementNode {
		return n.Type == html.CommentNode
	}
	if dropTags[n.Data] || dropRoles[strings.ToLower(attr(n, "role"))] || hasAttr(n, "hidden") ||
		strings.EqualFold(attr(n, "aria-hidden"), "true") {
		return true
	}
	st := strings.ReplaceAll(strings.ToLower(attr(n, "style")), " ", "")
	return strings.Contains(st, "display:none") || strings.Contains(st, "visibility:hidden")
}

func nodeText(n *html.Node) string {
	var b strings.Builder
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.TextNode {
			b.WriteString(n.Data)
			b.WriteByte(' ')
		}
		if n.Type == html.ElementNode && (n.Data == "script" || n.Data == "style") {
			return
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(n)
	return strings.Join(strings.Fields(b.String()), " ")
}

// parseHTML takes the title, the links and the main content of a page.
// The content is the <main> element (or role=main), else the largest
// <article>, else <body>, without menus, headers, footers, sidebars and
// forms, written as Markdown-like text.
func parseHTML(s string, u *url.URL) webPage {
	doc, err := html.Parse(strings.NewReader(s))
	if err != nil {
		return webPage{}
	}
	var p webPage
	base := u
	var mainEl, body, h1 *html.Node
	var articles []*html.Node
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode {
			switch n.Data {
			case "title":
				if p.title == "" {
					p.title = clipTitle(nodeText(n))
				}
			case "base":
				if b, ok := canonicalURL(u, attr(n, "href")); ok && attr(n, "href") != "" {
					base = b
				}
			case "meta":
				if strings.EqualFold(attr(n, "name"), "robots") || strings.EqualFold(attr(n, "name"), robotsToken) {
					c := strings.ToLower(attr(n, "content"))
					p.noindex = p.noindex || strings.Contains(c, "noindex") || strings.Contains(c, "none")
					p.nofollow = p.nofollow || strings.Contains(c, "nofollow") || strings.Contains(c, "none")
				}
			case "a", "area":
				if href := attr(n, "href"); href != "" && !strings.Contains(strings.ToLower(attr(n, "rel")), "nofollow") {
					if l, ok := canonicalURL(base, href); ok {
						p.links = append(p.links, l)
					}
				}
			case "main":
				if mainEl == nil {
					mainEl = n
				}
			case "article":
				articles = append(articles, n)
			case "body":
				body = n
			case "h1":
				if h1 == nil {
					h1 = n
				}
			}
			if mainEl == nil && strings.EqualFold(attr(n, "role"), "main") {
				mainEl = n
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(doc)
	if p.title == "" && h1 != nil {
		p.title = clipTitle(nodeText(h1))
	}
	root := mainEl
	if root == nil && len(articles) > 0 {
		best := 0
		for _, a := range articles {
			if n := len(nodeText(a)); n > best {
				root, best = a, n
			}
		}
	}
	if root == nil {
		root = body
	}
	if root == nil {
		root = doc
	}
	var w mdWriter
	w.render(root)
	p.text = w.String()
	return p
}

// mdWriter writes HTML as Markdown-like text: headings, paragraphs,
// lists, code blocks and table rows.
type mdWriter struct {
	b      strings.Builder
	cell   int
	ol     []int
	quotes int
}

func (w *mdWriter) brk() {
	if w.cell > 0 {
		w.b.WriteByte(' ')
		return
	}
	w.b.WriteString("\n\n")
}

func (w *mdWriter) render(n *html.Node) {
	if dropped(n) {
		return
	}
	switch n.Type {
	case html.TextNode:
		t := n.Data
		f := strings.Join(strings.Fields(t), " ")
		if f == "" {
			if t != "" {
				w.b.WriteByte(' ')
			}
			return
		}
		if strings.ContainsRune(" \t\n\r", rune(t[0])) {
			w.b.WriteByte(' ')
		}
		w.b.WriteString(f)
		if strings.ContainsRune(" \t\n\r", rune(t[len(t)-1])) {
			w.b.WriteByte(' ')
		}
		return
	case html.ElementNode:
	default:
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			w.render(c)
		}
		return
	}
	children := func() {
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			w.render(c)
		}
	}
	switch tag := n.Data; tag {
	case "h1", "h2", "h3", "h4", "h5", "h6":
		w.brk()
		if w.cell == 0 {
			w.b.WriteString(strings.Repeat("#", int(tag[1]-'0')) + " ")
		}
		children()
		w.brk()
	case "br":
		if w.cell > 0 {
			w.b.WriteByte(' ')
		} else {
			w.b.WriteByte('\n')
		}
	case "pre":
		if w.cell > 0 {
			children()
			return
		}
		w.b.WriteString("\n\n```\n")
		w.b.WriteString(strings.Trim(rawText(n), "\n"))
		w.b.WriteString("\n```\n\n")
	case "ol":
		w.ol = append(w.ol, 0)
		w.brk()
		children()
		w.ol = w.ol[:len(w.ol)-1]
		w.brk()
	case "li":
		if w.cell > 0 {
			w.b.WriteByte(' ')
			children()
			return
		}
		w.b.WriteByte('\n')
		if len(w.ol) > 0 && n.Parent != nil && n.Parent.Data == "ol" {
			w.ol[len(w.ol)-1]++
			w.b.WriteString(strconv.Itoa(w.ol[len(w.ol)-1]) + ". ")
		} else {
			w.b.WriteString("- ")
		}
		children()
	case "tr":
		if w.cell > 0 {
			children()
			return
		}
		w.b.WriteString("\n|")
		children()
	case "td", "th":
		w.cell++
		w.b.WriteByte(' ')
		children()
		w.cell--
		if w.cell == 0 {
			w.b.WriteString(" |")
		}
	case "blockquote":
		w.brk()
		if w.cell == 0 {
			w.b.WriteString("> ")
		}
		children()
		w.brk()
	case "img":
		if alt := strings.TrimSpace(attr(n, "alt")); alt != "" && n.Parent != nil && n.Parent.Data == "figure" {
			w.b.WriteString(alt)
		}
	default:
		if blockTags[tag] || tag == "table" {
			w.brk()
			children()
			w.brk()
			return
		}
		children()
	}
}

func rawText(n *html.Node) string {
	var b strings.Builder
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		switch {
		case n.Type == html.TextNode:
			b.WriteString(n.Data)
		case n.Type == html.ElementNode && n.Data == "br":
			b.WriteByte('\n')
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(n)
	return b.String()
}

// String tidies the text: one space between words, at most one empty line,
// code blocks kept as they are.
func (w *mdWriter) String() string {
	lines := strings.Split(w.b.String(), "\n")
	var out []string
	code := false
	blank := true
	for _, l := range lines {
		if strings.TrimSpace(l) == "```" {
			code = !code
			out = append(out, "```")
			blank = false
			continue
		}
		if code {
			out = append(out, strings.TrimRight(l, " \t\r"))
			continue
		}
		l = strings.Join(strings.Fields(l), " ")
		if l == "" || l == "|" || l == ">" || l == "-" {
			if !blank {
				out = append(out, "")
				blank = true
			}
			continue
		}
		out = append(out, l)
		blank = false
	}
	return strings.TrimSpace(strings.Join(out, "\n"))
}
