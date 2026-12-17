//go:build windows

package host

import (
	"os/exec"
	"syscall"
)

// processGroupAttr is a no-op on Windows: there is no process group to signal.
func processGroupAttr() *syscall.SysProcAttr { return nil }

func terminateProcess(cmd *exec.Cmd) {
	if cmd.Process == nil {
		return
	}
	_ = cmd.Process.Kill()
}

func killProcess(cmd *exec.Cmd) {
	if cmd.Process == nil {
		return
	}
	_ = cmd.Process.Kill()
}
