//go:build windows

package main

import (
	"os"
	"syscall"
)

var (
	ntdll       = syscall.NewLazyDLL("ntdll.dll")
	ntSuspend   = ntdll.NewProc("NtSuspendProcess")
	ntResume    = ntdll.NewProc("NtResumeProcess")
	procSuspend = uint32(0x0800) // PROCESS_SUSPEND_RESUME
)

func callNt(p *os.Process, proc *syscall.LazyProc) error {
	h, err := syscall.OpenProcess(procSuspend, false, uint32(p.Pid))
	if err != nil {
		return err
	}
	defer syscall.CloseHandle(h)
	r, _, _ := proc.Call(uintptr(h))
	if r != 0 {
		return syscall.Errno(r)
	}
	return nil
}

func suspendProcess(p *os.Process) error { return callNt(p, ntSuspend) }
func resumeProcess(p *os.Process) error  { return callNt(p, ntResume) }
