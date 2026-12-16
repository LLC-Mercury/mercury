package filescan

import (
	"archive/zip"
	"bytes"
	"compress/flate"
	"compress/gzip"
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"io"
	"log/slog"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"mercury/internal/identity"
	"mercury/internal/secrets"
	"mercury/internal/store/storetest"
)

type fixture struct {
	svc             *Service
	ids             *identity.Service
	orbit, admin    string
	viewer, viewer2 string
}

func newFixture(t *testing.T, opt Options) *fixture {
	t.Helper()
	ctx := context.Background()
	db, err := storetest.Open(ctx, t, "scan.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err := db.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	key := make([]byte, 32)
	rand.Read(key)
	kr, _ := secrets.NewKeyring(key)
	ids, err := identity.NewService(db, kr, identity.NewPasswordHasher(2), nil)
	if err != nil {
		t.Fatal(err)
	}
	ann, err := ids.Register(ctx, identity.RegisterInput{Email: "ann@example.com", Password: "correct horse", Name: "Ann"}, identity.ClientMeta{})
	if err != nil {
		t.Fatal(err)
	}
	orbits, err := ids.ListOrbits(ctx, ann.Account.ID)
	if err != nil {
		t.Fatal(err)
	}
	opt.Log = slog.New(slog.DiscardHandler)
	f := &fixture{svc: New(db, ids, opt), ids: ids, orbit: orbits[0].ID, admin: ann.Account.ID}
	return f
}

// --- crafted files ---------------------------------------------------------

func makeZip(t *testing.T, files map[string][]byte, order ...string) []byte {
	t.Helper()
	var b bytes.Buffer
	zw := zip.NewWriter(&b)
	names := order
	if names == nil {
		for n := range files {
			names = append(names, n)
		}
	}
	for _, n := range names {
		w, err := zw.Create(n)
		if err != nil {
			t.Fatal(err)
		}
		w.Write(files[n])
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func docx(t *testing.T, extra map[string][]byte) []byte {
	files := map[string][]byte{"[Content_Types].xml": []byte("<Types/>"), "word/document.xml": []byte("<w:document>hello</w:document>"), "_rels/.rels": []byte("<Relationships/>")}
	for k, v := range extra {
		files[k] = v
	}
	return makeZip(t, files)
}

func gz(t *testing.T, data []byte) []byte {
	var b bytes.Buffer
	zw := gzip.NewWriter(&b)
	zw.Write(data)
	zw.Close()
	return b.Bytes()
}

func peFile() []byte {
	b := make([]byte, 256)
	copy(b, "MZ")
	binary.LittleEndian.PutUint32(b[0x3c:], 0x80)
	copy(b[0x80:], "PE\x00\x00")
	return b
}

func ole() []byte {
	b := append([]byte("\xd0\xcf\x11\xe0\xa1\xb1\x1a\xe1"), make([]byte, 2000)...)
	return b
}

func (f *fixture) check(t *testing.T, name string, data []byte, profile Profile) *Rejected {
	t.Helper()
	err := f.svc.Check(context.Background(), Input{OrbitID: f.orbit, ActorID: f.admin, Name: name, Source: "library",
		Size: int64(len(data)), R: bytes.NewReader(data), Profile: profile})
	if err == nil {
		return nil
	}
	var rej *Rejected
	if !errors.As(err, &rej) {
		t.Fatalf("%s: not a verdict: %v", name, err)
	}
	return rej
}

func wantRule(t *testing.T, f *fixture, name string, data []byte, rule string) {
	t.Helper()
	rej := f.check(t, name, data, ProfileDocument)
	if rule == "" {
		if rej != nil {
			t.Errorf("%s: unexpectedly rejected: %s (%s)", name, rej.Rule, rej.Reason)
		}
		return
	}
	if rej == nil || rej.Rule != rule {
		t.Errorf("%s: got %v, want rule %s", name, rej, rule)
	}
}

func TestBuiltinRules(t *testing.T) {
	f := newFixture(t, Options{})
	pdf := []byte("%PDF-1.7\n1 0 obj\n<<>>\nendobj\n%%EOF")
	png := append([]byte("\x89PNG\r\n\x1a\n"), make([]byte, 50)...)

	// Clean files of every supported family pass.
	wantRule(t, f, "report.pdf", pdf, "")
	wantRule(t, f, "notes.txt", []byte("Привет, мир\nline two\n"), "")
	wantRule(t, f, "data.csv", []byte("a,b\n1,2\n"), "")
	wantRule(t, f, "cp1251.txt", []byte("\xcf\xf0\xe8\xe2\xe5\xf2 \xec\xe8\xf0"), "")
	wantRule(t, f, "utf16.txt", append([]byte{0xff, 0xfe}, []byte("h\x00i\x00")...), "")
	wantRule(t, f, "letter.docx", docx(t, nil), "")
	wantRule(t, f, "old.doc", ole(), "")
	wantRule(t, f, "scan.png", png, "")
	wantRule(t, f, "unknown.abc", []byte("anything text"), "")
	wantRule(t, f, "Мой отчёт (1).pdf", pdf, "")

	// Programs and scripts, whatever they are called.
	wantRule(t, f, "invoice.pdf", peFile(), RuleExecutable)
	wantRule(t, f, "invoice.pdf", append([]byte("\x7fELF"), make([]byte, 64)...), RuleExecutable)
	wantRule(t, f, "invoice.docx", append([]byte("\xcf\xfa\xed\xfe"), make([]byte, 64)...), RuleExecutable)
	wantRule(t, f, "notes.txt", []byte("#!/bin/sh\nrm -rf /\n"), RuleScript)
	wantRule(t, f, "setup.exe", []byte("harmless text"), RuleExecutable)
	wantRule(t, f, "report.pdf.exe", pdf, RuleExecutable)
	wantRule(t, f, "report.pdf.exe . ", pdf, RuleExecutable)
	wantRule(t, f, "run.BAT", []byte("echo hi"), RuleExecutable)
	wantRule(t, f, "x.ps1", []byte("Write-Host hi"), RuleExecutable)
	wantRule(t, f, "evil.jar", makeZip(t, map[string][]byte{"a.class": []byte("x")}), RuleExecutable)

	// Declared type against content.
	wantRule(t, f, "report.pdf", []byte("just some text, not a pdf"), RuleTypeMismatch)
	wantRule(t, f, "report.pdf", docx(t, nil), RuleTypeMismatch)
	wantRule(t, f, "photo.png", pdf, RuleTypeMismatch)
	wantRule(t, f, "notes.txt", pdf, RuleTypeMismatch)
	wantRule(t, f, "notes.txt", docx(t, nil), RuleTypeMismatch)
	wantRule(t, f, "data.csv", append([]byte("a,b\n"), make([]byte, 100)...), RuleTypeMismatch)
	wantRule(t, f, "letter.docx", []byte("plain text pretending"), RuleTypeMismatch)
	wantRule(t, f, "letter.docx", makeZip(t, map[string][]byte{"readme.txt": []byte("x")}), RuleTypeMismatch) // a zip, not a Word file
	wantRule(t, f, "sheet.xlsx", docx(t, nil), RuleTypeMismatch)

	// Names built to fool.
	wantRule(t, f, "report‮fdp.exe", pdf, RuleBadName)
	wantRule(t, f, "a\x00b.pdf", pdf, RuleBadName)
	wantRule(t, f, "", pdf, RuleBadName)

	// The size limit.
	rej := func() *Rejected {
		err := f.svc.Check(context.Background(), Input{OrbitID: f.orbit, Name: "big.txt", Size: 100, R: bytes.NewReader(make([]byte, 100)), MaxSize: 50})
		var r *Rejected
		errors.As(err, &r)
		return r
	}()
	if rej == nil || rej.Rule != RuleTooLarge {
		t.Errorf("size: %v", rej)
	}
}

func TestArchiveRules(t *testing.T) {
	f := newFixture(t, Options{})

	// An archive bomb: a few kilobytes that unpack to 600 MB of zeros, written
	// with raw deflate so the test stays light on memory.
	bomb := func(entries int, size int64) []byte {
		var b bytes.Buffer
		zw := zip.NewWriter(&b)
		zw.RegisterCompressor(zip.Deflate, func(w io.Writer) (io.WriteCloser, error) { return flate.NewWriter(w, flate.BestCompression) })
		for i := 0; i < entries; i++ {
			w, _ := zw.Create("word/part" + strings.Repeat("x", i%7) + string(rune('a'+i%26)) + string(rune('a'+i/26%26)) + ".xml")
			zeros := make([]byte, 1<<20)
			for n := int64(0); n < size; n += int64(len(zeros)) {
				w.Write(zeros)
			}
		}
		zw.Close()
		return b.Bytes()
	}
	wantRule(t, f, "huge.docx", bomb(1, 8<<20), RuleArchiveBomb) // ratio far above the limit for one entry
	// 600 MB in total, by the headers alone: refused before anything is unpacked.
	forged := makeZip(t, map[string][]byte{"a.bin": []byte("x"), "b.bin": []byte("y")}, "a.bin", "b.bin")
	for i, off := 0, 0; i < 2; i++ {
		j := bytes.Index(forged[off:], []byte("PK\x01\x02")) + off
		binary.LittleEndian.PutUint32(forged[j+20:], 300<<20) // compressed size (so the ratio looks sane)
		binary.LittleEndian.PutUint32(forged[j+24:], 300<<20)
		off = j + 4
	}
	wantRule(t, f, "huge.zip", forged, RuleArchiveBomb)

	// Too many entries.
	files := map[string][]byte{"[Content_Types].xml": []byte("<Types/>")}
	var names []string
	for i := 0; i < maxEntries+10; i++ {
		n := "word/p" + strings.Repeat("0", 5-len(itoa(i))) + itoa(i) + ".xml"
		files[n] = []byte("x")
		names = append(names, n)
	}
	wantRule(t, f, "many.docx", makeZip(t, files, append(names, "[Content_Types].xml")...), RuleArchiveEntries)

	// Nested archives, by name and by content.
	inner := makeZip(t, map[string][]byte{"a.txt": []byte("hi")})
	wantRule(t, f, "x.docx", docx(t, map[string][]byte{"word/embeddings/payload.zip": inner}), RuleArchiveNested)
	wantRule(t, f, "x.docx", docx(t, map[string][]byte{"word/embeddings/oleObject1.bin": inner}), RuleArchiveNested)
	wantRule(t, f, "x.docx", docx(t, map[string][]byte{"word/media/image1.png": []byte("\x89PNG\r\n\x1a\n")}), "")

	// Unsafe paths, damaged and encrypted archives.
	wantRule(t, f, "x.zip", makeZip(t, map[string][]byte{"../../etc/passwd": []byte("x")}), RuleArchivePath)
	wantRule(t, f, "x.zip", append([]byte("PK\x03\x04"), make([]byte, 100)...), RuleArchiveInvalid)
	enc := makeZip(t, map[string][]byte{"a.txt": []byte("secret")})
	enc[6] |= 1 // local header flag
	// the central directory flag is what the reader sees
	if i := bytes.Index(enc, []byte("PK\x01\x02")); i > 0 {
		enc[i+8] |= 1
	}
	wantRule(t, f, "x.zip", enc, RuleArchiveEncrypted)

	// A header that understates the size: the entry is really unpacked and counted.
	liar := makeZip(t, map[string][]byte{"a.txt": bytes.Repeat([]byte("A"), 5000)})
	if i := bytes.Index(liar, []byte("PK\x01\x02")); i > 0 {
		binary.LittleEndian.PutUint32(liar[i+24:], 10) // declared uncompressed size
	}
	wantRule(t, f, "x.zip", liar, RuleArchiveBomb)

	// gzip.
	wantRule(t, f, "ok.gz", gz(t, []byte("hello")), "")
	big := make([]byte, 0)
	_ = big
	var gb bytes.Buffer
	gw, _ := gzip.NewWriterLevel(&gb, gzip.BestCompression)
	z := make([]byte, 1<<20)
	for i := 0; i < 520; i++ {
		gw.Write(z)
	}
	gw.Close()
	wantRule(t, f, "bomb.gz", gb.Bytes(), RuleArchiveBomb)
	wantRule(t, f, "bad.gz", []byte("\x1f\x8bnot gzip"), RuleArchiveInvalid)
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for ; n > 0; n /= 10 {
		b = append([]byte{byte('0' + n%10)}, b...)
	}
	return string(b)
}

func TestMacrosRule(t *testing.T) {
	f := newFixture(t, Options{})
	withMacro := docx(t, map[string][]byte{"word/vbaProject.bin": []byte("VBA")})
	oleMacro := append(ole(), utf16le("_VBA_PROJECT")...)
	oleMacro = append(oleMacro, make([]byte, 100)...)

	// Off by default: macros pass.
	wantRule(t, f, "m.docx", withMacro, "")
	wantRule(t, f, "m.docm", withMacro, "")
	wantRule(t, f, "m.doc", oleMacro, "")

	if _, err := f.svc.SetSettings(context.Background(), f.orbit, f.admin, Settings{BlockMacros: true, ClamAV: true, FailMode: FailOpen}); err != nil {
		t.Fatal(err)
	}
	wantRule(t, f, "m.docx", withMacro, RuleMacros)
	wantRule(t, f, "m.docm", docx(t, nil), RuleMacros) // macro-enabled by name
	wantRule(t, f, "m.doc", oleMacro, RuleMacros)
	wantRule(t, f, "plain.docx", docx(t, nil), "")
	wantRule(t, f, "plain.doc", ole(), "")
}

func TestPluginProfile(t *testing.T) {
	f := newFixture(t, Options{})
	wasm := append([]byte("\x00asm\x01\x00\x00\x00"), make([]byte, 20)...)
	if rej := f.check(t, "plugin.wasm", wasm, ProfilePlugin); rej != nil {
		t.Fatalf("wasm: %v", rej)
	}
	if rej := f.check(t, "", wasm, ProfilePlugin); rej != nil {
		t.Fatalf("a plugin may come without a name: %v", rej)
	}
	if rej := f.check(t, "plugin.wasm", []byte("not wasm"), ProfilePlugin); rej == nil || rej.Rule != RuleTypeMismatch {
		t.Fatalf("text as a plugin: %v", rej)
	}
	if rej := f.check(t, "plugin.wasm", peFile(), ProfilePlugin); rej == nil || rej.Rule != RuleExecutable {
		t.Fatalf("exe as a plugin: %v", rej)
	}
}

// --- ClamAV ------------------------------------------------------------------

// fakeClamd speaks enough of clamd: PING-less VERSION and INSTREAM. A file
// containing "EICAR" is a virus. mode: "" normal, "error" answers ERROR,
// "hang" never answers, "drop" closes at once.
type fakeClamd struct {
	ln   net.Listener
	mode string
	mu   sync.Mutex
	got  int
	max  int
}

func newFakeClamd(t *testing.T, mode string) *fakeClamd {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	c := &fakeClamd{ln: ln, mode: mode}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go c.serve(conn)
		}
	}()
	return c
}

func (c *fakeClamd) addr() string { return c.ln.Addr().String() }

func (c *fakeClamd) serve(conn net.Conn) {
	defer conn.Close()
	if c.mode == "drop" {
		return
	}
	cmd := make([]byte, 0, 16)
	one := make([]byte, 1)
	for {
		if _, err := conn.Read(one); err != nil {
			return
		}
		if one[0] == 0 {
			break
		}
		cmd = append(cmd, one[0])
	}
	if c.mode == "hang" {
		time.Sleep(5 * time.Second)
		return
	}
	switch string(cmd) {
	case "zVERSION":
		conn.Write([]byte("ClamAV 1.4.0/27000/Mon\x00"))
	case "zINSTREAM":
		var all []byte
		hdr := make([]byte, 4)
		for {
			if _, err := io.ReadFull(conn, hdr); err != nil {
				return
			}
			n := binary.BigEndian.Uint32(hdr)
			if n == 0 {
				break
			}
			buf := make([]byte, n)
			if _, err := io.ReadFull(conn, buf); err != nil {
				return
			}
			all = append(all, buf...)
		}
		c.mu.Lock()
		c.got++
		c.max = max(c.max, len(all))
		c.mu.Unlock()
		switch {
		case c.mode == "error":
			conn.Write([]byte("INSTREAM size limit exceeded. ERROR\x00"))
		case bytes.Contains(all, []byte("EICAR")):
			conn.Write([]byte("stream: Eicar-Test-Signature FOUND\x00"))
		default:
			conn.Write([]byte("stream: OK\x00"))
		}
	}
}

func TestClamAV(t *testing.T) {
	clamd := newFakeClamd(t, "")
	f := newFixture(t, Options{ClamAddr: clamd.addr(), ClamTimeout: 2 * time.Second})
	pdf := []byte("%PDF-1.4 hello")

	wantRule(t, f, "ok.pdf", pdf, "")
	// A multi-chunk file arrives whole.
	big := append([]byte("%PDF-1.4 "), bytes.Repeat([]byte("x"), 3*chunk+123)...)
	wantRule(t, f, "big.pdf", big, "")
	if clamd.max != len(big) {
		t.Fatalf("clamd got %d bytes, want %d", clamd.max, len(big))
	}
	rej := f.check(t, "eicar.pdf", append(pdf, []byte(" EICAR")...), ProfileDocument)
	if rej == nil || rej.Rule != RuleMalware || !strings.Contains(rej.Reason, "Eicar-Test-Signature") {
		t.Fatalf("virus: %v", rej)
	}

	// Built-in rules run first: a program is refused without bothering clamd.
	before := clamd.got
	wantRule(t, f, "a.pdf", peFile(), RuleExecutable)
	if clamd.got != before {
		t.Fatal("clamd was asked about a file the built-in rules refused")
	}

	// An orbit can switch the antivirus off.
	f.svc.SetSettings(context.Background(), f.orbit, f.admin, Settings{ClamAV: false, FailMode: FailOpen})
	wantRule(t, f, "eicar.pdf", append(pdf, []byte(" EICAR")...), "")

	st := f.svc.Status(context.Background())
	if st.State != "connected" || !strings.HasPrefix(st.Version, "ClamAV") {
		t.Fatalf("status: %+v", st)
	}
}

func TestClamAVFailModes(t *testing.T) {
	pdf := []byte("%PDF-1.4 hello")
	for _, mode := range []string{"error", "hang", "drop"} {
		clamd := newFakeClamd(t, mode)
		f := newFixture(t, Options{ClamAddr: clamd.addr(), ClamTimeout: time.Second})
		start := time.Now()
		// Fail open (the default): the file goes through.
		wantRule(t, f, "ok.pdf", pdf, "")
		// Fail closed: it does not, and the reason says why.
		f.svc.SetSettings(context.Background(), f.orbit, f.admin, Settings{ClamAV: true, FailMode: FailClosed})
		wantRule(t, f, "ok.pdf", pdf, RuleAVUnavailable)
		if d := time.Since(start); d > 6*time.Second {
			t.Errorf("%s: took %v, the timeout does not hold", mode, d)
		}
		if st := f.svc.Status(context.Background()); mode != "error" && st.State != "error" {
			t.Errorf("%s: status %+v", mode, st)
		}
	}

	// Nothing listens at the address.
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	addr := ln.Addr().String()
	ln.Close()
	f := newFixture(t, Options{ClamAddr: addr, ClamTimeout: time.Second})
	wantRule(t, f, "ok.pdf", pdf, "")
	f.svc.SetSettings(context.Background(), f.orbit, f.admin, Settings{ClamAV: true, FailMode: FailClosed})
	wantRule(t, f, "ok.pdf", pdf, RuleAVUnavailable)

	// Not configured at all: nothing to fail, and the status says so.
	g := newFixture(t, Options{})
	g.svc.SetSettings(context.Background(), g.orbit, g.admin, Settings{ClamAV: true, FailMode: FailClosed})
	wantRule(t, g, "ok.pdf", pdf, "")
	if st := g.svc.Status(context.Background()); st.State != "not_configured" {
		t.Fatalf("status: %+v", st)
	}
}

func TestBlockedListAndSettingsAccess(t *testing.T) {
	f := newFixture(t, Options{})
	ctx := context.Background()
	f.check(t, "a.exe", peFile(), ProfileDocument)
	f.check(t, "b.pdf", []byte("text"), ProfileDocument)
	list, err := f.svc.RecentBlocked(ctx, f.orbit, f.admin, 10)
	if err != nil || len(list) != 2 || list[0].FileName != "b.pdf" || list[0].Rule != RuleTypeMismatch || list[0].ActorName != "Ann" || list[1].Rule != RuleExecutable {
		t.Fatalf("list: %v %+v", err, list)
	}

	// Pruning keeps the newest keepEvents.
	for i := 0; i < keepEvents+20; i++ {
		f.check(t, "x"+itoa(i)+".exe", peFile(), ProfileDocument)
	}
	list, _ = f.svc.RecentBlocked(ctx, f.orbit, f.admin, 1000)
	if len(list) != keepEvents || list[0].FileName != "x"+itoa(keepEvents+19)+".exe" {
		t.Fatalf("pruned list: %d %s", len(list), list[0].FileName)
	}

	// Only admins and owners read or change anything; a non-member is no one.
	bob, err := f.ids.Register(ctx, identity.RegisterInput{Email: "bob@example.com", Password: "correct horse", Name: "Bob"}, identity.ClientMeta{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.Settings(ctx, f.orbit, bob.Account.ID); !errors.Is(err, identity.ErrForbidden) {
		t.Fatalf("stranger settings: %v", err)
	}
	if _, err := f.svc.RecentBlocked(ctx, f.orbit, bob.Account.ID, 5); !errors.Is(err, identity.ErrForbidden) {
		t.Fatalf("stranger list: %v", err)
	}
	if _, err := f.svc.SetSettings(ctx, f.orbit, f.admin, Settings{FailMode: "maybe"}); err == nil {
		t.Fatal("a bad fail mode was accepted")
	}
}
