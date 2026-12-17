package pyruntime

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"time"
)

// ErrChecksum is returned when a build does not match the pinned SHA-256.
var ErrChecksum = errors.New("the Python archive does not match the pinned checksum; it was not used")

// install gets the build (offline file or download), checks it, unpacks it
// next to the final place and renames it in one step, then makes the
// environment. Percent: download 0-60, check 60-65, unpack 65-90, environment 90-100.
func (m *Manager) install() error {
	if err := os.MkdirAll(m.dir, 0o700); err != nil {
		return err
	}
	m.cleanLeftovers()
	if _, err := os.Stat(m.tagDir()); err == nil { // a half-finished earlier install of this very release
		if _, err := os.Stat(m.baseInterpreter()); err != nil {
			_ = os.RemoveAll(m.tagDir())
		}
	}
	var archive string
	if _, err := os.Stat(m.baseInterpreter()); err != nil {
		var cleanup func()
		var err error
		if m.opt.Archive != "" {
			archive, cleanup, err = m.useArchive(m.opt.Archive)
		} else {
			archive, cleanup, err = m.download()
		}
		if err != nil {
			return err
		}
		defer cleanup()
		if err := m.unpack(archive); err != nil {
			return err
		}
	}
	if out, err := m.run(m.ctx, 30*time.Second, m.baseInterpreter(), "--version"); err != nil {
		return fmt.Errorf("the installed Python does not start: %w: %s", err, out)
	}
	m.mu.Lock()
	m.base, m.version = m.baseInterpreter(), PythonVersion
	m.mu.Unlock()
	return m.finish()
}

// useArchive copies a local file into the download folder while hashing it
// (so the bytes that are checked are the bytes that are unpacked) and checks
// the sum against the pinned one.
func (m *Manager) useArchive(path string) (string, func(), error) {
	f, err := os.Open(path) //nolint:gosec // path inside the Python runtime directory Mercury manages
	if err != nil {
		return "", nil, fmt.Errorf("MERCURY_PYTHON_ARCHIVE: %w", err)
	}
	defer func() { _ = f.Close() }()
	if st, err := f.Stat(); err != nil || !st.Mode().IsRegular() {
		return "", nil, errors.New("MERCURY_PYTHON_ARCHIVE is not a file")
	}
	dir := filepath.Join(m.dir, "download")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", nil, err
	}
	cleanup := func() { _ = os.RemoveAll(dir) }
	dst := filepath.Join(dir, "python.tar.gz")
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600) //nolint:gosec // path inside the Python runtime directory Mercury manages
	if err != nil {
		cleanup()
		return "", nil, err
	}
	m.setProgress(30, "checking the archive")
	h := sha256.New()
	_, err = io.Copy(io.MultiWriter(h, out), &ctxReader{ctx: m.ctx, r: f})
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		cleanup()
		return "", nil, err
	}
	if err := m.checkSum(h.Sum(nil)); err != nil {
		cleanup()
		return "", nil, err
	}
	m.setProgress(65, "unpacking")
	return dst, cleanup, nil
}

func (m *Manager) checkSum(sum []byte) error {
	if !strings.EqualFold(hex.EncodeToString(sum), m.asset.SHA256) {
		return fmt.Errorf("%w (expected %s, got %s)", ErrChecksum, m.asset.SHA256[:12]+"...", hex.EncodeToString(sum)[:12]+"...")
	}
	return nil
}

// download fetches the pinned asset into <data>/python/download, hashing as it goes.
func (m *Manager) download() (string, func(), error) {
	dir := filepath.Join(m.dir, "download")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", nil, err
	}
	cleanup := func() { _ = os.RemoveAll(dir) }
	u := strings.TrimRight(m.opt.DownloadURL, "/") + "/" + Release + "/" + strings.ReplaceAll(url.PathEscape(m.asset.Name), "+", "%2B")
	ctx, cancel := context.WithCancel(m.ctx)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		cleanup()
		return "", nil, err
	}
	req.Header.Set("User-Agent", "mercury-python-installer")
	m.setProgress(0, "downloading")
	resp, err := m.opt.HTTPClient.Do(req)
	if err != nil {
		cleanup()
		return "", nil, fmt.Errorf("download failed: %w (for a server without internet, set MERCURY_PYTHON_ARCHIVE)", shortURLErr(err))
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		cleanup()
		return "", nil, fmt.Errorf("download failed: the server answered %s", resp.Status)
	}
	path := filepath.Join(dir, "python.tar.gz")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600) //nolint:gosec // path inside the Python runtime directory Mercury manages
	if err != nil {
		cleanup()
		return "", nil, err
	}
	h := sha256.New()
	total := resp.ContentLength
	var got atomic.Int64
	// A download that stalls for a minute is given up.
	idle := time.AfterFunc(time.Minute, cancel)
	defer idle.Stop()
	buf := make([]byte, 128<<10)
	lastPct := -1
	for {
		n, rerr := resp.Body.Read(buf)
		if n > 0 {
			idle.Reset(time.Minute)
			h.Write(buf[:n])
			if _, werr := f.Write(buf[:n]); werr != nil {
				_ = f.Close()
				cleanup()
				return "", nil, werr
			}
			c := got.Add(int64(n))
			if total > 0 {
				if pct := int(c * 60 / total); pct != lastPct {
					lastPct = pct
					m.setProgress(pct, "downloading")
				}
			}
		}
		if errors.Is(rerr, io.EOF) {
			break
		}
		if rerr != nil {
			_ = f.Close()
			cleanup()
			if m.ctx.Err() == nil {
				rerr = errors.New("the download stalled or broke off")
			}
			return "", nil, rerr
		}
	}
	if err := f.Close(); err != nil {
		cleanup()
		return "", nil, err
	}
	m.setProgress(62, "checking the download")
	if err := m.checkSum(h.Sum(nil)); err != nil {
		cleanup()
		return "", nil, err
	}
	m.setProgress(65, "unpacking")
	return path, cleanup, nil
}

func shortURLErr(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		return ue.Err
	}
	return err
}

// unpack extracts the (already checked) archive into a temporary folder and
// renames it to <data>/python/<release>.
func (m *Manager) unpack(archive string) error {
	tmp, err := os.MkdirTemp(m.dir, ".tmp-"+Release+"-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	f, err := os.Open(archive) //nolint:gosec // path inside the Python runtime directory Mercury manages
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	st, err := f.Stat()
	if err != nil {
		return err
	}
	cr := &countReader{r: &ctxReader{ctx: m.ctx, r: f}}
	last := -1
	err = extractTarGz(cr, tmp, func(int64) {
		if st.Size() > 0 {
			if pct := 65 + int(cr.n.Load()*25/st.Size()); pct != last {
				last = pct
				m.setProgress(min(pct, 90), "unpacking")
			}
		}
	})
	if err != nil {
		return fmt.Errorf("unpacking failed: %w", err)
	}
	var exe string
	if runtime.GOOS == "windows" {
		exe = filepath.Join("python", "python.exe")
	} else {
		exe = filepath.Join("python", "bin", "python3")
	}
	if _, err := os.Stat(filepath.Join(tmp, exe)); err != nil {
		return errors.New("the archive has no Python in it")
	}
	m.setProgress(90, "installing")
	if err := os.Rename(tmp, m.tagDir()); err != nil {
		if _, serr := os.Stat(m.baseInterpreter()); serr == nil {
			return nil // another process finished first
		}
		return err
	}
	return nil
}

// ensureEnv makes <data>/python/env with the base interpreter if it is
// missing or belongs to another build. It reports whether it made one.
func (m *Manager) ensureEnv(ctx context.Context) (bool, error) {
	m.mu.Lock()
	base := m.base
	m.mu.Unlock()
	if m.envValid(base) {
		return false, nil
	}
	if err := os.RemoveAll(m.envDir()); err != nil {
		return false, fmt.Errorf("cannot remove the old environment: %w", err)
	}
	if err := os.MkdirAll(m.dir, 0o700); err != nil {
		return false, err
	}
	if out, err := m.run(ctx, 5*time.Minute, base, "-m", "venv", m.envDir()); err != nil {
		_ = os.RemoveAll(m.envDir())
		return false, fmt.Errorf("creating the environment failed: %w: %s", err, out)
	}
	return true, nil
}

// envValid: the environment exists and was made from this base interpreter.
func (m *Manager) envValid(base string) bool {
	if _, err := os.Stat(m.envPython()); err != nil {
		return false
	}
	b, err := os.ReadFile(filepath.Join(m.envDir(), "pyvenv.cfg"))
	if err != nil {
		return false
	}
	for _, line := range strings.Split(string(b), "\n") {
		k, v, ok := strings.Cut(line, "=")
		if ok && strings.TrimSpace(k) == "home" {
			return sameDir(strings.TrimSpace(v), filepath.Dir(base))
		}
	}
	return false
}

func sameDir(a, b string) bool {
	a, b = filepath.Clean(a), filepath.Clean(b)
	if runtime.GOOS == "windows" {
		return strings.EqualFold(a, b)
	}
	return a == b
}

// run runs a helper program (the base Python for --version or venv, pip)
// with a scrubbed environment and returns its combined output, tail only.
func (m *Manager) run(ctx context.Context, timeout time.Duration, prog string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, prog, args...) //nolint:gosec // runs the managed interpreter with arguments Mercury builds itself
	cmd.Env = m.helperEnv()
	cmd.Dir = m.dir
	quiet(cmd)
	var out tail
	out.max = 4 << 10
	cmd.Stdout, cmd.Stderr = &out, &out
	cmd.WaitDelay = 5 * time.Second
	err := cmd.Run()
	return strings.TrimSpace(out.String()), err
}

// helperEnv is the environment of pip and venv: no Mercury secrets; the
// proxy variables stay, because pip needs them to reach the index.
func (m *Manager) helperEnv() []string {
	home := filepath.Join(m.dir, "home")
	_ = os.MkdirAll(home, 0o700)
	env := []string{"HOME=" + home, "USERPROFILE=" + home, "TEMP=" + home, "TMP=" + home, "TMPDIR=" + home,
		"PIP_CONFIG_FILE=" + os.DevNull, "PIP_DISABLE_PIP_VERSION_CHECK=1", "PIP_NO_INPUT=1", "PYTHONUTF8=1"}
	for _, k := range []string{"HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY", "http_proxy", "https_proxy", "no_proxy", "SSL_CERT_FILE", "SSL_CERT_DIR", "REQUESTS_CA_BUNDLE"} {
		if v := os.Getenv(k); v != "" {
			env = append(env, k+"="+v)
		}
	}
	if runtime.GOOS == "windows" {
		env = append(env, "SYSTEMROOT="+os.Getenv("SYSTEMROOT"), "PATH="+filepath.Dir(m.interpreter()))
	} else {
		env = append(env, "PATH=/usr/local/bin:/usr/bin:/bin", "LANG=C.UTF-8")
	}
	return env
}

type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (c *ctxReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}

type countReader struct {
	r io.Reader
	n atomic.Int64
}

func (c *countReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n.Add(int64(n))
	return n, err
}
