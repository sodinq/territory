package paper

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sodinq/territory/api/v1alpha1"
	"github.com/sodinq/territory/internal/agent/runtime"
	"github.com/sodinq/territory/internal/agent/runtime/papermc"
)

// fakeDownloader writes a jar into the cache and records the call.
type fakeDownloader struct {
	calls int
	err   error
}

func (f *fakeDownloader) Fetch(_ context.Context, minecraftVersion, destDir string) (string, string, error) {
	f.calls++
	if f.err != nil {
		return "", "", f.err
	}
	path := filepath.Join(destDir, "paper-"+minecraftVersion+".jar")
	if err := os.WriteFile(path, []byte("jar"), 0o644); err != nil {
		return "", "", err
	}
	sum := sha256.Sum256([]byte("jar"))
	return path, hex.EncodeToString(sum[:]), nil
}

type fakeJava struct{ path string }

func (f fakeJava) Locate(context.Context, string) (string, bool, error) {
	return f.path, f.path != "", nil
}

func prepare(t *testing.T, spec v1alpha1.AllocationSpec, opts ...func(*Runtime)) (*runtime.LaunchSpec, string) {
	t.Helper()
	workDir := t.TempDir()
	rt := &Runtime{Downloader: &fakeDownloader{}, JavaLocator: fakeJava{path: "/usr/bin/java"}}
	for _, opt := range opts {
		opt(rt)
	}
	allocation := &v1alpha1.Allocation{}
	allocation.ObjectMeta.Name = "survival-0"
	allocation.Spec = spec
	launch, err := rt.Prepare(t.Context(), runtime.PrepareRequest{
		Allocation:  allocation,
		WorkDir:     workDir,
		ArtifactDir: t.TempDir(),
	})
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	return launch, workDir
}

func baseSpec() v1alpha1.AllocationSpec {
	return v1alpha1.AllocationSpec{
		Runtime: Name,
		Server:  v1alpha1.ServerSpec{Version: "1.21.11", EULA: true, Port: 25565, MOTD: "territory survival"},
		Java:    v1alpha1.JavaSpec{Version: "21", Memory: "4Gi", Flags: []string{"-XX:+UseG1GC"}},
		Network: v1alpha1.NetworkSpec{Port: 25565},
	}
}

func TestPrepareWritesConfigurationAndCommand(t *testing.T) {
	spec := baseSpec()
	spec.Server.Properties = map[string]string{"view-distance": "10", "server-port": "25566"}
	launch, workDir := prepare(t, spec)

	eula, err := os.ReadFile(filepath.Join(workDir, EULAText))
	if err != nil {
		t.Fatalf("read eula.txt: %v", err)
	}
	if !strings.Contains(string(eula), "eula=true") {
		t.Errorf("eula.txt = %q", eula)
	}

	properties, err := os.ReadFile(filepath.Join(workDir, PropertiesFile))
	if err != nil {
		t.Fatalf("read server.properties: %v", err)
	}
	for _, want := range []string{"view-distance=10", "server-port=25566", "level-name=world", "motd=territory survival"} {
		if !strings.Contains(string(properties), want) {
			t.Errorf("server.properties lacks %q:\n%s", want, properties)
		}
	}

	command := strings.Join(launch.Command, " ")
	for _, want := range []string{"/usr/bin/java", "-Xms4294967296", "-Xmx4294967296", "-XX:+UseG1GC", "-jar", "nogui"} {
		if !strings.Contains(command, want) {
			t.Errorf("command %q lacks %q", command, want)
		}
	}
	if launch.Dir != workDir {
		t.Errorf("launch dir = %q, want %q", launch.Dir, workDir)
	}
	if !strings.Contains(strings.Join(launch.Env, "\n"), "TERRITORY_SERVER_PORT=25565") {
		t.Errorf("env = %v, want the server port", launch.Env)
	}
	if launch.ReadyAddress != "127.0.0.1:25565" {
		t.Errorf("ReadyAddress = %q, want 127.0.0.1:25565", launch.ReadyAddress)
	}
	if len(launch.Artifacts) != 1 || launch.Artifacts[0].SHA256 == "" {
		t.Errorf("artifacts = %+v, want one with a checksum", launch.Artifacts)
	}
}

func TestPrepareIsIdempotentAndPreservesTheWorld(t *testing.T) {
	_, workDir := prepare(t, baseSpec())
	worldDir := filepath.Join(workDir, "world")
	if err := os.MkdirAll(worldDir, 0o750); err != nil {
		t.Fatalf("mkdir world: %v", err)
	}
	level := filepath.Join(worldDir, "level.dat")
	if err := os.WriteFile(level, []byte("precious"), 0o644); err != nil {
		t.Fatalf("write level: %v", err)
	}
	propertiesPath := filepath.Join(workDir, PropertiesFile)
	first, err := os.ReadFile(propertiesPath)
	if err != nil {
		t.Fatalf("read properties: %v", err)
	}

	prepare(t, baseSpec())

	content, err := os.ReadFile(level)
	if err != nil || string(content) != "precious" {
		t.Fatalf("world data was touched: %q, %v", content, err)
	}
	second, err := os.ReadFile(propertiesPath)
	if err != nil {
		t.Fatalf("read properties after second prepare: %v", err)
	}
	if string(first) != string(second) {
		t.Errorf("server.properties changed between identical prepares:\n%s\n---\n%s", first, second)
	}
}

func TestPrepareRefusesBadConfigBeforeDownloading(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*v1alpha1.AllocationSpec)
	}{
		{name: "eula not accepted", mutate: func(s *v1alpha1.AllocationSpec) { s.Server.EULA = false }},
		{name: "no server version", mutate: func(s *v1alpha1.AllocationSpec) { s.Server.Version = "" }},
		{name: "port out of range", mutate: func(s *v1alpha1.AllocationSpec) { s.Server.Port = 70000 }},
		{name: "wrong runtime", mutate: func(s *v1alpha1.AllocationSpec) { s.Runtime = "minecraft.forge" }},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			spec := baseSpec()
			tc.mutate(&spec)
			downloader := &fakeDownloader{}
			rt := &Runtime{Downloader: downloader, JavaLocator: fakeJava{}}
			allocation := &v1alpha1.Allocation{}
			allocation.ObjectMeta.Name = "survival-0"
			allocation.Spec = spec
			if _, err := rt.Prepare(t.Context(), runtime.PrepareRequest{Allocation: allocation, WorkDir: t.TempDir(), ArtifactDir: t.TempDir()}); err == nil {
				t.Fatal("Prepare accepted an invalid spec")
			}
			if downloader.calls != 0 {
				t.Errorf("downloader was called %d times before validation", downloader.calls)
			}
		})
	}
}

func TestCleanupPurge(t *testing.T) {
	workDir := t.TempDir()
	rt := &Runtime{}
	allocation := &v1alpha1.Allocation{}
	allocation.Spec = baseSpec()
	if err := rt.Cleanup(t.Context(), runtime.CleanupRequest{Allocation: allocation, WorkDir: workDir}); err != nil {
		t.Fatalf("Cleanup: %v", err)
	}
	if _, err := os.Stat(workDir); err != nil {
		t.Errorf("Cleanup without purge removed the directory: %v", err)
	}
	if err := rt.Cleanup(t.Context(), runtime.CleanupRequest{Allocation: allocation, WorkDir: workDir, PurgeData: true}); err != nil {
		t.Fatalf("Cleanup with purge: %v", err)
	}
	if _, err := os.Stat(workDir); !os.IsNotExist(err) {
		t.Errorf("Cleanup with purge left the directory: %v", err)
	}
}

func TestDownloaderUsesTheV3APIAndCaches(t *testing.T) {
	jar := []byte("server jar bytes")
	sum := sha256.Sum256(jar)
	checksum := hex.EncodeToString(sum[:])

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/builds"):
			if r.URL.Path != "/projects/paper/versions/1.21.11/builds" {
				http.NotFound(w, r)
				return
			}
			// newest first: an experimental build then a stable one
			_, _ = w.Write([]byte(`[
				{"id":200,"channel":"EXPERIMENTAL","downloads":{"server:default":{"name":"paper-1.21.11-200.jar","checksums":{"sha256":"deadbeef"},"size":1,"url":"http://` + r.Host + `/jar/200"}}},
				{"id":199,"channel":"STABLE","downloads":{"server:default":{"name":"paper-1.21.11-199.jar","checksums":{"sha256":"` + checksum + `"},"size":` + itoa(len(jar)) + `,"url":"http://` + r.Host + `/jar/199"}}}
			]`))
		case r.URL.Path == "/jar/199":
			_, _ = w.Write(jar)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	d := &papermc.Downloader{Project: "paper", APIURL: server.URL, Client: server.Client()}
	dest := t.TempDir()
	path, gotChecksum, err := d.Fetch(t.Context(), "1.21.11", dest)
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	if filepath.Base(path) != "paper-1.21.11-199.jar" || gotChecksum != checksum {
		t.Errorf("fetched %s (%s), want the stable build 199 with checksum %s", path, gotChecksum, checksum)
	}
	content, err := os.ReadFile(path)
	if err != nil || string(content) != string(jar) {
		t.Fatalf("jar content = %q, %v", content, err)
	}

	// Second fetch is served from the cache: the server is closed by then.
	server.Close()
	if _, _, err := d.Fetch(t.Context(), "1.21.11", dest); err != nil {
		t.Fatalf("cached Fetch: %v", err)
	}
}

func TestDownloadResumesAfterInterruptedTransfer(t *testing.T) {
	jar := make([]byte, 4096)
	for i := range jar {
		jar[i] = byte(i)
	}
	sum := sha256.Sum256(jar)
	checksum := hex.EncodeToString(sum[:])

	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempt := requests.Add(1)
		start := 0
		if header := r.Header.Get("Range"); strings.HasPrefix(header, "bytes=") {
			start, _ = strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(header, "bytes="), "-"))
		}
		if attempt == 1 {
			// Claim the full length, send half, then drop the connection.
			w.Header().Set("Content-Length", strconv.Itoa(len(jar)))
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(jar[:1000])
			if hijacker, ok := w.(http.Hijacker); ok {
				if conn, _, err := hijacker.Hijack(); err == nil {
					_ = conn.Close()
				}
			}
			return
		}
		if start > 0 {
			w.Header().Set("Content-Range", "bytes "+strconv.Itoa(start)+"-"+strconv.Itoa(len(jar)-1)+"/"+strconv.Itoa(len(jar)))
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write(jar[start:])
			return
		}
		_, _ = w.Write(jar)
	}))
	defer server.Close()

	d := &papermc.Downloader{Project: "paper", APIURL: server.URL, Client: server.Client()}
	target := filepath.Join(t.TempDir(), "paper-1.21.11-1.jar")
	if err := d.Download(t.Context(), server.URL+"/jar", target, checksum); err != nil {
		t.Fatalf("download: %v", err)
	}
	content, err := os.ReadFile(target)
	if err != nil {
		t.Fatalf("read target: %v", err)
	}
	if len(content) != len(jar) {
		t.Fatalf("downloaded %d bytes, want %d", len(content), len(jar))
	}
	for i := range jar {
		if content[i] != jar[i] {
			t.Fatalf("byte %d = %d, want %d", i, content[i], jar[i])
		}
	}
	if got := requests.Load(); got != 2 {
		t.Errorf("requests = %d, want 2 (one interrupted, one resumed)", got)
	}
}

func TestPreplacedJarWins(t *testing.T) {
	dest := t.TempDir()
	preplacedPath := filepath.Join(dest, "paper-1.21.11-42.jar")
	if err := os.WriteFile(preplacedPath, []byte("operator supplied"), 0o644); err != nil {
		t.Fatalf("write jar: %v", err)
	}
	d := &papermc.Downloader{Project: "paper", APIURL: "http://127.0.0.1:1", Client: http.DefaultClient}
	path, checksum, err := d.Fetch(t.Context(), "1.21.11", dest)
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	if path != preplacedPath {
		t.Errorf("path = %q, want the pre-placed jar %q", path, preplacedPath)
	}
	if checksum == "" {
		t.Error("pre-placed jar has no checksum")
	}
}

func TestJavaLocatorRejectsBadMajor(t *testing.T) {
	locator := NewJavaLocator()
	if _, _, err := locator.Locate(t.Context(), "twenty-one"); err == nil {
		t.Error("Locate accepted a non-numeric major version")
	}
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
