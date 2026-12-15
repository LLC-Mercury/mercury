package library

import (
	"context"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestCanonicalURL(t *testing.T) {
	base, _ := url.Parse("https://Example.com/docs/intro")
	cases := map[string]string{
		"a#section":                          "https://example.com/docs/a",
		"/b?utm_source=x&z=1&a=2&fbclid=abc": "https://example.com/b?a=2&z=1",
		"HTTPS://EXAMPLE.COM:443/c":          "https://example.com/c",
		"http://example.com:80":              "http://example.com/",
		"../up/./x":                          "https://example.com/up/x",
		"?utm_medium=mail":                   "https://example.com/docs/intro",
	}
	for in, want := range cases {
		u, ok := canonicalURL(base, in)
		if !ok || u.String() != want {
			t.Errorf("%q: got %v %v, want %s", in, u, ok, want)
		}
	}
	for _, bad := range []string{"mailto:a@b.c", "javascript:void(0)", "ftp://example.com/x", "https://user:pw@example.com/", "tel:+7"} {
		if _, ok := canonicalURL(base, bad); ok {
			t.Errorf("%q should be refused", bad)
		}
	}
	a, _ := canonicalURL(nil, "https://www.example.com/x?b=1&a=2")
	b, _ := canonicalURL(nil, "http://example.com/x?a=2&b=1")
	if pageKey(a) != pageKey(b) {
		t.Errorf("www and scheme should not split a page: %s vs %s", pageKey(a), pageKey(b))
	}
}

func TestGlobAndSkip(t *testing.T) {
	u, _ := url.Parse("https://x.com/blog/2024/post?id=1")
	for p, want := range map[string]bool{"/blog/*": true, "blog/*": true, "/news/*": false, "*post*": true,
		"/blog/????/post": true, "https://x.com/blog/*": true, "/blog/*?id=2": false} {
		if got := filterMatch(p, u); got != want {
			t.Errorf("%s: got %v", p, got)
		}
	}
	for raw, want := range map[string]bool{"https://x.com/a.pdf": true, "https://x.com/img/logo.PNG": true,
		"https://x.com/login": true, "https://x.com/user/logout/": true, "https://x.com/wp-login.php": true,
		"https://x.com/docs/account-settings": false, "https://x.com/docs/guide": false, "https://x.com/notes.txt": false,
		"https://x.com/index.php?action=logout": true} {
		u, _ := url.Parse(raw)
		if skipLink(u) != want {
			t.Errorf("skipLink(%s) = %v", raw, !want)
		}
	}
}

func TestRobots(t *testing.T) {
	r := parseRobots(`# comment
User-agent: Googlebot
Disallow: /

User-agent: *
Disallow: /private
Allow: /private/open
Disallow: /*.json$
Crawl-delay: 1.5

Sitemap: https://x.com/sm.xml
`)
	check := func(p string, want bool) {
		t.Helper()
		u, _ := url.Parse("https://x.com" + p)
		if r.allowed(u) != want {
			t.Errorf("%s: want %v", p, want)
		}
	}
	check("/", true)
	check("/private", false)
	check("/private/x", false)
	check("/private/open/y", true)
	check("/data.json", false)
	check("/data.json?x=1", true)
	if r.delay != 1500*time.Millisecond || len(r.sitemaps) != 1 {
		t.Fatalf("delay %v sitemaps %v", r.delay, r.sitemaps)
	}
	// A group for us wins over *.
	m := parseRobots("User-agent: *\nDisallow: /\n\nUser-agent: Mercury\nDisallow: /secret\n")
	u, _ := url.Parse("https://x.com/page")
	s, _ := url.Parse("https://x.com/secret/1")
	if !m.allowed(u) || m.allowed(s) {
		t.Fatal("the Mercury group should apply")
	}
}

func TestMainContentExtraction(t *testing.T) {
	page := `<!doctype html><html><head><title>Delivery | Shop</title><meta name="robots" content="index, follow"></head><body>
<header><a href="/">Logo</a><nav><a href="/a">Menu A</a> <a href="/b" rel="nofollow">B</a></nav></header>
<div class="cookie" hidden>We use cookies</div>
<main>
  <h1>Delivery</h1>
  <p>We deliver <b>in two</b> days.</p>
  <ul><li>Moscow</li><li>Kazan</li></ul>
  <ol><li>Order</li><li>Pay</li></ol>
  <table><tr><th>City</th><th>Days</th></tr><tr><td>Omsk</td><td>5</td></tr></table>
  <pre>line one
  line two</pre>
  <form><input name="q"><button>Search</button></form>
  <aside>Related posts</aside>
  <script>var x = 1;</script>
</main>
<footer>Copyright FOOTER</footer>
</body></html>`
	u, _ := url.Parse("https://shop.example/help/delivery")
	p := parseHTML(page, u)
	if p.title != "Delivery | Shop" {
		t.Fatalf("title %q", p.title)
	}
	for _, want := range []string{"# Delivery", "We deliver in two days.", "- Moscow", "- Kazan", "1. Order", "2. Pay",
		"| City | Days |", "| Omsk | 5 |", "```\nline one\n  line two\n```"} {
		if !strings.Contains(p.text, want) {
			t.Errorf("text misses %q:\n%s", want, p.text)
		}
	}
	for _, bad := range []string{"FOOTER", "Menu A", "cookies", "Related", "var x", "Search", "Logo"} {
		if strings.Contains(p.text, bad) {
			t.Errorf("text keeps %q:\n%s", bad, p.text)
		}
	}
	// Links come from the whole page, nofollow ones aside.
	var links []string
	for _, l := range p.links {
		links = append(links, l.String())
	}
	if strings.Join(links, " ") != "https://shop.example/ https://shop.example/a" {
		t.Fatalf("links %v", links)
	}

	// Without <main>, the longest <article> wins; title falls back to <h1>.
	p = parseHTML(`<body><article><p>short</p></article><article><h1>Long one</h1><p>much longer text here</p></article></body>`, u)
	if p.title != "Long one" || strings.Contains(p.text, "short") || !strings.Contains(p.text, "much longer") {
		t.Fatalf("article pick: %q %q", p.title, p.text)
	}
	p = parseHTML(`<head><meta name="robots" content="noindex,nofollow"></head><body>x</body>`, u)
	if !p.noindex || !p.nofollow {
		t.Fatal("robots meta ignored")
	}
}

func TestSitemapParse(t *testing.T) {
	idx, locs := parseSitemap([]byte(`<?xml version="1.0"?><sitemapindex xmlns="http://www.sitemaps.org/schemas/sitemap/0.9">
<sitemap><loc>https://x.com/a.xml</loc></sitemap></sitemapindex>`))
	if !idx || len(locs) != 1 {
		t.Fatalf("index: %v %v", idx, locs)
	}
	idx, locs = parseSitemap([]byte(`<urlset><url><loc> https://x.com/1 </loc></url><url><loc>https://x.com/2</loc></url></urlset>`))
	if idx || len(locs) != 2 || locs[0] != "https://x.com/1" {
		t.Fatalf("urlset: %v %v", idx, locs)
	}
}

func TestPacer(t *testing.T) {
	p := &pacer{interval: 40 * time.Millisecond}
	start := time.Now()
	for range 4 {
		if err := p.wait(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if el := time.Since(start); el < 120*time.Millisecond {
		t.Fatalf("4 requests took %v, want at least 3 intervals", el)
	}
}

func TestWebConfigValidation(t *testing.T) {
	c, err := parseWebConfig([]byte(`{"url":"example.com/docs"}`))
	if err != nil || c.URL != "https://example.com/docs" || c.MaxPages != 50 || c.MaxDepth != 2 || !c.SamePath || !c.UseSitemap {
		t.Fatalf("defaults: %+v %v", c, err)
	}
	c, err = parseWebConfig([]byte(`{"url":"https://x.com","max_depth":0,"same_path":false,"use_sitemap":false}`))
	if err != nil || c.MaxDepth != 0 || c.SamePath || c.UseSitemap {
		t.Fatalf("explicit zero values: %+v %v", c, err)
	}
	for _, bad := range []string{`{}`, `{"url":"ftp://x.com"}`, `{"url":"https://x.com","max_pages":0}`,
		`{"url":"https://x.com","max_pages":501}`, `{"url":"https://x.com","max_depth":6}`, `{"url":"https://u:p@x.com"}`} {
		if _, err := parseWebConfig([]byte(bad)); err == nil {
			t.Errorf("%s accepted", bad)
		}
	}
}

func TestNotionID(t *testing.T) {
	want := "0123abcd-ef01-2345-6789-abcdef012345"
	for _, in := range []string{"0123abcdef0123456789abcdef012345", want,
		"https://www.notion.so/team/Cafe-Menu-0123abcdef0123456789abcdef012345?pvs=4",
		"https://www.notion.so/0123abcdef0123456789abcdef012345#heading"} {
		if got, ok := notionID(in); !ok || got != want {
			t.Errorf("%s: %s %v", in, got, ok)
		}
	}
	if _, ok := notionID("https://www.notion.so/Just-a-title"); ok {
		t.Error("a link without an id was accepted")
	}
}
