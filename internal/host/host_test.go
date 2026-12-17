package host

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"

	"github.com/sodinq/territory/api/v1alpha1"
	controllerv1 "github.com/sodinq/territory/gen/go/territory/controller/v1"
	runtimev1 "github.com/sodinq/territory/gen/go/territory/runtime/v1"
	agentruntime "github.com/sodinq/territory/internal/agent/runtime"
	"github.com/sodinq/territory/internal/extension"
)

type fakeExtension struct {
	runtimev1.UnimplementedRuntimeServiceServer
	name         string
	capabilities []string
}

func (f *fakeExtension) Describe(context.Context, *runtimev1.DescribeRequest) (*runtimev1.DescribeResponse, error) {
	return &runtimev1.DescribeResponse{
		Name:           f.name,
		Version:        "1.2.3",
		Capabilities:   f.capabilities,
		HostApiVersion: "v1",
	}, nil
}

func (f *fakeExtension) Prepare(_ context.Context, req *runtimev1.PrepareRequest) (*runtimev1.PrepareResponse, error) {
	response := &runtimev1.PrepareResponse{
		Command:            []string{"java", "-Xmx1G", "-jar", "server.jar"},
		Dir:                req.GetWorkDir(),
		Env:                []string{"ARTIFACT_DIR=" + req.GetArtifactDir(), "RUNTIME_DIR=" + req.GetRuntimeDir()},
		ReadyAddress:       "127.0.0.1:25565",
		ReadyTimeoutMillis: 90_000,
		StopTimeoutMillis:  30_000,
	}
	if override := os.Getenv("FAKE_DIR"); override != "" {
		response.Dir = override
	}
	if artifactDir := req.GetArtifactDir(); artifactDir != "" {
		path := filepath.Join(artifactDir, "server.jar")
		if override := os.Getenv("FAKE_ARTIFACT_PATH"); override != "" {
			path = override
		}
		response.Artifacts = []*runtimev1.Artifact{{Path: path, Sha256: "abc123", SizeBytes: 42}}
	}
	return response, nil
}

func (f *fakeExtension) Stop(context.Context, *runtimev1.StopRequest) (*runtimev1.StopResponse, error) {
	return &runtimev1.StopResponse{}, nil
}

func (f *fakeExtension) Cleanup(context.Context, *runtimev1.CleanupRequest) (*runtimev1.CleanupResponse, error) {
	return &runtimev1.CleanupResponse{}, nil
}

// TestMain lets the test binary double as a fake extension: the host launches
// a copy of it (or itself) with TERRITORY_EXTENSION_SOCKET set.
func TestMain(m *testing.M) {
	if socket := os.Getenv(EnvSocket); socket != "" {
		serveFakeExtension(socket)
		return
	}
	os.Exit(m.Run())
}

func serveFakeExtension(socket string) {
	if marker := os.Getenv("FAKE_EXIT_UNTIL_FILE"); marker != "" {
		if _, err := os.Stat(marker); err != nil {
			_ = os.WriteFile(marker, []byte("exited"), 0o600)
			os.Exit(7)
		}
	}
	if report := os.Getenv("FAKE_REPORT_ENV"); report != "" {
		interesting := map[string]string{}
		for _, name := range []string{EnvID, EnvVersion, EnvDir, EnvSocket, EnvCapabilities, "SECRET_TOKEN"} {
			if value, ok := os.LookupEnv(name); ok {
				interesting[name] = value
			}
		}
		if data, err := json.Marshal(interesting); err == nil {
			_ = os.WriteFile(report, data, 0o600)
		}
	}
	_ = os.Remove(socket)
	listener, err := net.Listen("unix", socket)
	if err != nil {
		os.Exit(3)
	}
	name := os.Getenv("FAKE_NAME")
	if name == "" {
		name = os.Getenv(EnvID)
	}
	manifest, _ := extension.Load(filepath.Join(os.Getenv(EnvDir), extension.ManifestFileName))
	var capabilities []string
	if override := os.Getenv("FAKE_CAPABILITIES"); override != "" {
		capabilities = strings.Split(override, ",")
	} else if manifest != nil {
		// A package launched without test overrides reports what its own
		// manifest declares, like a real extension would.
		capabilities = manifest.Capabilities
	}
	server := grpc.NewServer()
	if manifest != nil && len(manifest.Resources) > 0 {
		controllerv1.RegisterControllerServiceServer(server, &fakeController{name: name, capabilities: capabilities})
	} else {
		runtimev1.RegisterRuntimeServiceServer(server, &fakeExtension{name: name, capabilities: capabilities})
	}
	_ = server.Serve(listener)
	os.Exit(0)
}

// fakeController is the controller-extension side of the test binary: a
// ProxyGroup becomes one Workload named "proxy-<group>", and its deletion
// removes that Workload.
type fakeController struct {
	controllerv1.UnimplementedControllerServiceServer
	name         string
	capabilities []string
}

func (f *fakeController) Describe(context.Context, *controllerv1.DescribeRequest) (*controllerv1.DescribeResponse, error) {
	return &controllerv1.DescribeResponse{
		Name:           f.name,
		Version:        "1.2.3",
		Capabilities:   f.capabilities,
		HostApiVersion: "v1",
	}, nil
}

func (f *fakeController) Reconcile(_ context.Context, req *controllerv1.ReconcileRequest) (*controllerv1.ReconcileResponse, error) {
	if req.GetKind() != "ProxyGroup" {
		return &controllerv1.ReconcileResponse{Message: "nothing to do for " + req.GetKind()}, nil
	}
	workloadName := "proxy-" + req.GetName()
	if req.GetDeleted() {
		body, _ := json.Marshal(map[string]any{
			"apiVersion": v1alpha1.GroupVersion,
			"kind":       v1alpha1.KindWorkload,
			"metadata":   map[string]any{"name": workloadName},
		})
		return &controllerv1.ReconcileResponse{Writes: []*controllerv1.ResourceWrite{{
			Operation:  controllerv1.ResourceWrite_OPERATION_DELETE,
			ObjectJson: body,
		}}}, nil
	}
	var group struct {
		Spec struct {
			Members []string `json:"members"`
		} `json:"spec"`
	}
	_ = json.Unmarshal(req.GetObjectJson(), &group)
	body, _ := json.Marshal(map[string]any{
		"apiVersion": v1alpha1.GroupVersion,
		"kind":       v1alpha1.KindWorkload,
		"metadata": map[string]any{
			"name": workloadName,
			"ownerReferences": []map[string]any{{
				"apiVersion": "networking.io/v1",
				"kind":       "ProxyGroup",
				"name":       req.GetName(),
				"controller": true,
			}},
		},
		"spec": map[string]any{
			"runtime":  "minecraft.paper",
			"replicas": 1,
			"server": map[string]any{
				"version": "1.21.11",
				"eula":    true,
				"motd":    fmt.Sprintf("%d members", len(group.Spec.Members)),
			},
		},
	})
	return &controllerv1.ReconcileResponse{Writes: []*controllerv1.ResourceWrite{{
		Operation:  controllerv1.ResourceWrite_OPERATION_APPLY,
		ObjectJson: body,
	}}}, nil
}

func testManifest(t *testing.T, capabilities ...string) *extension.Manifest {
	t.Helper()
	manifest := &extension.Manifest{
		ID:           "minecraft.test",
		Version:      "0.1.0",
		Platform:     "agent",
		Entrypoint:   "test-ext",
		HostAPI:      extension.HostAPIVersion,
		Capabilities: capabilities,
		Requires:     []string{extension.CapWorkloadDirs, extension.CapArtifactCache},
	}
	if err := manifest.Validate(); err != nil {
		t.Fatalf("test manifest is invalid: %v", err)
	}
	return manifest
}

type hostRig struct {
	host     *Host
	statuses chan Status
	cancel   context.CancelFunc
	done     chan error
	stopped  bool
}

func startHost(t *testing.T, manifest *extension.Manifest, extraEnv ...string) *hostRig {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	socketDir, err := os.MkdirTemp("", "th")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(socketDir) })
	if len(extraEnv) == 0 {
		extraEnv = []string{"FAKE_CAPABILITIES=" + strings.Join(manifest.Capabilities, ",")}
	}
	extraEnv = append([]string{}, extraEnv...)
	statuses := make(chan Status, 32)
	host, err := New(Options{
		PackageDir:       t.TempDir(),
		Manifest:         manifest,
		SocketDir:        socketDir,
		OnStatus:         func(status Status) { statuses <- status },
		Command:          []string{self},
		Env:              extraEnv,
		HandshakeTimeout: 5 * time.Second,
		StopTimeout:      3 * time.Second,
		RestartBaseDelay: 50 * time.Millisecond,
		RestartMaxDelay:  200 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- host.Run(ctx) }()
	rig := &hostRig{host: host, statuses: statuses, cancel: cancel, done: done}
	t.Cleanup(func() { rig.stop(t) })
	return rig
}

func (r *hostRig) stop(t *testing.T) {
	t.Helper()
	r.cancel()
	if r.stopped {
		return
	}
	r.stopped = true
	select {
	case err := <-r.done:
		if err != nil {
			t.Errorf("Run returned %v, want nil after cancellation", err)
		}
	case <-time.After(10 * time.Second):
		t.Error("host did not stop")
	}
}

func (r *hostRig) waitFor(t *testing.T, phase v1alpha1.ExtensionPhase) Status {
	t.Helper()
	deadline := time.After(10 * time.Second)
	for {
		select {
		case status := <-r.statuses:
			if status.Phase == phase {
				return status
			}
		case <-deadline:
			t.Fatalf("no %s status within 10s", phase)
		}
	}
}

func TestHostRunsAndStops(t *testing.T) {
	manifest := testManifest(t, "runtime.minecraft.test")
	t.Setenv("SECRET_TOKEN", "leak")
	report := filepath.Join(t.TempDir(), "env.json")
	rig := startHost(t, manifest,
		"FAKE_CAPABILITIES=runtime.minecraft.test",
		"FAKE_REPORT_ENV="+report,
	)

	running := rig.waitFor(t, v1alpha1.ExtensionPhaseRunning)
	if running.Version != "1.2.3" || running.PID <= 0 || running.RestartCount != 0 {
		t.Errorf("running status = %+v", running)
	}
	if len(running.Capabilities) != 1 || running.Capabilities[0] != "runtime.minecraft.test" {
		t.Errorf("running capabilities = %v", running.Capabilities)
	}
	if running.Message != "pid "+strconv.Itoa(running.PID) {
		t.Errorf("running message = %q", running.Message)
	}

	runtime, ok := rig.host.Runtime()
	if !ok {
		t.Fatal("Runtime() is not available while Running")
	}
	if runtime.Name() != "minecraft.test" || runtime.Version() != "1.2.3" {
		t.Errorf("runtime identity = %s %s", runtime.Name(), runtime.Version())
	}
	allocation := &v1alpha1.Allocation{}
	allocation.ObjectMeta.Name = "survival-0"
	workDir := filepath.Join(t.TempDir(), "work")
	artifactDir := filepath.Join(t.TempDir(), "artifacts")
	runtimeDir := filepath.Join(t.TempDir(), "runtimes")
	spec, err := runtime.Prepare(t.Context(), agentruntime.PrepareRequest{
		Allocation:  allocation,
		WorkDir:     workDir,
		ArtifactDir: artifactDir,
		RuntimeDir:  runtimeDir,
		NodeLabels:  map[string]string{"region": "eu"},
	})
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	if len(spec.Command) != 4 || spec.Command[0] != "java" || spec.Dir != workDir {
		t.Errorf("launch command/dir = %v / %q", spec.Command, spec.Dir)
	}
	if spec.ReadyAddress != "127.0.0.1:25565" || spec.ReadyTimeout != 90*time.Second || spec.StopTimeout != 30*time.Second {
		t.Errorf("readiness = %q %s %s", spec.ReadyAddress, spec.ReadyTimeout, spec.StopTimeout)
	}
	if len(spec.Env) != 2 || spec.Env[0] != "ARTIFACT_DIR="+artifactDir || spec.Env[1] != "RUNTIME_DIR="+runtimeDir {
		t.Errorf("env = %v", spec.Env)
	}
	if len(spec.Artifacts) != 1 || spec.Artifacts[0].SHA256 != "abc123" || spec.Artifacts[0].SizeBytes != 42 || spec.Artifacts[0].Path != filepath.Join(artifactDir, "server.jar") {
		t.Errorf("artifacts = %+v", spec.Artifacts)
	}
	if err := runtime.Stop(t.Context(), agentruntime.StopRequest{Allocation: allocation, WorkDir: workDir, PID: 42, Graceful: true}); err != nil {
		t.Errorf("Stop: %v", err)
	}
	if err := runtime.Cleanup(t.Context(), agentruntime.CleanupRequest{Allocation: allocation, WorkDir: workDir, PurgeData: true}); err != nil {
		t.Errorf("Cleanup: %v", err)
	}

	// The extension saw the contract variables and nothing from the host's
	// environment.
	data, err := os.ReadFile(report)
	if err != nil {
		t.Fatalf("read env report: %v", err)
	}
	var reported map[string]string
	if err := json.Unmarshal(data, &reported); err != nil {
		t.Fatalf("decode env report: %v", err)
	}
	if reported[EnvID] != "minecraft.test" || reported[EnvVersion] != "0.1.0" || reported[EnvSocket] != rig.host.SocketPath() || reported[EnvCapabilities] != "filesystem.workload-dirs,filesystem.artifact-cache" {
		t.Errorf("extension env = %v", reported)
	}
	if _, leaked := reported["SECRET_TOKEN"]; leaked {
		t.Error("the host environment leaked into the extension process")
	}

	rig.stop(t)

	// After a clean stop the runtime is gone and the socket is removed.
	if _, ok := rig.host.Runtime(); ok {
		t.Error("Runtime() still available after stop")
	}
	if _, err := os.Stat(rig.host.SocketPath()); !os.IsNotExist(err) {
		t.Errorf("socket still exists after stop: %v", err)
	}
	stopped := false
	for len(rig.statuses) > 0 {
		status := <-rig.statuses
		if status.Phase == v1alpha1.ExtensionPhaseInstalled && status.Reason == "Stopped" {
			stopped = true
		}
	}
	if !stopped {
		t.Error("no Stopped status after cancellation")
	}
}

func TestPrepareRefusesWithoutWorkloadDirsGrant(t *testing.T) {
	manifest := testManifest(t, "runtime.minecraft.test")
	manifest.Requires = nil
	if err := manifest.Validate(); err != nil {
		t.Fatalf("manifest without requires is invalid: %v", err)
	}
	rig := startHost(t, manifest, "FAKE_CAPABILITIES=runtime.minecraft.test")
	rig.waitFor(t, v1alpha1.ExtensionPhaseRunning)
	runtime, ok := rig.host.Runtime()
	if !ok {
		t.Fatal("Runtime() is not available")
	}
	allocation := &v1alpha1.Allocation{}
	allocation.ObjectMeta.Name = "survival-0"
	dir := t.TempDir()
	_, err := runtime.Prepare(t.Context(), agentruntime.PrepareRequest{
		Allocation:  allocation,
		WorkDir:     dir,
		ArtifactDir: dir,
		RuntimeDir:  dir,
	})
	if err == nil || !strings.Contains(err.Error(), `does not grant "filesystem.workload-dirs"`) {
		t.Errorf("Prepare error = %v, want a missing-grant refusal", err)
	}
	if err := runtime.Stop(t.Context(), agentruntime.StopRequest{Allocation: allocation, WorkDir: dir}); err == nil {
		t.Error("Stop succeeded without the workload-dirs grant")
	}
}

func TestPrepareHidesCachesWithoutArtifactGrant(t *testing.T) {
	manifest := testManifest(t, "runtime.minecraft.test")
	manifest.Requires = []string{extension.CapWorkloadDirs}
	rig := startHost(t, manifest, "FAKE_CAPABILITIES=runtime.minecraft.test")
	rig.waitFor(t, v1alpha1.ExtensionPhaseRunning)
	runtime, ok := rig.host.Runtime()
	if !ok {
		t.Fatal("Runtime() is not available")
	}
	allocation := &v1alpha1.Allocation{}
	allocation.ObjectMeta.Name = "survival-0"
	workDir := t.TempDir()
	spec, err := runtime.Prepare(t.Context(), agentruntime.PrepareRequest{
		Allocation:  allocation,
		WorkDir:     workDir,
		ArtifactDir: t.TempDir(),
		RuntimeDir:  t.TempDir(),
	})
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	for _, entry := range spec.Env {
		if entry != "ARTIFACT_DIR=" && entry != "RUNTIME_DIR=" {
			t.Errorf("extension saw a cache path without the grant: %q", entry)
		}
	}
}

func TestPrepareRejectsEscapingPaths(t *testing.T) {
	manifest := testManifest(t, "runtime.minecraft.test")
	elsewhere := t.TempDir()
	allocation := &v1alpha1.Allocation{}
	allocation.ObjectMeta.Name = "survival-0"

	rig := startHost(t, manifest, "FAKE_CAPABILITIES=runtime.minecraft.test", "FAKE_DIR="+elsewhere)
	rig.waitFor(t, v1alpha1.ExtensionPhaseRunning)
	runtime, ok := rig.host.Runtime()
	if !ok {
		t.Fatal("Runtime() is not available")
	}
	_, err := runtime.Prepare(t.Context(), agentruntime.PrepareRequest{
		Allocation:  allocation,
		WorkDir:     t.TempDir(),
		ArtifactDir: t.TempDir(),
		RuntimeDir:  t.TempDir(),
	})
	if err == nil || !strings.Contains(err.Error(), "outside the directories granted") {
		t.Errorf("escaped launch dir error = %v", err)
	}

	rig2 := startHost(t, manifest, "FAKE_CAPABILITIES=runtime.minecraft.test", "FAKE_ARTIFACT_PATH="+filepath.Join(elsewhere, "passwd"))
	rig2.waitFor(t, v1alpha1.ExtensionPhaseRunning)
	runtime2, ok := rig2.host.Runtime()
	if !ok {
		t.Fatal("Runtime() is not available")
	}
	_, err = runtime2.Prepare(t.Context(), agentruntime.PrepareRequest{
		Allocation:  allocation,
		WorkDir:     t.TempDir(),
		ArtifactDir: t.TempDir(),
		RuntimeDir:  t.TempDir(),
	})
	if err == nil || !strings.Contains(err.Error(), "artifact") || !strings.Contains(err.Error(), "outside the directories granted") {
		t.Errorf("escaped artifact error = %v", err)
	}
}

func TestHostRefusesAnIdentityMismatch(t *testing.T) {
	manifest := testManifest(t, "runtime.minecraft.test")
	rig := startHost(t, manifest,
		"FAKE_NAME=someone.else",
		"FAKE_CAPABILITIES=runtime.minecraft.test",
	)
	degraded := rig.waitFor(t, v1alpha1.ExtensionPhaseDegraded)
	if degraded.Reason != "HandshakeFailed" {
		t.Errorf("reason = %q, want HandshakeFailed", degraded.Reason)
	}
	if !strings.Contains(degraded.Message, `process reports "someone.else"`) {
		t.Errorf("message = %q", degraded.Message)
	}
	if _, ok := rig.host.Runtime(); ok {
		t.Error("Runtime() available after a refused handshake")
	}
	for len(rig.statuses) > 0 {
		if status := <-rig.statuses; status.Phase == v1alpha1.ExtensionPhaseRunning {
			t.Fatalf("a mismatched process was reported Running: %+v", status)
		}
	}
}

func TestHostRefusesUndeclaredCapabilities(t *testing.T) {
	manifest := testManifest(t, "runtime.minecraft.test")
	rig := startHost(t, manifest,
		"FAKE_CAPABILITIES=runtime.minecraft.test,controller.everything",
	)
	degraded := rig.waitFor(t, v1alpha1.ExtensionPhaseDegraded)
	if !strings.Contains(degraded.Message, `provides capability "controller.everything" that manifest "minecraft.test" does not declare`) {
		t.Errorf("message = %q", degraded.Message)
	}
}

func TestHostRefusesMissingDeclaredCapabilities(t *testing.T) {
	manifest := testManifest(t, "runtime.minecraft.test", "controller.proxygroup")
	rig := startHost(t, manifest, "FAKE_CAPABILITIES=runtime.minecraft.test")
	degraded := rig.waitFor(t, v1alpha1.ExtensionPhaseDegraded)
	if !strings.Contains(degraded.Message, `declares capability "controller.proxygroup" that the process does not provide`) {
		t.Errorf("message = %q", degraded.Message)
	}
}

func TestHostRestartsAProcessThatExits(t *testing.T) {
	manifest := testManifest(t, "runtime.minecraft.test")
	marker := filepath.Join(t.TempDir(), "exited-once")
	rig := startHost(t, manifest,
		"FAKE_CAPABILITIES=runtime.minecraft.test",
		"FAKE_EXIT_UNTIL_FILE="+marker,
	)
	sawExited := false
	running := func() Status {
		deadline := time.After(10 * time.Second)
		for {
			select {
			case status := <-rig.statuses:
				if status.Phase == v1alpha1.ExtensionPhaseDegraded && status.Reason == "HandshakeFailed" {
					sawExited = true
					if !strings.Contains(status.Message, "process exited before serving") || status.RestartCount != 1 {
						t.Errorf("crash status = %+v", status)
					}
				}
				if status.Phase == v1alpha1.ExtensionPhaseRunning {
					return status
				}
			case <-deadline:
				t.Fatal("no Running status after the crash")
			}
		}
	}()
	if !sawExited {
		t.Error("the crash was not reported as Degraded/Exited")
	}
	if running.RestartCount != 1 {
		t.Errorf("restart count after one crash = %d, want 1", running.RestartCount)
	}
}

func TestNewValidatesThePackage(t *testing.T) {
	manifest := testManifest(t, "runtime.minecraft.test")
	if _, err := New(Options{PackageDir: t.TempDir()}); err == nil {
		t.Error("New accepted a nil manifest")
	}
	if _, err := New(Options{Manifest: manifest}); err == nil {
		t.Error("New accepted an empty package directory")
	}
	if _, err := New(Options{PackageDir: filepath.Join(t.TempDir(), "missing"), Manifest: manifest}); err == nil {
		t.Error("New accepted a missing package directory")
	}
	packageDir := t.TempDir()
	if _, err := New(Options{PackageDir: packageDir, Manifest: manifest}); err == nil {
		t.Error("New accepted a package without its entrypoint file")
	}
	if err := os.WriteFile(filepath.Join(packageDir, manifest.Entrypoint), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatalf("write entrypoint: %v", err)
	}
	host, err := New(Options{PackageDir: packageDir, Manifest: manifest, SocketDir: t.TempDir()})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if !strings.HasPrefix(filepath.Base(host.SocketPath()), "e-") || !strings.HasSuffix(host.SocketPath(), ".sock") {
		t.Errorf("socket path = %q", host.SocketPath())
	}
}
