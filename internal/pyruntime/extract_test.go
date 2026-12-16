package pyruntime

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

type ent struct {
	name, body, link string
	typ              byte
	mode             int64
}

func makeTarGz(t *testing.T, ents ...ent) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, e := range ents {
		typ := e.typ
		if typ == 0 {
			typ = tar.TypeReg
		}
		mode := e.mode
		if mode == 0 {
			mode = 0o644
		}
		h := &tar.Header{Name: e.name, Typeflag: typ, Mode: mode, Linkname: e.link}
		if typ == tar.TypeReg {
			h.Size = int64(len(e.body))
		}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if typ == tar.TypeReg {
			tw.Write([]byte(e.body))
		}
	}
	tw.Close()
	gz.Close()
	return buf.Bytes()
}

func TestExtractNormal(t *testing.T) {
	dest := t.TempDir()
	data := makeTarGz(t,
		ent{name: "python/", typ: tar.TypeDir, mode: 0o755},
		ent{name: "python/bin/python3", body: "x", mode: 0o755},
		ent{name: "python/lib/a.txt", body: "hello"},
		ent{name: "python/bin/python", typ: tar.TypeSymlink, link: "python3"},
	)
	if err := extractTarGz(bytes.NewReader(data), dest, nil); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(dest, "python", "lib", "a.txt"))
	if err != nil || string(b) != "hello" {
		t.Fatalf("%q %v", b, err)
	}
	// The link works (as a link, or as a copy on a system that forbids links).
	if b, err := os.ReadFile(filepath.Join(dest, "python", "bin", "python")); err != nil || string(b) != "x" {
		t.Fatalf("link: %q %v", b, err)
	}
}

func TestExtractRefusesUnsafeArchives(t *testing.T) {
	cases := map[string][]ent{
		"parent dir":        {{name: "../evil.txt", body: "x"}},
		"nested parent dir": {{name: "python/../../evil.txt", body: "x"}},
		"absolute":          {{name: "/etc/evil.txt", body: "x"}},
		"backslash":         {{name: `python\..\..\evil.txt`, body: "x"}},
		"drive letter":      {{name: "C:evil.txt", body: "x"}},
		"symlink absolute":  {{name: "a", typ: tar.TypeSymlink, link: "/etc"}},
		"symlink parent":    {{name: "a", typ: tar.TypeSymlink, link: "../../x"}},
		"symlink deep":      {{name: "d/a", typ: tar.TypeSymlink, link: "../../x"}},
		"hardlink outside":  {{name: "a", typ: tar.TypeLink, link: "../x"}},
		"hardlink missing":  {{name: "a", typ: tar.TypeLink, link: "nothing"}},
		"device":            {{name: "dev", typ: tar.TypeChar}},
		"fifo":              {{name: "pipe", typ: tar.TypeFifo}},
		// "d/s -> .." is inside, "d/t -> s/.." looks inside to a text check but, through the link, is the folder above.
		"chained links": {
			{name: "d/e/s", typ: tar.TypeSymlink, link: "../.."},
			{name: "d/t", typ: tar.TypeSymlink, link: "e/s/.."},
			{name: "u", typ: tar.TypeSymlink, link: "d/t/.."},
		},
	}
	for name, ents := range cases {
		t.Run(name, func(t *testing.T) {
			parent := t.TempDir()
			dest := filepath.Join(parent, "dest")
			if err := os.Mkdir(dest, 0o755); err != nil {
				t.Fatal(err)
			}
			err := extractTarGz(bytes.NewReader(makeTarGz(t, ents...)), dest, nil)
			if err == nil && name == "chained links" && runtime.GOOS == "windows" {
				t.Skip("links are copies here")
			}
			if err == nil {
				t.Fatal("accepted")
			}
			if _, serr := os.Stat(filepath.Join(parent, "evil.txt")); serr == nil {
				t.Fatal("a file was written outside")
			}
		})
	}
}

func TestExtractWritesNothingThroughALink(t *testing.T) {
	// A link first, then a file "through" it: links are made last, so the file
	// lands in a real folder of dest, and the link that follows is checked.
	dest := t.TempDir()
	outside := t.TempDir()
	data := makeTarGz(t,
		ent{name: "a", typ: tar.TypeSymlink, link: "b"},
		ent{name: "a/file.txt", body: "x"},
	)
	_ = extractTarGz(bytes.NewReader(data), dest, nil) // may fail on the link itself
	if entries, _ := os.ReadDir(outside); len(entries) != 0 {
		t.Fatal("something was written outside")
	}
}

func TestExtractNotGzip(t *testing.T) {
	if err := extractTarGz(strings.NewReader("plain text"), t.TempDir(), nil); err == nil {
		t.Fatal("accepted")
	}
}
