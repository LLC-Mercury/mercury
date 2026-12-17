package library

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"mercury/internal/billing"
	"mercury/internal/identity"
	"mercury/internal/jobs"
	"mercury/internal/secrets"
)

// JobSourceSync is the job kind that syncs one source.
const JobSourceSync = "library.source_sync"

// Source limits.
const (
	maxSourcesPerLibrary = 20
	// staleSync is how long a sync may go without progress before another
	// one may start (the process running it died).
	staleSync = 30 * time.Minute
	// maxPageText bounds the text kept from one page.
	maxPageText = 5 << 20
)

// SourceOptions turn on website and Notion sources.
type SourceOptions struct {
	// Keys seal Notion tokens with the orbit data key.
	Keys *secrets.Keyring
	// Client makes every outbound request; it must be an egress client.
	Client *http.Client
	// NotionURL is the Notion API base; empty means https://api.notion.com.
	NotionURL string
	// GDriveURL is the Google Drive API base; empty means https://www.googleapis.com.
	GDriveURL string
	// GoogleTokenURL replaces the token address of service-account keys
	// (tests, a proxy); empty means the key's own token_uri.
	GoogleTokenURL string
	// Interval spaces the requests of one source (500 ms: 2 per second).
	Interval time.Duration
	// Tick is how often schedules are checked (30 s).
	Tick time.Duration
	// ExternalTimeout bounds one call to an external knowledge API (15 s).
	ExternalTimeout time.Duration
}

// EnableSources turns sources on and registers the sync job.
func (s *Service) EnableSources(o SourceOptions) {
	if o.Interval <= 0 {
		o.Interval = defaultInterval
	}
	if o.Tick <= 0 {
		o.Tick = 30 * time.Second
	}
	if o.NotionURL == "" {
		o.NotionURL = "https://api.notion.com"
	}
	o.NotionURL = strings.TrimRight(o.NotionURL, "/")
	if o.GDriveURL == "" {
		o.GDriveURL = gdriveDefaultAPI
	}
	o.GDriveURL = strings.TrimRight(o.GDriveURL, "/")
	s.src = &o
	s.ext = &externalOptions{Keys: o.Keys, Client: o.Client, Timeout: o.ExternalTimeout}
	s.queue.Register(JobSourceSync, s.handleSourceSync)
}

// SourceError is why a source could not be read. Code is stable.
type SourceError struct {
	Code    string
	Message string
}

func (e *SourceError) Error() string { return e.Code + ": " + e.Message }

var (
	errSourcesOff = &SourceError{Code: "sources_off", Message: "sources are not enabled on this server"}
	errSourceBusy = &SourceError{Code: "source_busy", Message: "this source is already syncing"}
	// errSourceGone stops a sync whose source was deleted meanwhile.
	errSourceGone = errors.New("source deleted while syncing")
)

// planLimitSourceError turns a plan limit into the sync error "plan_limit";
// any other error comes back as it is.
func planLimitSourceError(err error) error {
	var le *billing.LimitError
	if errors.As(err, &le) {
		return &SourceError{Code: "plan_limit", Message: le.Error()}
	}
	return err
}

// SyncResult counts what the last sync did.
type SyncResult struct {
	Added     int `json:"added"`
	Updated   int `json:"updated"`
	Unchanged int `json:"unchanged"`
	Removed   int `json:"removed"`
	Skipped   int `json:"skipped"`
	Failed    int `json:"failed"`
}

// Source is a website, a Notion workspace or a Google Drive that fills a library.
type Source struct {
	ID        string          `json:"id"`
	LibraryID string          `json:"library_id"`
	Kind      string          `json:"kind"`
	Name      string          `json:"name"`
	Config    json.RawMessage `json:"config"`
	// HasToken tells that a token is stored; the token itself is never returned.
	HasToken   bool       `json:"has_token"`
	Schedule   string     `json:"schedule"`
	Status     string     `json:"status"`
	Error      string     `json:"error,omitempty"`
	Pages      int        `json:"pages"`
	Result     SyncResult `json:"result"`
	LastSyncAt *time.Time `json:"last_sync_at,omitempty"`
	NextSyncAt *time.Time `json:"next_sync_at,omitempty"`
	CreatedAt  time.Time  `json:"created_at"`
	UpdatedAt  time.Time  `json:"updated_at"`

	orbitID   string
	createdBy string
	sealed    []byte
}

// SourceInput creates or changes a source. On update, nil fields stay.
type SourceInput struct {
	Kind     string          `json:"kind"`
	Name     *string         `json:"name"`
	Config   json.RawMessage `json:"config"`
	Token    *string         `json:"token"`
	Schedule *string         `json:"schedule"`
}

// NotionConfig is a Notion source: the pages to read (all shared pages
// when empty) and the workspace name, for display.
type NotionConfig struct {
	RootPages []string `json:"root_pages"`
	Workspace string   `json:"workspace,omitempty"`
}

const sourceSelect = `SELECT id, orbit_id, library_id, kind, name, config_json, secret_sealed, schedule, status, error, pages,
	result_json, last_sync_at, next_sync_at, created_by, created_at, updated_at FROM library_sources`

func scanSource(row interface{ Scan(...any) error }) (*Source, error) { return scanSourceWith(row) }

// scanSourceWith scans a sourceSelect row followed by extra columns.
func scanSourceWith(row interface{ Scan(...any) error }, extra ...any) (*Source, error) {
	var src Source
	var cfg, result string
	var last, next sql.NullInt64
	var created, updated int64
	err := row.Scan(append([]any{&src.ID, &src.orbitID, &src.LibraryID, &src.Kind, &src.Name, &cfg, &src.sealed, &src.Schedule, &src.Status,
		&src.Error, &src.Pages, &result, &last, &next, &src.createdBy, &created, &updated}, extra...)...)
	if err != nil {
		return nil, err
	}
	src.Config = json.RawMessage(cfg)
	src.HasToken = len(src.sealed) > 0
	_ = json.Unmarshal([]byte(result), &src.Result)
	if last.Valid {
		t := time.UnixMilli(last.Int64)
		src.LastSyncAt = &t
	}
	if next.Valid {
		t := time.UnixMilli(next.Int64)
		src.NextSyncAt = &t
	}
	src.CreatedAt, src.UpdatedAt = time.UnixMilli(created), time.UnixMilli(updated)
	return &src, nil
}

func (s *Service) source(ctx context.Context, orbitID, libraryID, id string) (*Source, error) {
	src, err := scanSource(s.db.R.QueryRowContext(ctx, sourceSelect+` WHERE id = ? AND library_id = ? AND orbit_id = ?`, id, libraryID, orbitID))
	return src, notFound(err)
}

func (s *Service) notifySource(ctx context.Context, id string) {
	if src, err := scanSource(s.db.R.QueryRowContext(ctx, sourceSelect+` WHERE id = ?`, id)); err == nil {
		s.opt.Notify(src.orbitID, "library_source.updated", src)
	}
}

// CheckSourceEditor tells whether actor may change the library's sources.
// The HTTP layer asks before spending the orbit's preview and sync budget.
func (s *Service) CheckSourceEditor(ctx context.Context, orbitID, libraryID, actor string) error {
	if err := s.require(ctx, orbitID, actor, identity.RoleEditor); err != nil {
		return err
	}
	lib, err := s.library(ctx, orbitID, libraryID)
	if err != nil {
		return err
	}
	return requireInternal(lib)
}

// ListSources returns a library's sources, oldest first.
func (s *Service) ListSources(ctx context.Context, orbitID, libraryID, actor string) ([]Source, error) {
	if err := s.require(ctx, orbitID, actor, identity.RoleViewer); err != nil {
		return nil, err
	}
	if _, err := s.library(ctx, orbitID, libraryID); err != nil {
		return nil, err
	}
	rows, err := s.db.R.QueryContext(ctx, sourceSelect+` WHERE library_id = ? ORDER BY created_at`, libraryID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []Source{}
	for rows.Next() {
		src, err := scanSource(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *src)
	}
	return out, rows.Err()
}

var notionToken = regexp.MustCompile(`^(secret_|ntn_)[A-Za-z0-9_-]{20,200}$`)

func cleanSourceName(v string) (string, error) {
	v = strings.Join(strings.Fields(v), " ")
	if utf8.RuneCountInString(v) > 80 {
		return "", validation("name", "too_long", "name is longer than 80 characters")
	}
	return v, nil
}

func parseSchedule(v string) (string, error) {
	switch v {
	case "off", "daily", "weekly":
		return v, nil
	}
	return "", validation("schedule", "invalid", "schedule is off, daily or weekly")
}

func scheduleEvery(schedule string) time.Duration {
	switch schedule {
	case "daily":
		return 24 * time.Hour
	case "weekly":
		return 7 * 24 * time.Hour
	}
	return 0
}

func (s *Service) nextSync(schedule string, from time.Time) any {
	if d := scheduleEvery(schedule); d > 0 {
		return from.Add(d).UnixMilli()
	}
	return nil
}

// parseNotionConfig checks a Notion config; root pages may be ids or links.
func parseNotionConfig(raw json.RawMessage) (NotionConfig, string, error) {
	var in struct {
		RootPages []string `json:"root_pages"`
		Name      string   `json:"name"`
	}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &in); err != nil {
			return NotionConfig{}, "", validation("config", "invalid", "config is not valid JSON")
		}
	}
	c := NotionConfig{RootPages: []string{}}
	for _, p := range in.RootPages {
		if strings.TrimSpace(p) == "" {
			continue
		}
		id, ok := notionID(p)
		if !ok {
			return c, "", validation("root_pages", "invalid", "a page must be a Notion link or a page id")
		}
		if !contains(c.RootPages, id) {
			c.RootPages = append(c.RootPages, id)
		}
	}
	if len(c.RootPages) > 50 {
		return c, "", validation("root_pages", "too_many", "at most 50 pages")
	}
	return c, in.Name, nil
}

func contains(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

func (s *Service) dek(ctx context.Context, orbitID string) ([]byte, error) {
	var dek []byte
	err := s.db.R.QueryRowContext(ctx, `SELECT wrapped_dek FROM secrets_keys WHERE orbit_id = ?`, orbitID).Scan(&dek)
	if err != nil {
		return nil, fmt.Errorf("orbit data key: %w", err)
	}
	return dek, nil
}

// sourceAD binds a sealed token to its source, so it cannot be moved to another row.
func sourceAD(id string) []byte { return []byte("library_sources:" + id) }

func (s *Service) seal(ctx context.Context, orbitID, id, token string) ([]byte, error) {
	dek, err := s.dek(ctx, orbitID)
	if err != nil {
		return nil, err
	}
	return s.src.Keys.Encrypt(dek, []byte(token), sourceAD(id))
}

func (s *Service) token(ctx context.Context, src *Source) (string, error) {
	if len(src.sealed) == 0 {
		if src.Kind == "gdrive" {
			return "", &SourceError{Code: "gdrive_unauthorized", Message: "no service-account key is stored for this source"}
		}
		return "", &SourceError{Code: "notion_unauthorized", Message: "no Notion token is stored for this source"}
	}
	dek, err := s.dek(ctx, src.orbitID)
	if err != nil {
		return "", err
	}
	b, err := s.src.Keys.Decrypt(dek, src.sealed, sourceAD(src.ID))
	if err != nil {
		return "", fmt.Errorf("open notion token: %w", err)
	}
	return string(b), nil
}

func checkToken(t string) (string, error) {
	t = strings.TrimSpace(t)
	if !notionToken.MatchString(t) {
		return "", validation("token", "invalid", "a Notion integration token starts with secret_ or ntn_")
	}
	return t, nil
}

func audit(ctx context.Context, tx *sql.Tx, orbitID, actor, action, target string, ms int64) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO audit_log(id, orbit_id, actor_id, action, target, created_at) VALUES (?, ?, ?, ?, ?, ?)`,
		uuid.Must(uuid.NewV7()).String(), orbitID, actor, action, target, ms)
	return err
}

// CreateSource adds a source and starts its first sync. A Notion token is
// checked with Notion first.
func (s *Service) CreateSource(ctx context.Context, orbitID, libraryID, actor string, in SourceInput) (*Source, error) {
	if s.src == nil {
		return nil, errSourcesOff
	}
	if err := s.CheckSourceEditor(ctx, orbitID, libraryID, actor); err != nil {
		return nil, err
	}
	var n int
	if err := s.db.R.QueryRowContext(ctx, `SELECT COUNT(*) FROM library_sources WHERE library_id = ?`, libraryID).Scan(&n); err != nil {
		return nil, err
	}
	if n >= maxSourcesPerLibrary {
		return nil, validation("kind", "too_many", fmt.Sprintf("a library has at most %d sources", maxSourcesPerLibrary))
	}
	schedule := "off"
	if in.Schedule != nil {
		var err error
		if schedule, err = parseSchedule(*in.Schedule); err != nil {
			return nil, err
		}
	}
	name := ""
	if in.Name != nil {
		var err error
		if name, err = cleanSourceName(*in.Name); err != nil {
			return nil, err
		}
	}
	id := uuid.Must(uuid.NewV7()).String()
	var cfg []byte
	var sealed []byte
	switch in.Kind {
	case "web":
		c, err := parseWebConfig(in.Config)
		if err != nil {
			return nil, err
		}
		if name == "" {
			if u, ok := canonicalURL(nil, c.URL); ok {
				name = strings.TrimPrefix(u.Hostname(), "www.")
			}
		}
		cfg, _ = json.Marshal(c)
	case "notion":
		c, cname, err := parseNotionConfig(in.Config)
		if err != nil {
			return nil, err
		}
		if in.Token == nil {
			return nil, validation("token", "required", "paste the integration token")
		}
		token, err := checkToken(*in.Token)
		if err != nil {
			return nil, err
		}
		ws, err := s.notion(token).workspace(ctx)
		if err != nil {
			return nil, err
		}
		c.Workspace = ws
		if name == "" {
			name, _ = cleanSourceName(cname)
		}
		if name == "" {
			name = cmp(ws, "Notion")
		}
		cfg, _ = json.Marshal(c)
		if sealed, err = s.seal(ctx, orbitID, id, token); err != nil {
			return nil, err
		}
	case "gdrive":
		c, cname, err := parseGDriveConfig(in.Config)
		if err != nil {
			return nil, err
		}
		if in.Token == nil {
			return nil, validation("token", "required", "paste the JSON key of the service account")
		}
		raw, g, err := s.openServiceKey(ctx, *in.Token)
		if err != nil {
			return nil, err
		}
		c.ServiceAccount = g.key.ClientEmail
		if name == "" {
			name, _ = cleanSourceName(cname)
		}
		if name == "" {
			name = "Google Drive"
		}
		cfg, _ = json.Marshal(c)
		if sealed, err = s.seal(ctx, orbitID, id, raw); err != nil {
			return nil, err
		}
	default:
		return nil, validation("kind", "invalid", "kind is web, notion or gdrive")
	}
	now := s.opt.Now()
	err := s.db.Tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `INSERT INTO library_sources(id, orbit_id, library_id, kind, name, config_json, secret_sealed, schedule,
			next_sync_at, created_by, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			id, orbitID, libraryID, in.Kind, name, string(cfg), sealed, schedule, s.nextSync(schedule, now), actor,
			now.UnixMilli(), now.UnixMilli()); err != nil {
			return err
		}
		return audit(ctx, tx, orbitID, actor, "library.source.create", id, now.UnixMilli())
	})
	if err != nil {
		return nil, err
	}
	if _, err := s.startSync(ctx, id); err != nil {
		s.opt.Log.Error("start source sync", "source", id, "err", err)
	}
	return s.source(ctx, orbitID, libraryID, id)
}

func cmp(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// UpdateSource changes a source's name, schedule, settings or token.
// The kind cannot change.
func (s *Service) UpdateSource(ctx context.Context, orbitID, libraryID, id, actor string, in SourceInput) (*Source, error) {
	if s.src == nil {
		return nil, errSourcesOff
	}
	if err := s.CheckSourceEditor(ctx, orbitID, libraryID, actor); err != nil {
		return nil, err
	}
	src, err := s.source(ctx, orbitID, libraryID, id)
	if err != nil {
		return nil, err
	}
	if in.Kind != "" && in.Kind != src.Kind {
		return nil, validation("kind", "immutable", "the kind of a source cannot change")
	}
	name, schedule, cfg, sealed := src.Name, src.Schedule, []byte(src.Config), src.sealed
	if in.Name != nil {
		if name, err = cleanSourceName(*in.Name); err != nil {
			return nil, err
		}
		if name == "" {
			return nil, validation("name", "required", "name is required")
		}
	}
	if in.Schedule != nil {
		if schedule, err = parseSchedule(*in.Schedule); err != nil {
			return nil, err
		}
	}
	tokenChanged := false
	if len(in.Config) > 0 && string(in.Config) != "null" {
		switch src.Kind {
		case "web":
			c, err := parseWebConfig(in.Config)
			if err != nil {
				return nil, err
			}
			cfg, _ = json.Marshal(c)
		case "notion":
			c, _, err := parseNotionConfig(in.Config)
			if err != nil {
				return nil, err
			}
			var old NotionConfig
			_ = json.Unmarshal(src.Config, &old)
			c.Workspace = old.Workspace
			cfg, _ = json.Marshal(c)
		case "gdrive":
			c, _, err := parseGDriveConfig(in.Config)
			if err != nil {
				return nil, err
			}
			var old GDriveConfig
			_ = json.Unmarshal(src.Config, &old)
			c.ServiceAccount = old.ServiceAccount
			cfg, _ = json.Marshal(c)
		}
	}
	if in.Token != nil && src.Kind == "gdrive" {
		raw, g, err := s.openServiceKey(ctx, *in.Token)
		if err != nil {
			return nil, err
		}
		var c GDriveConfig
		_ = json.Unmarshal(cfg, &c)
		c.ServiceAccount = g.key.ClientEmail
		cfg, _ = json.Marshal(c)
		if sealed, err = s.seal(ctx, orbitID, id, raw); err != nil {
			return nil, err
		}
		tokenChanged = true
	}
	if in.Token != nil && src.Kind == "notion" {
		token, err := checkToken(*in.Token)
		if err != nil {
			return nil, err
		}
		ws, err := s.notion(token).workspace(ctx)
		if err != nil {
			return nil, err
		}
		var c NotionConfig
		_ = json.Unmarshal(cfg, &c)
		c.Workspace = ws
		cfg, _ = json.Marshal(c)
		if sealed, err = s.seal(ctx, orbitID, id, token); err != nil {
			return nil, err
		}
		tokenChanged = true
	}
	now := s.opt.Now()
	err = s.db.Tx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE library_sources SET name = ?, schedule = ?, config_json = ?, secret_sealed = ?,
			next_sync_at = CASE WHEN ? = schedule THEN next_sync_at ELSE ? END, updated_at = ? WHERE id = ?`,
			name, schedule, string(cfg), sealed, schedule, s.nextSync(schedule, now), now.UnixMilli(), id)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return identity.ErrNotFound
		}
		if tokenChanged {
			return audit(ctx, tx, orbitID, actor, "library.source.token", id, now.UnixMilli())
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	s.notifySource(ctx, id)
	return s.source(ctx, orbitID, libraryID, id)
}

// DeleteSource removes a source together with its documents, in one
// transaction. It returns how many documents went.
func (s *Service) DeleteSource(ctx context.Context, orbitID, libraryID, id, actor string) (int, error) {
	if err := s.CheckSourceEditor(ctx, orbitID, libraryID, actor); err != nil {
		return 0, err
	}
	type gone struct{ id, sha string }
	var docs []gone
	now := s.opt.Now().UnixMilli()
	err := s.db.Tx(ctx, func(tx *sql.Tx) error {
		docs = nil // the transaction may run again
		rows, err := tx.QueryContext(ctx, `SELECT id, sha256 FROM documents WHERE source_id = ? AND library_id = ?`, id, libraryID)
		if err != nil {
			return err
		}
		for rows.Next() {
			var g gone
			if err := rows.Scan(&g.id, &g.sha); err != nil {
				_ = rows.Close() //nolint:sqlclosecheck // closed eagerly: the connection is needed again below
				return err
			}
			docs = append(docs, g)
		}
		_ = rows.Close()
		if _, err := tx.ExecContext(ctx, `DELETE FROM documents WHERE source_id = ? AND library_id = ?`, id, libraryID); err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, `DELETE FROM library_sources WHERE id = ? AND library_id = ? AND orbit_id = ?`, id, libraryID, orbitID)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return identity.ErrNotFound
		}
		ids := make([]string, len(docs))
		for i, g := range docs {
			ids[i] = g.id
		}
		if len(ids) > 0 { // no documents: no passages changed
			if err := bumpIndex(ctx, tx, libraryID, ids...); err != nil {
				return err
			}
		}
		return audit(ctx, tx, orbitID, actor, "library.source.delete", id, now)
	})
	if err != nil {
		return 0, err
	}
	for _, d := range docs {
		s.removeFileIfUnused(ctx, d.sha)
		s.opt.Notify(orbitID, "document.deleted", map[string]string{"id": d.id, "library_id": libraryID})
	}
	s.opt.Notify(orbitID, "library_source.deleted", map[string]string{"id": id, "library_id": libraryID})
	return len(docs), nil
}

// SyncSource starts a sync now. A source syncs one at a time.
func (s *Service) SyncSource(ctx context.Context, orbitID, libraryID, id, actor string) (*Source, error) {
	if s.src == nil {
		return nil, errSourcesOff
	}
	if err := s.CheckSourceEditor(ctx, orbitID, libraryID, actor); err != nil {
		return nil, err
	}
	if _, err := s.source(ctx, orbitID, libraryID, id); err != nil {
		return nil, err
	}
	started, err := s.startSync(ctx, id)
	if err != nil {
		return nil, err
	}
	if !started {
		return nil, errSourceBusy
	}
	return s.source(ctx, orbitID, libraryID, id)
}

type syncJob struct {
	SourceID string `json:"source_id"`
}

// startSync marks a source as syncing and queues the job, unless a sync
// is already running (or seems dead: no progress for half an hour).
func (s *Service) startSync(ctx context.Context, id string) (bool, error) {
	var orbitID string
	if err := s.db.R.QueryRowContext(ctx, `SELECT orbit_id FROM library_sources WHERE id = ?`, id).Scan(&orbitID); err != nil {
		return false, err
	}
	if err := s.checkGate(ctx, orbitID, billing.LimitDocuments, 1); err != nil {
		if se := planLimitSourceError(err); se != err { //nolint:errorlint // identity check: planLimitSourceError hands back its argument when it has nothing to translate
			_, _ = s.db.W.ExecContext(context.WithoutCancel(ctx), `UPDATE library_sources SET status = 'error', error = ?, updated_at = ?
				WHERE id = ? AND status != 'syncing'`, cutBytes(se.Error(), 500), s.opt.Now().UnixMilli(), id)
			s.notifySource(ctx, id)
		}
		return false, err
	}
	now := s.opt.Now().UnixMilli()
	res, err := s.db.W.ExecContext(ctx, `UPDATE library_sources SET status = 'syncing', error = '', pages = 0, updated_at = ?
		WHERE id = ? AND (status != 'syncing' OR updated_at < ?)`, now, id, now-staleSync.Milliseconds())
	if err != nil {
		return false, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return false, nil
	}
	// The status above already keeps one sync per source; the key names
	// this run of it (job keys stay unique until old jobs are cleaned up).
	_, err = s.queue.Enqueue(ctx, JobSourceSync, syncJob{SourceID: id},
		jobs.EnqueueOptions{DedupeKey: fmt.Sprintf("%s:%s:%s", JobSourceSync, id, uuid.Must(uuid.NewV7())), MaxAttempts: 2})
	if err != nil {
		_, _ = s.db.W.ExecContext(context.WithoutCancel(ctx), `UPDATE library_sources SET status = 'error', error = ? WHERE id = ?`,
			"internal: could not queue the sync", id)
		return false, err
	}
	s.notifySource(ctx, id)
	return true, nil
}

// recoverSources marks sources that have been syncing since before with no
// queued or running sync job as interrupted (see RecoverStuck).
func (s *Service) recoverSources(ctx context.Context, before int64) (int, error) {
	rows, err := s.db.W.QueryContext(ctx, `UPDATE library_sources SET status = 'error', error = ?, updated_at = ?
		WHERE status = 'syncing' AND updated_at < ?
		AND NOT EXISTS (SELECT 1 FROM jobs j WHERE j.kind = ? AND j.status IN ('queued', 'running')
			AND json_extract(j.payload_json, '$.source_id') = library_sources.id)
		RETURNING id`, "interrupted: the sync stopped before it finished; start it again", s.opt.Now().UnixMilli(), before, JobSourceSync)
	if err != nil {
		return 0, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close() //nolint:sqlclosecheck // closed eagerly: the connection is needed again below
			return 0, err
		}
		ids = append(ids, id)
	}
	_ = rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	for _, id := range ids {
		s.notifySource(ctx, id)
	}
	return len(ids), nil
}

// RunSources starts scheduled syncs every tick until ctx is cancelled.
func (s *Service) RunSources(ctx context.Context) {
	if s.src == nil {
		return
	}
	t := time.NewTicker(s.src.Tick)
	defer t.Stop()
	for {
		s.RunDueSources(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// RunDueSources starts the sync of every source whose schedule is due.
// Several replicas may call it: a compare-and-set on next_sync_at lets
// exactly one of them take each firing. Missed firings collapse into one.
func (s *Service) RunDueSources(ctx context.Context) {
	if s.src == nil {
		return
	}
	now := s.opt.Now()
	rows, err := s.db.R.QueryContext(ctx, `SELECT id, schedule, next_sync_at FROM library_sources
		WHERE schedule != 'off' AND next_sync_at IS NOT NULL AND next_sync_at <= ? ORDER BY next_sync_at LIMIT 100`, now.UnixMilli())
	if err != nil {
		if ctx.Err() == nil {
			s.opt.Log.Error("sources: due syncs", "err", err)
		}
		return
	}
	type due struct {
		id, schedule string
		next         int64
	}
	var list []due
	for rows.Next() {
		var d due
		if err := rows.Scan(&d.id, &d.schedule, &d.next); err != nil {
			_ = rows.Close() //nolint:sqlclosecheck // closed eagerly: the connection is needed again below
			return
		}
		list = append(list, d)
	}
	_ = rows.Close()
	for _, d := range list {
		res, err := s.db.W.ExecContext(ctx, `UPDATE library_sources SET next_sync_at = ? WHERE id = ? AND next_sync_at = ? AND schedule = ?`,
			s.nextSync(d.schedule, now), d.id, d.next, d.schedule)
		if err != nil {
			s.opt.Log.Error("sources: claim", "source", d.id, "err", err)
			continue
		}
		if n, _ := res.RowsAffected(); n == 0 {
			continue // another replica took it
		}
		if _, err := s.startSync(ctx, d.id); err != nil {
			s.opt.Log.Error("sources: start", "source", d.id, "err", err)
		}
	}
}

// --- sync ---

// fetchedPage is one page a source read.
type fetchedPage struct {
	Ref   string // canonical URL or Notion page id
	URL   string
	Title string
	Text  string
	// Edited is Notion's last_edited_time or Drive's modifiedTime.
	Edited string
	// Raw, when set, is a file stored as it is (Title is its file name and
	// Mime its type); extraction reads it by that name. Text is then unused.
	Raw  []byte
	Mime string
	// Extra are more metadata keys the source writes (Drive: mime, md5).
	Extra map[string]any
}

type knownDoc struct {
	id, hash, sha, name, edited string
	meta                        map[string]any
}

// syncRun is one sync of one source.
type syncRun struct {
	s     *Service
	src   *Source
	known map[string]knownDoc
	// all is every document of the source when the sync started: id -> ref, file
	all     map[string]struct{ ref, sha string }
	seen    map[string]bool
	res     SyncResult
	pages   int
	notedAt time.Time
	beatAt  time.Time // last write of updated_at
}

func (s *Service) newRun(ctx context.Context, src *Source) (*syncRun, error) {
	r := &syncRun{s: s, src: src, beatAt: s.opt.Now(), known: map[string]knownDoc{}, seen: map[string]bool{}, all: map[string]struct{ ref, sha string }{}}
	rows, err := s.db.R.QueryContext(ctx, `SELECT id, COALESCE(source_ref, ''), COALESCE(source_hash, ''), sha256, name, metadata_json
		FROM documents WHERE source_id = ?`, src.ID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var k knownDoc
		var ref, meta string
		if err := rows.Scan(&k.id, &ref, &k.hash, &k.sha, &k.name, &meta); err != nil {
			return nil, err
		}
		k.meta = map[string]any{}
		_ = json.Unmarshal([]byte(meta), &k.meta)
		if e, ok := k.meta["edited_at"].(string); ok {
			k.edited = e
		}
		r.all[k.id] = struct{ ref, sha string }{ref, k.sha}
		if _, dup := r.known[ref]; dup {
			continue // a second document for the same page is removed at the end
		}
		r.known[ref] = k
	}
	return r, rows.Err()
}

func (s *Service) handleSourceSync(ctx context.Context, job jobs.Job) error {
	var p syncJob
	if err := json.Unmarshal(job.Payload, &p); err != nil {
		return jobs.Permanent(err)
	}
	src, err := scanSource(s.db.R.QueryRowContext(ctx, sourceSelect+` WHERE id = ?`, p.SourceID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if src.Status != "syncing" {
		return nil
	}
	run, err := s.newRun(ctx, src)
	if err != nil {
		return err
	}
	switch src.Kind {
	case "web":
		err = s.syncWeb(ctx, run)
	case "notion":
		err = s.syncNotion(ctx, run)
	case "gdrive":
		err = s.syncGDrive(ctx, run)
	}
	if errors.Is(err, errSourceGone) {
		return nil
	}
	if ctx.Err() != nil {
		return ctx.Err() // shutting down: the queue runs it again
	}
	s.finishSync(context.WithoutCancel(ctx), run, err)
	return nil
}

func (s *Service) syncWeb(ctx context.Context, run *syncRun) error {
	cfg, err := parseWebConfig(run.src.Config)
	if err != nil {
		return &SourceError{Code: "invalid_config", Message: err.Error()}
	}
	c, err := newCrawler(cfg, s.src.Client, s.src.Interval)
	if err != nil {
		return err
	}
	return c.crawl(ctx, run)
}

// finishSync removes pages that are gone (only after a sync that went
// through) and records the outcome.
func (s *Service) finishSync(ctx context.Context, run *syncRun, syncErr error) {
	if syncErr == nil {
		if err := run.removeGone(ctx); err != nil {
			syncErr = err
		}
	}
	status, msg := "idle", ""
	if syncErr != nil {
		status = "error"
		var se *SourceError
		if errors.As(syncErr, &se) {
			msg = se.Error()
		} else {
			msg = "internal: " + syncErr.Error()
		}
		msg = cutBytes(msg, 500)
	}
	var count int
	_ = s.db.R.QueryRowContext(ctx, `SELECT COUNT(*) FROM documents WHERE source_id = ?`, run.src.ID).Scan(&count)
	result, _ := json.Marshal(run.res)
	now := s.opt.Now()
	_, err := s.db.W.ExecContext(ctx, `UPDATE library_sources SET status = ?, error = ?, pages = ?, result_json = ?, last_sync_at = ?,
		next_sync_at = CASE WHEN schedule = 'off' THEN NULL ELSE CAST(? AS BIGINT) + (CASE schedule WHEN 'daily' THEN 86400000 ELSE 604800000 END) END,
		updated_at = ? WHERE id = ?`,
		status, msg, count, string(result), now.UnixMilli(), now.UnixMilli(), now.UnixMilli(), run.src.ID)
	if err != nil {
		s.opt.Log.Error("record source sync", "source", run.src.ID, "err", err)
	}
	s.notifySource(ctx, run.src.ID)
}

// progress counts a page and stops the sync if the source is gone.
func (r *syncRun) progress(ctx context.Context) error {
	r.pages++
	now := r.s.opt.Now()
	r.beatAt = now
	res, err := r.s.db.W.ExecContext(ctx, `UPDATE library_sources SET pages = ?, updated_at = ? WHERE id = ? AND status = 'syncing'`,
		r.pages, now.UnixMilli(), r.src.ID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return errSourceGone
	}
	if time.Since(r.notedAt) > time.Second {
		r.notedAt = time.Now()
		r.s.notifySource(ctx, r.src.ID)
	}
	return nil
}

// heartbeatEvery is how often a sync that saves nothing still shows it is
// alive (staleSync is far longer).
const heartbeatEvery = 30 * time.Second

// heartbeat bumps updated_at, at most every heartbeatEvery, so a sync that
// is busy with skipped pages or Notion rate limits is not taken over. It
// stops the sync if the source is gone.
func (r *syncRun) heartbeat(ctx context.Context) error {
	now := r.s.opt.Now()
	if now.Sub(r.beatAt) < heartbeatEvery {
		return nil
	}
	r.beatAt = now
	res, err := r.s.db.W.ExecContext(ctx, `UPDATE library_sources SET updated_at = ? WHERE id = ? AND status = 'syncing'`,
		now.UnixMilli(), r.src.ID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return errSourceGone
	}
	return nil
}

func (r *syncRun) skipped() { r.res.Skipped++ }

// failed keeps the document of a page that could not be read this time.
func (r *syncRun) failed(ref string) {
	r.res.Failed++
	r.seen[ref] = true
}

// keep counts a page whose document is up to date (Notion: not edited).
func (r *syncRun) keep(ctx context.Context, ref string) error {
	r.seen[ref] = true
	r.res.Unchanged++
	return r.progress(ctx)
}

// touch counts a file whose content is the same although its modified
// time moved (same checksum): only the time in the metadata changes.
func (r *syncRun) touch(ctx context.Context, ref, edited string) error {
	k := r.known[ref]
	meta := map[string]any{}
	for key, v := range k.meta {
		meta[key] = v
	}
	meta["edited_at"] = edited
	mj, _ := json.Marshal(meta)
	if _, err := r.s.db.W.ExecContext(ctx, `UPDATE documents SET metadata_json = ?, updated_at = ? WHERE id = ?`,
		string(mj), r.s.opt.Now().UnixMilli(), k.id); err != nil {
		return err
	}
	return r.keep(ctx, ref)
}

// pageText is what a document of a page holds: the title as a heading,
// then the text.
func pageText(p fetchedPage) string {
	text := strings.TrimSpace(p.Text)
	if first, _, _ := strings.Cut(text, "\n"); p.Title != "" && strings.TrimSpace(first) != "# "+p.Title {
		text = "# " + p.Title + "\n\n" + text
	}
	if len(text) > maxPageText {
		cut := maxPageText
		for cut > 0 && !utf8.RuneStart(text[cut]) {
			cut--
		}
		text = text[:cut]
	}
	return text
}

func docName(p fetchedPage) string {
	name := clipTitle(p.Title)
	if name == "" {
		name = clipTitle(p.URL)
	}
	if name == "" {
		name = p.Ref
	}
	return name
}

// page saves one fetched page: new pages become documents, changed ones
// are reindexed, unchanged ones are left alone.
func (r *syncRun) page(ctx context.Context, p fetchedPage) error {
	if r.seen[p.Ref] {
		r.res.Skipped++
		return nil
	}
	r.seen[p.Ref] = true
	s := r.s
	var text, hash string
	mime := "text/markdown"
	if p.Raw != nil {
		hash = hashText(string(p.Raw))
		mime = cmp(p.Mime, "application/octet-stream")
	} else {
		text = pageText(p)
		hash = hashText(text)
	}
	name := docName(p)
	k, exists := r.known[p.Ref]
	meta := map[string]any{}
	for key, v := range k.meta {
		meta[key] = v
	}
	meta["source"] = r.src.Kind
	meta["url"] = p.URL
	meta["title"] = name
	if p.Edited != "" {
		meta["edited_at"] = p.Edited
	}
	for key, v := range p.Extra {
		meta[key] = v
	}
	mj, _ := json.Marshal(meta)
	now := s.opt.Now().UnixMilli()

	if exists && k.hash == hash {
		r.res.Unchanged++
		if k.name != name || !sameMeta(k.meta, meta) {
			if _, err := s.db.W.ExecContext(ctx, `UPDATE documents SET name = ?, metadata_json = ?, updated_at = ? WHERE id = ?`,
				name, string(mj), now, k.id); err != nil {
				return err
			}
			s.notifySourceDoc(ctx, r.src, k.id, p.URL)
		}
		return r.progress(ctx)
	}

	var body io.Reader = strings.NewReader(text)
	if p.Raw != nil {
		body = bytes.NewReader(p.Raw)
	}
	var check func(int64) error
	if !exists {
		// A new document counts against the plan; a changed one replaces its old file.
		if err := s.checkGate(ctx, r.src.orbitID, billing.LimitDocuments, 1); err != nil {
			return planLimitSourceError(err)
		}
		check = func(n int64) error { return s.checkGate(ctx, r.src.orbitID, billing.LimitStorage, n) }
	}
	var scan *FileInfo
	if p.Raw != nil { // a fetched file, not text we extracted ourselves
		scan = &FileInfo{OrbitID: r.src.orbitID, Name: name, Source: "source"}
	}
	sha, size, release, err := s.storeFile(ctx, body, scan, check)
	if err != nil {
		if e := planLimitSourceError(err); e != err { //nolint:errorlint // identity check: planLimitSourceError hands back its argument when it has nothing to translate
			return e
		}
		var fr interface{ FileRejected() }
		if errors.As(err, &fr) {
			r.res.Skipped++ // the scan refused this file; the rest of the source goes on
			return r.progress(ctx)
		}
		var ve *identity.ValidationError
		if errors.As(err, &ve) {
			r.res.Skipped++
			return r.progress(ctx)
		}
		return err
	}
	id := k.id
	err = s.db.Tx(ctx, func(tx *sql.Tx) error {
		id = k.id // the transaction may run again
		var one int
		if err := tx.QueryRowContext(ctx, `SELECT 1 FROM library_sources WHERE id = ?`, r.src.ID).Scan(&one); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return errSourceGone
			}
			return err
		}
		if exists {
			res, err := tx.ExecContext(ctx, `UPDATE documents SET name = ?, mime = ?, size = ?, sha256 = ?, source_hash = ?,
				metadata_json = ?, status = 'queued', error = '', done = 0, generation = generation + 1, updated_at = ?
				WHERE id = ? AND source_id = ?`, name, mime, size, sha, hash, string(mj), now, k.id, r.src.ID)
			if err != nil {
				return err
			}
			if n, _ := res.RowsAffected(); n > 0 {
				return nil
			}
			// deleted by hand meanwhile: add it again
		}
		id = uuid.Must(uuid.NewV7()).String()
		_, err := tx.ExecContext(ctx, `INSERT INTO documents(id, library_id, orbit_id, name, mime, size, sha256, status, created_by,
			created_at, updated_at, metadata_json, source_id, source_ref, source_hash)
			VALUES (?, ?, ?, ?, ?, ?, ?, 'queued', ?, ?, ?, ?, ?, ?, ?)`,
			id, r.src.LibraryID, r.src.orbitID, name, mime, size, sha, r.src.createdBy, now, now, string(mj), r.src.ID, p.Ref, hash)
		return err
	})
	release()
	if err != nil {
		return err
	}
	if exists && id == k.id {
		r.res.Updated++
		if k.sha != sha {
			s.removeFileIfUnused(ctx, k.sha)
		}
	} else {
		r.res.Added++
	}
	s.enqueue(ctx, []string{id})
	s.notifySourceDoc(ctx, r.src, id, p.URL)
	return r.progress(ctx)
}

func sameMeta(a, b map[string]any) bool {
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	return string(x) == string(y)
}

func (s *Service) notifySourceDoc(ctx context.Context, src *Source, id, url string) {
	d, err := s.document(ctx, s.db.R, src.orbitID, src.LibraryID, id)
	if err != nil {
		return
	}
	d.SourceID, d.SourceURL = src.ID, url
	s.opt.Notify(src.orbitID, "document.updated", d)
}

// removeGone deletes the documents of pages this sync did not see, and
// extra documents of one page.
func (r *syncRun) removeGone(ctx context.Context) error {
	s := r.s
	type gone struct{ id, sha string }
	var list []gone
	for id, d := range r.all {
		if k, ok := r.known[d.ref]; ok && k.id == id && r.seen[d.ref] {
			continue
		}
		list = append(list, gone{id, d.sha})
	}
	if len(list) == 0 {
		return nil
	}
	err := s.db.Tx(ctx, func(tx *sql.Tx) error {
		for _, g := range list {
			if _, err := tx.ExecContext(ctx, `DELETE FROM documents WHERE id = ? AND source_id = ?`, g.id, r.src.ID); err != nil {
				return err
			}
		}
		ids := make([]string, len(list))
		for i, g := range list {
			ids[i] = g.id
		}
		return bumpIndex(ctx, tx, r.src.LibraryID, ids...)
	})
	if err != nil {
		return err
	}
	r.res.Removed += len(list)
	for _, g := range list {
		s.removeFileIfUnused(ctx, g.sha)
		s.opt.Notify(r.src.orbitID, "document.deleted", map[string]string{"id": g.id, "library_id": r.src.LibraryID})
	}
	return nil
}

// --- preview ---

// SourcePreview shows what a source would read, before it is added.
type SourcePreview struct {
	Kind string `json:"kind"`
	// Web: the start page's title and the first URLs a crawl would visit.
	Title string   `json:"title,omitempty"`
	URLs  []string `json:"urls,omitempty"`
	// Notion: the workspace and up to 20 pages the token can read.
	Workspace string       `json:"workspace,omitempty"`
	Pages     []NotionPage `json:"pages,omitempty"`
	// Google Drive: the service account to share folders with, and up to
	// 20 files it can read.
	ServiceAccount string      `json:"service_account,omitempty"`
	Files          []DriveFile `json:"files,omitempty"`
}

// NotionPage is a page in a preview.
type NotionPage struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	URL   string `json:"url"`
}

// PreviewSource checks a would-be source: for a site it reads robots.txt,
// the sitemap and the start page; for Notion it checks the token and
// lists pages it can read.
func (s *Service) PreviewSource(ctx context.Context, orbitID, libraryID, actor string, in SourceInput) (*SourcePreview, error) {
	if s.src == nil {
		return nil, errSourcesOff
	}
	if err := s.CheckSourceEditor(ctx, orbitID, libraryID, actor); err != nil {
		return nil, err
	}
	switch in.Kind {
	case "web":
		cfg, err := parseWebConfig(in.Config)
		if err != nil {
			return nil, err
		}
		c, err := newCrawler(cfg, s.src.Client, s.src.Interval)
		if err != nil {
			return nil, err
		}
		title, urls, err := c.plan(ctx, 20)
		if err != nil {
			return nil, err
		}
		return &SourcePreview{Kind: "web", Title: title, URLs: urls}, nil
	case "notion":
		cfg, _, err := parseNotionConfig(in.Config)
		if err != nil {
			return nil, err
		}
		if in.Token == nil {
			return nil, validation("token", "required", "paste the integration token")
		}
		token, err := checkToken(*in.Token)
		if err != nil {
			return nil, err
		}
		return s.notion(token).preview(ctx, cfg, 20)
	case "gdrive":
		cfg, _, err := parseGDriveConfig(in.Config)
		if err != nil {
			return nil, err
		}
		if in.Token == nil {
			return nil, validation("token", "required", "paste the JSON key of the service account")
		}
		raw, _, _, err := checkServiceKey(*in.Token)
		if err != nil {
			return nil, err
		}
		g, err := s.gdrive(raw)
		if err != nil {
			return nil, err
		}
		return g.preview(ctx, cfg, 20)
	}
	return nil, validation("kind", "invalid", "kind is web, notion or gdrive")
}

// --- hooks for documents ---

// sourceParseName is the name extraction goes by: a source's pages hold
// Markdown whatever their title says; files a source stored as they are
// (Drive: pdf, docx, ...) go by their real name.
func (s *Service) sourceParseName(d *Document) string {
	var src sql.NullString
	var mime string
	if err := s.db.R.QueryRowContext(context.Background(), `SELECT source_id, mime FROM documents WHERE id = ?`, d.ID).Scan(&src, &mime); err == nil && src.Valid && mime == "text/markdown" {
		return "page.md"
	}
	return d.Name
}

// openServiceKey checks a pasted service-account key and signs in with it,
// so a key Google rejects is refused before it is stored.
func (s *Service) openServiceKey(ctx context.Context, pasted string) (string, *gdriveClient, error) {
	raw, _, _, err := checkServiceKey(pasted)
	if err != nil {
		return "", nil, err
	}
	g, err := s.gdrive(raw)
	if err != nil {
		return "", nil, err
	}
	if _, err := g.accessToken(ctx, true); err != nil {
		return "", nil, err
	}
	return raw, g, nil
}

// attachSources fills in which source made each document and its URL.
func (s *Service) attachSources(ctx context.Context, libraryID string, docs []Document) error {
	rows, err := s.db.R.QueryContext(ctx, `SELECT id, source_id,
		CASE WHEN json_valid(metadata_json) THEN COALESCE(json_extract(metadata_json, '$.url'), '') ELSE '' END
		FROM documents WHERE library_id = ? AND source_id IS NOT NULL`, libraryID)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	type info struct{ source, url string }
	found := map[string]info{}
	for rows.Next() {
		var id string
		var in info
		if err := rows.Scan(&id, &in.source, &in.url); err != nil {
			return err
		}
		found[id] = in
	}
	for i := range docs {
		if in, ok := found[docs[i].ID]; ok {
			docs[i].SourceID, docs[i].SourceURL = in.source, in.url
		}
	}
	return rows.Err()
}
