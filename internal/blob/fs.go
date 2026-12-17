package blob

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// FS keeps objects as files under a root directory: key "a/b" is root/a/b.
type FS struct{ root string }

// NewFS stores under root (created on first write).
func NewFS(root string) *FS { return &FS{root: root} }

func (f *FS) Kind() string { return "fs" }

func (f *FS) path(key string) (string, error) {
	if err := ValidKey(key); err != nil {
		return "", err
	}
	return filepath.Join(f.root, filepath.FromSlash(key)), nil
}

func (f *FS) Put(ctx context.Context, key string, r io.Reader, size int64) error {
	dst, err := f.path(key)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(dst), ".tmp-*")
	if err != nil {
		return err
	}
	n, err := io.Copy(tmp, io.LimitReader(r, size+1))
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil && n != size {
		err = fmt.Errorf("blob: expected %d bytes, got %d", size, n)
	}
	if err == nil {
		err = os.Rename(tmp.Name(), dst)
	}
	if err != nil {
		_ = os.Remove(tmp.Name())
	}
	return err
}

// PutFile moves a finished file into place (a copy when the rename fails,
// e.g. across file systems). The source is consumed on success.
func (f *FS) PutFile(ctx context.Context, key, path string) error {
	dst, err := f.path(key)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return err
	}
	if err := os.Rename(path, dst); err == nil {
		return nil
	}
	in, err := os.Open(path) //nolint:gosec // a file Mercury staged itself or a key resolved under the store root
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	st, err := in.Stat()
	if err != nil {
		return err
	}
	return f.Put(ctx, key, in, st.Size())
}

func (f *FS) Get(ctx context.Context, key string) (io.ReadCloser, error) {
	p, err := f.path(key)
	if err != nil {
		return nil, ErrNotFound
	}
	file, err := os.Open(p) //nolint:gosec // a file Mercury staged itself or a key resolved under the store root
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	if st, err := file.Stat(); err != nil || st.IsDir() {
		_ = file.Close()
		return nil, ErrNotFound
	}
	return file, nil
}

func (f *FS) Stat(ctx context.Context, key string) (Info, error) {
	p, err := f.path(key)
	if err != nil {
		return Info{}, ErrNotFound
	}
	st, err := os.Stat(p)
	if err != nil || st.IsDir() {
		return Info{}, ErrNotFound
	}
	return Info{Size: st.Size()}, nil
}

func (f *FS) Delete(ctx context.Context, key string) error {
	p, err := f.path(key)
	if err != nil {
		return err
	}
	if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	// Tidy up folders this left empty (never the root itself).
	root := filepath.Clean(f.root)
	for d := filepath.Dir(p); d != root && strings.HasPrefix(d, root); d = filepath.Dir(d) {
		if os.Remove(d) != nil {
			break
		}
	}
	return nil
}

func (f *FS) List(ctx context.Context, prefix string, fn func(string) error) error {
	if err := validPrefix(prefix); err != nil {
		return err
	}
	start := f.root
	if dir := strings.TrimSuffix(prefix, "/"); dir != "" {
		start = filepath.Join(f.root, filepath.FromSlash(dir))
	}
	err := filepath.WalkDir(start, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return err
		}
		if cerr := ctx.Err(); cerr != nil {
			return cerr
		}
		if d.IsDir() || strings.HasPrefix(d.Name(), ".tmp-") {
			return nil
		}
		rel, err := filepath.Rel(f.root, p)
		if err != nil {
			return nil
		}
		key := filepath.ToSlash(rel)
		if strings.HasPrefix(key, prefix) {
			return fn(key)
		}
		return nil
	})
	return err
}

func (f *FS) Ping(ctx context.Context) error {
	if err := os.MkdirAll(f.root, 0o700); err != nil {
		return err
	}
	t, err := os.CreateTemp(f.root, ".tmp-ping-*")
	if err != nil {
		return err
	}
	name := t.Name()
	_ = t.Close()
	return os.Remove(name)
}
