//go:build !windows

package connector

import (
	"os/exec"
	"syscall"
)

// prepare puts the process in its own group, so the whole tree can be stopped.
func prepare(cmd *exec.Cmd) { cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true} }

func attach(*exec.Cmd) {}

// killTree kills the process and every process it started (its group).
func killTree(cmd *exec.Cmd) {
	if cmd.Process == nil {
		return
	}
	_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	_ = cmd.Process.Kill()
}

func forget(*exec.Cmd) {}
