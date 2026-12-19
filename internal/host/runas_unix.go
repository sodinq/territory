//go:build !windows

package host

import (
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"regexp"
	"strconv"
	"syscall"
)

var runAsNamePattern = regexp.MustCompile(`^[a-z_][a-z0-9_-]*$`)

// runAsState is the resolved unprivileged account for extension processes.
type runAsState struct {
	username string
	uid      uint32
	gid      uint32
}

// prepareRunAs resolves the configured extension user, creating it when the
// host runs as root and the account is missing, and makes the extension
// directories it needs owned by that user. A missing account the host cannot
// create, or a directory owned by someone else while the host is not root,
// fails startup with an actionable message.
func prepareRunAs(username string, dirs []string) (*runAsState, error) {
	if !runAsNamePattern.MatchString(username) {
		return nil, fmt.Errorf("host: extensions.run_as %q is not a valid user name (use lowercase letters, digits, '_' or '-')", username)
	}
	account, err := user.Lookup(username)
	if err != nil {
		if os.Geteuid() != 0 {
			return nil, fmt.Errorf("host: extensions.run_as %q: user does not exist; create it (e.g. useradd --system --no-create-home --shell /usr/sbin/nologin %s) or remove run_as", username, username)
		}
		create := exec.Command("useradd", "--system", "--no-create-home", "--shell", "/usr/sbin/nologin", username)
		if output, createErr := create.CombinedOutput(); createErr != nil {
			return nil, fmt.Errorf("host: extensions.run_as %q: user does not exist and useradd failed (%v: %s); create the user manually or remove run_as", username, createErr, string(output))
		}
		account, err = user.Lookup(username)
		if err != nil {
			return nil, fmt.Errorf("host: extensions.run_as %q: user still missing after useradd: %v", username, err)
		}
	}
	uid64, err := strconv.ParseUint(account.Uid, 10, 32)
	if err != nil {
		return nil, fmt.Errorf("host: extensions.run_as %q: invalid uid %q: %w", username, account.Uid, err)
	}
	gid64, err := strconv.ParseUint(account.Gid, 10, 32)
	if err != nil {
		return nil, fmt.Errorf("host: extensions.run_as %q: invalid gid %q: %w", username, account.Gid, err)
	}
	state := &runAsState{username: username, uid: uint32(uid64), gid: uint32(gid64)}
	for _, dir := range dirs {
		if err := ensureOwnedBy(dir, state); err != nil {
			return nil, err
		}
	}
	return state, nil
}

func ensureOwnedBy(dir string, state *runAsState) error {
	info, err := os.Stat(dir)
	if err != nil {
		return fmt.Errorf("host: extensions.run_as %q: directory %s: %w", state.username, dir, err)
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return nil
	}
	if stat.Uid == state.uid {
		return nil
	}
	if os.Geteuid() != 0 {
		return fmt.Errorf("host: extensions.run_as %q: directory %s is owned by uid %d, not %q (uid %d); run `chown -R %s: %s %s` or start the control plane as root so the host can fix ownership",
			state.username, dir, stat.Uid, state.username, state.uid, state.username, state.username, dir)
	}
	if err := filepath.WalkDir(dir, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if err := os.Lchown(path, int(state.uid), int(state.gid)); err != nil {
			return fmt.Errorf("chown %s: %w", path, err)
		}
		return nil
	}); err != nil {
		return fmt.Errorf("host: extensions.run_as %q: give ownership of %s to the user: %w", state.username, dir, err)
	}
	return nil
}

func processGroupAttr(runAs *runAsState) *syscall.SysProcAttr {
	attr := &syscall.SysProcAttr{Setpgid: true}
	if runAs != nil {
		attr.Credential = &syscall.Credential{Uid: runAs.uid, Gid: runAs.gid}
	}
	return attr
}

// secureSocket restricts a socket to its owner and, when run_as is set,
// hands it to the extension user so only the host and extension can open it.
func secureSocket(path string, runAs *runAsState) error {
	if err := os.Chmod(path, 0o600); err != nil {
		return fmt.Errorf("chmod socket %s: %w", path, err)
	}
	if runAs != nil {
		if err := os.Chown(path, int(runAs.uid), int(runAs.gid)); err != nil {
			return fmt.Errorf("chown socket %s to %s: %w", path, runAs.username, err)
		}
	}
	return nil
}
