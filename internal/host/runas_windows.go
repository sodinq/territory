//go:build windows

package host

import (
	"fmt"
	"os"
	"syscall"
)

type runAsState struct{}

func prepareRunAs(username string, _ []string) (*runAsState, error) {
	return nil, fmt.Errorf("host: extensions.run_as %q is only supported on Linux/Unix; remove run_as or run the control plane on Linux", username)
}

func processGroupAttr(*runAsState) *syscall.SysProcAttr { return nil }

func secureSocket(path string, _ *runAsState) error {
	if err := os.Chmod(path, 0o600); err != nil {
		return fmt.Errorf("chmod socket %s: %w", path, err)
	}
	return nil
}
