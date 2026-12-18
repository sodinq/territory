package resource

import (
	"errors"
	"testing"

	"github.com/sodinq/territory/api/v1alpha1"
	"github.com/sodinq/territory/internal/storage"
)

func testClient(t *testing.T) *Client {
	t.Helper()
	store := storage.NewMemStore()
	t.Cleanup(func() { _ = store.Close() })
	return NewClient(store)
}

func testWorkload(name string) *v1alpha1.Workload {
	workload := &v1alpha1.Workload{
		TypeMeta: v1alpha1.TypeMeta{Kind: v1alpha1.KindWorkload},
	}
	workload.ObjectMeta.Name = name
	workload.Spec.Runtime = "minecraft.paper"
	workload.Spec.Replicas = 1
	workload.Spec.Server.Version = "1.21.11"
	workload.Spec.Server.EULA = true
	return workload
}

func TestCreateAssignsIdentity(t *testing.T) {
	ctx := t.Context()
	client := testClient(t)

	snap, err := client.Create(ctx, testWorkload("survival"))
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	meta := snap.Meta()
	if meta.UID == "" {
		t.Error("UID was not assigned")
	}
	if meta.Generation != 1 {
		t.Errorf("Generation = %d, want 1", meta.Generation)
	}
	if meta.CreationTimestamp == nil {
		t.Error("CreationTimestamp was not assigned")
	}
	if meta.ResourceVersion == 0 {
		t.Error("ResourceVersion was not assigned")
	}
	if snap.Object.GetTypeMeta().APIVersion != v1alpha1.GroupVersion {
		t.Errorf("APIVersion = %q, want %q", snap.Object.GetTypeMeta().APIVersion, v1alpha1.GroupVersion)
	}
}

func TestCreateRejectsDuplicateAndInvalid(t *testing.T) {
	ctx := t.Context()
	client := testClient(t)

	if _, err := client.Create(ctx, testWorkload("survival")); err != nil {
		t.Fatalf("Create: %v", err)
	}
	if _, err := client.Create(ctx, testWorkload("survival")); !errors.Is(err, storage.ErrAlreadyExists) {
		t.Fatalf("second Create error = %v, want ErrAlreadyExists", err)
	}

	invalid := testWorkload("Survival_Server")
	if _, err := client.Create(ctx, invalid); err == nil {
		t.Fatal("Create with an invalid name succeeded")
	}

	noRuntime := testWorkload("no-runtime")
	noRuntime.Spec.Runtime = ""
	if _, err := client.Create(ctx, noRuntime); err == nil {
		t.Fatal("Create without a runtime succeeded")
	}
}

func TestGetMergesStatusIntoObject(t *testing.T) {
	ctx := t.Context()
	client := testClient(t)

	created, err := client.Create(ctx, testWorkload("survival"))
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	workload := created.Object.(*v1alpha1.Workload)
	workload.Status.Phase = v1alpha1.WorkloadPhaseRunning
	workload.Status.ReadyReplicas = 1
	statusSnap, err := client.UpdateStatus(ctx, workload, created.StatusRevision)
	if err != nil {
		t.Fatalf("UpdateStatus: %v", err)
	}
	if statusSnap.StatusRevision == 0 {
		t.Fatal("StatusRevision was not assigned")
	}

	got, err := client.Get(ctx, v1alpha1.KindWorkload, "survival")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	merged := got.Object.(*v1alpha1.Workload)
	if merged.Status.Phase != v1alpha1.WorkloadPhaseRunning {
		t.Errorf("Status.Phase = %q, want Running", merged.Status.Phase)
	}
	if merged.Spec.Server.Version != "1.21.11" {
		t.Errorf("Spec.Server.Version = %q, spec was lost in the merge", merged.Spec.Server.Version)
	}
	if got.StatusRevision != statusSnap.StatusRevision {
		t.Errorf("StatusRevision = %d, want %d", got.StatusRevision, statusSnap.StatusRevision)
	}
}

func TestUpdateBumpsGenerationOnlyOnSpecChange(t *testing.T) {
	ctx := t.Context()
	client := testClient(t)

	created, err := client.Create(ctx, testWorkload("survival"))
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	sameSpec := created.Object.(*v1alpha1.Workload).DeepCopy()
	updated, err := client.Update(ctx, sameSpec, created.Revision)
	if err != nil {
		t.Fatalf("Update: %v", err)
	}
	if updated.Meta().Generation != 1 {
		t.Errorf("Generation = %d after no-op update, want 1", updated.Meta().Generation)
	}

	changed := updated.Object.(*v1alpha1.Workload).DeepCopy()
	changed.Spec.Replicas = 2
	replicas, err := client.Update(ctx, changed, updated.Revision)
	if err != nil {
		t.Fatalf("Update: %v", err)
	}
	if replicas.Meta().Generation != 2 {
		t.Errorf("Generation = %d after spec change, want 2", replicas.Meta().Generation)
	}
}

func TestUpdateAssertsRevision(t *testing.T) {
	ctx := t.Context()
	client := testClient(t)

	created, err := client.Create(ctx, testWorkload("survival"))
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	stale := created.Object.(*v1alpha1.Workload).DeepCopy()

	first := created.Object.(*v1alpha1.Workload).DeepCopy()
	first.Spec.Replicas = 2
	if _, err := client.Update(ctx, first, created.Revision); err != nil {
		t.Fatalf("Update: %v", err)
	}

	if _, err := client.Update(ctx, stale, created.Revision); !errors.Is(err, storage.ErrConflict) {
		t.Fatalf("stale Update error = %v, want ErrConflict", err)
	}
}

func TestDeleteRemovesStatusToo(t *testing.T) {
	ctx := t.Context()
	client := testClient(t)

	created, err := client.Create(ctx, testWorkload("survival"))
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	workload := created.Object.(*v1alpha1.Workload)
	workload.Status.Phase = v1alpha1.WorkloadPhaseRunning
	if _, err := client.UpdateStatus(ctx, workload, 0); err != nil {
		t.Fatalf("UpdateStatus: %v", err)
	}

	if err := client.Delete(ctx, v1alpha1.KindWorkload, "survival", 0); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, err := client.Get(ctx, v1alpha1.KindWorkload, "survival"); !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("Get after Delete error = %v, want ErrNotFound", err)
	}
	if _, err := client.Store().Get(ctx, storage.Ref{Kind: v1alpha1.KindWorkload, Name: "survival", Section: storage.SectionStatus}); !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("status record survived Delete: %v", err)
	}
}

func TestListFiltersAndSorts(t *testing.T) {
	ctx := t.Context()
	client := testClient(t)

	for _, name := range []string{"zulu", "alpha"} {
		workload := testWorkload(name)
		workload.ObjectMeta.Labels = map[string]string{"region": "cn"}
		if _, err := client.Create(ctx, workload); err != nil {
			t.Fatalf("Create %s: %v", name, err)
		}
	}
	other := testWorkload("bravo")
	other.ObjectMeta.Labels = map[string]string{"region": "eu"}
	if _, err := client.Create(ctx, other); err != nil {
		t.Fatalf("Create bravo: %v", err)
	}

	all, err := client.List(ctx, v1alpha1.KindWorkload, ListOptions{})
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(all) != 3 {
		t.Fatalf("List returned %d objects, want 3", len(all))
	}
	if all[0].Name() != "alpha" || all[2].Name() != "zulu" {
		t.Errorf("List order = %s..%s, want alpha..zulu", all[0].Name(), all[2].Name())
	}

	filtered, err := client.List(ctx, v1alpha1.KindWorkload, ListOptions{
		LabelSelector: &v1alpha1.LabelSelector{MatchLabels: map[string]string{"region": "cn"}},
	})
	if err != nil {
		t.Fatalf("List with selector: %v", err)
	}
	if len(filtered) != 2 {
		t.Fatalf("filtered list returned %d objects, want 2", len(filtered))
	}
}

func TestWatchReportsSpecAndStatusChanges(t *testing.T) {
	ctx := t.Context()
	client := testClient(t)

	objectEvents, stopObject, err := client.Watch(ctx, v1alpha1.KindWorkload, WatchOptions{Section: storage.SectionObject})
	if err != nil {
		t.Fatalf("Watch: %v", err)
	}
	defer stopObject()

	created, err := client.Create(ctx, testWorkload("survival"))
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	ev, ok := <-objectEvents
	if !ok {
		t.Fatal("object watch closed unexpectedly")
	}
	if ev.Type != EventAdded {
		t.Errorf("event type = %q, want ADDED", ev.Type)
	}
	if ev.Snapshot.Name() != "survival" {
		t.Errorf("event object = %q, want survival", ev.Snapshot.Name())
	}

	statusEvents, stopStatus, err := client.Watch(ctx, v1alpha1.KindWorkload, WatchOptions{Section: storage.SectionStatus})
	if err != nil {
		t.Fatalf("Watch status: %v", err)
	}
	defer stopStatus()

	workload := created.Object.(*v1alpha1.Workload)
	workload.Status.Phase = v1alpha1.WorkloadPhaseRunning
	if _, err := client.UpdateStatus(ctx, workload, 0); err != nil {
		t.Fatalf("UpdateStatus: %v", err)
	}

	statusEv, ok := <-statusEvents
	if !ok {
		t.Fatal("status watch closed unexpectedly")
	}
	if statusEv.Section != storage.SectionStatus {
		t.Errorf("event section = %q, want status", statusEv.Section)
	}
	merged := statusEv.Snapshot.Object.(*v1alpha1.Workload)
	if merged.Status.Phase != v1alpha1.WorkloadPhaseRunning {
		t.Errorf("event status phase = %q, want Running", merged.Status.Phase)
	}
	if merged.Spec.Server.Version != "1.21.11" {
		t.Errorf("status event lost the spec: %+v", merged.Spec)
	}
}

func TestUpdateStatusPreconditions(t *testing.T) {
	ctx := t.Context()
	client := testClient(t)
	created, err := client.Create(ctx, testWorkload("survival"))
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	object := created.Object.(*v1alpha1.Workload)
	object.Status.Phase = v1alpha1.WorkloadPhaseScheduling

	// 0 (the StatusRevision of a fresh object) is create-only: the first
	// writer wins and a second stale writer cannot overwrite it.
	if _, err := client.UpdateStatus(ctx, object, 0); err != nil {
		t.Fatalf("first status write: %v", err)
	}
	if _, err := client.UpdateStatus(ctx, object, 0); !errors.Is(err, storage.ErrAlreadyExists) {
		t.Errorf("second create-only write error = %v, want ErrAlreadyExists", err)
	}

	// AnyStatusRevision overwrites without a precondition.
	object.Status.Phase = v1alpha1.WorkloadPhaseRunning
	if _, err := client.UpdateStatus(ctx, object, AnyStatusRevision); err != nil {
		t.Fatalf("unconditional status write: %v", err)
	}
	fetched, err := client.Get(ctx, v1alpha1.KindWorkload, "survival")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got := fetched.Object.(*v1alpha1.Workload).Status.Phase; got != v1alpha1.WorkloadPhaseRunning {
		t.Errorf("phase after unconditional write = %q", got)
	}

	// A stale real revision conflicts.
	if _, err := client.UpdateStatus(ctx, object, fetched.StatusRevision+7); !errors.Is(err, storage.ErrConflict) {
		t.Errorf("stale revision write error = %v, want ErrConflict", err)
	}
}
