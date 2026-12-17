//go:build !windows

package pyruntime

import (
	"os/exec"
	"syscall"
)

// tree is the process group of one run.
type tree struct{ pgid int }

// configure gives the process its own process group, so one signal reaches
// it and everything it started. The memory limit is set by the runner itself
// (setrlimit) before user code runs.
func configure(cmd *exec.Cmd) { cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true} }

// quiet is configure for helper programs (pip, venv).
func quiet(cmd *exec.Cmd) { configure(cmd) }

func adopt(cmd *exec.Cmd, _ int) (*tree, error) { return &tree{pgid: cmd.Process.Pid}, nil }

func (t *tree) kill() {
	if t != nil && t.pgid > 0 {
		_ = syscall.Kill(-t.pgid, syscall.SIGKILL)
	}
}

func (t *tree) release() { t.kill() }

// memoryExit reports whether an exit code says the process ran out of memory.
// On Unix nothing does: a process over its limit gets a MemoryError instead.
func memoryExit(int) bool { return false }
