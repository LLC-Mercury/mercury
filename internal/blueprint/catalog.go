package blueprint

// The catalog of templates people publish themselves. A template is an
// assistant or a flow exported as a blueprint (with secrets stripped by
// Export) plus a card. Scope "orbit" shows it to the members of the orbit it
// was published in; scope "instance" to every orbit of the server. The
// catalog checks nothing about who may do what: the caller does.

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"go.yaml.in/yaml/v3"

	"mercury/internal/store"
)

// Scopes of a published template.
const (
	ScopeOrbit    = "orbit"
	ScopeInstance = "instance"
)

// Limits of the catalog.
const (
	maxOrbitTemplates    = 200
	maxInstanceTemplates = 500
)

// ErrTooMany means the scope holds as many templates as it may.
var ErrTooMany = errors.New("too many templates")

// ErrNoTemplate means there is no such template, or it is not visible.
var ErrNoTemplate = errors.New("no such template")

// Catalog keeps published templates.
type Catalog struct {
	db  *store.DB
	now func() time.Time
}

// NewCatalog opens the catalog on db.
func NewCatalog(db *store.DB) *Catalog { return &Catalog{db: db, now: time.Now} }

// Publication is what a person publishes.
type Publication struct {
	Scope    string // orbit or instance
	OrbitID  string // the orbit the app is in
	AppID    string
	AuthorID string
	Kind     string
	Category string
	Icon     string
	Title    Text
	Descr    Text
	Tags     []Tag
	Needs    []string
	Library  *LibrarySpec
	// Blueprint is the app's export, YAML or JSON.
	Blueprint []byte
}

// ToJSON turns a blueprint file into JSON and checks it reads back.
func ToJSON(data []byte) ([]byte, error) {
	var doc map[string]any
	if err := yaml.Unmarshal(data, &doc); err != nil || doc == nil {
		return nil, ErrFormat
	}
	doc = jsonable(doc).(map[string]any)
	delete(doc, "gallery")
	out, err := json.Marshal(doc)
	if err != nil {
		return nil, ErrFormat
	}
	if len(out) > MaxTemplateBytes {
		return nil, bad("a template is at most 512 KB")
	}
	if _, err := Import(out, Orbit{}); err != nil {
		return nil, err
	}
	return out, nil
}

// Publish stores the template, or updates the one this app already has in
// this scope and raises its version. created says which.
func (c *Catalog) Publish(ctx context.Context, p Publication) (t *Template, created bool, err error) {
	if p.Scope != ScopeOrbit && p.Scope != ScopeInstance {
		return nil, false, bad("scope is orbit or instance")
	}
	body, err := ToJSON(p.Blueprint)
	if err != nil {
		return nil, false, err
	}
	title, _ := json.Marshal(p.Title.Both())
	descr, _ := json.Marshal(p.Descr.Both())
	if p.Tags == nil {
		p.Tags = []Tag{}
	}
	tags, _ := json.Marshal(p.Tags)
	if p.Needs == nil {
		p.Needs = []string{}
	}
	needs, _ := json.Marshal(p.Needs)
	lib := ""
	if p.Library != nil {
		b, _ := json.Marshal(p.Library)
		lib = string(b)
	}
	now := c.now().UnixMilli()

	tx, err := c.db.W.BeginTx(ctx, nil)
	if err != nil {
		return nil, false, err
	}
	defer func() { _ = tx.Rollback() }()
	var id string
	err = tx.QueryRowContext(ctx, `SELECT id FROM user_templates WHERE scope = ? AND orbit_id = ? AND source_app_id = ?`,
		p.Scope, p.OrbitID, p.AppID).Scan(&id)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		created = true
		var n, limit int
		if p.Scope == ScopeOrbit {
			limit = maxOrbitTemplates
			err = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM user_templates WHERE scope = 'orbit' AND orbit_id = ?`, p.OrbitID).Scan(&n)
		} else {
			limit = maxInstanceTemplates
			err = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM user_templates WHERE scope = 'instance'`).Scan(&n)
		}
		if err != nil {
			return nil, false, err
		}
		if n >= limit {
			return nil, false, ErrTooMany
		}
		prefix := "o-"
		if p.Scope == ScopeInstance {
			prefix = "i-"
		}
		id = prefix + uuid.Must(uuid.NewV7()).String()
		_, err = tx.ExecContext(ctx, `INSERT INTO user_templates(id, scope, orbit_id, source_app_id, kind, category, icon,
			title_json, descr_json, tags_json, needs_json, library_json, blueprint, author_id, version, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 1, ?, ?)`,
			id, p.Scope, p.OrbitID, p.AppID, p.Kind, p.Category, p.Icon, string(title), string(descr), string(tags), string(needs),
			lib, string(body), p.AuthorID, now, now)
	case err != nil:
		return nil, false, err
	default:
		_, err = tx.ExecContext(ctx, `UPDATE user_templates SET kind = ?, category = ?, icon = ?, title_json = ?, descr_json = ?,
			tags_json = ?, needs_json = ?, library_json = ?, blueprint = ?, author_id = ?, version = version + 1, updated_at = ?
			WHERE id = ?`, p.Kind, p.Category, p.Icon, string(title), string(descr), string(tags), string(needs), lib, string(body),
			p.AuthorID, now, id)
	}
	if err != nil {
		return nil, false, err
	}
	if err := tx.Commit(); err != nil {
		return nil, false, err
	}
	t, err = c.row(ctx, `t.id = ?`, id)
	return t, created, err
}

const templateColumns = `t.id, t.scope, t.orbit_id, t.kind, t.category, t.icon, t.title_json, t.descr_json, t.tags_json,
	t.needs_json, t.library_json, t.blueprint, t.author_id, COALESCE(a.name, ''), t.version, t.created_at, t.updated_at
	FROM user_templates t LEFT JOIN accounts a ON a.id = t.author_id`

func scanTemplate(r interface{ Scan(...any) error }) (*Template, error) {
	var id, scope, orbit, kind, category, icon, title, descr, tags, needs, lib, body, author, authorName string
	var version int
	var created, updated int64
	if err := r.Scan(&id, &scope, &orbit, &kind, &category, &icon, &title, &descr, &tags, &needs, &lib, &body,
		&author, &authorName, &version, &created, &updated); err != nil {
		return nil, err
	}
	g := Gallery{ID: id, Category: category}
	if err := json.Unmarshal([]byte(title), &g.Title); err != nil {
		return nil, err
	}
	if err := json.Unmarshal([]byte(descr), &g.Description); err != nil {
		return nil, err
	}
	if err := json.Unmarshal([]byte(tags), &g.Tags); err != nil || g.Tags == nil {
		g.Tags = []Tag{}
	}
	if err := json.Unmarshal([]byte(needs), &g.Needs); err != nil || g.Needs == nil {
		g.Needs = []string{}
	}
	if lib != "" {
		g.Library = &LibrarySpec{}
		if err := json.Unmarshal([]byte(lib), g.Library); err != nil {
			g.Library = nil
		}
	}
	var doc map[string]any
	if err := json.Unmarshal([]byte(body), &doc); err != nil {
		return nil, err
	}
	ca, ua := time.UnixMilli(created), time.UnixMilli(updated)
	t := &Template{Gallery: g, Kind: kind, AppKind: appKindOf(doc), Source: "user", Scope: scope, Icon: icon, Version: version,
		Author: &Author{ID: author, Name: authorName}, CreatedAt: &ca, UpdatedAt: &ua,
		OrbitID: orbit, AuthorID: author, doc: doc}
	return t, nil
}

func (c *Catalog) row(ctx context.Context, where string, args ...any) (*Template, error) {
	t, err := scanTemplate(c.db.R.QueryRowContext(ctx, `SELECT `+templateColumns+` WHERE `+where, args...))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNoTemplate
	}
	return t, err
}

// List returns what the orbit sees: its own templates and the server's,
// most recently published first.
func (c *Catalog) List(ctx context.Context, orbitID string) ([]*Template, error) {
	rows, err := c.db.R.QueryContext(ctx, `SELECT `+templateColumns+`
		WHERE t.scope = 'instance' OR (t.scope = 'orbit' AND t.orbit_id = ?) ORDER BY t.updated_at DESC LIMIT 1000`, orbitID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []*Template{}
	for rows.Next() {
		t, err := scanTemplate(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// Get returns a template the orbit may see.
func (c *Catalog) Get(ctx context.Context, orbitID, id string) (*Template, error) {
	return c.row(ctx, `t.id = ? AND (t.scope = 'instance' OR t.orbit_id = ?)`, id, orbitID)
}

// Instance returns a template of the server, whatever the orbit.
func (c *Catalog) Instance(ctx context.Context, id string) (*Template, error) {
	return c.row(ctx, `t.id = ? AND t.scope = 'instance'`, id)
}

// Delete removes a template.
func (c *Catalog) Delete(ctx context.Context, id string) error {
	res, err := c.db.W.ExecContext(ctx, `DELETE FROM user_templates WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNoTemplate
	}
	return nil
}

// IsUserID reports whether id names a published template.
func IsUserID(id string) bool { return strings.HasPrefix(id, "o-") || strings.HasPrefix(id, "i-") }

// Libraries returns the ids a settings value (an assistant's config or a
// flow's graph, as JSON) lists under "libraries", in order and without repeats.
func Libraries(raw json.RawMessage) []string {
	var v any
	if json.Unmarshal(raw, &v) != nil {
		return nil
	}
	seen := map[string]bool{}
	var out []string
	var walk func(v any)
	walk = func(v any) {
		switch x := v.(type) {
		case map[string]any:
			if list, ok := x["libraries"].([]any); ok {
				for _, it := range list {
					if id, ok := it.(string); ok && id != "" && !seen[id] {
						seen[id] = true
						out = append(out, id)
					}
				}
			}
			for _, val := range x {
				walk(val)
			}
		case []any:
			for _, val := range x {
				walk(val)
			}
		}
	}
	walk(v)
	return out
}

// NeedsOf lists what the exported blueprint wants from the orbit that uses
// it, as the card's needs.
func NeedsOf(data []byte) []string {
	var b Blueprint
	if yaml.Unmarshal(data, &b) != nil {
		return []string{}
	}
	out := []string{}
	if len(b.Needs.Providers) > 0 {
		out = append(out, "chat_model")
	}
	if len(b.Needs.Libraries) > 0 {
		out = append(out, "knowledge_base")
	}
	if len(b.Needs.Connectors) > 0 {
		out = append(out, "connector")
	}
	return out
}

func (t *Template) String() string { return fmt.Sprintf("%s (%s)", t.ID, t.Scope) }
