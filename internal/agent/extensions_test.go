package agent

import (
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"testing"
	"time"

	"go.uber.org/zap"
	"google.golang.org/grpc"

	"github.com/sodinq/territory/api/v1alpha1"
	runtimev1 "github.com/sodinq/territory/gen/go/territory/runtime/v1"
	"github.com/sodinq/territory/internal/agent/runtime"
	"github.com/sodinq/territory/internal/host"
)

// The test binary doubles as a runtime extension: the agent's extension host
// launches a copy of it with TERRITORY_EXTENSION_SOCKET set, and TestMain
// serves RuntimeService instead of running tests.
func TestMain(m *testing.M) {
	if socket := os.Getenv(host.EnvSocket); socket != "" {
		serveFakeRuntimeExtension(socket)
		return
	}
	os.Exit(m.Run())
}

type fakeRuntimeExtension struct {
	runtimev1.UnimplementedRuntimeServiceServer
	name string
}

func (f *fakeRuntimeExtension) Describe(context.Context, *runtimev1.DescribeRequest) (*runtimev1.DescribeResponse, error) {
	return &runtimev1.DescribeResponse{
		Name:           f.name,
		Version:        "1.2.3",
		Capabilities:   []string{"runtime.minecraft.test"},
		HostApiVersion: "v1",
	}, nil
}

func (f *fakeRuntimeExtension) Prepare(_ context.Context, req *runtimev1.PrepareRequest) (*runtimev1.PrepareResponse, error) {
	return &runtimev1.PrepareResponse{
		Command:      []string{"java", "-jar", "server.jar"},
		Dir:          req.GetWorkDir(),
		Env:          []string{"ARTIFACT_DIR=" + req.GetArtifactDir()},
		ReadyAddress: "127.0.0.1:25565",
		Artifacts:    []*runtimev1.Artifact{{Path: filepath.Join(req.GetArtifactDir(), "server.jar"), Sha256: "abc", SizeBytes: 3}},
	}, nil
}

func (f *fakeRuntimeExtension) Stop(context.Context, *runtimev1.StopRequest) (*runtimev1.StopResponse, error) {
	return &runtimev1.StopResponse{}, nil
}

func (f *fakeRuntimeExtension) Cleanup(context.Context, *runtimev1.CleanupRequest) (*runtimev1.CleanupResponse, error) {
	return &runtimev1.CleanupResponse{}, nil
}

func serveFakeRuntimeExtension(socket string) {
	_ = os.Remove(socket)
	listener, err := net.Listen("unix", socket)
	if err != nil {
		os.Exit(3)
	}
	server := grpc.NewServer()
	runtimev1.RegisterRuntimeServiceServer(server, &fakeRuntimeExtension{name: os.Getenv(host.EnvID)})
	_ = server.Serve(listener)
	os.Exit(0)
}

type builtinRuntime struct {
	name    string
	version string
}

func (b builtinRuntime) Name() string    { return b.name }
func (b builtinRuntime) Version() string { return b.version }
func (b builtinRuntime) Prepare(context.Context, runtime.PrepareRequest) (*runtime.LaunchSpec, error) {
	return &runtime.LaunchSpec{Command: []string{"builtin"}}, nil
}
func (b builtinRuntime) Stop(context.Context, runtime.StopRequest) error       { return nil }
func (b builtinRuntime) Cleanup(context.Context, runtime.CleanupRequest) error { return nil }

func writeAgentExtensionPackage(t *testing.T, extensionsDir, id, version, platform string, capabilities []string) string {
	t.Helper()
	dir := filepath.Join(extensionsDir, id, version)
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
  capabilities = [%s]
  requires     = ["filesystem.workload-dirs", "filesystem.artifact-cache"]
}
`, id, version, platform, entrypoint, quoteAll(capabilities))
	if err := os.WriteFile(filepath.Join(dir, "extension.hcl"), []byte(manifest), 0o644); err != nil {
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

// shortDataDir avoids t.TempDir, whose name includes the test name: a Unix
// socket path has to stay under about a hundred bytes.
func shortDataDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "ag")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

func quoteAll(values []string) string {
	quoted := make([]string, len(values))
	for i, value := range values {
		quoted[i] = fmt.Sprintf("%q", value)
	}
	return strings.Join(quoted, ", ")
}

func testAgent(t *testing.T, dataDir string, runtimes *runtime.Registry) *Agent {
	t.Helper()
	a, err := New(Config{
		NodeName:     "node-01",
		ControlPlane: "127.0.0.1:1",
		DataDir:      dataDir,
		Insecure:     true,
	}, Options{Runtimes: runtimes, Logger: zap.NewNop()})
	if err != nil {
		t.Fatalf("agent.New: %v", err)
	}
	return a
}

func TestRuntimeExtensionSupersedesBuiltinAndServesPrepare(t *testing.T) {
	dataDir := shortDataDir(t)
	extensionsDir := filepath.Join(dataDir, "extensions")
	writeAgentExtensionPackage(t, extensionsDir, "minecraft.test", "0.1.0", "agent", []string{"runtime.minecraft.test"})

	runtimes := runtime.NewRegistry()
	if err := runtimes.Register(builtinRuntime{name: "minecraft.test", version: "builtin"}); err != nil {
		t.Fatalf("register builtin: %v", err)
	}
	a := testAgent(t, dataDir, runtimes)

	stop, err := a.StartExtensions(t.Context())
	if err != nil {
		t.Fatalf("startExtensions: %v", err)
	}
	stopped := false
	defer func() {
		if !stopped {
			stop()
		}
	}()

	registered, err := runtimes.Get("minecraft.test")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if registered.Version() != "0.1.0" {
		t.Errorf("runtime version = %q, want the extension's 0.1.0 (builtin was %q)", registered.Version(), "builtin")
	}
	if names := runtimes.Names(); len(names) != 1 || names[0] != "minecraft.test" {
		t.Errorf("runtime names = %v", names)
	}

	allocation := &v1alpha1.Allocation{}
	allocation.ObjectMeta.Name = "survival-0"
	workDir := filepath.Join(t.TempDir(), "work")
	artifactDir := filepath.Join(t.TempDir(), "artifacts")
	request := runtime.PrepareRequest{
		Allocation:  allocation,
		WorkDir:     workDir,
		ArtifactDir: artifactDir,
		RuntimeDir:  filepath.Join(t.TempDir(), "runtimes"),
	}
	var spec *runtime.LaunchSpec
	deadline := time.Now().Add(10 * time.Second)
	for {
		spec, err = registered.Prepare(t.Context(), request)
		if err == nil {
			break
		}
		if !strings.Contains(err.Error(), "not running") {
			t.Fatalf("Prepare: %v", err)
		}
		if time.Now().After(deadline) {
			t.Fatalf("extension never became ready: %v", err)
		}
		time.Sleep(50 * time.Millisecond)
	}
	if len(spec.Command) != 3 || spec.Command[0] != "java" || spec.Dir != workDir {
		t.Errorf("launch spec = %+v", spec)
	}
	if spec.ReadyAddress != "127.0.0.1:25565" {
		t.Errorf("ready address = %q", spec.ReadyAddress)
	}
	if len(spec.Artifacts) != 1 || spec.Artifacts[0].Path != filepath.Join(artifactDir, "server.jar") {
		t.Errorf("artifacts = %+v", spec.Artifacts)
	}

	stop()
	stopped = true
	if _, err := registered.Prepare(t.Context(), request); err == nil || !strings.Contains(err.Error(), "is not running") {
		t.Errorf("Prepare after stop = %v, want a not-running error", err)
	}
}

func TestStartExtensionsSkipsControlPlanePackagesAndMissingDirs(t *testing.T) {
	dataDir := shortDataDir(t)
	writeAgentExtensionPackage(t, filepath.Join(dataDir, "extensions"), "networking.proxy", "0.1.0", "control-plane", []string{"controller.proxygroup"})

	runtimes := runtime.NewRegistry()
	if err := runtimes.Register(builtinRuntime{name: "minecraft.paper", version: "builtin"}); err != nil {
		t.Fatalf("register builtin: %v", err)
	}
	a := testAgent(t, dataDir, runtimes)
	stop, err := a.StartExtensions(t.Context())
	if err != nil {
		t.Fatalf("startExtensions: %v", err)
	}
	stop()
	if names := runtimes.Names(); len(names) != 1 || names[0] != "minecraft.paper" {
		t.Errorf("runtime names = %v, want only the built-in", names)
	}

	// A node with no extensions directory starts with nothing installed.
	emptyDir := shortDataDir(t)
	emptyAgent := testAgent(t, emptyDir, runtime.NewRegistry())
	stop, err = emptyAgent.StartExtensions(t.Context())
	if err != nil {
		t.Fatalf("startExtensions without a directory: %v", err)
	}
	stop()
}

func TestStartExtensionsReportsBrokenPackages(t *testing.T) {
	dataDir := shortDataDir(t)
	dir := filepath.Join(dataDir, "extensions", "minecraft.test", "0.1.0")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "extension.hcl"), []byte("extension \"minecraft.test\" {"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	a := testAgent(t, dataDir, runtime.NewRegistry())
	_, err := a.StartExtensions(t.Context())
	if err == nil {
		t.Fatal("startExtensions accepted a broken package")
	}
	if !strings.Contains(err.Error(), "extensions in") {
		t.Errorf("error = %v, want it to name the extensions directory", err)
	}
}
