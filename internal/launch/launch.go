// Package launch is Launchpad and Insights: how published apps look and
// behave outside the console (site settings, access, feedback, ready-made
// answers) and what happened in them (usage charts, logs, export, retention).
//
// It reads the tables of assistants and flows directly and never imports
// their packages, so both can call into it.
package launch

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"mercury/internal/identity"
	"mercury/internal/store"
)

// Roles answers "what is this account's role in this orbit".
type Roles interface {
	Role(ctx context.Context, orbitID, accountID string) (string, error)
}

var rank = map[string]int{identity.RoleViewer: 1, identity.RoleEditor: 2, identity.RoleAdmin: 3, identity.RoleOwner: 4}

// App kinds.
const (
	KindAssistant = "assistant"
	KindFlow      = "flow"
	KindChatFlow  = "chat_flow"
)

// ErrMembersOnly means the page is open to orbit members only.
var ErrMembersOnly = errors.New("this page is for orbit members only")

// Service keeps site settings, feedback, annotations and usage reports.
type Service struct {
	db    *store.DB
	roles Roles
	log   *slog.Logger
	now   func() time.Time

	mu    sync.Mutex
	cache map[string]*annotationSet // app id -> loaded annotations
	gens  map[string]uint64         // app id -> bumped by forget, so a load racing an edit is not stored

	afterLoad func() // test hook: runs between the database read and the cache store
}

// New creates the service.
func New(db *store.DB, roles Roles, log *slog.Logger) *Service {
	if log == nil {
		log = slog.Default()
	}
	return &Service{db: db, roles: roles, log: log, now: time.Now, cache: map[string]*annotationSet{}, gens: map[string]uint64{}}
}

func newID() string { return uuid.Must(uuid.NewV7()).String() }

func (s *Service) require(ctx context.Context, orbitID, actor, min string) error {
	role, err := s.roles.Role(ctx, orbitID, actor)
	if err != nil {
		return err
	}
	if rank[role] < rank[min] {
		return identity.ErrForbidden
	}
	return nil
}

// RequireEditor fails with ErrForbidden unless the actor may edit the orbit.
func (s *Service) RequireEditor(ctx context.Context, orbitID, actor string) error {
	return s.require(ctx, orbitID, actor, identity.RoleEditor)
}

func validation(field, reason, msg string) error {
	return &identity.ValidationError{Field: field, Reason: reason, Message: msg}
}

func notFound(err error) error {
	if errors.Is(err, sql.ErrNoRows) {
		return identity.ErrNotFound
	}
	return err
}

// cleanText trims v and checks its length in characters.
func cleanText(field, v string, min, max int) (string, error) {
	v = strings.TrimSpace(v)
	n := utf8.RuneCountInString(v)
	if n < min {
		return "", validation(field, "required", "required")
	}
	if n > max {
		return "", validation(field, "too_long", "too long")
	}
	return v, nil
}

// App is an assistant or a flow as Launchpad sees it.
type App struct {
	ID      string `json:"id"`
	OrbitID string `json:"orbit_id"`
	Kind    string `json:"kind"`
	Name    string `json:"name"`
}

const appQuery = `SELECT id, orbit_id, 'assistant', name FROM assistants WHERE %s
	UNION ALL SELECT id, orbit_id, CASE kind WHEN 'chat' THEN 'chat_flow' ELSE 'flow' END, name FROM flows WHERE %s`

func (s *Service) app(ctx context.Context, orbitID, appID string) (*App, error) {
	var a App
	err := s.db.R.QueryRowContext(ctx, strings.ReplaceAll(appQuery, "%s", "id = ? AND orbit_id = ?"), appID, orbitID, appID, orbitID).
		Scan(&a.ID, &a.OrbitID, &a.Kind, &a.Name)
	if err != nil {
		return nil, notFound(err)
	}
	return &a, nil
}

// Accents are the colour themes an app page can use.
var Accents = []string{"mercury", "ocean", "forest", "amber", "rose", "violet", "graphite"}

// Site is how an app's page looks and behaves.
type Site struct {
	// Title replaces the app name on the page; empty keeps the name.
	Title       string `json:"title"`
	Description string `json:"description"`
	// Icon is one emoji shown in the header and on the widget button.
	Icon   string `json:"icon"`
	Accent string `json:"accent"`
	// Starters are questions offered before the first message.
	Starters []string `json:"starters"`
	// Access: "link" lets anyone with the link in; "members" asks for an
	// account in the orbit.
	Access string `json:"access"`
	// Interface of an assistant: "chat", or "writer" (a form and one answer).
	Interface string `json:"interface"`
	Feedback  bool   `json:"feedback"`
	// FollowUps suggests three next questions after each answer (one more,
	// short model call).
	FollowUps bool `json:"follow_ups"`
	// ReadAloud adds a button that reads answers aloud in the browser.
	ReadAloud bool `json:"read_aloud"`
	// Branding shows "Powered by Mercury" under the page.
	Branding    bool        `json:"branding"`
	Annotations Annotations `json:"annotations"`
	// Voice sets the models that read answers aloud and turn speech into text.
	Voice Voice `json:"voice"`
	// WidgetPosition is the corner of the website widget: "right" or "left".
	WidgetPosition string `json:"widget_position"`
	// EmbedOrigins are the sites (scheme://host[:port]) whose widget may call
	// the public chat API from the browser. Empty means any site.
	EmbedOrigins []string `json:"embed_origins"`
}

// Voice holds an app's speech models. A nil model is off: the page then uses
// the browser's own voice for reading aloud and has no microphone button.
type Voice struct {
	TTS *AudioModel `json:"tts"`
	STT *AudioModel `json:"stt"`
}

// AudioModel is one speech model on one connected provider.
type AudioModel struct {
	CredentialID string `json:"credential_id"`
	Model        string `json:"model"`
	// Voice and Format are for speech only: a voice name and mp3 or opus.
	Voice  string `json:"voice,omitempty"`
	Format string `json:"format,omitempty"`
}

// SpeechFormats are the audio formats read-aloud can use.
var SpeechFormats = []string{"mp3", "opus"}

// Public is the site as a visitor may see it: no provider keys or models, no
// list of allowed origins.
func (x Site) Public() Site {
	x.Voice, x.EmbedOrigins = Voice{}, []string{}
	return x
}

// Annotations turns ready answers on for an app.
type Annotations struct {
	Enabled bool `json:"enabled"`
	// Threshold is how similar a question must be, from 0.5 to 1.
	Threshold float64 `json:"threshold"`
}

// DefaultSite is what an app page looks like before anyone changes it.
func DefaultSite() Site {
	return Site{Accent: "mercury", Access: "link", Interface: "chat", Feedback: true, Branding: true, Starters: []string{},
		Annotations: Annotations{Threshold: 0.9}, WidgetPosition: "right", EmbedOrigins: []string{}}
}

func (x *Site) clean() error {
	var err error
	if x.Title, err = cleanText("title", x.Title, 0, 80); err != nil {
		return err
	}
	if x.Description, err = cleanText("description", x.Description, 0, 500); err != nil {
		return err
	}
	x.Icon = strings.TrimSpace(x.Icon)
	if utf8.RuneCountInString(x.Icon) > 8 || strings.ContainsAny(x.Icon, "<>\"'&") {
		return validation("icon", "invalid", "one emoji")
	}
	if x.Accent == "" {
		x.Accent = "mercury"
	}
	ok := false
	for _, a := range Accents {
		ok = ok || a == x.Accent
	}
	if !ok {
		return validation("accent", "invalid", "unknown colour")
	}
	if len(x.Starters) > 4 {
		return validation("starters", "too_many", "at most 4 questions")
	}
	starters := []string{}
	for _, q := range x.Starters {
		q, err := cleanText("starters", q, 0, 200)
		if err != nil {
			return err
		}
		if q != "" {
			starters = append(starters, q)
		}
	}
	x.Starters = starters
	switch x.Access {
	case "":
		x.Access = "link"
	case "link", "members":
	default:
		return validation("access", "invalid", "link or members")
	}
	switch x.Interface {
	case "":
		x.Interface = "chat"
	case "chat", "writer":
	default:
		return validation("interface", "invalid", "chat or writer")
	}
	switch x.WidgetPosition {
	case "":
		x.WidgetPosition = "right"
	case "right", "left":
	default:
		return validation("widget_position", "invalid", "right or left")
	}
	if x.EmbedOrigins, err = cleanOrigins(x.EmbedOrigins); err != nil {
		return err
	}
	if x.Voice.TTS, err = cleanAudio("voice.tts", x.Voice.TTS, true); err != nil {
		return err
	}
	if x.Voice.STT, err = cleanAudio("voice.stt", x.Voice.STT, false); err != nil {
		return err
	}
	if x.Annotations.Threshold == 0 {
		x.Annotations.Threshold = 0.9
	}
	if x.Annotations.Threshold < 0.5 || x.Annotations.Threshold > 1 {
		return validation("annotations.threshold", "range", "from 0.5 to 1")
	}
	return nil
}

// cleanOrigins keeps scheme://host[:port] of each site, without duplicates.
func cleanOrigins(in []string) ([]string, error) {
	out := []string{}
	if len(in) > 20 {
		return nil, validation("embed_origins", "too_many", "at most 20 sites")
	}
	for _, o := range in {
		o = strings.TrimSpace(o)
		if o == "" {
			continue
		}
		u, err := url.Parse(o)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.User != nil {
			return nil, validation("embed_origins", "invalid", "use addresses like https://example.com")
		}
		n := u.Scheme + "://" + strings.ToLower(u.Host)
		if !slices.Contains(out, n) {
			out = append(out, n)
		}
	}
	return out, nil
}

// cleanAudio checks one speech model; an empty model switches the feature off.
func cleanAudio(field string, a *AudioModel, speech bool) (*AudioModel, error) {
	if a == nil {
		return nil, nil
	}
	var err error
	a.CredentialID = strings.TrimSpace(a.CredentialID)
	if a.Model, err = cleanText(field+".model", a.Model, 0, 200); err != nil {
		return nil, err
	}
	if a.Model == "" && a.CredentialID == "" {
		return nil, nil
	}
	if a.Model == "" || a.CredentialID == "" {
		return nil, validation(field, "required", "choose a provider and a model")
	}
	if !speech {
		a.Voice, a.Format = "", ""
		return a, nil
	}
	if a.Voice, err = cleanText(field+".voice", a.Voice, 0, 64); err != nil {
		return nil, err
	}
	if a.Voice == "" {
		a.Voice = "alloy"
	}
	if a.Format == "" {
		a.Format = "mp3"
	}
	if !slices.Contains(SpeechFormats, a.Format) {
		return nil, validation(field+".format", "invalid", "mp3 or opus")
	}
	return a, nil
}

// checkCredentials makes sure the speech models use providers of this orbit.
func (s *Service) checkCredentials(ctx context.Context, orbitID string, v Voice) error {
	for field, a := range map[string]*AudioModel{"voice.tts": v.TTS, "voice.stt": v.STT} {
		if a == nil {
			continue
		}
		var n int
		if err := s.db.R.QueryRowContext(ctx, `SELECT COUNT(*) FROM provider_credentials WHERE id = ? AND orbit_id = ?`, a.CredentialID, orbitID).Scan(&n); err != nil {
			return err
		}
		if n == 0 {
			return validation(field, "unknown_provider", "this provider is not connected to the orbit")
		}
	}
	return nil
}

func (s *Service) site(ctx context.Context, appID string) (Site, error) {
	var raw string
	err := s.db.R.QueryRowContext(ctx, `SELECT settings_json FROM sites WHERE app_id = ?`, appID).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return DefaultSite(), nil
	}
	if err != nil {
		return Site{}, err
	}
	x := DefaultSite()
	if err := json.Unmarshal([]byte(raw), &x); err != nil {
		return DefaultSite(), nil
	}
	if x.Starters == nil {
		x.Starters = []string{}
	}
	if x.EmbedOrigins == nil {
		x.EmbedOrigins = []string{}
	}
	return x, nil
}

// Site returns an app's page settings.
func (s *Service) Site(ctx context.Context, orbitID, actor, appID string) (*Site, error) {
	if err := s.require(ctx, orbitID, actor, identity.RoleViewer); err != nil {
		return nil, err
	}
	if _, err := s.app(ctx, orbitID, appID); err != nil {
		return nil, err
	}
	x, err := s.site(ctx, appID)
	return &x, err
}

// SaveSite replaces an app's page settings.
func (s *Service) SaveSite(ctx context.Context, orbitID, actor, appID string, x Site) (*Site, error) {
	if err := s.require(ctx, orbitID, actor, identity.RoleEditor); err != nil {
		return nil, err
	}
	if _, err := s.app(ctx, orbitID, appID); err != nil {
		return nil, err
	}
	if err := x.clean(); err != nil {
		return nil, err
	}
	if err := s.checkCredentials(ctx, orbitID, x.Voice); err != nil {
		return nil, err
	}
	b, _ := json.Marshal(x)
	_, err := s.db.W.ExecContext(ctx, `INSERT INTO sites(app_id, orbit_id, settings_json, updated_by, updated_at) VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(app_id) DO UPDATE SET settings_json = excluded.settings_json, updated_by = excluded.updated_by, updated_at = excluded.updated_at`,
		appID, orbitID, string(b), actor, s.now().UnixMilli())
	if err != nil {
		return nil, err
	}
	s.forget(appID)
	return &x, nil
}

// Page is a published app reached by its public code.
type Page struct {
	App
	Site Site `json:"site"`
}

// Resolve finds the app behind a public link. It fails when the link is off
// or the app has no published version.
func (s *Service) Resolve(ctx context.Context, code string) (*Page, error) {
	if code == "" || len(code) > 64 {
		return nil, identity.ErrNotFound
	}
	var p Page
	err := s.db.R.QueryRowContext(ctx, strings.ReplaceAll(appQuery, "%s",
		"public_code = ? AND public_enabled = 1 AND live_version_id IS NOT NULL"), code, code).
		Scan(&p.ID, &p.OrbitID, &p.Kind, &p.Name)
	if err != nil {
		return nil, notFound(err)
	}
	if p.Site, err = s.site(ctx, p.ID); err != nil {
		return nil, err
	}
	return &p, nil
}

// Admit checks that account may open a members-only page; links open to
// everyone admit anyone.
func (s *Service) Admit(ctx context.Context, p *Page, account string) error {
	if p.Site.Access != "members" {
		return nil
	}
	if account == "" {
		return ErrMembersOnly
	}
	if _, err := s.roles.Role(ctx, p.OrbitID, account); err != nil {
		return ErrMembersOnly
	}
	return nil
}

// SiteOf returns the settings of an app without checking roles: the runtime
// side (chat, flows) uses it.
func (s *Service) SiteOf(ctx context.Context, appID string) Site {
	x, err := s.site(ctx, appID)
	if err != nil {
		return DefaultSite()
	}
	return x
}

// App returns an assistant or a flow of the orbit.
func (s *Service) App(ctx context.Context, orbitID, actor, appID string) (*App, error) {
	if err := s.require(ctx, orbitID, actor, identity.RoleViewer); err != nil {
		return nil, err
	}
	return s.app(ctx, orbitID, appID)
}
