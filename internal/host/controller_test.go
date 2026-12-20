package host

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/sodinq/territory/api/v1"
	controllerv1 "github.com/sodinq/territory/gen/go/territory/controller/v1"
	"github.com/sodinq/territory/internal/extension"
	"github.com/sodinq/territory/internal/resource"
	"github.com/sodinq/territory/internal/storage"
	"go.uber.org/zap"
)

func controllerTestLoop(t *testing.T, requires []string, allowed ...string) (*controllerLoop, *resource.Client) {
	t.Helper()
	store := storage.NewMemStore()
	t.Cleanup(func() { _ = store.Close() })
	resources := resource.NewClient(store)
	manifest := &extension.Manifest{
		ID:           "networking.proxy",
		Version:      "0.1.0",
		Platform:     "control-plane",
		Entrypoint:   "proxy-controller",
		Capabilities: []string{"controller.proxygroup"},
		Requires:     requires,
	}
	if err := manifest.Validate(); err != nil {
		t.Fatalf("test manifest invalid: %v", err)
	}
	allowedSet := map[string]bool{}
	for _, kind := range allowed {
		allowedSet[kind] = true
	}
	return &controllerLoop{
		resources:    resources,
		manifest:     manifest,
		allowedKinds: allowedSet,
		logger:       zap.NewNop(),
	}, resources
}

func workloadWriteJSON(t *testing.T, name, motd string) []byte {
	t.Helper()
	body, err := json.Marshal(map[string]any{
		"apiVersion": v1.GroupVersion,
		"kind":       v1.KindWorkload,
		"metadata":   map[string]any{"name": name},
		"spec": map[string]any{
			"runtime":  "minecraft.paper",
			"replicas": 1,
			"server":   map[string]any{"version": "1.21.11", "eula": true, "motd": motd},
		},
	})
	if err != nil {
		t.Fatalf("marshal workload: %v", err)
	}
	return body
}

func TestControllerWriteRefusedWithoutGrant(t *testing.T) {
	loop, resources := controllerTestLoop(t, []string{extension.CapResourcesRead}, "Workload")
	write := &controllerv1.ResourceWrite{
		Operation:  controllerv1.ResourceWrite_OPERATION_APPLY,
		ObjectJson: workloadWriteJSON(t, "survival", "motd"),
	}
	err := loop.apply(t.Context(), write)
	if err == nil || !strings.Contains(err.Error(), `does not grant "resources.write"`) {
		t.Fatalf("apply error = %v, want a missing-grant refusal", err)
	}
	if _, err := resources.Get(t.Context(), v1.KindWorkload, "survival"); err == nil {
		t.Error("a refused write still created the object")
	}
}

func TestControllerWriteRefusedForUndeclaredKind(t *testing.T) {
	loop, resources := controllerTestLoop(t, []string{extension.CapResourcesWrite})
	write := &controllerv1.ResourceWrite{
		Operation:  controllerv1.ResourceWrite_OPERATION_APPLY,
		ObjectJson: workloadWriteJSON(t, "survival", "motd"),
	}
	err := loop.apply(t.Context(), write)
	if err == nil || !strings.Contains(err.Error(), "is not declared by the extension's manifest") {
		t.Fatalf("apply error = %v, want an undeclared-kind refusal", err)
	}
	if _, err := resources.Get(t.Context(), v1.KindWorkload, "survival"); err == nil {
		t.Error("a refused write still created the object")
	}
}

func TestControllerWriteRejections(t *testing.T) {
	loop, _ := controllerTestLoop(t, []string{extension.CapResourcesWrite}, "Workload")
	tests := []struct {
		name  string
		write *controllerv1.ResourceWrite
		want  string
	}{
		{
			name:  "missing name",
			write: &controllerv1.ResourceWrite{Operation: controllerv1.ResourceWrite_OPERATION_APPLY, ObjectJson: []byte(`{"kind":"Workload"}`)},
			want:  "write needs kind and metadata.name",
		},
		{
			name:  "unknown kind",
			write: &controllerv1.ResourceWrite{Operation: controllerv1.ResourceWrite_OPERATION_APPLY, ObjectJson: []byte(`{"kind":"Widget","metadata":{"name":"x"}}`)},
			want:  `unknown kind "Widget"`,
		},
		{
			name:  "unknown operation",
			write: &controllerv1.ResourceWrite{Operation: controllerv1.ResourceWrite_OPERATION_UNSPECIFIED, ObjectJson: []byte(`{"kind":"Workload","metadata":{"name":"x"}}`)},
			want:  "unknown write operation",
		},
		{
			name:  "bad json",
			write: &controllerv1.ResourceWrite{Operation: controllerv1.ResourceWrite_OPERATION_APPLY, ObjectJson: []byte(`{`)},
			want:  "decode write",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := loop.apply(t.Context(), tc.write)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("apply error = %v, want it to contain %q", err, tc.want)
			}
		})
	}
}

func TestControllerWriteApplyStatusDelete(t *testing.T) {
	loop, resources := controllerTestLoop(t, []string{extension.CapResourcesWrite}, "Workload")
	ctx := t.Context()
	// APPLY creates, then updates the same name without a resourceVersion.
	create := &controllerv1.ResourceWrite{Operation: controllerv1.ResourceWrite_OPERATION_APPLY, ObjectJson: workloadWriteJSON(t, "survival", "first")}
	if err := loop.apply(ctx, create); err != nil {
		t.Fatalf("create apply: %v", err)
	}
	snapshot, err := resources.Get(ctx, v1.KindWorkload, "survival")
	if err != nil {
		t.Fatalf("workload not created: %v", err)
	}
	if snapshot.Object.(*v1.Workload).Spec.Server.MOTD != "first" {
		t.Errorf("motd after create = %q", snapshot.Object.(*v1.Workload).Spec.Server.MOTD)
	}
	update := &controllerv1.ResourceWrite{Operation: controllerv1.ResourceWrite_OPERATION_APPLY, ObjectJson: workloadWriteJSON(t, "survival", "second")}
	if err := loop.apply(ctx, update); err != nil {
		t.Fatalf("update apply: %v", err)
	}
	snapshot, err = resources.Get(ctx, v1.KindWorkload, "survival")
	if err != nil {
		t.Fatalf("get after update: %v", err)
	}
	workload := snapshot.Object.(*v1.Workload)
	if workload.Spec.Server.MOTD != "second" || workload.ObjectMeta.Generation != 2 {
		t.Errorf("after update: motd %q generation %d, want second/2", workload.Spec.Server.MOTD, workload.ObjectMeta.Generation)
	}
	// UPDATE_STATUS writes only the status.
	statusBody, _ := json.Marshal(map[string]any{
		"apiVersion": v1.GroupVersion,
		"kind":       v1.KindWorkload,
		"metadata":   map[string]any{"name": "survival"},
		"status":     map[string]any{"phase": v1.WorkloadPhaseRunning, "readyReplicas": 1},
	})
	if err := loop.apply(ctx, &controllerv1.ResourceWrite{Operation: controllerv1.ResourceWrite_OPERATION_UPDATE_STATUS, ObjectJson: statusBody}); err != nil {
		t.Fatalf("update status: %v", err)
	}
	snapshot, err = resources.Get(ctx, v1.KindWorkload, "survival")
	if err != nil {
		t.Fatalf("get after status: %v", err)
	}
	workload = snapshot.Object.(*v1.Workload)
	if workload.Status.Phase != v1.WorkloadPhaseRunning || workload.Status.ReadyReplicas != 1 {
		t.Errorf("status = %+v", workload.Status)
	}
	if workload.Spec.Server.MOTD != "second" {
		t.Error("status write changed the spec")
	}
	deleteBody, _ := json.Marshal(map[string]any{
		"apiVersion": v1.GroupVersion,
		"kind":       v1.KindWorkload,
		"metadata":   map[string]any{"name": "survival"},
	})
	if err := loop.apply(ctx, &controllerv1.ResourceWrite{Operation: controllerv1.ResourceWrite_OPERATION_DELETE, ObjectJson: deleteBody}); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if _, err := resources.Get(ctx, v1.KindWorkload, "survival"); !errors.Is(err, storage.ErrNotFound) {
		t.Errorf("workload still present after delete: %v", err)
	}
}

func TestControllerPatchMetadataPreservesSpecAndGeneration(t *testing.T) {
	loop, resources := controllerTestLoop(t, []string{extension.CapResourcesWrite}, "Workload")
	ctx := t.Context()
	create := &controllerv1.ResourceWrite{Operation: controllerv1.ResourceWrite_OPERATION_APPLY, ObjectJson: workloadWriteJSON(t, "survival", "first")}
	if err := loop.apply(ctx, create); err != nil {
		t.Fatalf("create: %v", err)
	}
	before, err := resources.Get(ctx, v1.KindWorkload, "survival")
	if err != nil {
		t.Fatal(err)
	}
	patchBody, _ := json.Marshal(map[string]any{
		"apiVersion": v1.GroupVersion,
		"kind":       v1.KindWorkload,
		"metadata":   map[string]any{"name": "survival", "annotations": map[string]string{"content.test": "resolved"}},
	})
	if err := loop.apply(ctx, &controllerv1.ResourceWrite{Operation: controllerv1.ResourceWrite_OPERATION_PATCH_METADATA, ObjectJson: patchBody}); err != nil {
		t.Fatalf("patch metadata: %v", err)
	}
	after, err := resources.Get(ctx, v1.KindWorkload, "survival")
	if err != nil {
		t.Fatal(err)
	}
	workload := after.Object.(*v1.Workload)
	if workload.Annotations["content.test"] != "resolved" || workload.Spec.Server.MOTD != "first" {
		t.Fatalf("patched workload = annotations %+v motd %q", workload.Annotations, workload.Spec.Server.MOTD)
	}
	if workload.ObjectMeta.Generation != before.Object.GetObjectMeta().Generation {
		t.Fatalf("metadata patch bumped generation %d -> %d", before.Object.GetObjectMeta().Generation, workload.ObjectMeta.Generation)
	}
	removeBody, _ := json.Marshal(map[string]any{
		"apiVersion": v1.GroupVersion,
		"kind":       v1.KindWorkload,
		"metadata":   map[string]any{"name": "survival", "annotations": map[string]string{"content.test": ""}},
	})
	if err := loop.apply(ctx, &controllerv1.ResourceWrite{Operation: controllerv1.ResourceWrite_OPERATION_PATCH_METADATA, ObjectJson: removeBody}); err != nil {
		t.Fatalf("remove annotation: %v", err)
	}
	after, err = resources.Get(ctx, v1.KindWorkload, "survival")
	if err != nil {
		t.Fatal(err)
	}
	if _, present := after.Object.(*v1.Workload).Annotations["content.test"]; present {
		t.Error("empty metadata patch value did not remove annotation")
	}
}
