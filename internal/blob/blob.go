// Package blob stores files (library uploads, big flow step outputs) behind a
// small interface with two backends: the local disk (the default; the same
// paths Mercury has always used) and S3-compatible object storage (profile
// Scale, where several processes or hosts need the same files).
//
// Keys are slash-separated relative names such as "files/ab/abcd…". They are
// checked: no empty, absolute or ".." parts, no backslashes.
package blob

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
)

// ErrNotFound is returned when a key does not exist.
var ErrNotFound = errors.New("blob: not found")

// MaxObjectSize is the largest single object: one S3 PUT is capped at 5 GB.
const MaxObjectSize int64 = 5 << 30

// Store is a flat key to bytes store.
type Store interface {
	// Put stores exactly size bytes from r under key, replacing any object.
	// It is atomic: readers see the old object or the whole new one.
	Put(ctx context.Context, key string, r io.Reader, size int64) error
	// Get opens an object; ErrNotFound when it is absent.
	Get(ctx context.Context, key string) (io.ReadCloser, error)
	// Stat returns an object's size; ErrNotFound when it is absent.
	Stat(ctx context.Context, key string) (Info, error)
	// Delete removes an object; a missing key is not an error.
	Delete(ctx context.Context, key string) error
	// List calls fn for every key that starts with prefix (a "dir/" prefix or
	// empty), in no particular order. A non-nil error from fn stops the walk.
	List(ctx context.Context, prefix string, fn func(key string) error) error
	// Ping checks that the backend is reachable and usable.
	Ping(ctx context.Context) error
	// Kind is "fs" or "s3".
	Kind() string
}

// Info describes one object.
type Info struct{ Size int64 }

// FilePutter is an optional fast path: store a finished local file (the disk
// backend renames it instead of copying).
type FilePutter interface {
	PutFile(ctx context.Context, key, path string) error
}

// PutFile stores the local file at path under key.
func PutFile(ctx context.Context, s Store, key, path string) error {
	if fp, ok := s.(FilePutter); ok {
		return fp.PutFile(ctx, key, path)
	}
	f, err := os.Open(path) //nolint:gosec // a file Mercury staged itself or a key resolved under the store root
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	st, err := f.Stat()
	if err != nil {
		return err
	}
	return s.Put(ctx, key, f, st.Size())
}

// ReadAll reads a whole object.
func ReadAll(ctx context.Context, s Store, key string) ([]byte, error) {
	r, err := s.Get(ctx, key)
	if err != nil {
		return nil, err
	}
	defer func() { _ = r.Close() }()
	return io.ReadAll(r)
}

// ValidKey reports whether key is a safe relative key.
func ValidKey(key string) error {
	if key == "" || len(key) > 900 || strings.ContainsAny(key, "\\\x00") || strings.HasPrefix(key, "/") {
		return fmt.Errorf("blob: invalid key %q", key)
	}
	for _, part := range strings.Split(key, "/") {
		if part == "" || part == "." || part == ".." {
			return fmt.Errorf("blob: invalid key %q", key)
		}
	}
	return nil
}

func validPrefix(prefix string) error {
	if prefix == "" {
		return nil
	}
	if !strings.HasSuffix(prefix, "/") {
		return fmt.Errorf("blob: list prefix %q must end with a slash", prefix)
	}
	return ValidKey(strings.TrimSuffix(prefix, "/"))
}

type prefixed struct {
	s      Store
	prefix string
}

// Prefix scopes s to keys under prefix ("files/"): the library and the flow
// engine each get their own corner of one store.
func Prefix(s Store, prefix string) Store {
	if prefix == "" {
		return s
	}
	if !strings.HasSuffix(prefix, "/") {
		prefix += "/"
	}
	return &prefixed{s: s, prefix: prefix}
}

func (p *prefixed) Put(ctx context.Context, key string, r io.Reader, size int64) error {
	if err := ValidKey(key); err != nil {
		return err
	}
	return p.s.Put(ctx, p.prefix+key, r, size)
}

func (p *prefixed) PutFile(ctx context.Context, key, path string) error {
	if err := ValidKey(key); err != nil {
		return err
	}
	return PutFile(ctx, p.s, p.prefix+key, path)
}

func (p *prefixed) Get(ctx context.Context, key string) (io.ReadCloser, error) {
	if err := ValidKey(key); err != nil {
		return nil, ErrNotFound
	}
	return p.s.Get(ctx, p.prefix+key)
}

func (p *prefixed) Stat(ctx context.Context, key string) (Info, error) {
	if err := ValidKey(key); err != nil {
		return Info{}, ErrNotFound
	}
	return p.s.Stat(ctx, p.prefix+key)
}

func (p *prefixed) Delete(ctx context.Context, key string) error {
	if err := ValidKey(key); err != nil {
		return err
	}
	return p.s.Delete(ctx, p.prefix+key)
}

func (p *prefixed) List(ctx context.Context, prefix string, fn func(string) error) error {
	if err := validPrefix(prefix); err != nil {
		return err
	}
	return p.s.List(ctx, p.prefix+prefix, func(k string) error {
		return fn(strings.TrimPrefix(k, p.prefix))
	})
}

func (p *prefixed) Ping(ctx context.Context) error { return p.s.Ping(ctx) }
func (p *prefixed) Kind() string                   { return p.s.Kind() }

// DeletePrefix removes every object whose key starts with prefix (a "dir/"
// prefix, never empty) and reports how many it removed. The keys are listed
// first and deleted after, so a backend that cannot delete while it walks
// (the disk one) is safe. It stops at the first failure.
func DeletePrefix(ctx context.Context, s Store, prefix string) (int, error) {
	if prefix == "" {
		return 0, fmt.Errorf("blob: DeletePrefix needs a prefix")
	}
	var keys []string
	if err := s.List(ctx, prefix, func(k string) error {
		keys = append(keys, k)
		return nil
	}); err != nil {
		return 0, err
	}
	for i, k := range keys {
		if err := s.Delete(ctx, k); err != nil {
			return i, err
		}
	}
	return len(keys), nil
}
