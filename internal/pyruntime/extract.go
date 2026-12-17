package pyruntime

import (
	"archive/tar"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// Limits on what an archive may unpack to; the real builds are far below.
const (
	maxEntries      = 200_000
	maxFileBytes    = 1 << 30
	maxExtractBytes = 3 << 30
)

// extractTarGz unpacks a .tar.gz into dest (which must exist and be empty).
// It refuses names that leave dest (absolute, "..", drive letters, reserved
// names), special files, and links that point outside dest. Symbolic links
// are made last, after every file is in place, so no later entry can be
// written through one.
func extractTarGz(r io.Reader, dest string, progress func(read int64)) error {
	gz, err := gzip.NewReader(r)
	if err != nil {
		return fmt.Errorf("not a gzip archive: %w", err)
	}
	defer func() { _ = gz.Close() }()
	tr := tar.NewReader(gz)
	type link struct{ name, target string }
	var symlinks []link
	var total int64
	entries := 0
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("reading the archive: %w", err)
		}
		if entries++; entries > maxEntries {
			return errors.New("the archive has too many entries")
		}
		name := strings.TrimPrefix(hdr.Name, "./")
		if name == "" || name == "." {
			continue
		}
		target, err := safeJoin(dest, name)
		if err != nil {
			return err
		}
		switch hdr.Typeflag {
		case tar.TypeDir:
			//nolint:gosec // the extracted runtime must stay readable for the interpreter; modes follow the archive
			if err := os.MkdirAll(target, 0o755); err != nil {
				return err
			}
		case tar.TypeReg:
			if hdr.Size > maxFileBytes {
				return fmt.Errorf("%s is too big", name)
			}
			if total += hdr.Size; total > maxExtractBytes {
				return errors.New("the archive unpacks to too much data")
			}
			//nolint:gosec // the extracted runtime must stay readable for the interpreter; modes follow the archive
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			// 0o755 or 0o644: the exec bit is kept, setuid and friends are not.
			mode := os.FileMode(0o644)
			if hdr.Mode&0o111 != 0 {
				mode = 0o755
			}
			f, err := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode) //nolint:gosec // path inside the Python runtime directory Mercury manages
			if err != nil {
				return err
			}
			n, err := io.Copy(f, io.LimitReader(tr, hdr.Size))
			if cerr := f.Close(); err == nil {
				err = cerr
			}
			if err != nil {
				return err
			}
			if n != hdr.Size {
				return fmt.Errorf("%s is cut short", name)
			}
		case tar.TypeSymlink:
			// A relative target that, resolved from the link's own folder, stays inside dest.
			if hdr.Linkname == "" || path.IsAbs(hdr.Linkname) || filepath.IsAbs(hdr.Linkname) || strings.HasPrefix(hdr.Linkname, "/") {
				return fmt.Errorf("%s: link to an absolute path", name)
			}
			resolved := path.Join(path.Dir(name), hdr.Linkname) //nolint:gosec // safeJoin checks the resolved link target on the next line
			if _, err := safeJoin(dest, resolved); err != nil {
				return fmt.Errorf("%s: link leaves the folder", name)
			}
			symlinks = append(symlinks, link{name, hdr.Linkname})
		case tar.TypeLink:
			src, err := safeJoin(dest, strings.TrimPrefix(hdr.Linkname, "./"))
			if err != nil {
				return fmt.Errorf("%s: hard link leaves the folder", name)
			}
			if st, err := os.Lstat(src); err != nil || !st.Mode().IsRegular() {
				return fmt.Errorf("%s: hard link to something that is not an unpacked file", name)
			}
			//nolint:gosec // the extracted runtime must stay readable for the interpreter; modes follow the archive
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			if err := os.Link(src, target); err != nil {
				if err := copyFile(src, target); err != nil {
					return err
				}
			}
		case tar.TypeXGlobalHeader:
		default:
			return fmt.Errorf("%s: unsupported entry type %q", name, hdr.Typeflag)
		}
		if progress != nil {
			progress(total)
		}
	}
	for _, l := range symlinks {
		target, _ := safeJoin(dest, l.name)
		//nolint:gosec // the extracted runtime must stay readable for the interpreter; modes follow the archive
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		if err := os.Symlink(filepath.FromSlash(l.target), target); err != nil {
			// Windows without the privilege: a copy of what it points at does the same job.
			src, _ := safeJoin(dest, path.Join(path.Dir(l.name), l.target))
			if st, serr := os.Stat(src); serr == nil && st.Mode().IsRegular() {
				if err := copyFile(src, target); err != nil {
					return err
				}
				continue
			}
			return fmt.Errorf("%s: %w", l.name, err)
		}
	}
	// The lexical check above cannot see through chains of links ("a/b -> ..",
	// then "c -> a/b/.."): resolve every link for real and make sure it ends inside dest.
	realDest, err := filepath.EvalSymlinks(dest)
	if err != nil {
		return err
	}
	for _, l := range symlinks {
		target, _ := safeJoin(dest, l.name)
		if st, err := os.Lstat(target); err != nil || st.Mode()&os.ModeSymlink == 0 {
			continue // a copy, made where links are not allowed
		}
		resolved, err := filepath.EvalSymlinks(target)
		if err != nil {
			return fmt.Errorf("%s: link does not resolve inside the folder", l.name)
		}
		if rel, err := filepath.Rel(realDest, resolved); err != nil || !filepath.IsLocal(rel) && rel != "." {
			return fmt.Errorf("%s: link leaves the folder", l.name)
		}
	}
	return nil
}

// safeJoin joins a slash-separated archive name under dest, refusing any name
// that is not a plain relative path inside it.
func safeJoin(dest, name string) (string, error) {
	local := filepath.FromSlash(name)
	// "C:x" is only a drive on Windows, but is refused everywhere: the
	// archive is one portable file and a name like that is never legitimate.
	drive := len(name) >= 2 && name[1] == ':' && (name[0]|0x20 >= 'a' && name[0]|0x20 <= 'z')
	if strings.ContainsRune(name, 0) || strings.Contains(name, `\`) || drive || !filepath.IsLocal(local) {
		return "", fmt.Errorf("unsafe path in the archive: %q", name)
	}
	return filepath.Join(dest, local), nil
}

func copyFile(src, dst string) error {
	in, err := os.Open(src) //nolint:gosec // path inside the Python runtime directory Mercury manages
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	st, err := in.Stat()
	if err != nil {
		return err
	}
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, st.Mode().Perm()) //nolint:gosec // path inside the Python runtime directory Mercury manages
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	return err
}
