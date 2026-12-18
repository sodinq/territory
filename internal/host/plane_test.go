package host

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sodinq/territory/api/v1alpha1"
	"github.com/sodinq/territory/internal/extension"
	"github.com/sodinq/territory/internal/resource"
	"github.com/sodinq/territory/internal/storage"
)

func planeControlPlane(t *testing.T) (*ControlPlane, *resource.Client, *extension.Store) {
	t.Helper()
	store := storage.NewMemStore()
	t.Cleanup(func() { _ = store.Close() })
	extensionStore, err := extension.NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("extension.NewStore: %v", err)
	}
	socketDir, err := os.MkdirTemp("", "pl")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(socketDir) })
	resources := resource.NewClient(store)
	return &ControlPlane{
		Resources:        resources,
		Store:            extensionStore,
		SocketDir:        socketDir,
		HandshakeTimeout: 5 * time.Second,
		StopTimeout:      2 * time.Second,
		RestartBaseDelay: 50 * time.Millisecond,
		RestartMaxDelay:  200 * time.Millisecond,
	}, resources, extensionStore
}

func controlPlaneManifestText(id, version, entrypoint string) string {
	return fmt.Sprintf(`
extension %q {
  version      = %q
  platform     = "control-plane"
  entrypoint   = %q
  capabilities = ["controller.%s"]
  requires     = ["resources.read"]
}
`, id, version, entrypoint, id)
}

func controlPlaneEntrypoint() string {
	if filepath.Ext(os.Args[0]) == ".exe" {
		return "test-ext.exe"
	}
	return "test-ext"
}

func controllerManifestText(id, version, entrypoint string) string {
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

// installControlPlanePackage writes a package whose entrypoint is a copy of
// this test binary and records the Extension object that references it.
func installControlPlanePackage(t *testing.T, resources *resource.Client, store *extension.Store, id, version string) {
	t.Helper()
	dir := installControlPlanePackageSource(t, resources, store, id, version, controlPlaneManifestText(id, version, controlPlaneEntrypoint()))
	_ = dir
}

func installControlPlanePackageSource(t *testing.T, resources *resource.Client, store *extension.Store, id, version, manifestSrc string) string {
	t.Helper()
	entrypoint := controlPlaneEntrypoint()
	manifest, err := extension.DecodeString(extension.ManifestFileName, []byte(manifestSrc))
	if err != nil {
		t.Fatalf("decode manifest: %v", err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	binary, err := os.ReadFile(self)
	if err != nil {
		t.Fatalf("read test binary: %v", err)
	}
	staging, err := store.Begin(id, version)
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	if err := staging.WriteFile(entrypoint, bytes.NewReader(binary), 0o755); err != nil {
		staging.Abort()
		t.Fatalf("WriteFile: %v", err)
	}
	committed, err := staging.Commit([]byte(manifestSrc), entrypoint)
	if err != nil {
		staging.Abort()
		t.Fatalf("Commit: %v", err)
	}

	object := &v1alpha1.Extension{TypeMeta: v1alpha1.TypeMeta{APIVersion: v1alpha1.GroupVersion, Kind: v1alpha1.KindExtension}}
	object.ObjectMeta.Name = id
	object.Spec = v1alpha1.ExtensionSpec{
		Version:        version,
		Platform:       v1alpha1.PlatformControlPlane,
		Capabilities:   manifest.Capabilities,
		Manifest:       manifest.ToAPI(),
		ExecutablePath: entrypoint,
		Checksum:       committed.Checksum,
	}
	setExtensionStatus(t, resources, object, v1alpha1.ExtensionStatus{
		Phase:              v1alpha1.ExtensionPhaseInstalled,
		ObservedGeneration: object.ObjectMeta.Generation,
		Conditions: []v1alpha1.Condition{{
			Type:               v1alpha1.ConditionReady,
			Status:             v1alpha1.ConditionTrue,
			Reason:             "Installed",
			ObservedGeneration: object.ObjectMeta.Generation,
		}},
	})
	return committed.Dir
}

func setExtensionStatus(t *testing.T, resources *resource.Client, object *v1alpha1.Extension, status v1alpha1.ExtensionStatus) {
	t.Helper()
	ctx := t.Context()
	snapshot, err := resources.Get(ctx, v1alpha1.KindExtension, object.ObjectMeta.Name)
	if err != nil {
		snapshot, err = resources.Create(ctx, object)
		if err != nil {
			t.Fatalf("create extension: %v", err)
		}
	}
	current := snapshot.Object.(*v1alpha1.Extension)
	current.Status = status
	if _, err := resources.UpdateStatus(ctx, current, resource.AnyStatusRevision); err != nil {
		t.Fatalf("update extension status: %v", err)
	}
}

func getExtension(t *testing.T, resources *resource.Client, name string) *v1alpha1.Extension {
	t.Helper()
	snapshot, err := resources.Get(t.Context(), v1alpha1.KindExtension, name)
	if err != nil {
		t.Fatalf("get extension: %v", err)
	}
	return snapshot.Object.(*v1alpha1.Extension)
}

func runPlane(t *testing.T, plane *ControlPlane) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- plane.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("ControlPlane.Run returned %v", err)
			}
		case <-time.After(10 * time.Second):
			t.Error("ControlPlane.Run did not stop")
		}
	})
}

func waitForPlane(t *testing.T, what string, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for !condition() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func TestControlPlaneStartsAndUpgradesExtensions(t *testing.T) {
	plane, resources, extensionStore := planeControlPlane(t)
	const id = "networking.test"
	installControlPlanePackage(t, resources, extensionStore, id, "0.1.0")
	runPlane(t, plane)

	waitForPlane(t, "extension Running", func() bool {
		object := getExtension(t, resources, id)
		return object.Status.Phase == v1alpha1.ExtensionPhaseRunning &&
			object.Status.ObservedGeneration == object.ObjectMeta.Generation &&
			len(object.Status.Conditions) == 1 &&
			object.Status.Conditions[0].Status == v1alpha1.ConditionTrue &&
			object.Status.Conditions[0].Reason == "Running"
	})
	first := getExtension(t, resources, id)
	if !strings.HasPrefix(first.Status.Message, "pid ") {
		t.Errorf("running message = %q, want a pid", first.Status.Message)
	}

	// Upgrading: new package directory and spec.version on the object move the
	// process over and bump the observed generation.
	installControlPlanePackage(t, resources, extensionStore, id, "0.2.0")
	snapshot, err := resources.Get(t.Context(), v1alpha1.KindExtension, id)
	if err != nil {
		t.Fatalf("get extension: %v", err)
	}
	updating := snapshot.Object.(*v1alpha1.Extension)
	manifest, err := extension.DecodeString(extension.ManifestFileName, []byte(controlPlaneManifestText(id, "0.2.0", updating.Spec.ExecutablePath)))
	if err != nil {
		t.Fatalf("decode manifest: %v", err)
	}
	updating.Spec.Version = "0.2.0"
	updating.Spec.Manifest = manifest.ToAPI()
	updated, err := resources.Update(t.Context(), updating, snapshot.Revision)
	if err != nil {
		t.Fatalf("update extension: %v", err)
	}
	generation := updated.Object.GetObjectMeta().Generation
	if generation != 2 {
		t.Fatalf("generation after upgrade = %d, want 2", generation)
	}
	waitForPlane(t, "upgraded extension Running", func() bool {
		object := getExtension(t, resources, id)
		return object.Status.Phase == v1alpha1.ExtensionPhaseRunning &&
			object.Status.ObservedGeneration == generation
	})
	plane.mu.Lock()
	runningVersion := ""
	if entry := plane.running[id]; entry != nil {
		runningVersion = entry.version
	}
	plane.mu.Unlock()
	if runningVersion != "0.2.0" {
		t.Errorf("running version = %q, want 0.2.0", runningVersion)
	}

	// Deleting the Extension stops its process.
	if err := resources.Delete(t.Context(), v1alpha1.KindExtension, id, 0); err != nil {
		t.Fatalf("delete extension: %v", err)
	}
	waitForPlane(t, "extension process stopped", func() bool {
		plane.mu.Lock()
		defer plane.mu.Unlock()
		return plane.running[id] == nil
	})
}

func TestControlPlaneRunsControllerExtension(t *testing.T) {
	plane, resources, extensionStore := planeControlPlane(t)
	definition := &v1alpha1.ResourceDefinition{TypeMeta: v1alpha1.TypeMeta{APIVersion: v1alpha1.GroupVersion, Kind: v1alpha1.KindResourceDefinition}}
	definition.ObjectMeta.Name = "proxygroups.networking.io.github.sodinq.territory"
	definition.Spec = v1alpha1.ResourceDefinitionSpec{
		Group:             "networking.io.github.sodinq.territory",
		Version:           "v1",
		Kind:              "ProxyGroup",
		Plural:            "proxygroups",
		StatusSubresource: true,
		Schema:            []byte(`{"type":"object"}`),
	}
	if err := resources.Registry().AddDefinition(definition); err != nil {
		t.Fatalf("AddDefinition: %v", err)
	}

	const id = "networking.proxy"
	installControlPlanePackageSource(t, resources, extensionStore, id, "0.1.0",
		controllerManifestText(id, "0.1.0", controlPlaneEntrypoint()))
	runPlane(t, plane)
	waitForPlane(t, "controller extension Running", func() bool {
		object := getExtension(t, resources, id)
		return object.Status.Phase == v1alpha1.ExtensionPhaseRunning
	})

	group := v1alpha1.NewUnstructured("networking.io.github.sodinq.territory/v1", "ProxyGroup")
	group.ObjectMeta.Name = "tennismatch"
	group.Spec = []byte(`{"members":["alice","bob"]}`)
	if _, err := resources.Create(t.Context(), group); err != nil {
		t.Fatalf("create ProxyGroup: %v", err)
	}

	var workload *v1alpha1.Workload
	waitForPlane(t, "controller-created Workload", func() bool {
		snapshot, err := resources.Get(t.Context(), v1alpha1.KindWorkload, "proxy-tennismatch")
		if err != nil {
			return false
		}
		workload, _ = snapshot.Object.(*v1alpha1.Workload)
		return workload != nil
	})
	if workload.Spec.Runtime != "minecraft.velocity" || workload.Spec.Server.MOTD != "2 members" || workload.Spec.Network.ProxyGroup != "tennismatch" {
		t.Errorf("proxy workload spec = %+v", workload.Spec)
	}
	backends := workload.Spec.Extensions["minecraft.velocity"].Config["backends"].(map[string]any)
	if backends["alice"] != "127.0.0.1:25566" || backends["bob"] != "127.0.0.1:25567" {
		t.Errorf("proxy backends = %v", backends)
	}
	waitForPlane(t, "controller-created member Workload", func() bool {
		snapshot, err := resources.Get(t.Context(), v1alpha1.KindWorkload, "tennismatch-alice")
		if err != nil {
			return false
		}
		member, _ := snapshot.Object.(*v1alpha1.Workload)
		return member != nil && member.Spec.Runtime == "minecraft.paper" && member.Spec.Server.Port == 25566
	})
	if len(workload.ObjectMeta.OwnerReferences) != 1 || workload.ObjectMeta.OwnerReferences[0].Kind != "ProxyGroup" || workload.ObjectMeta.OwnerReferences[0].Name != "tennismatch" {
		t.Errorf("owner references = %+v", workload.ObjectMeta.OwnerReferences)
	}

	if err := resources.Delete(t.Context(), "proxygroups", "tennismatch", 0); err != nil {
		t.Fatalf("delete ProxyGroup: %v", err)
	}
	waitForPlane(t, "workloads removed on ProxyGroup delete", func() bool {
		for _, name := range []string{"proxy-tennismatch", "tennismatch-alice", "tennismatch-bob"} {
			if _, err := resources.Get(t.Context(), v1alpha1.KindWorkload, name); !errors.Is(err, storage.ErrNotFound) {
				return false
			}
		}
		return true
	})
}

func TestControlPlaneDegradesBrokenExtensions(t *testing.T) {
	plane, resources, extensionStore := planeControlPlane(t)

	// A package that is not on disk cannot start.
	manifestText := controlPlaneManifestText("networking.missing", "0.1.0", "test-ext")
	manifest, err := extension.DecodeString(extension.ManifestFileName, []byte(manifestText))
	if err != nil {
		t.Fatalf("decode manifest: %v", err)
	}
	missing := &v1alpha1.Extension{TypeMeta: v1alpha1.TypeMeta{APIVersion: v1alpha1.GroupVersion, Kind: v1alpha1.KindExtension}}
	missing.ObjectMeta.Name = "networking.missing"
	missing.Spec = v1alpha1.ExtensionSpec{
		Version:      "0.1.0",
		Platform:     v1alpha1.PlatformControlPlane,
		Manifest:     manifest.ToAPI(),
		Capabilities: manifest.Capabilities,
	}
	setExtensionStatus(t, resources, missing, v1alpha1.ExtensionStatus{})
	_ = extensionStore

	// An object without a manifest is invalid.
	noManifest := &v1alpha1.Extension{TypeMeta: v1alpha1.TypeMeta{APIVersion: v1alpha1.GroupVersion, Kind: v1alpha1.KindExtension}}
	noManifest.ObjectMeta.Name = "networking.empty"
	noManifest.Spec = v1alpha1.ExtensionSpec{Version: "0.1.0", Platform: v1alpha1.PlatformControlPlane}
	setExtensionStatus(t, resources, noManifest, v1alpha1.ExtensionStatus{})

	runPlane(t, plane)

	waitForPlane(t, "missing package to degrade", func() bool {
		object := getExtension(t, resources, "networking.missing")
		return object.Status.Phase == v1alpha1.ExtensionPhaseDegraded &&
			object.Status.Conditions[0].Reason == "StartFailed" &&
			strings.Contains(object.Status.Message, "package directory")
	})
	waitForPlane(t, "missing manifest to degrade", func() bool {
		object := getExtension(t, resources, "networking.empty")
		return object.Status.Phase == v1alpha1.ExtensionPhaseDegraded &&
			object.Status.Conditions[0].Reason == "Invalid" &&
			strings.Contains(object.Status.Message, "spec.manifest is missing")
	})
}
