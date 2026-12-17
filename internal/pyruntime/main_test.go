package pyruntime

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
)

// TestMain lets the test binary stand in for the Python interpreter: when it
// is started the way the pool starts Python (-I -X utf8 -c <runner>), it
// speaks the runner's protocol in Go. That tests the pool without Python.
func TestMain(m *testing.M) {
	if len(os.Args) > 5 && os.Args[1] == "-I" && os.Args[2] == "-X" && os.Args[4] == "-c" {
		fakeRunner()
		return
	}
	code := m.Run()
	if realDir != "" {
		os.RemoveAll(realDir)
	}
	os.Exit(code)
}

// fakeRunner: the "code" of a job picks what happens.
//
//	pid           -> outputs {"pid": <pid>}
//	sleep         -> sleeps a minute (to be killed)
//	crash         -> exits without an answer
//	selfkill      -> kills itself (as if killed from outside)
//	log:<text>    -> writes <text> to the log file and answers {"logged": true}
//	echo          -> outputs the inputs
//	spawn         -> starts a child that sleeps and reports its pid in outputs
func fakeRunner() {
	out := bufio.NewWriter(os.Stdout)
	send := func(v any) {
		b, _ := json.Marshal(v)
		out.Write(append(b, '\n'))
		out.Flush()
	}
	send(map[string]any{"ready": true})
	line, err := bufio.NewReader(os.Stdin).ReadBytes('\n')
	if err != nil {
		os.Exit(0)
	}
	var job struct {
		Code    string
		Inputs  map[string]any
		LogPath string `json:"log_path"`
	}
	_ = json.Unmarshal(line, &job)
	switch {
	case job.Code == "pid":
		send(map[string]any{"outputs": map[string]any{"pid": os.Getpid()}})
	case job.Code == "sleep":
		fmt.Fprint(os.Stderr, "")
		_ = os.WriteFile(job.LogPath, []byte("before sleeping\n"), 0o600)
		time.Sleep(time.Minute)
	case job.Code == "crash":
		os.Exit(3)
	case job.Code == "selfkill":
		p, _ := os.FindProcess(os.Getpid())
		_ = p.Kill()
		time.Sleep(time.Minute)
	case strings.HasPrefix(job.Code, "log:"):
		_ = os.WriteFile(job.LogPath, []byte(strings.TrimPrefix(job.Code, "log:")), 0o600)
		send(map[string]any{"outputs": map[string]any{"logged": true}})
	case job.Code == "echo":
		send(map[string]any{"outputs": job.Inputs})
	case job.Code == "cwd":
		wd, _ := os.Getwd()
		send(map[string]any{"outputs": map[string]any{"cwd": wd, "secret": os.Getenv("MERCURY_MASTER_KEY"), "tmp": os.Getenv("TEMP") + os.Getenv("TMPDIR")}})
	case job.Code == "error":
		send(map[string]any{"error": map[string]any{"kind": "error", "message": "ZeroDivisionError: x"}})
	case job.Code == "badreply":
		out.WriteString("not json\n")
		out.Flush()
	default:
		send(map[string]any{"outputs": map[string]any{"code": job.Code}})
	}
	os.Exit(0)
}
