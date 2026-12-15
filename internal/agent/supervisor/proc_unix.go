//go:build !windows

package supervisor

import (
	"os/exec"
	"syscall"
)

// processGroupAttr puts the server in its own process group, so a stop signal
// reaches the JVM and any child it spawned.
func processGroupAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Setpgid: true}
}

// terminateProcess asks politely: SIGTERM to the whole group.
func terminateProcess(cmd *exec.Cmd) {
	if cmd.Process == nil {
		return
	}
	_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
}

// killProcess is the last resort after the grace period.
func killProcess(cmd *exec.Cmd) {
	if cmd.Process == nil {
		return
	}
	_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
}
