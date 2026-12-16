package marketplace

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"mercury/internal/blueprint"
)

func sum(b []byte) string { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }

func TestBuiltinIndexIsValid(t *testing.T) {
	s := New(Options{Templates: blueprint.Builtin})
	items, err := s.loadBuiltin()
	if err != nil {
		t.Fatal(err)
	}
	kinds := map[string]int{}
	for _, it := range items {
		kinds[it.Kind]++
		if it.Origin != OriginBuiltin {
			t.Errorf("%s: origin %s", it.ID, it.Origin)
		}
	}
	if kinds[KindPlugin] < 2 || kinds[KindTemplate] != 12 || kinds[KindBundle] < 1 {
		t.Fatalf("built-in kinds: %v", kinds)
	}
	// Every embedded file is read and matches its sha256.
	for _, it := range items {
		if it.Kind != KindPlugin {
			continue
		}
		if _, err := s.Artifact(context.Background(), it.Entry); err != nil {
			t.Errorf("%s: %v", it.ID, err)
		}
	}
}

func TestParseIndexRejectsWholeIndex(t *testing.T) {
	for name, in := range map[string]string{
		"not json":      `{`,
		"wrong version": `{"version": 2, "entries": []}`,
		"no version":    `{"entries": []}`,
	} {
		if _, _, err := ParseIndex([]byte(in), nil, false); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if _, _, err := ParseIndex([]byte(`{"version":1,"entries":[`+strings.Repeat(`{},`, MaxEntries+1)+`{}]}`), nil, false); err == nil {
		t.Error("too many entries accepted")
	}
}

func TestParseIndexEntries(t *testing.T) {
	sha := strings.Repeat("a", 64)
	base, _ := url.Parse("https://cat.example.com/market/index.json")
	good := `{"version":1,"name":"Acme","entries":[
	 {"id":"p1","kind":"plugin","name":"Plug","description":{"ru":"Описание","en":"Desc"},"author":"Acme","version":"1.2.0","tags":["Text"," text ","ОК"],
	  "source":{"url":"p1.wasm","sha256":"` + sha + `","size":10}},
	 {"id":"m1","kind":"mcp","name":"M","description":"d","author":"a","version":"1","source":{"url":"https://mcp.example.com/mcp","auth":"bearer"}},
	 {"id":"m2","kind":"mcp","name":"M2","description":"d","author":"a","version":"1","source":{"transport":"stdio","command":"npx","args":["-y","pkg"],"env":["TOKEN"]}},
	 {"id":"o1","kind":"openapi","name":"O","description":"d","author":"a","version":"1","source":{"spec_url":"/specs/o1.json","auth":"header","auth_name":"X-Key"}},
	 {"id":"t1","kind":"template","name":"T","description":"d","author":"a","version":"3","source":{"url":"t1.yaml","sha256":"` + sha + `"}},
	 {"id":"b1","kind":"bundle","name":"B","description":"d","author":"a","version":"1","source":{"items":["p1","t1","p1"]}}
	]}`
	idx, rej, err := ParseIndex([]byte(good), base, false)
	if err != nil || len(rej) != 0 || len(idx.Entries) != 6 {
		t.Fatalf("good index: %v %v %d", err, rej, len(idx.Entries))
	}
	p := idx.Entries[0]
	if p.Source.URL != "https://cat.example.com/market/p1.wasm" || p.Name.EN != "Plug" || p.Name.RU != "Plug" {
		t.Errorf("plugin entry: %+v", p)
	}
	if strings.Join(p.Tags, ",") != "text,ок" {
		t.Errorf("tags: %v", p.Tags)
	}
	if idx.Entries[3].Source.SpecURL != "https://cat.example.com/specs/o1.json" {
		t.Errorf("spec url: %s", idx.Entries[3].Source.SpecURL)
	}
	if len(idx.Entries[5].Source.Items) != 2 {
		t.Errorf("bundle items not deduplicated: %v", idx.Entries[5].Source.Items)
	}

	bad := map[string]string{
		"bad id":           `{"id":"Bad_ID","kind":"mcp","name":"x","description":"d","author":"a","version":"1","source":{"url":"https://x.example.com"}}`,
		"unknown kind":     `{"id":"k","kind":"widget","name":"x","description":"d","author":"a","version":"1","source":{}}`,
		"no description":   `{"id":"k","kind":"mcp","name":"x","author":"a","version":"1","source":{"url":"https://x.example.com"}}`,
		"no author":        `{"id":"k","kind":"mcp","name":"x","description":"d","version":"1","source":{"url":"https://x.example.com"}}`,
		"no version":       `{"id":"k","kind":"mcp","name":"x","description":"d","author":"a","source":{"url":"https://x.example.com"}}`,
		"plugin no sha":    `{"id":"k","kind":"plugin","name":"x","description":"d","author":"a","version":"1","source":{"url":"https://x.example.com/a.wasm"}}`,
		"plugin bad sha":   `{"id":"k","kind":"plugin","name":"x","description":"d","author":"a","version":"1","source":{"url":"https://x.example.com/a.wasm","sha256":"zz"}}`,
		"plugin file":      `{"id":"k","kind":"plugin","name":"x","description":"d","author":"a","version":"1","source":{"file":"plugins/a.wasm","sha256":"` + sha + `"}}`,
		"plugin too big":   `{"id":"k","kind":"plugin","name":"x","description":"d","author":"a","version":"1","source":{"url":"https://x.example.com/a.wasm","sha256":"` + sha + `","size":99999999}}`,
		"ftp url":          `{"id":"k","kind":"mcp","name":"x","description":"d","author":"a","version":"1","source":{"url":"ftp://x.example.com"}}`,
		"url with login":   `{"id":"k","kind":"mcp","name":"x","description":"d","author":"a","version":"1","source":{"url":"https://u:p@x.example.com"}}`,
		"template ref":     `{"id":"k","kind":"template","name":"x","description":"d","author":"a","version":"1","source":{"template":"support-kb"}}`,
		"template no sha":  `{"id":"k","kind":"template","name":"x","description":"d","author":"a","version":"1","source":{"url":"k.yaml"}}`,
		"header no name":   `{"id":"k","kind":"openapi","name":"x","description":"d","author":"a","version":"1","source":{"spec_url":"https://x.example.com/s.json","auth":"header"}}`,
		"bad auth":         `{"id":"k","kind":"mcp","name":"x","description":"d","author":"a","version":"1","source":{"url":"https://x.example.com","auth":"magic"}}`,
		"stdio with space": `{"id":"k","kind":"mcp","name":"x","description":"d","author":"a","version":"1","source":{"transport":"stdio","command":"npx -y"}}`,
		"empty bundle":     `{"id":"k","kind":"bundle","name":"x","description":"d","author":"a","version":"1","source":{"items":[]}}`,
		"long icon":        `{"id":"k","kind":"mcp","name":"x","description":"d","author":"a","version":"1","icon":"123456789","source":{"url":"https://x.example.com"}}`,
	}
	for name, e := range bad {
		idx, rej, err := ParseIndex([]byte(`{"version":1,"entries":[`+e+`]}`), base, false)
		if err != nil || len(idx.Entries) != 0 || len(rej) != 1 {
			t.Errorf("%s: accepted (%v, %d entries, %v)", name, err, len(idx.Entries), rej)
		}
	}
	// A bad entry does not hide the good ones next to it; a repeated id is dropped.
	idx, rej, _ = ParseIndex([]byte(`{"version":1,"entries":[`+bad["bad id"]+`,`+
		`{"id":"ok","kind":"mcp","name":"x","description":"d","author":"a","version":"1","source":{"url":"https://x.example.com"}},`+
		`{"id":"ok","kind":"mcp","name":"y","description":"d","author":"a","version":"1","source":{"url":"https://x.example.com"}}]}`), base, false)
	if len(idx.Entries) != 1 || len(rej) != 2 {
		t.Errorf("mixed index: %d entries, %v", len(idx.Entries), rej)
	}
	// The built-in index may name embedded files.
	if _, rej, _ := ParseIndex([]byte(`{"version":1,"entries":[`+bad["plugin file"]+`]}`), nil, true); len(rej) != 0 {
		t.Errorf("builtin file source rejected: %v", rej)
	}
}

func TestNewer(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want bool
	}{
		{"1.10.0", "1.9.0", true}, {"1.9.0", "1.10.0", false}, {"1.0.0", "1.0.0", false}, {"v2", "1.9", true},
		{"1.0.1", "1.0", true}, {"1.0", "1.0.0", false}, {"2", "10", false}, {"1.0.0", "1.0.0-beta", true}, {"1.0.0-beta", "1.0.0", false},
	} {
		if got := Newer(c.a, c.b); got != c.want {
			t.Errorf("Newer(%q, %q) = %v", c.a, c.b, got)
		}
	}
}

func TestFilter(t *testing.T) {
	items := []Item{
		{Entry: Entry{ID: "a", Kind: KindPlugin, Name: Text{RU: "Погода", EN: "Weather"}, Description: Text{RU: "x", EN: "x"}, Author: "Acme", Tags: []string{"weather", "api"}}},
		{Entry: Entry{ID: "b", Kind: KindTemplate, Name: Text{RU: "Бот", EN: "Bot"}, Description: Text{RU: "y", EN: "y"}, Author: "Bob", Tags: []string{"support"}}},
		{Entry: Entry{ID: "c", Kind: KindMCP, Name: Text{RU: "Почта", EN: "Mail"}, Description: Text{RU: "z", EN: "z"}, Author: "Bob", Tags: []string{"api"}}},
	}
	count := func(f Filter) int {
		n := 0
		for _, it := range items {
			if f.Match(it) {
				n++
			}
		}
		return n
	}
	for f, want := range map[Filter]int{
		{}: 3, {Kind: KindPlugin}: 1, {Kind: "plugins"}: 2, {Kind: KindTemplate}: 1, {Tag: "API"}: 2, {Text: "погода"}: 1, {Text: "bob"}: 2, {Text: "bob api"}: 1, {Text: "nothing"}: 0,
	} {
		if got := count(f); got != want {
			t.Errorf("%+v: %d, want %d", f, got, want)
		}
	}
	if tags := Tags(items); tags[0].Tag != "api" || tags[0].Count != 2 {
		t.Errorf("tags: %v", tags)
	}
}

// A remote index: entries are fetched, relative addresses resolved, and a
// file whose sha256 does not match is refused.
func TestRemoteIndexAndChecksum(t *testing.T) {
	wasm := append([]byte("\x00asm\x01\x00\x00\x00"), []byte("pretend module")...)
	var hits atomic.Int32
	mux := http.NewServeMux()
	var srv *httptest.Server
	mux.HandleFunc("/index.json", func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Write([]byte(`{"version":1,"name":"Acme market","entries":[
		 {"id":"good","kind":"plugin","name":"Good","description":"d","author":"Acme","version":"1.0.0","source":{"url":"good.wasm","sha256":"` + sum(wasm) + `","size":` + itoa(len(wasm)) + `}},
		 {"id":"tampered","kind":"plugin","name":"Tampered","description":"d","author":"Acme","version":"1.0.0","source":{"url":"tampered.wasm","sha256":"` + sum(wasm) + `"}},
		 {"id":"big","kind":"plugin","name":"Big","description":"d","author":"Acme","version":"1.0.0","source":{"url":"big.wasm","sha256":"` + sum(wasm) + `","size":10}},
		 {"id":"support-kb","kind":"mcp","name":"Clash","description":"d","author":"Acme","version":"1","source":{"url":"https://x.example.com"}},
		 {"id":"broken","kind":"nope"}
		]}`))
	})
	mux.HandleFunc("/good.wasm", func(w http.ResponseWriter, r *http.Request) { w.Write(wasm) })
	mux.HandleFunc("/tampered.wasm", func(w http.ResponseWriter, r *http.Request) { w.Write(append(append([]byte{}, wasm...), '!')) })
	mux.HandleFunc("/big.wasm", func(w http.ResponseWriter, r *http.Request) { w.Write(wasm) })
	srv = httptest.NewServer(mux)
	defer srv.Close()

	s := New(Options{Client: srv.Client(), Indexes: []string{srv.URL + "/index.json"}, Templates: blueprint.Builtin})
	ctx := context.Background()
	l, err := s.Catalog(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	var good, tampered, big *Item
	for i := range l.Items {
		switch l.Items[i].ID {
		case "good":
			good = &l.Items[i]
		case "tampered":
			tampered = &l.Items[i]
		case "big":
			big = &l.Items[i]
		case "support-kb":
			if l.Items[i].Origin != OriginBuiltin {
				t.Error("a remote entry replaced a built-in one")
			}
		}
	}
	if good == nil || tampered == nil || big == nil {
		t.Fatalf("remote entries missing: %+v", l.Sources)
	}
	if good.Origin != OriginRemote || good.Index != "Acme market" {
		t.Errorf("origin: %s %s", good.Origin, good.Index)
	}
	rs := l.Sources[1]
	if rs.Count != 3 || rs.Rejected != 2 || rs.Error != "" {
		t.Errorf("source status: %+v", rs)
	}
	if b, err := s.Artifact(ctx, good.Entry); err != nil || string(b) != string(wasm) {
		t.Errorf("good artifact: %v", err)
	}
	if b, err := s.Artifact(ctx, tampered.Entry); err != ErrChecksum || b != nil {
		t.Errorf("tampered artifact: %v", err)
	}
	if _, err := s.Artifact(ctx, big.Entry); err != ErrTooLarge {
		t.Errorf("declared size ignored: %v", err)
	}
	// The index is cached.
	s.Catalog(ctx, "")
	if hits.Load() != 1 {
		t.Errorf("index fetched %d times", hits.Load())
	}
}

func TestRemoteIndexFailure(t *testing.T) {
	for name, body := range map[string]string{"invalid": `{"version": 9}`, "unavailable": ""} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if body == "" {
				http.Error(w, "boom", 500)
				return
			}
			w.Write([]byte(body))
		}))
		s := New(Options{Client: srv.Client(), Indexes: []string{srv.URL + "/i.json"}, Templates: blueprint.Builtin})
		l, err := s.Catalog(context.Background(), "")
		srv.Close()
		if err != nil {
			t.Fatal(err)
		}
		if len(l.Sources) != 2 || l.Sources[1].Error != name || l.Sources[1].Count != 0 {
			t.Errorf("%s: %+v", name, l.Sources)
		}
		if len(l.Items) == 0 {
			t.Errorf("%s: the built-in entries are gone", name)
		}
	}
	// A size limit stops a huge index.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"version":1,"entries":[],"pad":"` + strings.Repeat("x", MaxIndexBytes) + `"}`))
	}))
	defer srv.Close()
	s := New(Options{Client: srv.Client(), Indexes: []string{srv.URL}, Templates: blueprint.Builtin})
	if l, _ := s.Catalog(context.Background(), ""); l.Sources[1].Error == "" {
		t.Error("an index larger than 1 MB was read")
	}
}

func itoa(n int) string { return strconv.Itoa(n) }
