package host

import (
	"os"
	"runtime"
	"strings"
	"testing"

	"github.com/sodinq/territory/internal/extension"
)

func runAsTestManifest(t *testing.T) *extension.Manifest {
	t.Helper()
	manifest := &extension.Manifest{
		ID:           "minecraft.test",
		Version:      "0.1.0",
		Platform:     "agent",
		Entrypoint:   "entrypoint",
		Capabilities: []string{"runtime.test"},
	}
	if err := manifest.Validate(); err != nil {
		t.Fatalf("manifest: %v", err)
	}
	return manifest
}

func TestRunAsRefusesUnknownUserOrUnsupportedPlatform(t *testing.T) {
	_, err := New(Options{
		PackageDir: t.TempDir(),
		Manifest:   runAsTestManifest(t),
		SocketDir:  t.TempDir(),
		RunAs:      "definitely-no-such-territory-user",
		Command:    []string{os.Args[0]},
	})
	if err == nil {
		t.Fatal("unknown run_as user was accepted")
	}
	if runtime.GOOS == "windows" {
		if !strings.Contains(err.Error(), "only supported on Linux/Unix") {
			t.Fatalf("windows run_as error = %v, want actionable unsupported message", err)
		}
		return
	}
	for _, want := range []string{"definitely-no-such-territory-user", "does not exist", "create it"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("unknown user error %q lacks %q", err, want)
		}
	}
}
