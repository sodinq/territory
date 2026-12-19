package host

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/sodinq/territory/api/v1"
	"github.com/sodinq/territory/internal/controllerhost"
	"github.com/sodinq/territory/internal/extension"
	"github.com/sodinq/territory/internal/resource"
	"github.com/sodinq/territory/internal/storage"
)

func readTestManifest(t *testing.T, requires []string, blocks ...extension.ResourceBlock) *extension.Manifest {
	t.Helper()
	if len(blocks) == 0 {
		blocks = []extension.ResourceBlock{{Group: v1.GroupName, Version: v1.Version, Kind: v1.KindWorkload, Plural: "workloads"}}
	}
	manifest := &extension.Manifest{
		ID:           "networking.test",
		Version:      "0.1.0",
		Platform:     "control-plane",
		Entrypoint:   "controller",
		Capabilities: []string{"controller.test"},
		Requires:     requires,
		Resources:    blocks,
	}
	if err := manifest.Validate(); err != nil {
		t.Fatalf("test manifest invalid: %v", err)
	}
	return manifest
}

// startReadHost builds a controller Host, starts only its host socket and
// returns the Host together with the ControllerHostService client.
func startReadHost(t *testing.T, manifest *extension.Manifest, resources *resource.Client, logger *zap.Logger) (*Host, *controllerhost.HostClient) {
	t.Helper()
	socketDir, err := os.MkdirTemp("", "hr")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(socketDir) })
	host, err := New(Options{
		PackageDir: t.TempDir(),
		Manifest:   manifest,
		SocketDir:  socketDir,
		Controller: true,
		Resources:  resources,
		Command:    []string{os.Args[0]},
		Logger:     logger,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if host.hostSocket == "" {
		t.Fatal("controller host did not allocate a host socket")
	}
	if err := host.startHostServer(); err != nil {
		t.Fatalf("startHostServer: %v", err)
	}
	t.Cleanup(host.stopHostServer)
	t.Setenv(extension.EnvHostSocket, host.hostSocket)
	client, err := controllerhost.OpenHost()
	if err != nil {
		t.Fatalf("OpenHost: %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })
	return host, client
}

func createReadTestWorkload(t *testing.T, resources *resource.Client, name string, labels map[string]string) {
	t.Helper()
	workload := &v1.Workload{TypeMeta: v1.TypeMeta{APIVersion: v1.GroupVersion, Kind: v1.KindWorkload}}
	workload.ObjectMeta.Name = name
	workload.ObjectMeta.Labels = labels
	workload.Spec.Runtime = "minecraft.paper"
	workload.Spec.Replicas = 1
	workload.Spec.Server.Version = "1.21.11"
	workload.Spec.Server.EULA = true
	if _, err := resources.Create(t.Context(), workload); err != nil {
		t.Fatalf("create workload %s: %v", name, err)
	}
}

func TestControllerHostReadListWatch(t *testing.T) {
	store := storage.NewMemStore()
	t.Cleanup(func() { _ = store.Close() })
	resources := resource.NewClient(store)
	createReadTestWorkload(t, resources, "survival", map[string]string{"app": "pvp"})
	createReadTestWorkload(t, resources, "tennis", map[string]string{"app": "other"})

	manifest := readTestManifest(t, []string{extension.CapResourcesRead, extension.CapResourcesWatch})
	_, client := startReadHost(t, manifest, resources, zap.NewNop())
	ctx := t.Context()

	raw, revision, err := client.Read(ctx, "Workload", "survival")
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if revision == 0 {
		t.Errorf("Read revision = 0")
	}
	var workload v1.Workload
	if err := json.Unmarshal(raw, &workload); err != nil {
		t.Fatalf("decode read object: %v", err)
	}
	if workload.ObjectMeta.Name != "survival" || workload.Spec.Runtime != "minecraft.paper" {
		t.Errorf("read object = %+v", workload)
	}
	if _, _, err := client.Read(ctx, "Workload", "missing"); status.Code(err) != codes.NotFound {
		t.Fatalf("Read missing error = %v, want NotFound", err)
	}

	items, err := client.List(ctx, "Workload", "app=pvp")
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(items) != 1 {
		t.Fatalf("List selector returned %d items, want 1", len(items))
	}
	all, err := client.List(ctx, "Workload", "")
	if err != nil || len(all) != 2 {
		t.Fatalf("List all = %d items, err=%v; want 2", len(all), err)
	}
	if _, err := client.List(ctx, "Workload", "not-a-selector"); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("bad selector error = %v, want InvalidArgument", err)
	}

	watchCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	events := make(chan controllerhost.WatchEvent, 4)
	watchErr := make(chan error, 1)
	go func() {
		watchErr <- client.Watch(watchCtx, "Workload", "app=pvp", 0, func(event controllerhost.WatchEvent) error {
			events <- event
			return nil
		})
	}()
	// Give the stream a moment to open, then create a matching workload.
	time.Sleep(100 * time.Millisecond)
	createReadTestWorkload(t, resources, "watch-one", map[string]string{"app": "pvp"})
	select {
	case event := <-events:
		if event.Type != "ADDED" {
			t.Errorf("watch event type = %q, want ADDED", event.Type)
		}
		var watched v1.Workload
		if err := json.Unmarshal(event.Object, &watched); err != nil {
			t.Fatalf("decode watch object: %v", err)
		}
		if watched.ObjectMeta.Name != "watch-one" || event.Revision == 0 {
			t.Errorf("watched object = %+v revision=%d", watched, event.Revision)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for a watch event")
	}
	cancel()
	select {
	case err := <-watchErr:
		if err != nil && !strings.Contains(err.Error(), "context canceled") && status.Code(err) != codes.Canceled {
			t.Errorf("Watch after cancel = %v, want nil or Canceled", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Watch did not return after the client cancelled")
	}

	// A callback error stops the stream and is returned unchanged.
	callbackCtx, callbackCancel := context.WithCancel(ctx)
	defer callbackCancel()
	sentinel := errors.New("stop watching")
	callbackErr := make(chan error, 1)
	go func() {
		callbackErr <- client.Watch(callbackCtx, "Workload", "", 0, func(controllerhost.WatchEvent) error {
			return sentinel
		})
	}()
	time.Sleep(100 * time.Millisecond)
	createReadTestWorkload(t, resources, "watch-two", nil)
	select {
	case err := <-callbackErr:
		if !errors.Is(err, sentinel) {
			t.Fatalf("Watch callback error = %v, want sentinel", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Watch did not return when the callback failed")
	}
}

func TestControllerHostRefusesWithoutGrantOrDeclaredKind(t *testing.T) {
	store := storage.NewMemStore()
	t.Cleanup(func() { _ = store.Close() })
	resources := resource.NewClient(store)
	createReadTestWorkload(t, resources, "survival", nil)
	createReadTestWorkload(t, resources, "tennis", nil)

	core, logs := observer.New(zap.WarnLevel)
	logger := zap.New(core)

	// Only resources.watch: reads and lists are refused and logged.
	manifest := readTestManifest(t, []string{extension.CapResourcesWatch})
	_, client := startReadHost(t, manifest, resources, logger)
	if _, _, err := client.Read(t.Context(), "Workload", "survival"); status.Code(err) != codes.PermissionDenied || !strings.Contains(err.Error(), "resources.read") {
		t.Fatalf("Read without resources.read = %v, want PermissionDenied naming resources.read", err)
	}
	if _, err := client.List(t.Context(), "Workload", ""); status.Code(err) != codes.PermissionDenied || !strings.Contains(err.Error(), "resources.read") {
		t.Fatalf("List without resources.read = %v", err)
	}
	if logs.FilterMessageSnippet("missing grant").Len() == 0 {
		t.Error("refused read was not logged")
	}

	// Only resources.read: watch is refused.
	manifest = readTestManifest(t, []string{extension.CapResourcesRead})
	_, client = startReadHost(t, manifest, resources, logger)
	if err := client.Watch(t.Context(), "Workload", "", 0, func(controllerhost.WatchEvent) error { return nil }); status.Code(err) != codes.PermissionDenied || !strings.Contains(err.Error(), "resources.watch") {
		t.Fatalf("Watch without resources.watch = %v, want PermissionDenied naming resources.watch", err)
	}

	// Undeclared kind: the manifest only declares Workload.
	manifest = readTestManifest(t, []string{extension.CapResourcesRead, extension.CapResourcesWatch})
	_, client = startReadHost(t, manifest, resources, logger)
	if _, _, err := client.Read(t.Context(), "Node", "node-01"); status.Code(err) != codes.PermissionDenied || !strings.Contains(err.Error(), "not declared") {
		t.Fatalf("Read undeclared kind = %v, want PermissionDenied", err)
	}
	if _, err := client.List(t.Context(), "Node", ""); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("List undeclared kind = %v, want PermissionDenied", err)
	}
	if logs.FilterMessageSnippet("undeclared kind").Len() == 0 {
		t.Error("refused undeclared kind was not logged")
	}
}

func TestControllerHostRefusesUnknownKindAndBadName(t *testing.T) {
	store := storage.NewMemStore()
	t.Cleanup(func() { _ = store.Close() })
	resources := resource.NewClient(store)
	manifest := readTestManifest(t, []string{extension.CapResourcesRead})
	_, client := startReadHost(t, manifest, resources, zap.NewNop())

	if _, _, err := client.Read(t.Context(), "Widget", "x"); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("unknown kind error = %v, want InvalidArgument", err)
	}
	if _, _, err := client.Read(t.Context(), "Workload", "BAD NAME"); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("bad name error = %v, want InvalidArgument", err)
	}
}

// Assert the host service is registered under the generated service name and
// that a host without Resources keeps no host socket.
func TestHostWithoutResourcesHasNoHostSocket(t *testing.T) {
	manifest := readTestManifest(t, []string{extension.CapResourcesRead})
	host, err := New(Options{
		PackageDir: t.TempDir(),
		Manifest:   manifest,
		SocketDir:  t.TempDir(),
		Controller: true,
		Command:    []string{os.Args[0]},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if host.hostSocket != "" {
		t.Fatalf("hostSocket = %q, want empty without Resources", host.hostSocket)
	}
	if err := host.startHostServer(); err != nil {
		t.Fatalf("startHostServer: %v", err)
	}
	// A controller with Resources gets a socket path.
	resources := resource.NewClient(storage.NewMemStore())
	withResources, err := New(Options{
		PackageDir: t.TempDir(),
		Manifest:   manifest,
		SocketDir:  t.TempDir(),
		Controller: true,
		Resources:  resources,
		Command:    []string{os.Args[0]},
	})
	if err != nil {
		t.Fatalf("New with resources: %v", err)
	}
	if withResources.hostSocket == "" || !strings.HasPrefix(filepath.Base(withResources.hostSocket), "h-") {
		t.Fatalf("hostSocket = %q, want h-<hash>.sock", withResources.hostSocket)
	}
}
