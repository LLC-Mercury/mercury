// Package branding keeps an orbit's brand: a logo, a name, an accent colour
// and the switch that hides "Made with Mercury". It applies to everything the
// orbit publishes (public app pages, the website widget, the page behind a
// human-in-the-loop link, public chat links). An app's own page settings win
// over the orbit's brand where both exist, see Resolve.
package branding

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"image"
	"image/jpeg"
	"image/png"
	"io"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"mercury/internal/blob"
	"mercury/internal/filescan"
	"mercury/internal/identity"
	"mercury/internal/store"
)

// MaxLogoBytes is the largest logo file.
const MaxLogoBytes = 512 << 10

// maxLogoPixels bounds raster logos (width and height each).
const maxLogoPixels = 4096

// ErrNoStorage means file storage is not configured, so a logo cannot be kept.
var ErrNoStorage = errors.New("branding: file storage is not available")

// Brand is the orbit's brand as the console edits it.
type Brand struct {
	Name      string `json:"name"`
	AccentHex string `json:"accent_hex"`
	HideLabel bool   `json:"hide_label"`
	// HasLogo and LogoSHA say whether a logo is set and which one; the public
	// URL of the logo carries the hash, so it can be cached for good.
	HasLogo  bool   `json:"has_logo"`
	LogoMime string `json:"logo_mime,omitempty"`
	LogoSize int64  `json:"logo_size,omitempty"`
	LogoSHA  string `json:"logo_sha,omitempty"`
	// UpdatedAt is the time of the last change; it is also part of the ETag.
	UpdatedAt time.Time `json:"updated_at"`

	logoKey string
}

// Service stores brands.
type Service struct {
	db    *store.DB
	ids   *identity.Service
	blobs blob.Store
	scan  *filescan.Service
	now   func() time.Time
}

// New builds the service. blobs may be nil (then a logo cannot be uploaded);
// scan may be nil in tests that do not need the file scan.
func New(db *store.DB, ids *identity.Service, blobs blob.Store, scan *filescan.Service) *Service {
	return &Service{db: db, ids: ids, blobs: blobs, scan: scan, now: time.Now}
}

func validation(field, reason, msg string) error {
	return &identity.ValidationError{Field: field, Reason: reason, Message: msg}
}

func (s *Service) admin(ctx context.Context, orbitID, actor string) error {
	role, err := s.ids.Role(ctx, orbitID, actor)
	if err != nil {
		return err
	}
	if role != identity.RoleOwner && role != identity.RoleAdmin {
		return identity.ErrForbidden
	}
	return nil
}

const cols = `brand_name, accent_hex, hide_label, logo_key, logo_mime, logo_size, logo_sha, updated_at`

func scanBrand(r interface{ Scan(...any) error }) (Brand, error) {
	var b Brand
	var hide int
	var at int64
	if err := r.Scan(&b.Name, &b.AccentHex, &hide, &b.logoKey, &b.LogoMime, &b.LogoSize, &b.LogoSHA, &at); err != nil {
		return Brand{}, err
	}
	b.HideLabel, b.HasLogo = hide == 1, b.logoKey != ""
	if !b.HasLogo {
		b.LogoMime, b.LogoSize, b.LogoSHA = "", 0, ""
	}
	b.UpdatedAt = time.UnixMilli(at)
	return b, nil
}

// Get returns the orbit's brand for any member of the orbit.
func (s *Service) Get(ctx context.Context, orbitID, actor string) (Brand, error) {
	if _, err := s.ids.Role(ctx, orbitID, actor); err != nil {
		return Brand{}, err
	}
	return s.Public(ctx, orbitID)
}

// Public returns the brand without any permission check: for the public
// endpoints and the pages. An orbit that never set anything has the zero Brand.
func (s *Service) Public(ctx context.Context, orbitID string) (Brand, error) {
	b, err := scanBrand(s.db.R.QueryRowContext(ctx, `SELECT `+cols+` FROM orbit_branding WHERE orbit_id = ?`, orbitID))
	if errors.Is(err, sql.ErrNoRows) {
		return Brand{}, nil
	}
	return b, err
}

// Input is what an admin may change besides the logo.
type Input struct {
	Name      string `json:"name"`
	AccentHex string `json:"accent_hex"`
	HideLabel bool   `json:"hide_label"`
}

// CleanName trims and checks a brand name: at most 60 characters, no control
// characters or angle brackets.
func CleanName(v string) (string, error) {
	v = strings.TrimSpace(v)
	if utf8.RuneCountInString(v) > 60 {
		return "", validation("name", "too_long", "the brand name is at most 60 characters")
	}
	for _, r := range v {
		if unicode.IsControl(r) || r == '<' || r == '>' {
			return "", validation("name", "invalid", "the brand name has characters that are not allowed")
		}
	}
	return v, nil
}

// CleanHex checks a colour like #1a2b3c (or #abc) and returns it as lower
// case #rrggbb. Empty stays empty: no brand colour.
func CleanHex(v string) (string, error) {
	v = strings.ToLower(strings.TrimSpace(v))
	if v == "" {
		return "", nil
	}
	if len(v) == 4 && v[0] == '#' {
		v = "#" + string([]byte{v[1], v[1], v[2], v[2], v[3], v[3]})
	}
	if len(v) != 7 || v[0] != '#' {
		return "", validation("accent_hex", "invalid", "use a colour like #1a2b3c")
	}
	for _, c := range v[1:] {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return "", validation("accent_hex", "invalid", "use a colour like #1a2b3c")
		}
	}
	return v, nil
}

// Save changes the name, the colour and the label switch (owners and admins).
// Whether the plan allows hiding the label is the caller's check.
func (s *Service) Save(ctx context.Context, orbitID, actor string, in Input) (Brand, error) {
	if err := s.admin(ctx, orbitID, actor); err != nil {
		return Brand{}, err
	}
	name, err := CleanName(in.Name)
	if err != nil {
		return Brand{}, err
	}
	hex, err := CleanHex(in.AccentHex)
	if err != nil {
		return Brand{}, err
	}
	hide := 0
	if in.HideLabel {
		hide = 1
	}
	now := s.now().UnixMilli()
	_, err = s.db.W.ExecContext(ctx, `INSERT INTO orbit_branding(orbit_id, brand_name, accent_hex, hide_label, updated_by, updated_at) VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT(orbit_id) DO UPDATE SET brand_name = excluded.brand_name, accent_hex = excluded.accent_hex, hide_label = excluded.hide_label,
		updated_by = excluded.updated_by, updated_at = excluded.updated_at`, orbitID, name, hex, hide, actor, now)
	if err != nil {
		return Brand{}, err
	}
	return s.Public(ctx, orbitID)
}

// DetectLogo says what a logo file is by its content: "image/png",
// "image/jpeg", "image/webp" or "image/svg+xml". The name and the type the
// browser sent play no part. SVG files are checked by CheckSVG.
func DetectLogo(data []byte) (string, error) {
	switch {
	case len(data) == 0:
		return "", validation("file", "empty", "the file is empty")
	case len(data) > MaxLogoBytes:
		return "", validation("file", "too_large", "the logo is larger than 512 KB")
	case bytes.HasPrefix(data, []byte("\x89PNG\r\n\x1a\n")):
		cfg, err := png.DecodeConfig(bytes.NewReader(data))
		if err != nil || !pixelsOK(cfg) {
			return "", validation("file", "bad_image", "the picture is damaged or too big")
		}
		return "image/png", nil
	case bytes.HasPrefix(data, []byte("\xff\xd8\xff")):
		cfg, err := jpeg.DecodeConfig(bytes.NewReader(data))
		if err != nil || !pixelsOK(cfg) {
			return "", validation("file", "bad_image", "the picture is damaged or too big")
		}
		return "image/jpeg", nil
	case len(data) > 16 && string(data[0:4]) == "RIFF" && string(data[8:12]) == "WEBP":
		return "image/webp", nil
	}
	if err := CheckSVG(data); err != nil {
		return "", err
	}
	return "image/svg+xml", nil
}

func pixelsOK(c image.Config) bool {
	return c.Width > 0 && c.Height > 0 && c.Width <= maxLogoPixels && c.Height <= maxLogoPixels
}

var logoExt = map[string]string{"image/png": ".png", "image/jpeg": ".jpg", "image/webp": ".webp", "image/svg+xml": ".svg"}

// SetLogo checks, scans and stores a logo (owners and admins). A refused file
// comes back as *filescan.Rejected or a validation error.
func (s *Service) SetLogo(ctx context.Context, orbitID, actor string, data []byte) (Brand, error) {
	if err := s.admin(ctx, orbitID, actor); err != nil {
		return Brand{}, err
	}
	if s.blobs == nil {
		return Brand{}, ErrNoStorage
	}
	mime, err := DetectLogo(data)
	if err != nil {
		return Brand{}, err
	}
	if s.scan != nil {
		if err := s.scan.Check(ctx, filescan.Input{OrbitID: orbitID, ActorID: actor, Name: "logo" + logoExt[mime], Source: "branding",
			Size: int64(len(data)), R: bytes.NewReader(data), Profile: filescan.ProfileDocument, MaxSize: MaxLogoBytes}); err != nil {
			return Brand{}, err
		}
	}
	sum := sha256.Sum256(data)
	sha := hex.EncodeToString(sum[:])
	key := "branding/" + orbitID + "/" + sha
	if err := s.blobs.Put(ctx, key, bytes.NewReader(data), int64(len(data))); err != nil {
		return Brand{}, err
	}
	var old string
	_ = s.db.R.QueryRowContext(ctx, `SELECT logo_key FROM orbit_branding WHERE orbit_id = ?`, orbitID).Scan(&old)
	now := s.now().UnixMilli()
	_, err = s.db.W.ExecContext(ctx, `INSERT INTO orbit_branding(orbit_id, logo_key, logo_mime, logo_size, logo_sha, updated_by, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(orbit_id) DO UPDATE SET logo_key = excluded.logo_key, logo_mime = excluded.logo_mime, logo_size = excluded.logo_size,
		logo_sha = excluded.logo_sha, updated_by = excluded.updated_by, updated_at = excluded.updated_at`,
		orbitID, key, mime, len(data), sha, actor, now)
	if err != nil {
		return Brand{}, err
	}
	if old != "" && old != key {
		_ = s.blobs.Delete(ctx, old)
	}
	return s.Public(ctx, orbitID)
}

// PurgeOrbit removes every stored logo of an orbit that is being deleted (the
// branding row goes with the orbit). Call it after the deletion has committed.
func (s *Service) PurgeOrbit(ctx context.Context, orbitID string) (int, error) {
	if s.blobs == nil || orbitID == "" {
		return 0, nil
	}
	return blob.DeletePrefix(ctx, s.blobs, "branding/"+orbitID+"/")
}

// RemoveLogo drops the logo (owners and admins).
func (s *Service) RemoveLogo(ctx context.Context, orbitID, actor string) (Brand, error) {
	if err := s.admin(ctx, orbitID, actor); err != nil {
		return Brand{}, err
	}
	var old string
	_ = s.db.R.QueryRowContext(ctx, `SELECT logo_key FROM orbit_branding WHERE orbit_id = ?`, orbitID).Scan(&old)
	if _, err := s.db.W.ExecContext(ctx, `UPDATE orbit_branding SET logo_key = '', logo_mime = '', logo_size = 0, logo_sha = '', updated_by = ?, updated_at = ?
		WHERE orbit_id = ?`, actor, s.now().UnixMilli(), orbitID); err != nil {
		return Brand{}, err
	}
	if old != "" && s.blobs != nil {
		_ = s.blobs.Delete(ctx, old)
	}
	return s.Public(ctx, orbitID)
}

// Logo opens the stored logo for the public endpoint. It returns blob.ErrNotFound
// when the orbit has none.
func (s *Service) Logo(ctx context.Context, orbitID string) (rc io.ReadCloser, b Brand, err error) {
	b, err = s.Public(ctx, orbitID)
	if err != nil {
		return nil, b, err
	}
	if !b.HasLogo || s.blobs == nil {
		return nil, b, blob.ErrNotFound
	}
	r, err := s.blobs.Get(ctx, b.logoKey)
	if err != nil {
		return nil, b, err
	}
	return r, b, nil
}

// ETag is the validator of the brand: it changes with every edit.
func (b Brand) ETag() string {
	sum := sha256.Sum256([]byte(b.Name + "\x00" + b.AccentHex + "\x00" + b.LogoSHA + "\x00" + boolStr(b.HideLabel) + "\x00" + b.UpdatedAt.UTC().Format(time.RFC3339Nano)))
	return `"` + hex.EncodeToString(sum[:8]) + `"`
}

func boolStr(v bool) string {
	if v {
		return "1"
	}
	return "0"
}

// Visible is what a visitor's page needs: the brand after the per-app overrides
// and the plan.
type Visible struct {
	Name      string `json:"name,omitempty"`
	LogoURL   string `json:"logo_url,omitempty"`
	AccentHex string `json:"accent_hex,omitempty"`
	// HideLabel hides "Made with Mercury".
	HideLabel bool `json:"hide_label"`
}

// App is the app's own page settings that outrank the orbit's brand.
type App struct {
	// Accent is the app's named colour; "" or "mercury" is the default, which
	// leaves the orbit's colour in place.
	Accent string
	// Icon is the app's emoji; when set it stands in for the orbit's logo.
	Icon string
	// ShowLabel is the app's own "Powered by Mercury" switch (true by default).
	ShowLabel bool
}

// Resolve merges the orbit's brand with an app's settings.
//
//   - The app's colour wins over the brand colour when the app chose one other
//     than the default.
//   - The app's emoji icon wins over the logo.
//   - The label shows only when both the app and the orbit allow it: an app
//     that turned it off keeps it off; an orbit that hides it hides it on
//     every app. canHide says whether the orbit's plan permits hiding at all.
func Resolve(orbitID string, b Brand, a App, canHide bool) Visible {
	v := Visible{Name: b.Name, AccentHex: b.AccentHex}
	if a.Accent != "" && a.Accent != "mercury" {
		v.AccentHex = ""
	}
	if b.HasLogo && a.Icon == "" {
		v.LogoURL = LogoPath(orbitID, b)
	}
	v.HideLabel = !a.ShowLabel || (b.HideLabel && canHide)
	return v
}

// LogoPath is the public address of the logo; the hash makes it immutable.
func LogoPath(orbitID string, b Brand) string {
	return "/api/v1/brand/" + orbitID + "/logo?v=" + b.LogoSHA[:min(12, len(b.LogoSHA))]
}
