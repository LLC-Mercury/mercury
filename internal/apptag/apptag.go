// Package apptag keeps the tags of an orbit's apps. A tag is a short label
// with an optional colour; an assistant (of any kind: chat, text generator,
// agent) or a flow can carry several. Tags are for finding apps in the
// console; they change nothing about how an app runs.
//
// Who may do what: any editor creates tags and tags apps; renaming,
// recolouring and deleting a tag changes what every member sees, so those
// need an admin. Viewers only read.
package apptag

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"mercury/internal/identity"
	"mercury/internal/store"
)

// Limits.
const (
	MaxPerOrbit = 100
	MaxPerApp   = 10
	MaxName     = 32
)

// Palette is the fixed set of tag colours ("" means no colour).
var Palette = []string{"gray", "red", "orange", "yellow", "green", "teal", "blue", "purple", "pink"}

// Kind says which table of apps a tag link points at.
type Kind string

// The two kinds of app. Assistants cover chat assistants, text generators and agents.
const (
	Assistant Kind = "assistant"
	Flow      Kind = "flow"
)

// Errors with their own meaning for the API.
var (
	ErrNameTaken   = errors.New("a tag with this name already exists")
	ErrTooManyTags = errors.New("the orbit has too many tags")
)

// Roles answers "what is this account's role in this orbit".
type Roles interface {
	Role(ctx context.Context, orbitID, accountID string) (string, error)
}

var rank = map[string]int{identity.RoleViewer: 1, identity.RoleEditor: 2, identity.RoleAdmin: 3, identity.RoleOwner: 4}

// Tag is a label of an orbit.
type Tag struct {
	ID        string    `json:"id"`
	OrbitID   string    `json:"orbit_id"`
	Name      string    `json:"name"`
	Color     string    `json:"color"`
	Apps      int       `json:"apps"`
	CreatedAt time.Time `json:"created_at"`
}

// Service stores tags.
type Service struct {
	db    *store.DB
	roles Roles
	now   func() time.Time
}

// New builds the service.
func New(db *store.DB, roles Roles) *Service {
	return &Service{db: db, roles: roles, now: time.Now}
}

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

func invalid(field, reason, msg string) error {
	return &identity.ValidationError{Field: field, Reason: reason, Message: msg}
}

func table(k Kind) (tbl, link, col string, err error) {
	switch k {
	case Assistant:
		return "assistants", "assistant_tags", "assistant_id", nil
	case Flow:
		return "flows", "flow_tags", "flow_id", nil
	}
	return "", "", "", identity.ErrNotFound
}

// CleanName trims a tag name and checks its length.
func CleanName(v string) (string, error) {
	v = strings.Join(strings.Fields(v), " ")
	switch n := utf8.RuneCountInString(v); {
	case n == 0:
		return "", invalid("name", "required", "required")
	case n > MaxName:
		return "", invalid("name", "too_long", "at most 32 characters")
	}
	return v, nil
}

func cleanColor(c string) (string, error) {
	c = strings.ToLower(strings.TrimSpace(c))
	if c == "" {
		return "", nil
	}
	for _, p := range Palette {
		if p == c {
			return c, nil
		}
	}
	return "", invalid("color", "invalid", "choose a colour from the palette")
}

func key(name string) string { return strings.ToLower(name) }

// List returns the orbit's tags by name, each with the number of apps using it.
func (s *Service) List(ctx context.Context, orbitID, actor string) ([]Tag, error) {
	if err := s.require(ctx, orbitID, actor, identity.RoleViewer); err != nil {
		return nil, err
	}
	rows, err := s.db.R.QueryContext(ctx, `SELECT t.id, t.orbit_id, t.name, t.color, t.created_at,
		(SELECT COUNT(*) FROM assistant_tags l WHERE l.tag_id = t.id) + (SELECT COUNT(*) FROM flow_tags l WHERE l.tag_id = t.id)
		FROM app_tags t WHERE t.orbit_id = ? ORDER BY t.name_key`, orbitID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []Tag{}
	for rows.Next() {
		var t Tag
		var at int64
		if err := rows.Scan(&t.ID, &t.OrbitID, &t.Name, &t.Color, &at, &t.Apps); err != nil {
			return nil, err
		}
		t.CreatedAt = time.UnixMilli(at)
		out = append(out, t)
	}
	return out, rows.Err()
}

func (s *Service) get(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, orbitID, id string) (*Tag, error) {
	var t Tag
	var at int64
	err := q.QueryRowContext(ctx, `SELECT id, orbit_id, name, color, created_at FROM app_tags WHERE id = ? AND orbit_id = ?`, id, orbitID).
		Scan(&t.ID, &t.OrbitID, &t.Name, &t.Color, &at)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, identity.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	t.CreatedAt = time.UnixMilli(at)
	return &t, nil
}

// Create makes a tag. An editor may.
func (s *Service) Create(ctx context.Context, orbitID, actor, name, color string) (*Tag, error) {
	if err := s.require(ctx, orbitID, actor, identity.RoleEditor); err != nil {
		return nil, err
	}
	name, err := CleanName(name)
	if err != nil {
		return nil, err
	}
	color, err = cleanColor(color)
	if err != nil {
		return nil, err
	}
	return s.insert(ctx, orbitID, actor, name, color)
}

func (s *Service) insert(ctx context.Context, orbitID, actor, name, color string) (*Tag, error) {
	id := uuid.Must(uuid.NewV7()).String()
	err := s.db.Tx(ctx, func(tx *sql.Tx) error {
		var n int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM app_tags WHERE orbit_id = ?`, orbitID).Scan(&n); err != nil {
			return err
		}
		if n >= MaxPerOrbit {
			return ErrTooManyTags
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO app_tags(id, orbit_id, name, name_key, color, created_by, created_at)
			VALUES (?, ?, ?, ?, ?, ?, ?)`, id, orbitID, name, key(name), color, actor, s.now().UnixMilli())
		return err
	})
	if store.IsUniqueViolation(err) {
		return nil, ErrNameTaken
	}
	if err != nil {
		return nil, err
	}
	return s.get(ctx, s.db.R, orbitID, id)
}

// Update renames or recolours a tag. An admin may.
func (s *Service) Update(ctx context.Context, orbitID, actor, id string, name, color *string) (*Tag, error) {
	if err := s.require(ctx, orbitID, actor, identity.RoleAdmin); err != nil {
		return nil, err
	}
	err := s.db.Tx(ctx, func(tx *sql.Tx) error {
		t, err := s.get(ctx, tx, orbitID, id)
		if err != nil {
			return err
		}
		n, c := t.Name, t.Color
		if name != nil {
			if n, err = CleanName(*name); err != nil {
				return err
			}
		}
		if color != nil {
			if c, err = cleanColor(*color); err != nil {
				return err
			}
		}
		_, err = tx.ExecContext(ctx, `UPDATE app_tags SET name = ?, name_key = ?, color = ? WHERE id = ? AND orbit_id = ?`,
			n, key(n), c, id, orbitID)
		return err
	})
	if store.IsUniqueViolation(err) {
		return nil, ErrNameTaken
	}
	if err != nil {
		return nil, err
	}
	return s.get(ctx, s.db.R, orbitID, id)
}

// Delete removes a tag; the apps lose it. An admin may.
func (s *Service) Delete(ctx context.Context, orbitID, actor, id string) error {
	if err := s.require(ctx, orbitID, actor, identity.RoleAdmin); err != nil {
		return err
	}
	res, err := s.db.W.ExecContext(ctx, `DELETE FROM app_tags WHERE id = ? AND orbit_id = ?`, id, orbitID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return identity.ErrNotFound
	}
	return nil
}

// SetAppTags replaces the tags of one app and returns the ids now set. An
// editor may. Unknown tags (or tags of another orbit) are refused.
func (s *Service) SetAppTags(ctx context.Context, orbitID, actor string, kind Kind, appID string, tagIDs []string) ([]string, error) {
	if err := s.require(ctx, orbitID, actor, identity.RoleEditor); err != nil {
		return nil, err
	}
	tbl, link, col, err := table(kind)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	ids := []string{}
	for _, id := range tagIDs {
		if !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	if len(ids) > MaxPerApp {
		return nil, invalid("tag_ids", "too_many", "an app has at most 10 tags")
	}
	var out []string
	err = s.db.Tx(ctx, func(tx *sql.Tx) error {
		out = nil
		var one int
		err := tx.QueryRowContext(ctx, `SELECT 1 FROM `+tbl+` WHERE id = ? AND orbit_id = ?`, appID, orbitID).Scan(&one)
		if errors.Is(err, sql.ErrNoRows) {
			return identity.ErrNotFound
		}
		if err != nil {
			return err
		}
		for _, id := range ids {
			err := tx.QueryRowContext(ctx, `SELECT 1 FROM app_tags WHERE id = ? AND orbit_id = ?`, id, orbitID).Scan(&one)
			if errors.Is(err, sql.ErrNoRows) {
				return invalid("tag_ids", "unknown", "no such tag")
			}
			if err != nil {
				return err
			}
		}
		//nolint:gosec // only placeholders and fixed identifiers are concatenated; values are bound arguments
		if _, err := tx.ExecContext(ctx, `DELETE FROM `+link+` WHERE `+col+` = ?`, appID); err != nil {
			return err
		}
		for _, id := range ids {
			//nolint:gosec // only placeholders and fixed identifiers are concatenated; values are bound arguments
			if _, err := tx.ExecContext(ctx, `INSERT INTO `+link+`(`+col+`, tag_id) VALUES (?, ?)`, appID, id); err != nil {
				return err
			}
		}
		out = append([]string{}, ids...)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// Ensure finds the orbit's tags by name, case-insensitively, and creates the
// ones that are missing. It is for imports: names that are not valid, or that
// do not fit under the orbit's limit, are returned in skipped. At most ten
// names are read.
func (s *Service) Ensure(ctx context.Context, orbitID, actor string, names []string) (ids, skipped []string, err error) {
	if err := s.require(ctx, orbitID, actor, identity.RoleEditor); err != nil {
		return nil, nil, err
	}
	ids, skipped = []string{}, []string{}
	seen := map[string]bool{}
	for _, raw := range names {
		name, err := CleanName(raw)
		if err != nil {
			skipped = append(skipped, raw)
			continue
		}
		if seen[key(name)] {
			continue
		}
		seen[key(name)] = true
		if len(ids) >= MaxPerApp {
			skipped = append(skipped, name)
			continue
		}
		var id string
		err = s.db.R.QueryRowContext(ctx, `SELECT id FROM app_tags WHERE orbit_id = ? AND name_key = ?`, orbitID, key(name)).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			var t *Tag
			t, err = s.insert(ctx, orbitID, actor, name, "")
			if errors.Is(err, ErrNameTaken) { // made by someone else meanwhile
				err = s.db.R.QueryRowContext(ctx, `SELECT id FROM app_tags WHERE orbit_id = ? AND name_key = ?`, orbitID, key(name)).Scan(&id)
			} else if errors.Is(err, ErrTooManyTags) {
				skipped = append(skipped, name)
				continue
			} else if err == nil {
				id = t.ID
			}
		}
		if err != nil {
			return nil, nil, err
		}
		ids = append(ids, id)
	}
	return ids, skipped, nil
}

// Querier is what the lookups below read through.
type Querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// IDs returns the tag ids of every app of the orbit that has tags, keyed by
// app id. The services use it to fill their list responses.
func IDs(ctx context.Context, q Querier, orbitID string, kind Kind) (map[string][]string, error) {
	tbl, link, col, err := table(kind)
	if err != nil {
		return nil, err
	}
	rows, err := q.QueryContext(ctx, `SELECT l.`+col+`, l.tag_id FROM `+link+` l
		JOIN `+tbl+` a ON a.id = l.`+col+` JOIN app_tags t ON t.id = l.tag_id
		WHERE a.orbit_id = ? ORDER BY l.`+col+`, t.name_key`, orbitID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := map[string][]string{}
	for rows.Next() {
		var app, tag string
		if err := rows.Scan(&app, &tag); err != nil {
			return nil, err
		}
		out[app] = append(out[app], tag)
	}
	return out, rows.Err()
}

// IDsOf returns the tag ids of one app (never nil).
func IDsOf(ctx context.Context, q Querier, kind Kind, appID string) ([]string, error) {
	_, link, col, err := table(kind)
	if err != nil {
		return nil, err
	}
	rows, err := q.QueryContext(ctx, `SELECT l.tag_id FROM `+link+` l JOIN app_tags t ON t.id = l.tag_id
		WHERE l.`+col+` = ? ORDER BY t.name_key`, appID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// Names returns the tag names of one app, for a blueprint.
func Names(ctx context.Context, q Querier, kind Kind, appID string) ([]string, error) {
	_, link, col, err := table(kind)
	if err != nil {
		return nil, err
	}
	rows, err := q.QueryContext(ctx, `SELECT t.name FROM `+link+` l JOIN app_tags t ON t.id = l.tag_id
		WHERE l.`+col+` = ? ORDER BY t.name_key`, appID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []string{}
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}
