package vanilla

import (
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sodinq/territory/api/v1alpha1"
	"github.com/sodinq/territory/internal/agent/runtime"
	"github.com/sodinq/territory/internal/agent/runtime/minecraft"
)

type stubLocator struct {
	path string
}

func (s stubLocator) Locate(context.Context, string) (string, bool, error) {
	if s.path == "" {
		return "", false, nil
	}
	return s.path, true, nil
}

var jarBytes = []byte("not really a jar, but stable bytes for hashing")

func mojangServer(t *testing.T, servedJar []byte, publishedSHA1 string) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	var server *httptest.Server
	mux.HandleFunc("/version_manifest_v2.json", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"versions": []map[string]any{
				{"id": "1.20.6", "type": "release", "url": server.URL + "/v/1.20.6.json"},
				{"id": "1.21.11", "type": "release", "url": server.URL + "/v/1.21.11.json"},
			},
		})
	})
	mux.HandleFunc("/v/1.21.11.json", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"downloads": map[string]any{
				"server": map[string]any{
					"url":  server.URL + "/jar/1.21.11",
					"sha1": publishedSHA1,
					"size": len(servedJar),
				},
			},
		})
	})
	mux.HandleFunc("/jar/1.21.11", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(servedJar)
	})
	server = httptest.NewServer(mux)
	t.Cleanup(server.Close)
	return server
}

func sha1Hex(data []byte) string {
	sum := sha1.Sum(data)
	return hex.EncodeToString(sum[:])
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func vanillaAllocation(version string) *v1alpha1.Allocation {
	allocation := &v1alpha1.Allocation{}
	allocation.ObjectMeta.Name = "lobby-0"
	allocation.Spec = v1alpha1.AllocationSpec{
		Runtime: Name,
		Server: v1alpha1.ServerSpec{
			Version: version,
			EULA:    true,
			Port:    25571,
			MOTD:    "vanilla lobby",
		},
		Java: v1alpha1.JavaSpec{Memory: "2Gi"},
	}
	return allocation
}

func TestPrepareDownloadsVerifiesAndWritesConfiguration(t *testing.T) {
	server := mojangServer(t, jarBytes, sha1Hex(jarBytes))
	rt := &Runtime{
		ManifestURL: server.URL + "/version_manifest_v2.json",
		Client:      server.Client(),
		JavaLocator: stubLocator{path: "/opt/java/bin/java"},
	}
	workDir := t.TempDir()
	artifactDir := t.TempDir()
	spec, err := rt.Prepare(t.Context(), runtime.PrepareRequest{
		Allocation:  vanillaAllocation("1.21.11"),
		WorkDir:     workDir,
		ArtifactDir: artifactDir,
	})
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	jarPath := filepath.Join(artifactDir, "vanilla", "1.21.11", minecraft.ServerJar)
	if spec.Dir != workDir {
		t.Errorf("dir = %q, want %q", spec.Dir, workDir)
	}
	if spec.ReadyAddress != "127.0.0.1:25571" {
		t.Errorf("ready address = %q", spec.ReadyAddress)
	}
	wantCommand := []string{"/opt/java/bin/java", "-Xms2147483648", "-Xmx2147483648", "-jar", jarPath, "nogui"}
	if strings.Join(spec.Command, " ") != strings.Join(wantCommand, " ") {
		t.Errorf("command = %v, want %v", spec.Command, wantCommand)
	}
	if len(spec.Artifacts) != 1 || spec.Artifacts[0].Path != jarPath || spec.Artifacts[0].SHA256 != sha256Hex(jarBytes) {
		t.Errorf("artifacts = %+v", spec.Artifacts)
	}
	if data, err := os.ReadFile(filepath.Join(workDir, minecraft.EULAText)); err != nil || !strings.Contains(string(data), "eula=true") {
		t.Errorf("eula.txt = %q, %v", data, err)
	}
	properties, err := os.ReadFile(filepath.Join(workDir, minecraft.PropertiesFile))
	if err != nil {
		t.Fatalf("read properties: %v", err)
	}
	for _, want := range []string{"server-port=25571", "motd=vanilla lobby", "level-name=world"} {
		if !strings.Contains(string(properties), want) {
			t.Errorf("server.properties lacks %q:\n%s", want, properties)
		}
	}
	if data, err := os.ReadFile(jarPath); err != nil || string(data) != string(jarBytes) {
		t.Errorf("jar on disk = %q, %v", data, err)
	}
}

func TestPreplacedJarSkipsTheNetwork(t *testing.T) {
	artifactDir := t.TempDir()
	jarDir := filepath.Join(artifactDir, "vanilla", "1.21.11")
	if err := os.MkdirAll(jarDir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(jarDir, minecraft.ServerJar), jarBytes, 0o600); err != nil {
		t.Fatalf("write jar: %v", err)
	}
	rt := &Runtime{ManifestURL: "http://127.0.0.1:1/unreachable"}
	spec, err := rt.Prepare(t.Context(), runtime.PrepareRequest{
		Allocation:  vanillaAllocation("1.21.11"),
		WorkDir:     t.TempDir(),
		ArtifactDir: artifactDir,
	})
	if err != nil {
		t.Fatalf("Prepare with a cached jar tried the network: %v", err)
	}
	if len(spec.Artifacts) != 1 || spec.Artifacts[0].SHA256 != sha256Hex(jarBytes) {
		t.Errorf("artifacts = %+v", spec.Artifacts)
	}
}

func TestPrepareRejectsBadDownloads(t *testing.T) {
	t.Run("checksum mismatch", func(t *testing.T) {
		server := mojangServer(t, jarBytes, sha1Hex([]byte("something else")))
		rt := &Runtime{ManifestURL: server.URL + "/version_manifest_v2.json", Client: server.Client()}
		_, err := rt.Prepare(t.Context(), runtime.PrepareRequest{
			Allocation:  vanillaAllocation("1.21.11"),
			WorkDir:     t.TempDir(),
			ArtifactDir: t.TempDir(),
		})
		if err == nil || !strings.Contains(err.Error(), "SHA-1") {
			t.Fatalf("Prepare error = %v, want a SHA-1 mismatch", err)
		}
	})
	t.Run("unknown version", func(t *testing.T) {
		server := mojangServer(t, jarBytes, sha1Hex(jarBytes))
		rt := &Runtime{ManifestURL: server.URL + "/version_manifest_v2.json", Client: server.Client()}
		_, err := rt.Prepare(t.Context(), runtime.PrepareRequest{
			Allocation:  vanillaAllocation("9.9.9"),
			WorkDir:     t.TempDir(),
			ArtifactDir: t.TempDir(),
		})
		if err == nil || !strings.Contains(err.Error(), `no Minecraft version "9.9.9"`) {
			t.Fatalf("Prepare error = %v, want an unknown-version error", err)
		}
	})
	t.Run("eula not accepted", func(t *testing.T) {
		allocation := vanillaAllocation("1.21.11")
		allocation.Spec.Server.EULA = false
		rt := &Runtime{ManifestURL: "http://127.0.0.1:1/unreachable"}
		_, err := rt.Prepare(t.Context(), runtime.PrepareRequest{Allocation: allocation, WorkDir: t.TempDir(), ArtifactDir: t.TempDir()})
		if err == nil || !strings.Contains(err.Error(), "spec.server.eula") {
			t.Fatalf("Prepare error = %v, want an eula error", err)
		}
	})
	t.Run("wrong runtime", func(t *testing.T) {
		allocation := vanillaAllocation("1.21.11")
		allocation.Spec.Runtime = "minecraft.paper"
		rt := &Runtime{ManifestURL: "http://127.0.0.1:1/unreachable"}
		_, err := rt.Prepare(t.Context(), runtime.PrepareRequest{Allocation: allocation, WorkDir: t.TempDir(), ArtifactDir: t.TempDir()})
		if err == nil || !strings.Contains(err.Error(), "minecraft.paper") {
			t.Fatalf("Prepare error = %v, want a runtime mismatch", err)
		}
	})
}

func TestCleanupPurge(t *testing.T) {
	rt := &Runtime{}
	workDir := filepath.Join(t.TempDir(), "world")
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := rt.Cleanup(t.Context(), runtime.CleanupRequest{WorkDir: workDir, PurgeData: false}); err != nil {
		t.Fatalf("Cleanup without purge: %v", err)
	}
	if _, err := os.Stat(workDir); err != nil {
		t.Errorf("Cleanup without purge removed the directory: %v", err)
	}
	if err := rt.Cleanup(t.Context(), runtime.CleanupRequest{WorkDir: workDir, PurgeData: true}); err != nil {
		t.Fatalf("Cleanup with purge: %v", err)
	}
	if _, err := os.Stat(workDir); !os.IsNotExist(err) {
		t.Errorf("Cleanup with purge left the directory: %v", err)
	}
}
