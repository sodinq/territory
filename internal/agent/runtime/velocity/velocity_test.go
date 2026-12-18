package velocity

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sodinq/territory/api/v1alpha1"
	"github.com/sodinq/territory/internal/agent/runtime"
)

type stubLocator struct{}

func (stubLocator) Locate(context.Context, string) (string, bool, error) {
	return "/opt/java/bin/java", true, nil
}

func proxyAllocation(backends map[string]any, try []any) *v1alpha1.Allocation {
	allocation := &v1alpha1.Allocation{}
	allocation.ObjectMeta.Name = "proxy-tennismatch-0"
	config := map[string]any{"backends": backends}
	if try != nil {
		config["try"] = try
	}
	allocation.Spec = v1alpha1.AllocationSpec{
		Runtime: Name,
		Server: v1alpha1.ServerSpec{
			Version: "4.4.1",
			Port:    25600,
			MOTD:    "Proxy",
		},
		Java:       v1alpha1.JavaSpec{Memory: "1Gi"},
		Extensions: map[string]v1alpha1.ExtensionRequirement{Name: {Version: "0.1.0", Config: config}},
	}
	return allocation
}

func fillServer(t *testing.T) (*httptest.Server, string) {
	t.Helper()
	jar := []byte("velocity jar bytes")
	sum := sha256.Sum256(jar)
	checksum := hex.EncodeToString(sum[:])
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/builds"):
			if r.URL.Path != "/projects/velocity/versions/4.4.1/builds" {
				http.NotFound(w, r)
				return
			}
			_, _ = w.Write([]byte(`[{"id":1,"channel":"STABLE","downloads":{"server:default":{"name":"velocity-4.4.1-1.jar","checksums":{"sha256":"` + checksum + `"},"size":` + itoa(len(jar)) + `,"url":"http://` + r.Host + `/jar"}}}]`))
		case r.URL.Path == "/jar":
			_, _ = w.Write(jar)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	return server, checksum
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	digits := ""
	for n > 0 {
		digits = string(rune('0'+n%10)) + digits
		n /= 10
	}
	return digits
}

func TestPrepareDownloadsAndWritesVelocityToml(t *testing.T) {
	server, checksum := fillServer(t)
	rt := &Runtime{Downloader: NewDownloaderFor(server.URL), JavaLocator: stubLocator{}}
	workDir := t.TempDir()
	artifactDir := t.TempDir()
	// Backends deliberately out of order: default try order is sorted.
	allocation := proxyAllocation(map[string]any{"tennismatch": "127.0.0.1:25566", "arena": "127.0.0.1:25567"}, nil)
	spec, err := rt.Prepare(t.Context(), runtime.PrepareRequest{Allocation: allocation, WorkDir: workDir, ArtifactDir: artifactDir})
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	jarPath := filepath.Join(artifactDir, "velocity-4.4.1-1.jar")
	wantCommand := []string{"/opt/java/bin/java", "-Xms1073741824", "-Xmx1073741824", "-jar", jarPath}
	if strings.Join(spec.Command, " ") != strings.Join(wantCommand, " ") {
		t.Errorf("command = %v, want %v", spec.Command, wantCommand)
	}
	if spec.Dir != workDir || spec.ReadyAddress != "127.0.0.1:25600" {
		t.Errorf("dir/ready = %q / %q", spec.Dir, spec.ReadyAddress)
	}
	if len(spec.Artifacts) != 1 || spec.Artifacts[0].Path != jarPath || spec.Artifacts[0].SHA256 != checksum {
		t.Errorf("artifacts = %+v", spec.Artifacts)
	}
	config, err := os.ReadFile(filepath.Join(workDir, ConfigFile))
	if err != nil {
		t.Fatalf("read velocity.toml: %v", err)
	}
	for _, want := range []string{
		`bind = "0.0.0.0:25600"`,
		`motd = "Proxy"`,
		`"tennismatch" = "127.0.0.1:25566"`,
		`"arena" = "127.0.0.1:25567"`,
		`try = ["arena", "tennismatch"]`,
	} {
		if !strings.Contains(string(config), want) {
			t.Errorf("velocity.toml lacks %q:\n%s", want, config)
		}
	}
}

func TestPrepareRespectsTryOrder(t *testing.T) {
	server, _ := fillServer(t)
	rt := &Runtime{Downloader: NewDownloaderFor(server.URL)}
	allocation := proxyAllocation(map[string]any{"a": "127.0.0.1:25566", "b": "127.0.0.1:25567"}, []any{"b", "a"})
	spec, err := rt.Prepare(t.Context(), runtime.PrepareRequest{Allocation: allocation, WorkDir: t.TempDir(), ArtifactDir: t.TempDir()})
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	config, _ := os.ReadFile(filepath.Join(spec.Dir, ConfigFile))
	if !strings.Contains(string(config), `try = ["b", "a"]`) {
		t.Errorf("velocity.toml lost the explicit try order:\n%s", config)
	}
}

func TestPreplacedVelocityJarWins(t *testing.T) {
	artifactDir := t.TempDir()
	preplaced := filepath.Join(artifactDir, "velocity-4.4.1-42.jar")
	if err := os.WriteFile(preplaced, []byte("operator supplied"), 0o644); err != nil {
		t.Fatalf("write jar: %v", err)
	}
	rt := &Runtime{Downloader: NewDownloaderFor("http://127.0.0.1:1")}
	spec, err := rt.Prepare(t.Context(), runtime.PrepareRequest{
		Allocation:  proxyAllocation(map[string]any{"a": "127.0.0.1:25566"}, nil),
		WorkDir:     t.TempDir(),
		ArtifactDir: artifactDir,
	})
	if err != nil {
		t.Fatalf("Prepare with a cached jar tried the network: %v", err)
	}
	if len(spec.Artifacts) != 1 || spec.Artifacts[0].Path != preplaced {
		t.Errorf("artifacts = %+v, want the pre-placed jar", spec.Artifacts)
	}
}

func TestPrepareRejectsBadInputs(t *testing.T) {
	rt := &Runtime{Downloader: NewDownloaderFor("http://127.0.0.1:1")}
	tests := []struct {
		name     string
		mutate   func(*v1alpha1.Allocation)
		wantPart string
	}{
		{"wrong runtime", func(a *v1alpha1.Allocation) { a.Spec.Runtime = "minecraft.paper" }, "asks for runtime"},
		{"missing version", func(a *v1alpha1.Allocation) { a.Spec.Server.Version = "" }, "spec.server.version is required"},
		{"no config", func(a *v1alpha1.Allocation) { a.Spec.Extensions = nil }, "spec.extensions"},
		{"no backends", func(a *v1alpha1.Allocation) {
			a.Spec.Extensions = map[string]v1alpha1.ExtensionRequirement{Name: {Config: map[string]any{"backends": map[string]any{}}}}
		}, "needs at least one server"},
		{"unknown try entry", func(a *v1alpha1.Allocation) {
			a.Spec.Extensions = map[string]v1alpha1.ExtensionRequirement{Name: {Config: map[string]any{
				"backends": map[string]any{"a": "127.0.0.1:1"},
				"try":      []any{"ghost"},
			}}}
		}, `try lists "ghost"`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			allocation := proxyAllocation(map[string]any{"a": "127.0.0.1:25566"}, nil)
			tc.mutate(allocation)
			_, err := rt.Prepare(t.Context(), runtime.PrepareRequest{Allocation: allocation, WorkDir: t.TempDir(), ArtifactDir: t.TempDir()})
			if err == nil || !strings.Contains(err.Error(), tc.wantPart) {
				t.Errorf("Prepare error = %v, want it to contain %q", err, tc.wantPart)
			}
		})
	}
}

func TestCleanupPurge(t *testing.T) {
	rt := &Runtime{}
	workDir := filepath.Join(t.TempDir(), "proxy")
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := rt.Cleanup(t.Context(), runtime.CleanupRequest{WorkDir: workDir, PurgeData: false}); err != nil {
		t.Fatalf("Cleanup: %v", err)
	}
	if _, err := os.Stat(workDir); err != nil {
		t.Errorf("Cleanup without purge removed the directory: %v", err)
	}
	if err := rt.Cleanup(t.Context(), runtime.CleanupRequest{WorkDir: workDir, PurgeData: true}); err != nil {
		t.Fatalf("Cleanup purge: %v", err)
	}
	if _, err := os.Stat(workDir); !os.IsNotExist(err) {
		t.Errorf("Cleanup with purge left the directory: %v", err)
	}
}
