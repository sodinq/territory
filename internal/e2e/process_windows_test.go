//go:build windows

package e2e

import "syscall"

var (
	kernel32        = syscall.NewLazyDLL("kernel32.dll")
	procOpenProcess = kernel32.NewProc("OpenProcess")
)

const (
	processQueryLimitedInfo = 0x1000
	stillActive             = 259
)

// processGone reports whether pid has exited, without waiting on it.
func processGone(pid int) bool {
	handle, _, _ := procOpenProcess.Call(processQueryLimitedInfo, 0, uintptr(uint32(pid)))
	if handle == 0 {
		return true
	}
	defer syscall.CloseHandle(syscall.Handle(handle))
	var code uint32
	if err := syscall.GetExitCodeProcess(syscall.Handle(handle), &code); err != nil {
		return true
	}
	return code != stillActive
}
