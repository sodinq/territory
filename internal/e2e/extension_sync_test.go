package e2e

import (
	"context"
	"fmt"
	"net"
	"net/http/httptest"
	"os"
	"path/filepath"
	goruntime "runtime"
	"testing"
	"time"

	"go.uber.org/zap"
	"google.golang.org/grpc"

	"github.com/sodinq/territory/api/v1alpha1"
	runtimev1 "github.com/sodinq/territory/gen/go/territory/runtime/v1"
	"github.com/sodinq/territory/internal/agent"
	agentruntime "github.com/sodinq/territory/internal/agent/runtime"
	"github.com/sodinq/territory/internal/api"
	"github.com/sodinq/territory/internal/client"
	"github.com/sodinq/territory/internal/controllerhost"
	"github.com/sodinq/territory/internal/extension"
	"github.com/sodinq/territory/internal/host"
	"github.com/sodinq/territory/internal/proxygroup"
	"github.com/sodinq/territory/internal/resource"
	"github.com/sodinq/territory/internal/storage"
)

// TestMain lets the test binary act as an extension: the host launches a copy
// of it with TERRITORY_EXTENSION_SOCKET set. A package whose manifest declares
// resource blocks is served as a controller (the shipped ProxyGroup
// reconciler); anything else is served as a runtime.
func TestMain(m *testing.M) {
	if socket := os.Getenv(host.EnvSocket); socket != "" {
		name := os.Getenv(host.EnvID)
		capabilities := []string{"runtime." + name}
		if manifest, err := extension.Load(filepath.Join(os.Getenv(host.EnvDir), extension.ManifestFileName)); err == nil && len(manifest.Resources) > 0 {
			identity := controllerhost.Identity{Name: name, Version: "1.2.3", Capabilities: manifest.Capabilities}
			if err := controllerhost.Serve(context.Background(), identity, proxygroup.Reconcile, controllerhost.Options{Socket: socket}); err != nil {
				os.Exit(4)
			}
			os.Exit(0)
		}
		serveFakeRuntimeExtensionFor(socket, name, capabilities)
		return
	}
	os.Exit(m.Run())
}

type syncTestExtension struct {
	runtimev1.UnimplementedRuntimeServiceServer
	name string
}

func (f *syncTestExtension) Describe(context.Context, *runtimev1.DescribeRequest) (*runtimev1.DescribeResponse, error) {
	return &runtimev1.DescribeResponse{
		Name:           f.name,
		Version:        "1.2.3",
		Capabilities:   []string{"runtime." + f.name},
		HostApiVersion: "v1",
	}, nil
}

func (f *syncTestExtension) Prepare(_ context.Context, req *runtimev1.PrepareRequest) (*runtimev1.PrepareResponse, error) {
	return &runtimev1.PrepareResponse{
		Command:      []string{"java", "-jar", "server.jar"},
		Dir:          req.GetWorkDir(),
		ReadyAddress: "127.0.0.1:25565",
		Artifacts:    []*runtimev1.Artifact{{Path: filepath.Join(req.GetArtifactDir(), "server.jar"), Sha256: "abc", SizeBytes: 3}},
	}, nil
}

func (f *syncTestExtension) Stop(context.Context, *runtimev1.StopRequest) (*runtimev1.StopResponse, error) {
	return &runtimev1.StopResponse{}, nil
}

func (f *syncTestExtension) Cleanup(context.Context, *runtimev1.CleanupRequest) (*runtimev1.CleanupResponse, error) {
	return &runtimev1.CleanupResponse{}, nil
}

func serveFakeRuntimeExtensionFor(socket, name string, capabilities []string) {
	_ = os.Remove(socket)
	listener, err := net.Listen("unix", socket)
	if err != nil {
		os.Exit(3)
	}
	server := grpc.NewServer()
	runtimev1.RegisterRuntimeServiceServer(server, &syncTestExtension{name: name})
	_ = server.Serve(listener)
	os.Exit(0)
}

// writeSyncTestPackage writes a package whose entrypoint is a copy of this
// test binary.
func writeSyncTestPackage(t *testing.T, root, id, version, platform string) string {
	t.Helper()
	dir := filepath.Join(root, id, version)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir package: %v", err)
	}
	entrypoint := "test-ext"
	if goruntime.GOOS == "windows" {
		entrypoint = "test-ext.exe"
	}
	manifest := fmt.Sprintf(`
extension %q {
  version      = %q
  platform     = %q
  entrypoint   = %q
  capabilities = ["runtime.%s"]
  requires     = ["filesystem.workload-dirs", "filesystem.artifact-cache"]
}
`, id, version, platform, entrypoint, id)
	if err := os.WriteFile(filepath.Join(dir, extension.ManifestFileName), []byte(manifest), 0o644); err != nil {
		t.Fatalf("write manifest: %v", err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	binary, err := os.ReadFile(self)
	if err != nil {
		t.Fatalf("read test binary: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, entrypoint), binary, 0o755); err != nil {
		t.Fatalf("write entrypoint: %v", err)
	}
	return dir
}

func uploadSyncTestPackage(t *testing.T, apiClient *client.Client, dir, id string) {
	t.Helper()
	manifest, err := os.ReadFile(filepath.Join(dir, extension.ManifestFileName))
	if err != nil {
		t.Fatalf("read manifest: %v", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read package: %v", err)
	}
	var files []client.PackageFile
	for _, entry := range entries {
		if entry.IsDir() || entry.Name() == extension.ManifestFileName {
			continue
		}
		content, err := os.ReadFile(filepath.Join(dir, entry.Name()))
		if err != nil {
			t.Fatalf("read %s: %v", entry.Name(), err)
		}
		files = append(files, client.PackageFile{Name: entry.Name(), Content: content})
	}
	if _, _, err := apiClient.InstallExtension(t.Context(), id, manifest, files); err != nil {
		t.Fatalf("InstallExtension: %v", err)
	}
}

func waitForCondition(t *testing.T, what string, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for !condition() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

type syncBuiltinRuntime struct{}

func (syncBuiltinRuntime) Name() string    { return "minecraft.test" }
func (syncBuiltinRuntime) Version() string { return "builtin" }
func (syncBuiltinRuntime) Prepare(context.Context, agentruntime.PrepareRequest) (*agentruntime.LaunchSpec, error) {
	return &agentruntime.LaunchSpec{Command: []string{"builtin"}}, nil
}
func (syncBuiltinRuntime) Stop(context.Context, agentruntime.StopRequest) error       { return nil }
func (syncBuiltinRuntime) Cleanup(context.Context, agentruntime.CleanupRequest) error { return nil }

func TestAgentSyncsExtensionsFromControlPlane(t *testing.T) {
	store := storage.NewMemStore()
	t.Cleanup(func() { _ = store.Close() })
	controlStore, err := extension.NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("extension.NewStore: %v", err)
	}
	server, err := api.New(api.Options{
		Addr:       "127.0.0.1:0",
		Resources:  resource.NewClient(store),
		Insecure:   true,
		Extensions: controlStore,
	})
	if err != nil {
		t.Fatalf("api.New: %v", err)
	}
	httpServer := httptest.NewServer(server.Handler())
	t.Cleanup(httpServer.Close)
	apiClient, err := client.New(client.Config{Endpoint: httpServer.URL, Insecure: true, Timeout: 10 * time.Second})
	if err != nil {
		t.Fatalf("client.New: %v", err)
	}

	source := t.TempDir()
	v1 := writeSyncTestPackage(t, source, "minecraft.test", "0.1.0", "agent")
	uploadSyncTestPackage(t, apiClient, v1, "minecraft.test")

	// Short data dir: the extension socket path has to stay under ~100 bytes.
	dataDir, err := os.MkdirTemp("", "e2e")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dataDir) })

	runtimes := agentruntime.NewRegistry()
	if err := runtimes.Register(syncBuiltinRuntime{}); err != nil {
		t.Fatalf("register builtin runtime: %v", err)
	}
	node, err := agent.New(agent.Config{
		NodeName:              "node-01",
		ControlPlane:          "127.0.0.1:1",
		APIServer:             httpServer.URL,
		DataDir:               dataDir,
		Insecure:              true,
		ExtensionSyncInterval: 50 * time.Millisecond,
	}, agent.Options{Runtimes: runtimes, Logger: zap.NewNop()})
	if err != nil {
		t.Fatalf("agent.New: %v", err)
	}
	stop, err := node.StartExtensions(t.Context())
	if err != nil {
		t.Fatalf("StartExtensions: %v", err)
	}
	defer stop()

	allocation := &v1alpha1.Allocation{}
	allocation.ObjectMeta.Name = "survival-0"
	request := agentruntime.PrepareRequest{
		Allocation:  allocation,
		WorkDir:     filepath.Join(t.TempDir(), "work"),
		ArtifactDir: filepath.Join(t.TempDir(), "artifacts"),
		RuntimeDir:  filepath.Join(t.TempDir(), "runtimes"),
	}

	// 0.1.0 arrives from the control plane, replaces the built-in runtime and
	// answers Prepare.
	waitForCondition(t, "extension 0.1.0 to serve", func() bool {
		registered, err := runtimes.Get("minecraft.test")
		if err != nil || registered.Version() != "0.1.0" {
			return false
		}
		_, err = registered.Prepare(t.Context(), request)
		return err == nil
	})

	// Upgrading on the control plane rolls the node over, keeping old dirs.
	v2 := writeSyncTestPackage(t, source, "minecraft.test", "0.2.0", "agent")
	uploadSyncTestPackage(t, apiClient, v2, "minecraft.test")
	waitForCondition(t, "extension 0.2.0 to serve", func() bool {
		registered, err := runtimes.Get("minecraft.test")
		if err != nil || registered.Version() != "0.2.0" {
			return false
		}
		_, err = registered.Prepare(t.Context(), request)
		return err == nil
	})
	for _, version := range []string{"0.1.0", "0.2.0"} {
		if _, err := os.Stat(controlStore.VersionDir("minecraft.test", version)); err != nil {
			t.Errorf("control-plane version %s missing: %v", version, err)
		}
		if _, err := os.Stat(filepath.Join(dataDir, "extensions", "minecraft.test", version)); err != nil {
			t.Errorf("node version %s missing: %v", version, err)
		}
	}

	// The node downloaded exactly the uploaded bytes.
	remote, err := controlStore.Read("minecraft.test", "0.2.0")
	if err != nil {
		t.Fatalf("control store Read: %v", err)
	}
	local, err := extension.NewStore(filepath.Join(dataDir, "extensions"))
	if err != nil {
		t.Fatalf("node store: %v", err)
	}
	nodePackage, err := local.Read("minecraft.test", "0.2.0")
	if err != nil {
		t.Fatalf("node store Read: %v", err)
	}
	if string(nodePackage.Manifest) != string(remote.Manifest) || len(nodePackage.Files) != len(remote.Files) {
		t.Errorf("downloaded package differs from the uploaded one")
	} else {
		for i := range remote.Files {
			if remote.Files[i].Name != nodePackage.Files[i].Name || string(remote.Files[i].Data) != string(nodePackage.Files[i].Data) {
				t.Errorf("file %d differs: %s vs %s", i, remote.Files[i].Name, nodePackage.Files[i].Name)
			}
		}
	}

	// Uninstalling stops the process, unregisters the runtime and removes the
	// package from the node.
	if err := apiClient.Delete(t.Context(), "extensions", "minecraft.test", 0); err != nil {
		t.Fatalf("Delete extension: %v", err)
	}
	waitForCondition(t, "extension removal", func() bool {
		if _, err := runtimes.Get("minecraft.test"); err == nil {
			return false
		}
		_, err := os.Stat(filepath.Join(dataDir, "extensions", "minecraft.test"))
		return os.IsNotExist(err)
	})
}

func TestAgentExtensionSyncFailsOverBetweenAPIServers(t *testing.T) {
	store := storage.NewMemStore()
	t.Cleanup(func() { _ = store.Close() })
	controlStore, err := extension.NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("extension.NewStore: %v", err)
	}
	server, err := api.New(api.Options{
		Addr:       "127.0.0.1:0",
		Resources:  resource.NewClient(store),
		Insecure:   true,
		Extensions: controlStore,
	})
	if err != nil {
		t.Fatalf("api.New: %v", err)
	}
	live := httptest.NewServer(server.Handler())
	t.Cleanup(live.Close)
	dead := httptest.NewServer(server.Handler())
	deadURL := dead.URL
	dead.Close()

	apiClient, err := client.New(client.Config{Endpoint: live.URL, Insecure: true, Timeout: 10 * time.Second})
	if err != nil {
		t.Fatalf("client.New: %v", err)
	}
	source := t.TempDir()
	pkg := writeSyncTestPackage(t, source, "minecraft.test", "0.1.0", "agent")
	uploadSyncTestPackage(t, apiClient, pkg, "minecraft.test")

	dataDir := shortTempDir(t, "ag")
	runtimes := agentruntime.NewRegistry()
	node, err := agent.New(agent.Config{
		NodeName:              "node-01",
		ControlPlane:          "127.0.0.1:1",
		APIServer:             deadURL + "," + live.URL,
		DataDir:               dataDir,
		Insecure:              true,
		ExtensionSyncInterval: 50 * time.Millisecond,
	}, agent.Options{Runtimes: runtimes, Logger: zap.NewNop()})
	if err != nil {
		t.Fatalf("agent.New: %v", err)
	}
	stop, err := node.StartExtensions(t.Context())
	if err != nil {
		t.Fatalf("StartExtensions: %v", err)
	}
	t.Cleanup(stop)

	allocation := &v1alpha1.Allocation{}
	allocation.ObjectMeta.Name = "survival-0"
	request := agentruntime.PrepareRequest{
		Allocation:  allocation,
		WorkDir:     filepath.Join(t.TempDir(), "work"),
		ArtifactDir: filepath.Join(t.TempDir(), "artifacts"),
		RuntimeDir:  filepath.Join(t.TempDir(), "runtimes"),
	}
	waitForCondition(t, "extension served via the second API endpoint", func() bool {
		registered, err := runtimes.Get("minecraft.test")
		if err != nil || registered.Version() != "0.1.0" {
			return false
		}
		_, err = registered.Prepare(t.Context(), request)
		return err == nil
	})
}
