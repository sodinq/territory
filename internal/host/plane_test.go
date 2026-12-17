package host

import (
	"bytes"
	"context"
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
	return &ControlPlane{
		Resources:        resource.NewClient(store),
		Store:            extensionStore,
		SocketDir:        socketDir,
		HandshakeTimeout: 5 * time.Second,
		StopTimeout:      2 * time.Second,
		RestartBaseDelay: 50 * time.Millisecond,
		RestartMaxDelay:  200 * time.Millisecond,
	}, resource.NewClient(store), extensionStore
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

// installControlPlanePackage writes a package whose entrypoint is a copy of
// this test binary and records the Extension object that references it.
func installControlPlanePackage(t *testing.T, resources *resource.Client, store *extension.Store, id, version string) {
	t.Helper()
	entrypoint := "test-ext"
	if filepath.Ext(os.Args[0]) == ".exe" {
		entrypoint = "test-ext.exe"
	}
	manifestSrc := controlPlaneManifestText(id, version, entrypoint)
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
	if _, err := resources.UpdateStatus(ctx, current, 0); err != nil {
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
