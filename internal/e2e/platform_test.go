package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"go.uber.org/zap"

	"github.com/sodinq/territory/api/v1alpha1"
	"github.com/sodinq/territory/internal/agent"
	agentruntime "github.com/sodinq/territory/internal/agent/runtime"
	"github.com/sodinq/territory/internal/api"
	"github.com/sodinq/territory/internal/client"
	"github.com/sodinq/territory/internal/controller"
	"github.com/sodinq/territory/internal/extension"
	"github.com/sodinq/territory/internal/host"
	"github.com/sodinq/territory/internal/resource"
	"github.com/sodinq/territory/internal/storage"
)

func controllerExtensionManifestText(id, version, entrypoint string) string {
	return fmt.Sprintf(`
extension %q {
  version      = %q
  platform     = "control-plane"
  entrypoint   = %q
  capabilities = ["controller.proxygroup"]
  requires     = ["resources.read", "resources.write"]
  writes       = ["Workload"]

  resource {
    group   = "networking.io.github.sodinq.territory"
    version = "v1"
    kind    = "ProxyGroup"
    plural  = "proxygroups"
    scope   = "Cluster"
  }
}
`, id, version, entrypoint)
}

// writeControlPlaneTestPackage writes a controller-extension package whose
// entrypoint is a copy of this test binary.
func writeControlPlaneTestPackage(t *testing.T, root, id, version string) string {
	t.Helper()
	dir := filepath.Join(root, id, version)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir package: %v", err)
	}
	entrypoint := "test-ext"
	if goruntime.GOOS == "windows" {
		entrypoint = "test-ext.exe"
	}
	manifest := controllerExtensionManifestText(id, version, entrypoint)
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

func shortTempDir(t *testing.T, prefix string) string {
	t.Helper()
	dir, err := os.MkdirTemp("", prefix)
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

func decodeJSON[T any](t *testing.T, raw json.RawMessage) T {
	t.Helper()
	var out T
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("decode %s: %v", raw, err)
	}
	return out
}

type extensionEnvelope struct {
	Metadata struct {
		Name       string   `json:"name"`
		Finalizers []string `json:"finalizers"`
	} `json:"metadata"`
	Status struct {
		Phase string `json:"phase"`
	} `json:"status"`
}

// TestPlatformInstallRuntimeKindControllerUninstall drives the whole 0.2 loop
// in one process: API server, controller manager with the definition
// controller, control-plane extension supervisor and an agent syncing runtime
// extensions from the control plane.
func TestPlatformInstallRuntimeKindControllerUninstall(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	store := storage.NewMemStore()
	t.Cleanup(func() { _ = store.Close() })
	resources := resource.NewClient(store)
	controlStore, err := extension.NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("extension.NewStore: %v", err)
	}
	apiServer, err := api.New(api.Options{
		Addr:       "127.0.0.1:0",
		Resources:  resources,
		Insecure:   true,
		Extensions: controlStore,
	})
	if err != nil {
		t.Fatalf("api.New: %v", err)
	}
	httpServer := httptest.NewServer(apiServer.Handler())
	t.Cleanup(httpServer.Close)
	apiClient, err := client.New(client.Config{Endpoint: httpServer.URL, Insecure: true, Timeout: 10 * time.Second})
	if err != nil {
		t.Fatalf("client.New: %v", err)
	}

	manager, err := controller.NewManager(controller.Options{Resources: resources, Logger: zap.NewNop()})
	if err != nil {
		t.Fatalf("controller.NewManager: %v", err)
	}
	if err := manager.Register(&controller.DefinitionReconciler{Resources: resources, Resync: 100 * time.Millisecond}); err != nil {
		t.Fatalf("register definition reconciler: %v", err)
	}
	go func() { _ = manager.Run(ctx) }()

	plane := &host.ControlPlane{
		Resources:        resources,
		Store:            controlStore,
		SocketDir:        shortTempDir(t, "px"),
		HandshakeTimeout: 5 * time.Second,
		StopTimeout:      2 * time.Second,
		RestartBaseDelay: 50 * time.Millisecond,
		RestartMaxDelay:  200 * time.Millisecond,
	}
	go func() { _ = plane.Run(ctx) }()

	dataDir := shortTempDir(t, "ag")
	runtimes := agentruntime.NewRegistry()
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
	stopExtensions, err := node.StartExtensions(ctx)
	if err != nil {
		t.Fatalf("StartExtensions: %v", err)
	}
	t.Cleanup(stopExtensions)

	// 1. A dynamic kind, owned by the controller extension.
	definition := &v1alpha1.ResourceDefinition{
		TypeMeta: v1alpha1.TypeMeta{APIVersion: v1alpha1.GroupVersion, Kind: v1alpha1.KindResourceDefinition},
		Spec: v1alpha1.ResourceDefinitionSpec{
			Group:             "networking.io.github.sodinq.territory",
			Version:           "v1",
			Kind:              "ProxyGroup",
			Plural:            "proxygroups",
			ShortNames:        []string{"pg"},
			Scope:             v1alpha1.ScopeCluster,
			StatusSubresource: true,
			OwnerExtension:    "networking.proxy",
			Schema:            []byte(`{"type":"object","required":["members"]}`),
		},
	}
	definition.ObjectMeta.Name = "proxygroups.networking.io.github.sodinq.territory"
	definitionBody, err := json.Marshal(definition)
	if err != nil {
		t.Fatalf("marshal definition: %v", err)
	}
	if _, err := apiClient.Create(ctx, "resourcedefinitions", definitionBody); err != nil {
		t.Fatalf("create definition: %v", err)
	}
	waitForCondition(t, "definition finalizer", func() bool {
		raw, err := apiClient.Get(ctx, "resourcedefinitions", "proxygroups.networking.io.github.sodinq.territory")
		if err != nil {
			return false
		}
		envelope := decodeJSON[extensionEnvelope](t, raw)
		return slices.Contains(envelope.Metadata.Finalizers, controller.FinalizerDefinitionProtect)
	})
	waitForCondition(t, "ProxyGroup kind served", func() bool {
		_, err := apiClient.ResolveKind(ctx, "proxygroups")
		return err == nil
	})

	// 2. Install a runtime extension: the agent downloads and starts it.
	source := t.TempDir()
	runtimePackage := writeSyncTestPackage(t, source, "minecraft.test", "0.1.0", "agent")
	uploadSyncTestPackage(t, apiClient, runtimePackage, "minecraft.test")
	allocation := &v1alpha1.Allocation{}
	allocation.ObjectMeta.Name = "survival-0"
	prepareRequest := agentruntime.PrepareRequest{
		Allocation:  allocation,
		WorkDir:     filepath.Join(t.TempDir(), "work"),
		ArtifactDir: filepath.Join(t.TempDir(), "artifacts"),
		RuntimeDir:  filepath.Join(t.TempDir(), "runtimes"),
	}
	waitForCondition(t, "runtime extension 0.1.0 serving on the agent", func() bool {
		registered, err := runtimes.Get("minecraft.test")
		if err != nil || registered.Version() != "0.1.0" {
			return false
		}
		_, err = registered.Prepare(ctx, prepareRequest)
		return err == nil
	})

	// 3. Install the controller extension: the control plane starts it, the
	// controller watches the dynamic kind and writes Workloads.
	controllerPackage := writeControlPlaneTestPackage(t, source, "networking.proxy", "0.1.0")
	uploadSyncTestPackage(t, apiClient, controllerPackage, "networking.proxy")
	waitForCondition(t, "controller extension Running", func() bool {
		raw, err := apiClient.Get(ctx, "extensions", "networking.proxy")
		if err != nil {
			return false
		}
		return decodeJSON[extensionEnvelope](t, raw).Status.Phase == string(v1alpha1.ExtensionPhaseRunning)
	})

	groupBody, err := json.Marshal(map[string]any{
		"apiVersion": "networking.io.github.sodinq.territory/v1",
		"kind":       "ProxyGroup",
		"metadata":   map[string]any{"name": "tennismatch"},
		"spec":       map[string]any{"members": []string{"alice", "bob"}},
	})
	if err != nil {
		t.Fatalf("marshal ProxyGroup: %v", err)
	}
	if _, err := apiClient.Create(ctx, "proxygroups", groupBody); err != nil {
		t.Fatalf("create ProxyGroup: %v", err)
	}
	var workload v1alpha1.Workload
	waitForCondition(t, "controller-created Workload", func() bool {
		raw, err := apiClient.Get(ctx, "workloads", "proxy-tennismatch")
		if err != nil {
			return false
		}
		workload = decodeJSON[v1alpha1.Workload](t, raw)
		return true
	})
	if workload.Spec.Runtime != "minecraft.velocity" || workload.Spec.Server.MOTD != "2 members" || workload.Spec.Network.ProxyGroup != "tennismatch" {
		t.Errorf("proxy workload spec = %+v", workload.Spec)
	}
	if len(workload.ObjectMeta.OwnerReferences) != 1 || workload.ObjectMeta.OwnerReferences[0].Name != "tennismatch" {
		t.Errorf("owner references = %+v", workload.ObjectMeta.OwnerReferences)
	}
	waitForCondition(t, "member Workloads created", func() bool {
		for _, name := range []string{"tennismatch-alice", "tennismatch-bob"} {
			if _, err := apiClient.Get(ctx, "workloads", name); err != nil {
				return false
			}
		}
		return true
	})

	// Deleting the group removes the proxy and the member Workloads.
	if err := apiClient.Delete(ctx, "proxygroups", "tennismatch", 0); err != nil {
		t.Fatalf("delete ProxyGroup: %v", err)
	}
	waitForCondition(t, "Workloads removed with their ProxyGroup", func() bool {
		for _, name := range []string{"proxy-tennismatch", "tennismatch-alice", "tennismatch-bob"} {
			if _, err := apiClient.Get(ctx, "workloads", name); !client.IsNotFound(err) {
				return false
			}
		}
		return true
	})

	// 4. Refusals: a definition with instances, and an extension a definition
	// names as owner, both stay put.
	if _, err := apiClient.Create(ctx, "proxygroups", groupBody); err != nil {
		t.Fatalf("re-create ProxyGroup: %v", err)
	}
	if err := apiClient.Delete(ctx, "resourcedefinitions", "proxygroups.networking.io.github.sodinq.territory", 0); err == nil || !strings.Contains(err.Error(), "ProxyGroup") {
		t.Errorf("delete definition with instance error = %v, want a refusal naming ProxyGroup", err)
	}
	if err := apiClient.Delete(ctx, "extensions", "networking.proxy", 0); err == nil || !strings.Contains(err.Error(), "in use by resourcedefinition") {
		t.Errorf("uninstall in use error = %v, want a refusal naming the definition", err)
	}

	// Once the instance is gone, the definition finalizes through the real
	// controller, and then the extension uninstalls.
	if err := apiClient.Delete(ctx, "proxygroups", "tennismatch", 0); err != nil {
		t.Fatalf("delete ProxyGroup: %v", err)
	}
	if err := apiClient.Delete(ctx, "resourcedefinitions", "proxygroups.networking.io.github.sodinq.territory", 0); err != nil {
		t.Fatalf("delete definition: %v", err)
	}
	waitForCondition(t, "definition finalized", func() bool {
		_, err := apiClient.Get(ctx, "resourcedefinitions", "proxygroups.networking.io.github.sodinq.territory")
		return client.IsNotFound(err)
	})
	waitForCondition(t, "ProxyGroup kind unserved", func() bool {
		// A fresh client: this one resolved the kind earlier and caches
		// discovery answers.
		fresh, err := client.New(client.Config{Endpoint: httpServer.URL, Insecure: true, Timeout: 5 * time.Second})
		if err != nil {
			return false
		}
		_, err = fresh.ResolveKind(ctx, "proxygroups")
		return err != nil
	})
	if err := apiClient.Delete(ctx, "extensions", "networking.proxy", 0); err != nil {
		t.Fatalf("uninstall controller extension: %v", err)
	}
	waitForCondition(t, "controller extension gone", func() bool {
		_, err := apiClient.Get(ctx, "extensions", "networking.proxy")
		return client.IsNotFound(err)
	})

	// 5. Upgrading the runtime extension rolls the agent over and keeps the
	// old version on both sides; uninstalling stops it.
	runtimePackageV2 := writeSyncTestPackage(t, source, "minecraft.test", "0.2.0", "agent")
	uploadSyncTestPackage(t, apiClient, runtimePackageV2, "minecraft.test")
	waitForCondition(t, "runtime extension 0.2.0 serving on the agent", func() bool {
		registered, err := runtimes.Get("minecraft.test")
		if err != nil || registered.Version() != "0.2.0" {
			return false
		}
		_, err = registered.Prepare(ctx, prepareRequest)
		return err == nil
	})
	for _, version := range []string{"0.1.0", "0.2.0"} {
		if _, err := os.Stat(filepath.Join(dataDir, "extensions", "minecraft.test", version)); err != nil {
			t.Errorf("node version %s missing: %v", version, err)
		}
	}
	if err := apiClient.Delete(ctx, "extensions", "minecraft.test", 0); err != nil {
		t.Fatalf("uninstall runtime extension: %v", err)
	}
	waitForCondition(t, "runtime extension stopped on the agent", func() bool {
		if _, err := runtimes.Get("minecraft.test"); err == nil {
			return false
		}
		_, err := os.Stat(filepath.Join(dataDir, "extensions", "minecraft.test"))
		return os.IsNotExist(err)
	})
}
