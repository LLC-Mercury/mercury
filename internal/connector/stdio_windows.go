//go:build windows

package connector

import (
	"os/exec"
	"sync"
	"syscall"
	"unsafe"
)

// On Windows a process tree is stopped through a job object: every process
// the child starts belongs to the job, and ending the job ends them all, even
// when the child itself is already gone.

var (
	kernel32            = syscall.NewLazyDLL("kernel32.dll")
	pCreateJob          = kernel32.NewProc("CreateJobObjectW")
	pSetJobInfo         = kernel32.NewProc("SetInformationJobObject")
	pAssignJob          = kernel32.NewProc("AssignProcessToJobObject")
	pTerminateJob       = kernel32.NewProc("TerminateJobObject")
	jobs                sync.Map // *exec.Cmd -> syscall.Handle
	jobLimitKillOnClose uint32   = 0x2000
)

// prepare hides the console window of the child.
func prepare(cmd *exec.Cmd) { cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true} }

// attach puts the started process into a new job that dies with Mercury.
func attach(cmd *exec.Cmd) {
	h, _, _ := pCreateJob.Call(0, 0)
	if h == 0 {
		return
	}
	// JOBOBJECT_EXTENDED_LIMIT_INFORMATION: only LimitFlags matters; the
	// structure is 144 bytes on 64-bit Windows and 112 on 32-bit.
	var info [144]byte
	flagsOffset := 16                                                    // BasicLimitInformation.LimitFlags
	*(*uint32)(unsafe.Pointer(&info[flagsOffset])) = jobLimitKillOnClose //nolint:gosec // Win32 job-object call: pointer to a local struct whose size is passed along
	size := uintptr(len(info))
	if unsafe.Sizeof(uintptr(0)) == 4 {
		size = 112
	}
	_, _, _ = pSetJobInfo.Call(h, 9, uintptr(unsafe.Pointer(&info[0])), size) //nolint:gosec // Win32 job-object call (JobObjectExtendedLimitInformation): pointer to a local buffer whose size is passed along
	ph, err := syscall.OpenProcess(0x1F0FFF, false, uint32(cmd.Process.Pid))  //nolint:gosec // process ids are small positive integers; exit codes are DWORDs
	if err != nil {
		_ = syscall.CloseHandle(syscall.Handle(h))
		return
	}
	defer func() { _ = syscall.CloseHandle(ph) }()
	if r, _, _ := pAssignJob.Call(h, uintptr(ph)); r == 0 {
		_ = syscall.CloseHandle(syscall.Handle(h))
		return
	}
	jobs.Store(cmd, syscall.Handle(h))
}

// killTree ends the job (every process in it), or just the process.
func killTree(cmd *exec.Cmd) {
	if v, ok := jobs.Load(cmd); ok {
		_, _, _ = pTerminateJob.Call(uintptr(v.(syscall.Handle)), 1)
	}
	if cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
}

// forget releases the job handle once the process is waited for.
func forget(cmd *exec.Cmd) {
	if v, ok := jobs.LoadAndDelete(cmd); ok {
		_ = syscall.CloseHandle(v.(syscall.Handle))
	}
}
