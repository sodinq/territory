//go:build windows

package supervisor

import (
	"os/exec"
	"syscall"
)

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
