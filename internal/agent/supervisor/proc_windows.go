//go:build windows

package supervisor

import (
	"os/exec"
	"syscall"
)

// processGroupAttr is a no-op on Windows: there is no process group to signal.
func processGroupAttr() *syscall.SysProcAttr { return nil }

// terminateProcess asks the process to exit.
func terminateProcess(cmd *exec.Cmd) {
	if cmd.Process == nil {
		return
	}
	_ = cmd.Process.Kill()
}

// killProcess is the same on Windows; there is no softer signal to escalate to.
func killProcess(cmd *exec.Cmd) {
	if cmd.Process == nil {
		return
	}
	_ = cmd.Process.Kill()
}
