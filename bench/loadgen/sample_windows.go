//go:build windows

package main

import (
	"syscall"
	"unsafe"
)

var (
	kernel32         = syscall.NewLazyDLL("kernel32.dll")
	procGetProcMemKB = kernel32.NewProc("K32GetProcessMemoryInfo")
)

type processMemoryCounters struct {
	Cb                         uint32
	PageFaultCount             uint32
	PeakWorkingSetSize         uintptr
	WorkingSetSize             uintptr
	QuotaPeakPagedPoolUsage    uintptr
	QuotaPagedPoolUsage        uintptr
	QuotaPeakNonPagedPoolUsage uintptr
	QuotaNonPagedPoolUsage     uintptr
	PagefileUsage              uintptr
	PeakPagefileUsage          uintptr
}

// procUsage returns the working set (what Task Manager shows as memory) in
// bytes and the CPU time (kernel + user) in seconds of a process.
func procUsage(pid int) (rss int64, cpu float64, ok bool) {
	h, err := syscall.OpenProcess(0x1410, false, uint32(pid)) //nolint:gosec // process ids are small positive integers (access mask: query information, VM read, query limited)
	if err != nil {
		return 0, 0, false
	}
	defer func() { _ = syscall.CloseHandle(h) }()
	var c processMemoryCounters
	c.Cb = uint32(unsafe.Sizeof(c))
	//nolint:gosec // Win32 call: pointer to a local struct whose size is passed along
	if r, _, _ := procGetProcMemKB.Call(uintptr(h), uintptr(unsafe.Pointer(&c)), uintptr(c.Cb)); r == 0 {
		return 0, 0, false
	}
	var cr, ex, kr, us syscall.Filetime
	if err := syscall.GetProcessTimes(h, &cr, &ex, &kr, &us); err != nil {
		return 0, 0, false
	}
	ticks := func(f syscall.Filetime) float64 {
		return float64(uint64(f.HighDateTime)<<32|uint64(f.LowDateTime)) / 1e7
	}
	return int64(c.WorkingSetSize), ticks(kr) + ticks(us), true //nolint:gosec // process ids are small positive integers; the working-set size is a byte count
}
