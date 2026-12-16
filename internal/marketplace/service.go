package marketplace

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"embed"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"mercury/internal/blueprint"
	"mercury/internal/connector"
	"mercury/internal/store"
)

//go:embed builtin/index.json builtin/plugins/*.wasm
var builtinFS embed.FS

// Origins of an item.
const (
	OriginBuiltin  = "builtin"
	OriginRemote   = "remote"
	OriginOrbit    = "orbit"
	OriginInstance = "instance"
)

const (
	maxRemoteIndexes = 8
	remoteTTL        = time.Hour
	remoteFailTTL    = 2 * time.Minute
	fetchTimeout     = 60 * time.Second
	maxTemplateCache = 64
)

// Errors a caller maps to answers.
var (
	// ErrChecksum means a downloaded file is not the one the index promised.
	ErrChecksum = errors.New("the file does not match the sha256 of the index")
	// ErrTooLarge means a file is larger than the index or the limit allows.
	ErrTooLarge = errors.New("the file is too large")
	// ErrFetch means a file or an index could not be downloaded.
	ErrFetch = errors.New("the file could not be downloaded")
	// ErrOff means plugins or connectors are not available on this server.
	ErrOff = errors.New("connectors are not available on this server")
	// ErrNotInstallable is for entries that are installed another way (templates, bundles).
	ErrNotInstallable = errors.New("this entry is not installed as a connector")
	// ErrAlreadyInstalled means the orbit has this entry; update it instead.
	ErrAlreadyInstalled = errors.New("this entry is already installed in this orbit")
)

// Options build a Service.
type Options struct {
	DB         *store.DB
	Connectors *connector.Service
	// Client downloads remote indexes and files: the public egress client.
	Client *http.Client
	// Indexes are the addresses of the extra indexes an operator configured.
	Indexes []string
	// Templates returns the gallery templates that ship in the binary.
	Templates func() ([]*blueprint.Template, error)
	// OrbitTemplates returns the templates published for an orbit (its own and the server's).
	OrbitTemplates func(ctx context.Context, orbitID string) ([]*blueprint.Template, error)
	// ValidateTemplate runs the checks only the server can on a downloaded template.
	ValidateTemplate func(*blueprint.Template) error
	Log              *slog.Logger
	Now              func() time.Time
}

// Service is the catalog and what is installed from it.
type Service struct {
	o Options

	once       sync.Once
	builtin    []Item
	builtinErr error

	remotes []*remote

	tmu       sync.Mutex
	templates map[string]*blueprint.Template // by sha256 of the file
}

// New builds the service. Remote indexes beyond the first eight are ignored.
func New(o Options) *Service {
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Log == nil {
		o.Log = slog.Default()
	}
	s := &Service{o: o, templates: map[string]*blueprint.Template{}}
	for _, u := range o.Indexes {
		if u = strings.TrimSpace(u); u != "" && len(s.remotes) < maxRemoteIndexes {
			s.remotes = append(s.remotes, &remote{url: u})
		}
	}
	return s
}

// Item is an entry as one orbit sees it.
type Item struct {
	Entry
	// Origin is builtin, remote, orbit or instance (a template people published).
	Origin string `json:"origin"`
	// Index names the remote index the entry came from.
	Index string `json:"index,omitempty"`

	authorID string
	orbitID  string
}

// AuthorID is the account that published the item, when it was published here.
func (i Item) AuthorID() string { return i.authorID }

// SourceStatus is how one index fared.
type SourceStatus struct {
	Origin   string `json:"origin"`
	Name     string `json:"name"`
	Host     string `json:"host,omitempty"`
	Count    int    `json:"count"`
	Rejected int    `json:"rejected"`
	// Error is "unavailable" or "invalid" when the index could not be used.
	Error string `json:"error,omitempty"`
}

// Listing is the whole catalog of one orbit.
type Listing struct {
	Items   []Item
	Sources []SourceStatus
}

// ---- built-in index ----

func (s *Service) loadBuiltin() ([]Item, error) {
	s.once.Do(func() {
		data, err := builtinFS.ReadFile("builtin/index.json")
		if err != nil {
			s.builtinErr = err
			return
		}
		idx, rejected, err := ParseIndex(data, nil, true)
		if err != nil {
			s.builtinErr = err
			return
		}
		if len(rejected) > 0 {
			s.builtinErr = fmt.Errorf("built-in index: entry %s: %s", rejected[0].ID, rejected[0].Reason)
			return
		}
		for _, e := range idx.Entries {
			if e.Source.File != "" {
				b, err := builtinFS.ReadFile("builtin/" + e.Source.File)
				if err != nil {
					s.builtinErr = fmt.Errorf("built-in index: %s: %w", e.ID, err)
					return
				}
				if sum := sha256.Sum256(b); hex.EncodeToString(sum[:]) != e.Source.SHA256 {
					s.builtinErr = fmt.Errorf("built-in index: %s: %w", e.ID, ErrChecksum)
					return
				}
			}
			s.builtin = append(s.builtin, Item{Entry: e, Origin: OriginBuiltin})
		}
		// The gallery's templates are entries too: they are not written out twice.
		if s.o.Templates != nil {
			list, err := s.o.Templates()
			if err != nil {
				s.builtinErr = err
				return
			}
			taken := map[string]bool{}
			for _, it := range s.builtin {
				taken[it.ID] = true
			}
			for _, t := range list {
				if taken[t.ID] {
					s.builtinErr = fmt.Errorf("built-in index: id %s is used by a template and an entry", t.ID)
					return
				}
				s.builtin = append(s.builtin, Item{Entry: TemplateEntry(t, "Mercury", BuiltinTemplateVersion), Origin: OriginBuiltin})
			}
		}
		// A bundle may only list entries of the catalog it is in.
		ids := map[string]Item{}
		for _, it := range s.builtin {
			ids[it.ID] = it
		}
		for _, it := range s.builtin {
			for _, id := range it.Source.Items {
				if x, ok := ids[id]; !ok || x.Kind == KindBundle {
					s.builtinErr = fmt.Errorf("built-in index: bundle %s lists %s, which is not a plain entry", it.ID, id)
				}
			}
		}
	})
	return s.builtin, s.builtinErr
}

// BuiltinTemplateVersion is the version the gallery templates carry as entries.
const BuiltinTemplateVersion = "1.0.0"

// TemplateEntry describes a template as a catalog entry. The template's
// category is its first tag; its tags follow, in English where it has any.
func TemplateEntry(t *blueprint.Template, author, version string) Entry {
	tags := []string{t.Category}
	for _, g := range t.Tags {
		label := strings.ToLower(strings.TrimSpace(g.For("en")))
		if label == "" {
			label = strings.ToLower(strings.TrimSpace(g.For("ru")))
		}
		if label != "" && utf8Len(label) <= 40 {
			tags = append(tags, label)
		}
	}
	if len(tags) > 12 {
		tags = tags[:12]
	}
	return Entry{
		ID: t.ID, Kind: KindTemplate,
		Name:        Text{RU: t.Title.RU, EN: t.Title.EN}.both(),
		Description: Text{RU: t.Description.RU, EN: t.Description.EN}.both(),
		Author:      author, Version: version, Tags: dedupe(tags), Icon: t.Icon,
		Source: Source{Template: t.ID, Needs: t.Needs},
	}
}

func utf8Len(s string) int { return len([]rune(s)) }

// ---- the catalog of an orbit ----

// Catalog lists everything an orbit can install: the built-in entries, the
// entries of the extra indexes and the templates published here.
func (s *Service) Catalog(ctx context.Context, orbitID string) (*Listing, error) {
	builtin, err := s.loadBuiltin()
	if err != nil {
		return nil, err
	}
	out := &Listing{Sources: []SourceStatus{{Origin: OriginBuiltin, Name: "Mercury", Count: len(builtin)}}}
	taken := map[string]bool{}
	for _, it := range builtin {
		taken[it.ID] = true
		out.Items = append(out.Items, it)
	}
	for _, r := range s.remotes {
		res := r.get(ctx, s)
		st := SourceStatus{Origin: OriginRemote, Name: res.name, Host: res.host, Rejected: len(res.rejected), Error: res.errCode}
		for _, e := range res.entries {
			if taken[e.ID] {
				st.Rejected++
				continue
			}
			taken[e.ID] = true
			st.Count++
			out.Items = append(out.Items, Item{Entry: e, Origin: OriginRemote, Index: res.name})
		}
		out.Sources = append(out.Sources, st)
	}
	if s.o.OrbitTemplates != nil && orbitID != "" {
		list, err := s.o.OrbitTemplates(ctx, orbitID)
		if err != nil {
			return nil, err
		}
		st := map[string]*SourceStatus{}
		for _, t := range list {
			if taken[t.ID] {
				continue
			}
			taken[t.ID] = true
			origin := OriginOrbit
			if t.Scope == blueprint.ScopeInstance {
				origin = OriginInstance
			}
			author := "Mercury"
			if t.Author != nil && t.Author.Name != "" {
				author = t.Author.Name
			}
			it := Item{Entry: TemplateEntry(t, author, strconv.Itoa(max(t.Version, 1))), Origin: origin, authorID: t.AuthorID, orbitID: t.OrbitID}
			out.Items = append(out.Items, it)
			if st[origin] == nil {
				st[origin] = &SourceStatus{Origin: origin, Name: origin}
			}
			st[origin].Count++
		}
		for _, o := range []string{OriginOrbit, OriginInstance} {
			if st[o] != nil {
				out.Sources = append(out.Sources, *st[o])
			}
		}
	}
	return out, nil
}

// Find returns one item of the orbit's catalog, or nil.
func (s *Service) Find(ctx context.Context, orbitID, id string) (*Item, error) {
	l, err := s.Catalog(ctx, orbitID)
	if err != nil {
		return nil, err
	}
	for i := range l.Items {
		if l.Items[i].ID == id {
			return &l.Items[i], nil
		}
	}
	return nil, nil
}

// ---- remote indexes ----

type remote struct {
	url string

	mu      sync.Mutex
	fetched time.Time
	res     remoteResult
}

type remoteResult struct {
	name     string
	host     string
	entries  []Entry
	rejected []Rejected
	errCode  string
}

func (r *remote) get(ctx context.Context, s *Service) remoteResult {
	r.mu.Lock()
	defer r.mu.Unlock()
	ttl := remoteTTL
	if r.res.errCode != "" {
		ttl = remoteFailTTL
	}
	if !r.fetched.IsZero() && s.o.Now().Sub(r.fetched) < ttl {
		return r.res
	}
	res, err := s.fetchIndex(ctx, r.url)
	r.fetched = s.o.Now()
	if err != nil {
		s.o.Log.Warn("marketplace index failed", "index", hostOf(r.url), "err", err)
		// Keep what the last good fetch gave; say it is stale.
		prev := r.res
		prev.errCode = "unavailable"
		if errors.Is(err, ErrIndex) {
			prev.errCode = "invalid"
		}
		if prev.host == "" {
			prev.host, prev.name = hostOf(r.url), hostOf(r.url)
		}
		r.res = prev
		return r.res
	}
	r.res = res
	return r.res
}

func hostOf(raw string) string {
	if u, err := url.Parse(raw); err == nil {
		return u.Host
	}
	return ""
}

func (s *Service) fetchIndex(ctx context.Context, raw string) (remoteResult, error) {
	base, err := url.Parse(raw)
	if err != nil || (base.Scheme != "http" && base.Scheme != "https") || base.Host == "" || base.User != nil {
		return remoteResult{}, fmt.Errorf("%w: the address is not an http(s) URL", ErrIndex)
	}
	data, err := s.download(ctx, raw, MaxIndexBytes)
	if err != nil {
		return remoteResult{}, err
	}
	idx, rejected, err := ParseIndex(data, base, false)
	if err != nil {
		return remoteResult{}, err
	}
	name := idx.Name
	if name == "" {
		name = base.Host
	}
	return remoteResult{name: name, host: base.Host, entries: idx.Entries, rejected: rejected}, nil
}

// download fetches a file through the egress client, at most limit bytes.
func (s *Service) download(ctx context.Context, raw string, limit int64) ([]byte, error) {
	if s.o.Client == nil {
		return nil, fmt.Errorf("%w: no network client", ErrFetch)
	}
	ctx, cancel := context.WithTimeout(ctx, fetchTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, raw, nil)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrFetch, err)
	}
	req.Header.Set("User-Agent", "Mercury-marketplace")
	resp, err := s.o.Client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrFetch, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%w: status %d", ErrFetch, resp.StatusCode)
	}
	if resp.ContentLength > limit {
		return nil, ErrTooLarge
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrFetch, err)
	}
	if int64(len(data)) > limit {
		return nil, ErrTooLarge
	}
	return data, nil
}

// Artifact returns the file of a plugin or template entry, checked against
// the sha256 of the index. Nothing is returned, and nothing is stored, when
// the checksum does not match.
func (s *Service) Artifact(ctx context.Context, e Entry) ([]byte, error) {
	var data []byte
	var err error
	switch {
	case e.Source.File != "":
		data, err = builtinFS.ReadFile("builtin/" + e.Source.File)
	case e.Source.URL != "":
		limit := int64(MaxPluginBytes)
		if e.Kind == KindTemplate {
			limit = blueprint.MaxTemplateBytes
		}
		if e.Source.Size > 0 && e.Source.Size < limit {
			limit = e.Source.Size
		}
		data, err = s.download(ctx, e.Source.URL, limit)
	default:
		return nil, ErrNotInstallable
	}
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(data)
	if subtle.ConstantTimeCompare([]byte(hex.EncodeToString(sum[:])), []byte(e.Source.SHA256)) != 1 {
		return nil, ErrChecksum
	}
	return data, nil
}

// RemoteTemplate finds a template that an extra index offers: it downloads the
// file, checks its sha256 and the template itself. Nil when there is none.
func (s *Service) RemoteTemplate(ctx context.Context, id string) (*blueprint.Template, error) {
	for _, r := range s.remotes {
		for _, e := range r.get(ctx, s).entries {
			if e.ID != id || e.Kind != KindTemplate || e.Source.URL == "" {
				continue
			}
			if builtin, _ := s.loadBuiltin(); isTaken(builtin, id) {
				return nil, nil
			}
			s.tmu.Lock()
			t := s.templates[e.Source.SHA256]
			s.tmu.Unlock()
			if t != nil {
				return t, nil
			}
			data, err := s.Artifact(ctx, e)
			if err != nil {
				return nil, err
			}
			t, err = blueprint.ParseTemplate(data, "remote")
			if err != nil {
				return nil, err
			}
			if t.ID != e.ID {
				return nil, fmt.Errorf("%w: the template inside is %q, the index says %q", blueprint.ErrTemplate, t.ID, e.ID)
			}
			if s.o.ValidateTemplate != nil {
				if err := s.o.ValidateTemplate(t); err != nil {
					return nil, fmt.Errorf("%w: %v", blueprint.ErrTemplate, err)
				}
			}
			s.tmu.Lock()
			if len(s.templates) >= maxTemplateCache {
				s.templates = map[string]*blueprint.Template{}
			}
			s.templates[e.Source.SHA256] = t
			s.tmu.Unlock()
			return t, nil
		}
	}
	return nil, nil
}

func isTaken(list []Item, id string) bool {
	for _, it := range list {
		if it.ID == id {
			return true
		}
	}
	return false
}

// ---- installed state ----

// Install is what an orbit has installed from the catalog.
type Install struct {
	EntryID     string    `json:"entry_id"`
	Kind        string    `json:"kind"`
	Version     string    `json:"version"`
	RefKind     string    `json:"ref_kind"` // connector, app or bundle
	RefID       string    `json:"ref_id,omitempty"`
	RefName     string    `json:"ref_name,omitempty"`
	InstalledBy string    `json:"-"`
	InstalledAt time.Time `json:"installed_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

// Installs returns the orbit's installs. A connector that was deleted since
// is not listed: the entry is installable again.
func (s *Service) Installs(ctx context.Context, orbitID string) (map[string]Install, error) {
	rows, err := s.o.DB.R.QueryContext(ctx, `SELECT i.entry_id, i.kind, i.version, i.ref_kind, i.ref_id, i.ref_name, i.installed_by, i.installed_at, i.updated_at
		FROM marketplace_installs i LEFT JOIN connectors c ON c.id = i.ref_id AND c.orbit_id = i.orbit_id
		WHERE i.orbit_id = ? AND (i.ref_kind <> 'connector' OR c.id IS NOT NULL)`, orbitID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]Install{}
	for rows.Next() {
		var in Install
		var a, u int64
		if err := rows.Scan(&in.EntryID, &in.Kind, &in.Version, &in.RefKind, &in.RefID, &in.RefName, &in.InstalledBy, &a, &u); err != nil {
			return nil, err
		}
		in.InstalledAt, in.UpdatedAt = time.UnixMilli(a), time.UnixMilli(u)
		out[in.EntryID] = in
	}
	return out, rows.Err()
}

// Installed returns one install, if the orbit has it.
func (s *Service) Installed(ctx context.Context, orbitID, entryID string) (*Install, error) {
	all, err := s.Installs(ctx, orbitID)
	if err != nil {
		return nil, err
	}
	if in, ok := all[entryID]; ok {
		return &in, nil
	}
	return nil, nil
}

// Record notes that an entry was installed (or updated) in an orbit.
func (s *Service) Record(ctx context.Context, orbitID, actor string, in Install) error {
	now := s.o.Now().UnixMilli()
	_, err := s.o.DB.W.ExecContext(ctx, `INSERT INTO marketplace_installs(orbit_id, entry_id, kind, version, ref_kind, ref_id, ref_name, installed_by, installed_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(orbit_id, entry_id) DO UPDATE SET kind = excluded.kind, version = excluded.version, ref_kind = excluded.ref_kind,
		ref_id = excluded.ref_id, ref_name = excluded.ref_name, updated_at = excluded.updated_at`,
		orbitID, in.EntryID, in.Kind, in.Version, in.RefKind, in.RefID, in.RefName, actor, now, now)
	return err
}

// RecordTemplateUse notes that an app was made from a template that the
// catalog lists. A template the catalog does not list is ignored.
func (s *Service) RecordTemplateUse(ctx context.Context, orbitID, actor, templateID, appID, appName string) {
	it, err := s.Find(ctx, orbitID, templateID)
	if err != nil || it == nil {
		return
	}
	if err := s.Record(ctx, orbitID, actor, Install{EntryID: it.ID, Kind: KindTemplate, Version: it.Version, RefKind: "app", RefID: appID, RefName: appName}); err != nil {
		s.o.Log.Warn("marketplace: install not recorded", "entry", it.ID, "err", err)
	}
}

// ---- searching ----

// Filter narrows a listing.
type Filter struct {
	Kind string // one kind, or "" for all; "plugins" is every kind but template
	Tag  string
	Text string
}

// Match reports whether an item passes the filter.
func (f Filter) Match(it Item) bool {
	switch f.Kind {
	case "":
	case "plugins":
		if it.Kind == KindTemplate {
			return false
		}
	default:
		if it.Kind != f.Kind {
			return false
		}
	}
	if f.Tag != "" {
		found := false
		for _, t := range it.Tags {
			found = found || t == strings.ToLower(f.Tag)
		}
		if !found {
			return false
		}
	}
	if q := strings.ToLower(strings.TrimSpace(f.Text)); q != "" {
		hay := strings.ToLower(strings.Join([]string{it.Name.RU, it.Name.EN, it.Description.RU, it.Description.EN, it.Author, it.ID, it.Kind, strings.Join(it.Tags, " ")}, " "))
		for _, w := range strings.Fields(q) {
			if !strings.Contains(hay, w) {
				return false
			}
		}
	}
	return true
}

// TagCount is a tag and how many items carry it.
type TagCount struct {
	Tag   string `json:"tag"`
	Count int    `json:"count"`
}

// Tags counts the tags of items, most used first.
func Tags(items []Item) []TagCount {
	n := map[string]int{}
	for _, it := range items {
		for _, t := range it.Tags {
			n[t]++
		}
	}
	out := make([]TagCount, 0, len(n))
	for t, c := range n {
		out = append(out, TagCount{t, c})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Count != out[j].Count {
			return out[i].Count > out[j].Count
		}
		return out[i].Tag < out[j].Tag
	})
	return out
}

// ---- versions ----

// Newer reports whether version a is later than b. Versions are compared part
// by part (1.10.0 is later than 1.9.0); a part that is not a number is
// compared as text, and a leading "v" is ignored.
func Newer(a, b string) bool { return compareVersions(a, b) > 0 }

func compareVersions(a, b string) int {
	split := func(v string) []string {
		v = strings.TrimPrefix(strings.ToLower(strings.TrimSpace(v)), "v")
		return strings.FieldsFunc(v, func(r rune) bool { return r == '.' || r == '-' || r == '+' || r == '_' })
	}
	pa, pb := split(a), split(b)
	for i := 0; i < len(pa) || i < len(pb); i++ {
		var x, y string
		if i < len(pa) {
			x = pa[i]
		}
		if i < len(pb) {
			y = pb[i]
		}
		nx, ex := strconv.Atoi(x)
		ny, ey := strconv.Atoi(y)
		if x == "" {
			nx, ex = 0, nil
		}
		if y == "" {
			ny, ey = 0, nil
		}
		switch {
		case ex == nil && ey == nil:
			if nx != ny {
				return cmp(nx, ny)
			}
		case x != y:
			if x == "" { // 1.0 against 1.0-beta: the longer one is a pre-release
				return 1
			}
			if y == "" {
				return -1
			}
			return strings.Compare(x, y)
		}
	}
	return 0
}

func cmp(a, b int) int {
	if a < b {
		return -1
	}
	return 1
}
