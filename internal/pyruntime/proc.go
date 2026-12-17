package pyruntime

import (
	"bufio"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

//go:embed runner.py
var runnerSource string

const (
	// maxLine bounds one reply line of the runner (its own result cap is 16 MB).
	maxLine = 32 << 20
	// maxJob bounds the code and inputs sent to one run.
	maxJob = 8 << 20
	// maxLog is the most of a run's printed text that is read back.
	maxLog = 64 << 10
)

// procConfig is what a process needs to be started.
type procConfig struct {
	Interpreter string
	TmpDir      string // a folder under which each process gets its own
	MemoryMB    int
	Network     bool
}

// proc is one Python process: it is started ahead of time, runs exactly one
// job and is then gone.
type proc struct {
	cmd     *exec.Cmd
	stdin   io.WriteCloser
	msgs    chan []byte // lines of the runner's stdout; closed at its end
	done    chan struct{}
	tree    *tree
	root    string
	logPath string
	stderr  *tail
	started time.Time

	killed   atomic.Bool
	timedOut atomic.Bool
	idleAt   time.Time
	exitErr  error
	once     sync.Once
}

// startProc starts the runner. It does not wait for it to be ready.
func startProc(c procConfig) (*proc, error) {
	if err := os.MkdirAll(c.TmpDir, 0o700); err != nil {
		return nil, err
	}
	root, err := os.MkdirTemp(c.TmpDir, "run-")
	if err != nil {
		return nil, err
	}
	work := filepath.Join(root, "work")
	if err := os.Mkdir(work, 0o700); err != nil {
		_ = os.RemoveAll(root)
		return nil, err
	}
	cmd := exec.CommandContext(context.Background(), c.Interpreter, "-I", "-X", "utf8", "-c", runnerSource) //nolint:gosec // runs the managed interpreter with arguments Mercury builds itself
	cmd.Dir = work
	cmd.Env = runEnv(c, work)
	p := &proc{cmd: cmd, root: root, logPath: filepath.Join(root, "log"), stderr: &tail{max: 4 << 10},
		msgs: make(chan []byte, 4), done: make(chan struct{}), started: time.Now()}
	cmd.Stderr = p.stderr
	if p.stdin, err = cmd.StdinPipe(); err != nil {
		_ = os.RemoveAll(root)
		return nil, err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		_ = os.RemoveAll(root)
		return nil, err
	}
	configure(cmd)
	if err := cmd.Start(); err != nil {
		_ = os.RemoveAll(root)
		return nil, fmt.Errorf("start Python: %w", err)
	}
	if p.tree, err = adopt(cmd, c.MemoryMB); err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		_ = os.RemoveAll(root)
		return nil, err
	}
	go p.read(out)
	return p, nil
}

// read passes the runner's stdout on as lines; a line over maxLine kills the process.
func (p *proc) read(out io.Reader) {
	br := bufio.NewReaderSize(out, 64<<10)
	var line []byte
	for {
		chunk, isPrefix, err := br.ReadLine()
		if err != nil {
			break
		}
		line = append(line, chunk...)
		if len(line) > maxLine {
			p.kill()
			_, _ = io.Copy(io.Discard, br)
			break
		}
		if isPrefix {
			continue
		}
		select {
		case p.msgs <- line:
		default: // a runner that talks too much is not worth waiting for
			p.kill()
		}
		line = nil
	}
	p.exitErr = p.cmd.Wait()
	close(p.msgs)
	close(p.done)
}

func (p *proc) alive() bool {
	select {
	case <-p.done:
		return false
	default:
		return !p.killed.Load()
	}
}

// kill ends the process and everything it started.
func (p *proc) kill() {
	p.killed.Store(true)
	p.tree.kill()
	if p.cmd.Process != nil {
		_ = p.cmd.Process.Kill()
	}
}

// discard kills the process and removes its folder.
func (p *proc) discard() {
	p.kill()
	p.once.Do(func() {
		go func() {
			<-p.done
			p.tree.release()
			removeAll(p.root)
		}()
	})
}

// removeAll tries a few times: on Windows a file stays locked for a moment
// after its process was killed.
func removeAll(dir string) {
	for i := 0; i < 20; i++ {
		if os.RemoveAll(dir) == nil {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// waitReady waits for the runner's ready line.
func (p *proc) waitReady(timeout time.Duration) error {
	t := time.NewTimer(timeout)
	defer t.Stop()
	select {
	case line, ok := <-p.msgs:
		if !ok {
			return fmt.Errorf("Python stopped while starting: %s", p.startupError()) //nolint:staticcheck // Python is a proper noun
		}
		var m struct {
			Ready bool `json:"ready"`
		}
		if json.Unmarshal(line, &m) != nil || !m.Ready {
			return errors.New("Python started but did not say it was ready") //nolint:staticcheck // Python is a proper noun
		}
		return nil
	case <-t.C:
		return errors.New("Python did not start in time") //nolint:staticcheck // Python is a proper noun
	}
}

func (p *proc) startupError() string {
	s := strings.TrimSpace(p.stderr.String())
	if s == "" {
		if p.exitErr != nil {
			return p.exitErr.Error()
		}
		return "no output"
	}
	return s
}

type jobMsg struct {
	Code    string          `json:"code"`
	Inputs  json.RawMessage `json:"inputs"`
	LogPath string          `json:"log_path"`
}

type replyMsg struct {
	Outputs map[string]any `json:"outputs"`
	Error   *struct {
		Kind    string `json:"kind"`
		Message string `json:"message"`
	} `json:"error"`
}

// run gives the process its one job and waits for the answer, for at most
// timeout. The process is killed in the end whatever happened. It returns the
// outputs and what the code printed.
func (p *proc) run(done <-chan struct{}, code string, inputs json.RawMessage, timeout time.Duration, memoryMB int) (map[string]any, string, error) {
	defer p.discard()
	line, err := json.Marshal(jobMsg{Code: code, Inputs: inputs, LogPath: p.logPath})
	if err != nil {
		return nil, "", &Error{CodeError, "the code and inputs cannot be sent to Python: " + err.Error()}
	}
	timer := time.AfterFunc(timeout, func() { p.timedOut.Store(true); p.kill() })
	defer timer.Stop()
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		select {
		case <-done:
			p.kill()
		case <-stop:
		}
	}()
	if _, err := p.stdin.Write(append(line, '\n')); err != nil && !p.timedOut.Load() {
		return nil, p.logs(), &Error{CodeError, "Python stopped before it got the code: " + p.startupError()}
	}
	_ = p.stdin.Close()
	reply, ok := <-p.msgs
	logs := p.logs()
	switch {
	case p.timedOut.Load():
		return nil, logs, &Error{CodeTimeout, fmt.Sprintf("the code ran longer than %s", fmtDuration(timeout))}
	case p.killed.Load() && !ok:
		return nil, logs, &Error{CodeUnavailable, "the Python run was cancelled"}
	case !ok:
		return nil, logs, &Error{CodeError, stopMessage(p.exitErr, p.stderr.String(), memoryMB)}
	}
	var r replyMsg
	if err := json.Unmarshal(reply, &r); err != nil {
		return nil, logs, &Error{CodeError, "Python answered with something that is not a result"}
	}
	if r.Error != nil {
		return nil, logs, &Error{CodeError, r.Error.Message}
	}
	if r.Outputs == nil {
		return nil, logs, &Error{CodeError, "main did not return a dict"}
	}
	return r.Outputs, logs, nil
}

// stopMessage says why a process ended without an answer. It names memory
// only when there is evidence (the system's out-of-memory exit code or a
// MemoryError in what the process wrote); a process that was killed from
// outside, by whatever, is just reported as killed, with the memory limit
// named as one possible cause.
func stopMessage(exitErr error, stderr string, memoryMB int) string {
	stderr = strings.TrimSpace(stderr)
	var ee *exec.ExitError
	errors.As(exitErr, &ee)
	var msg string
	switch {
	case (ee != nil && memoryExit(ee.ExitCode())) || strings.Contains(stderr, "MemoryError"):
		msg = "the Python process ran out of memory"
		if memoryMB > 0 {
			msg += fmt.Sprintf(" (the limit is %d MB)", memoryMB)
		}
	case ee != nil && ee.ExitCode() == -1:
		msg = "the Python process was killed (" + ee.Error() + ") and gave no answer"
		if memoryMB > 0 {
			msg += fmt.Sprintf("; one possible cause is the memory limit of %d MB", memoryMB)
		}
	default:
		msg = "the Python process stopped without an answer"
		if ee != nil {
			msg += " (" + ee.Error() + ")"
		}
	}
	if stderr != "" {
		msg += ": " + stderr
	}
	return msg
}

// logs reads what the code printed.
func (p *proc) logs() string {
	f, err := os.Open(p.logPath)
	if err != nil {
		return ""
	}
	defer func() { _ = f.Close() }()
	b, _ := io.ReadAll(io.LimitReader(f, maxLog+256))
	return strings.ToValidUTF8(string(b), "\uFFFD")
}

func fmtDuration(d time.Duration) string {
	if d >= time.Second && d%time.Second == 0 {
		return strconv.Itoa(int(d/time.Second)) + " s"
	}
	return d.Round(time.Millisecond).String()
}

// runEnv is the whole environment of a Python process: Mercury's own
// variables (keys, database addresses, tokens) never reach it.
func runEnv(c procConfig, work string) []string {
	env := []string{
		"TEMP=" + work, "TMP=" + work, "TMPDIR=" + work, "HOME=" + work, "USERPROFILE=" + work,
		"MPLCONFIGDIR=" + work, "MPLBACKEND=Agg",
		"OMP_NUM_THREADS=1", "OPENBLAS_NUM_THREADS=1", "MKL_NUM_THREADS=1", "NUMEXPR_NUM_THREADS=1",
		"PYTHONUTF8=1", "PYTHONIOENCODING=utf-8",
		"MERCURY_PY_MEMORY_MB=" + strconv.Itoa(c.MemoryMB),
	}
	if c.Network {
		env = append(env, "MERCURY_PY_NETWORK=1")
		for _, k := range []string{"HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY", "http_proxy", "https_proxy", "no_proxy", "SSL_CERT_FILE", "SSL_CERT_DIR", "REQUESTS_CA_BUNDLE"} {
			if v := os.Getenv(k); v != "" {
				env = append(env, k+"="+v)
			}
		}
	}
	if runtime.GOOS == "windows" {
		env = append(env, "SYSTEMROOT="+os.Getenv("SYSTEMROOT"), "PATH="+filepath.Dir(c.Interpreter))
	} else {
		env = append(env, "PATH=/usr/local/bin:/usr/bin:/bin", "LANG=C.UTF-8")
	}
	return env
}

// tail keeps the last max bytes written to it.
type tail struct {
	mu  sync.Mutex
	max int
	b   []byte
}

func (t *tail) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.b = append(t.b, p...)
	if len(t.b) > t.max {
		t.b = t.b[len(t.b)-t.max:]
	}
	return len(p), nil
}

func (t *tail) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return strings.ToValidUTF8(string(t.b), "\uFFFD")
}
