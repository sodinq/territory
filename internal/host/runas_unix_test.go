//go:build !windows

package host

import (
	"os"
	"os/user"
	"strings"
	"testing"

	"github.com/sodinq/territory/internal/extension"
)

func TestRunAsRejectsInvalidUserName(t *testing.T) {
	_, err := New(Options{
		PackageDir: t.TempDir(),
		Manifest:   runAsTestManifest(t),
		SocketDir:  t.TempDir(),
		RunAs:      "Bad Name!",
		Command:    []string{os.Args[0]},
	})
	if err == nil || !strings.Contains(err.Error(), "not a valid user name") {
		t.Fatalf("invalid user name error = %v", err)
	}
}

func TestRunAsCurrentUserOnUnix(t *testing.T) {
	current, err := user.Current()
	if err != nil {
		t.Fatalf("user.Current: %v", err)
	}
	host, err := New(Options{
		PackageDir: t.TempDir(),
		Manifest:   runAsTestManifest(t),
		SocketDir:  t.TempDir(),
		RunAs:      current.Username,
		Command:    []string{os.Args[0]},
	})
	if err != nil {
		t.Fatalf("New with current user %q: %v", current.Username, err)
	}
	if host.runAs == nil {
		t.Fatal("runAs state was not prepared")
	}
	attr := processGroupAttr(host.runAs)
	if attr == nil || attr.Credential == nil {
		t.Fatalf("processGroupAttr did not set a credential: %+v", attr)
	}
	if host.environment() == nil {
		t.Fatal("environment missing")
	}
}

func TestSecureSocketRestrictsMode(t *testing.T) {
	dir := t.TempDir()
	path := dir + "/s.sock"
	if err := os.WriteFile(path, nil, 0o777); err != nil {
		t.Fatalf("write fake socket: %v", err)
	}
	if err := os.Chmod(path, 0o777); err != nil {
		t.Fatalf("chmod 777: %v", err)
	}
	if err := secureSocket(path, nil); err != nil {
		t.Fatalf("secureSocket: %v", err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("socket mode = %o, want 600", info.Mode().Perm())
	}
}
