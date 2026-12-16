package branding

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"strings"
	"testing"

	"mercury/internal/blob"
	"mercury/internal/filescan"
	"mercury/internal/identity"
	"mercury/internal/secrets"
	"mercury/internal/store"
	"mercury/internal/store/storetest"
)

func pngBytes(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	img.Set(0, 0, color.RGBA{R: 200, A: 255})
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func jpegBytes(t *testing.T) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := jpeg.Encode(&b, image.NewRGBA(image.Rect(0, 0, 16, 16)), nil); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

const okSVG = `<?xml version="1.0"?><svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 10 10"><defs><linearGradient id="g"><stop offset="0" stop-color="#fff"/></linearGradient></defs><style>.a{fill:url(#g)}</style><path class="a" d="M0 0h10v10z"/><use href="#g"/></svg>`

func TestSVGSafety(t *testing.T) {
	if err := CheckSVG([]byte(okSVG)); err != nil {
		t.Fatalf("a plain drawing must pass: %v", err)
	}
	bad := map[string]string{
		"script":        `<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`,
		"onload":        `<svg xmlns="http://www.w3.org/2000/svg" onload="alert(1)"><rect/></svg>`,
		"onclick":       `<svg xmlns="http://www.w3.org/2000/svg"><rect onclick="x()"/></svg>`,
		"foreignObject": `<svg xmlns="http://www.w3.org/2000/svg"><foreignObject><div/></foreignObject></svg>`,
		"image":         `<svg xmlns="http://www.w3.org/2000/svg"><image href="http://evil/x.png"/></svg>`,
		"anchor":        `<svg xmlns="http://www.w3.org/2000/svg"><a href="javascript:alert(1)"><rect/></a></svg>`,
		"use external":  `<svg xmlns="http://www.w3.org/2000/svg"><use href="http://evil/x.svg#a"/></svg>`,
		"xlink":         `<svg xmlns="http://www.w3.org/2000/svg" xmlns:xlink="http://www.w3.org/1999/xlink"><use xlink:href="https://evil/x.svg#a"/></svg>`,
		"import":        `<svg xmlns="http://www.w3.org/2000/svg"><style>@import url(http://evil/x.css);</style></svg>`,
		"css url":       `<svg xmlns="http://www.w3.org/2000/svg"><style>.a{fill:url(http://evil/x)}</style></svg>`,
		"style attr":    `<svg xmlns="http://www.w3.org/2000/svg"><rect style="fill:url('http://evil/x')"/></svg>`,
		"fill url":      `<svg xmlns="http://www.w3.org/2000/svg"><rect fill="url(https://evil/x)"/></svg>`,
		"doctype":       `<!DOCTYPE svg [<!ENTITY x "y">]><svg xmlns="http://www.w3.org/2000/svg"/>`,
		"pi":            `<?xml-stylesheet href="http://evil/x.css"?><svg xmlns="http://www.w3.org/2000/svg"/>`,
		"not svg":       `<html><body/></html>`,
		"iframe":        `<svg xmlns="http://www.w3.org/2000/svg"><iframe src="x"/></svg>`,
		"animate":       `<svg xmlns="http://www.w3.org/2000/svg"><a><animate attributeName="href" values="javascript:alert(1)"/></a></svg>`,
		"upper script":  `<svg xmlns="http://www.w3.org/2000/svg"><SCRIPT>1</SCRIPT></svg>`,
		"broken":        `<svg xmlns="http://www.w3.org/2000/svg"><rect></svg>`,
		"text":          `just some text`,
	}
	for name, doc := range bad {
		if err := CheckSVG([]byte(doc)); err == nil {
			t.Errorf("%s: must be refused", name)
		}
	}
}

func TestDetectLogo(t *testing.T) {
	cases := []struct {
		name string
		data []byte
		mime string
		fail bool
	}{
		{"png", pngBytes(t, 8, 8), "image/png", false},
		{"jpeg", jpegBytes(t), "image/jpeg", false},
		{"webp", append([]byte("RIFF\x24\x00\x00\x00WEBPVP8 "), make([]byte, 24)...), "image/webp", false},
		{"svg", []byte(okSVG), "image/svg+xml", false},
		{"gif", []byte("GIF89a\x01\x00\x01\x00\x00\x00\x00;"), "", true},
		{"exe", append([]byte("MZ"), make([]byte, 100)...), "", true},
		{"empty", nil, "", true},
		{"huge png", pngBytes(t, 5000, 2), "", true},
		{"too big", bytes.Repeat([]byte{0x89}, MaxLogoBytes+1), "", true},
	}
	for _, c := range cases {
		m, err := DetectLogo(c.data)
		if c.fail != (err != nil) || m != c.mime {
			t.Errorf("%s: got %q, %v", c.name, m, err)
		}
	}
	// A PNG header followed by junk is not a picture.
	if _, err := DetectLogo(append([]byte("\x89PNG\r\n\x1a\n"), 1, 2, 3)); err == nil {
		t.Error("a damaged PNG must be refused")
	}
}

func TestCleanInputs(t *testing.T) {
	for in, want := range map[string]string{"#ABCDEF": "#abcdef", " #1a2b3c ": "#1a2b3c", "#fa0": "#ffaa00", "": ""} {
		if got, err := CleanHex(in); err != nil || got != want {
			t.Errorf("hex %q: %q %v", in, got, err)
		}
	}
	for _, in := range []string{"red", "#12345", "#gggggg", "123456", "#1234567", "rgb(1,2,3)", "#12 456"} {
		if _, err := CleanHex(in); err == nil {
			t.Errorf("hex %q must fail", in)
		}
	}
	if n, err := CleanName("  Acme  "); err != nil || n != "Acme" {
		t.Errorf("name: %q %v", n, err)
	}
	for _, in := range []string{strings.Repeat("я", 61), "<b>x</b>", "a\x00b", "a\nb"} {
		if _, err := CleanName(in); err == nil {
			t.Errorf("name %q must fail", in)
		}
	}
}

func TestResolvePrecedence(t *testing.T) {
	b := Brand{Name: "Acme", AccentHex: "#112233", HideLabel: true, HasLogo: true, LogoSHA: "abcdef0123456789"}
	// Nothing set on the app: the orbit's brand shows, and the label is hidden.
	v := Resolve("o1", b, App{Accent: "mercury", ShowLabel: true}, true)
	if v.Name != "Acme" || v.AccentHex != "#112233" || !v.HideLabel || !strings.HasPrefix(v.LogoURL, "/api/v1/brand/o1/logo?v=abcdef") {
		t.Fatalf("orbit brand: %+v", v)
	}
	// The app's own colour and emoji win over the orbit's colour and logo.
	v = Resolve("o1", b, App{Accent: "ocean", Icon: "🛟", ShowLabel: true}, true)
	if v.AccentHex != "" || v.LogoURL != "" || v.Name != "Acme" {
		t.Fatalf("app overrides: %+v", v)
	}
	// The plan does not allow hiding: the label stays.
	if v = Resolve("o1", b, App{ShowLabel: true}, false); v.HideLabel {
		t.Fatal("a plan without the feature keeps the label")
	}
	// An app that turned the label off keeps it off whatever the orbit says.
	if v = Resolve("o1", Brand{}, App{ShowLabel: false}, true); !v.HideLabel {
		t.Fatal("the app's own switch wins")
	}
	// No orbit brand and nothing on the app: the label shows, nothing else.
	if v = Resolve("o1", Brand{}, App{ShowLabel: true}, true); v.HideLabel || v.Name != "" || v.LogoURL != "" || v.AccentHex != "" {
		t.Fatalf("empty: %+v", v)
	}
}

func TestETagChanges(t *testing.T) {
	a := Brand{Name: "A"}
	b := a
	b.AccentHex = "#000000"
	c := a
	c.LogoSHA = "x"
	d := a
	d.HideLabel = true
	seen := map[string]bool{a.ETag(): true}
	for _, x := range []Brand{b, c, d} {
		if seen[x.ETag()] {
			t.Fatal("every edit changes the ETag")
		}
		seen[x.ETag()] = true
	}
	if a.ETag() != (Brand{Name: "A"}).ETag() {
		t.Fatal("the ETag is stable")
	}
}

type fixture struct {
	svc          *Service
	blobs        blob.Store
	db           *store.DB
	owner, admin string
	editor       string
	orbit        string
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	ctx := context.Background()
	db, err := storetest.Open(ctx, t, "branding.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err := db.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	key := make([]byte, 32)
	_, _ = rand.Read(key)
	kr, _ := secrets.NewKeyring(key)
	ids, err := identity.NewService(db, kr, identity.NewPasswordHasher(2), nil)
	if err != nil {
		t.Fatal(err)
	}
	f := &fixture{db: db, blobs: blob.NewFS(t.TempDir())}
	f.svc = New(db, ids, f.blobs, filescan.New(db, ids, filescan.Options{}))
	reg := func(email string) string {
		sess, err := ids.Register(ctx, identity.RegisterInput{Email: email, Password: "correct horse", Name: "N", Locale: "en"}, identity.ClientMeta{})
		if err != nil {
			t.Fatal(err)
		}
		return sess.Account.ID
	}
	f.owner = reg("o@example.com")
	f.admin, f.editor = reg("a@example.com"), reg("e@example.com")
	orbits, err := ids.ListOrbits(ctx, f.owner)
	if err != nil || len(orbits) == 0 {
		t.Fatalf("orbits: %v %v", orbits, err)
	}
	f.orbit = orbits[0].ID
	for acc, role := range map[string]string{f.admin: identity.RoleAdmin, f.editor: identity.RoleEditor} {
		if _, err := db.W.ExecContext(ctx, `INSERT INTO orbit_members(orbit_id, account_id, role, joined_at) VALUES (?, ?, ?, 0)`, f.orbit, acc, role); err != nil {
			t.Fatal(err)
		}
	}
	return f
}

func TestServiceSaveAndLogo(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()

	if _, err := f.svc.Save(ctx, f.orbit, f.editor, Input{Name: "X"}); !errors.Is(err, identity.ErrForbidden) {
		t.Fatalf("an editor cannot change the brand: %v", err)
	}
	if _, err := f.svc.Get(ctx, f.orbit, f.editor); err != nil {
		t.Fatalf("a member may read it: %v", err)
	}
	b, err := f.svc.Save(ctx, f.orbit, f.admin, Input{Name: " Acme ", AccentHex: "#ABC", HideLabel: true})
	if err != nil || b.Name != "Acme" || b.AccentHex != "#aabbcc" || !b.HideLabel || b.HasLogo {
		t.Fatalf("save: %+v %v", b, err)
	}
	if _, err := f.svc.Save(ctx, f.orbit, f.admin, Input{AccentHex: "blue"}); err == nil {
		t.Fatal("a bad colour is refused")
	}

	// Upload scan: a PNG goes in; a program renamed to a logo does not.
	logo := pngBytes(t, 32, 32)
	b, err = f.svc.SetLogo(ctx, f.orbit, f.owner, logo)
	if err != nil || !b.HasLogo || b.LogoMime != "image/png" || b.LogoSize != int64(len(logo)) || b.Name != "Acme" {
		t.Fatalf("set logo: %+v %v", b, err)
	}
	rc, got, err := f.svc.Logo(ctx, f.orbit)
	if err != nil {
		t.Fatal(err)
	}
	data := new(bytes.Buffer)
	_, _ = data.ReadFrom(rc)
	rc.Close()
	if !bytes.Equal(data.Bytes(), logo) || got.LogoSHA != b.LogoSHA {
		t.Fatal("the stored logo is what was uploaded")
	}
	if _, err := f.svc.SetLogo(ctx, f.orbit, f.editor, logo); !errors.Is(err, identity.ErrForbidden) {
		t.Fatalf("an editor cannot upload: %v", err)
	}
	for name, bad := range map[string][]byte{"exe": append([]byte("MZ\x90\x00"), make([]byte, 200)...), "script svg": []byte(`<svg xmlns="http://www.w3.org/2000/svg"><script/></svg>`), "gif": []byte("GIF89a....")} {
		if _, err := f.svc.SetLogo(ctx, f.orbit, f.owner, bad); err == nil {
			t.Errorf("%s must be refused", name)
		}
	}
	// A clean SVG replaces the PNG, and the old file is removed from storage.
	svg := []byte(`<svg xmlns="http://www.w3.org/2000/svg"><rect/></svg>`)
	if _, err := f.svc.SetLogo(ctx, f.orbit, f.owner, svg); err != nil {
		t.Fatalf("a clean svg: %v", err)
	}
	if keys := listKeys(t, f.blobs); len(keys) != 1 {
		t.Fatalf("the old logo file is removed: %v", keys)
	}

	b, err = f.svc.RemoveLogo(ctx, f.orbit, f.admin)
	if err != nil || b.HasLogo || b.LogoSHA != "" || b.Name != "Acme" {
		t.Fatalf("remove: %+v %v", b, err)
	}
	if _, _, err := f.svc.Logo(ctx, f.orbit); !errors.Is(err, blob.ErrNotFound) {
		t.Fatalf("no logo: %v", err)
	}
	if keys := listKeys(t, f.blobs); len(keys) != 0 {
		t.Fatalf("the file is deleted: %v", keys)
	}
}

func TestScanVerdictIsReported(t *testing.T) {
	f := newFixture(t)
	// The scan service the logo goes through refuses programs by content.
	var rej *filescan.Rejected
	err := f.svc.scan.Check(context.Background(), filescan.Input{OrbitID: f.orbit, Name: "logo.png", Source: "branding",
		Size: 4, R: bytes.NewReader([]byte("MZ\x90\x00")), Profile: filescan.ProfileDocument})
	if !errors.As(err, &rej) {
		t.Fatalf("scan: %v", err)
	}
}

func listKeys(t *testing.T, s blob.Store) []string {
	t.Helper()
	var keys []string
	if err := s.List(context.Background(), "", func(k string) error { keys = append(keys, k); return nil }); err != nil {
		t.Fatal(err)
	}
	return keys
}

func TestNoStorage(t *testing.T) {
	f := newFixture(t)
	f.svc.blobs = nil
	if _, err := f.svc.SetLogo(context.Background(), f.orbit, f.owner, pngBytes(t, 8, 8)); !errors.Is(err, ErrNoStorage) {
		t.Fatalf("no storage: %v", err)
	}
}
