//go:build windows

package pyruntime

import (
	"fmt"
	"os/exec"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// tree is the group of processes of one run: a Job Object that kills all of
// them when closed and limits the memory each may commit.
type tree struct{ job windows.Handle }

var ntResume = windows.NewLazySystemDLL("ntdll.dll").NewProc("NtResumeProcess")

// configure starts the process suspended (so no child can be made before it
// is in the job) and without a console window.
func configure(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{
		CreationFlags: windows.CREATE_SUSPENDED | windows.CREATE_NEW_PROCESS_GROUP | windows.CREATE_NO_WINDOW,
	}
}

// quiet is configure for helper programs (pip, venv) that need no job.
func quiet(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NEW_PROCESS_GROUP | windows.CREATE_NO_WINDOW}
}

// adopt puts a process started with configure under a new Job Object with
// kill-on-close and a per-process memory limit, then lets it run.
func adopt(cmd *exec.Cmd, memMB int) (*tree, error) {
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return nil, fmt.Errorf("job object: %w", err)
	}
	var info windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	info.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE | windows.JOB_OBJECT_LIMIT_DIE_ON_UNHANDLED_EXCEPTION
	if memMB > 0 {
		info.BasicLimitInformation.LimitFlags |= windows.JOB_OBJECT_LIMIT_PROCESS_MEMORY
		info.ProcessMemoryLimit = uintptr(memMB) << 20
	}
	if _, err := windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation,
		//nolint:gosec // Win32 job-object call: pointer to a local struct whose size is passed along
		uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info))); err != nil {
		_ = windows.CloseHandle(job)
		return nil, fmt.Errorf("job limits: %w", err)
	}
	h, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE|windows.PROCESS_SUSPEND_RESUME, false, uint32(cmd.Process.Pid)) //nolint:gosec // process ids are small positive integers; exit codes are DWORDs
	if err != nil {
		_ = windows.CloseHandle(job)
		return nil, fmt.Errorf("open process: %w", err)
	}
	defer func() { _ = windows.CloseHandle(h) }()
	if err := windows.AssignProcessToJobObject(job, h); err != nil {
		_ = windows.CloseHandle(job)
		return nil, fmt.Errorf("assign to job: %w", err)
	}
	if r, _, _ := ntResume.Call(uintptr(h)); r != 0 {
		_ = windows.CloseHandle(job)
		return nil, fmt.Errorf("resume process: status %#x", r)
	}
	return &tree{job: job}, nil
}

// memoryExit reports whether an exit code is the system's "no memory" status
// (no memory, commitment limit, quota, insufficient resources).
func memoryExit(code int) bool {
	//nolint:gosec // process ids are small positive integers; exit codes are DWORDs
	switch uint32(code) {
	case 0xC0000017, 0xC000012D, 0xC0000044, 0xC000009A:
		return true
	}
	return false
}

// kill ends every process of the run.
func (t *tree) kill() {
	if t == nil || t.job == 0 {
		return
	}
	_ = windows.TerminateJobObject(t.job, 1)
}

// release frees the job; processes still in it die with it.
func (t *tree) release() {
	if t == nil || t.job == 0 {
		return
	}
	_ = windows.CloseHandle(t.job)
	t.job = 0
}
