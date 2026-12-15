//go:build !windows

package e2e

import "syscall"

// processGone reports whether pid no longer exists.
func processGone(pid int) bool {
	return syscall.Kill(pid, 0) != nil
}
