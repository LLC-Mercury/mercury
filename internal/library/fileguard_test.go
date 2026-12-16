package library

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
)

type rejected struct{}

func (rejected) Error() string { return "no" }
func (rejected) FileRejected() {}

// The guard sees the whole spooled file before anything is stored, and a
// refusal stores nothing.
func TestFileGuardRunsBeforeStore(t *testing.T) {
	e := setupSources(t, false, "")
	var seen string
	var seenInfo FileInfo
	e.s.SetFileGuard(func(ctx context.Context, f FileInfo) error {
		b, _ := io.ReadAll(io.NewSectionReader(f.R, 0, f.Size))
		seen, seenInfo = string(b), f
		if strings.Contains(seen, "BAD") {
			return rejected{}
		}
		return nil
	})
	ctx := context.Background()
	info := &FileInfo{OrbitID: e.orbit, Actor: "u1", Name: "a.txt", Source: "library"}

	sha, size, release, err := e.s.storeFile(ctx, strings.NewReader("good file"), info, nil)
	if err != nil {
		t.Fatal(err)
	}
	release()
	if seen != "good file" || seenInfo.Size != 9 || seenInfo.Name != "a.txt" || size != 9 || sha == "" {
		t.Fatalf("guard saw %q %+v", seen, seenInfo)
	}

	_, _, _, err = e.s.storeFile(ctx, strings.NewReader("a BAD file"), info, nil)
	var fr interface{ FileRejected() }
	if !errors.As(err, &fr) {
		t.Fatalf("a refused file must come back as the guard's error: %v", err)
	}
	// Files that skip the scan (generated Q&A text) are not shown to the guard.
	seen = ""
	_, _, release, err = e.s.storeFile(ctx, strings.NewReader("BAD but internal"), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	release()
	if seen != "" {
		t.Fatal("an unscanned file reached the guard")
	}
}
