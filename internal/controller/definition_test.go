package controller

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/sodinq/territory/api/v1alpha1"
	"github.com/sodinq/territory/internal/registry"
	"github.com/sodinq/territory/internal/storage"
)

const testProxyGroupSchema = `{"type":"object"}`

func testDefinition(name string) *v1alpha1.ResourceDefinition {
	definition := &v1alpha1.ResourceDefinition{
		TypeMeta: v1alpha1.TypeMeta{APIVersion: v1alpha1.GroupVersion, Kind: v1alpha1.KindResourceDefinition},
	}
	definition.ObjectMeta.Name = name
	definition.Spec = v1alpha1.ResourceDefinitionSpec{
		Group:             "networking.io.github.sodinq.territory",
		Version:           "v1",
		Kind:              "ProxyGroup",
		Plural:            "proxygroups",
		StatusSubresource: true,
		Schema:            []byte(testProxyGroupSchema),
	}
	return definition
}

func (f *fixture) definition(t *testing.T, name string, instances int) *v1alpha1.ResourceDefinition {
	t.Helper()
	ctx := t.Context()
	definition := testDefinition(name)
	if _, err := f.client.Create(ctx, definition); err != nil {
		t.Fatalf("create definition: %v", err)
	}
	if err := f.client.Registry().AddDefinition(definition); err != nil {
		t.Fatalf("AddDefinition: %v", err)
	}
	snapshot, err := f.client.Get(ctx, v1alpha1.KindResourceDefinition, name)
	if err != nil {
		t.Fatalf("get definition: %v", err)
	}
	current := snapshot.Object.(*v1alpha1.ResourceDefinition)
	current.Status = v1alpha1.ResourceDefinitionStatus{
		Phase:              v1alpha1.DefinitionPhaseEstablished,
		ObservedGeneration: current.ObjectMeta.Generation,
		InstanceCount:      int32(instances),
	}
	if _, err := f.client.UpdateStatus(ctx, current, 0); err != nil {
		t.Fatalf("update definition status: %v", err)
	}
	return current
}

func (f *fixture) proxyGroup(t *testing.T, name string) {
	t.Helper()
	object := v1alpha1.NewUnstructured("networking.io.github.sodinq.territory/v1", "ProxyGroup")
	object.ObjectMeta.Name = name
	object.Spec = []byte(`{"members":["alice"]}`)
	if _, err := f.client.Create(t.Context(), object); err != nil {
		t.Fatalf("create ProxyGroup %s: %v", name, err)
	}
}

func (f *fixture) getDefinition(t *testing.T, name string) *v1alpha1.ResourceDefinition {
	t.Helper()
	snapshot, err := f.client.Get(t.Context(), v1alpha1.KindResourceDefinition, name)
	if err != nil {
		t.Fatalf("get definition: %v", err)
	}
	return snapshot.Object.(*v1alpha1.ResourceDefinition)
}

func TestDefinitionReconcilerAddsFinalizer(t *testing.T) {
	f := newFixture(t)
	f.definition(t, "proxygroups.networking.io.github.sodinq.territory", 0)
	reconciler := &DefinitionReconciler{Resources: f.client, Resync: 5 * time.Second}

	result, err := reconciler.Reconcile(t.Context(), Request{Name: "proxygroups.networking.io.github.sodinq.territory"})
	if err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	if result.RequeueAfter != 5*time.Second {
		t.Errorf("RequeueAfter = %s, want the resync interval", result.RequeueAfter)
	}
	definition := f.getDefinition(t, "proxygroups.networking.io.github.sodinq.territory")
	if !definition.ObjectMeta.HasFinalizer(FinalizerDefinitionProtect) {
		t.Fatalf("finalizers = %v, want %s", definition.ObjectMeta.Finalizers, FinalizerDefinitionProtect)
	}

	// A second pass changes nothing.
	before, err := f.client.Get(t.Context(), v1alpha1.KindResourceDefinition, "proxygroups.networking.io.github.sodinq.territory")
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if _, err := reconciler.Reconcile(t.Context(), Request{Name: "proxygroups.networking.io.github.sodinq.territory"}); err != nil {
		t.Fatalf("second Reconcile: %v", err)
	}
	after, err := f.client.Get(t.Context(), v1alpha1.KindResourceDefinition, "proxygroups.networking.io.github.sodinq.territory")
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if after.Revision != before.Revision {
		t.Errorf("revision moved on a no-op pass: %d -> %d", before.Revision, after.Revision)
	}
}

func TestDefinitionReconcilerRefreshesInstanceCount(t *testing.T) {
	f := newFixture(t)
	f.definition(t, "proxygroups.networking.io.github.sodinq.territory", 0)
	reconciler := &DefinitionReconciler{Resources: f.client}

	f.proxyGroup(t, "tennismatch")
	if _, err := reconciler.Reconcile(t.Context(), Request{Name: "proxygroups.networking.io.github.sodinq.territory"}); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	definition := f.getDefinition(t, "proxygroups.networking.io.github.sodinq.territory")
	if definition.Status.InstanceCount != 1 || definition.Status.Phase != v1alpha1.DefinitionPhaseEstablished {
		t.Errorf("status after instance create = %+v", definition.Status)
	}

	if err := f.client.Delete(t.Context(), "proxygroups", "tennismatch", 0); err != nil {
		t.Fatalf("delete ProxyGroup: %v", err)
	}
	if _, err := reconciler.Reconcile(t.Context(), Request{Name: "proxygroups.networking.io.github.sodinq.territory"}); err != nil {
		t.Fatalf("Reconcile after delete: %v", err)
	}
	if definition = f.getDefinition(t, "proxygroups.networking.io.github.sodinq.territory"); definition.Status.InstanceCount != 0 {
		t.Errorf("instanceCount after delete = %d, want 0", definition.Status.InstanceCount)
	}
}

func TestDefinitionReconcilerFinalizesDeletionAfterInstancesGo(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	const name = "proxygroups.networking.io.github.sodinq.territory"
	f.definition(t, name, 0)
	reconciler := &DefinitionReconciler{Resources: f.client}
	if _, err := reconciler.Reconcile(ctx, Request{Name: name}); err != nil {
		t.Fatalf("Reconcile (add finalizer): %v", err)
	}
	f.proxyGroup(t, "tennismatch")

	// A delete that slipped past the API server's instance check still marks
	// the object for deletion; the finalizer keeps it alive and the kind
	// stays served so its instances remain reachable.
	if err := f.client.Delete(ctx, v1alpha1.KindResourceDefinition, name, 0); err != nil {
		t.Fatalf("Delete definition: %v", err)
	}

	result, err := reconciler.Reconcile(ctx, Request{Name: name})
	if err != nil {
		t.Fatalf("Reconcile (terminating): %v", err)
	}
	if result.RequeueAfter == 0 {
		t.Error("terminating definition with instances was not requeued")
	}
	definition := f.getDefinition(t, name)
	if definition.ObjectMeta.DeletionTimestamp == nil {
		t.Error("definition was removed while an instance existed")
	}
	if !definition.ObjectMeta.HasFinalizer(FinalizerDefinitionProtect) {
		t.Error("finalizer was released while an instance existed")
	}
	if definition.Status.Phase != v1alpha1.DefinitionPhaseTerminating || definition.Status.InstanceCount != 1 {
		t.Errorf("terminating status = %+v", definition.Status)
	}
	condition, ok := v1alpha1.GetCondition(definition.Status.Conditions, "Established")
	if !ok || condition.Status != v1alpha1.ConditionFalse || condition.Reason != "Terminating" {
		t.Errorf("terminating condition = %+v", condition)
	}
	if !strings.Contains(condition.Message, "1 ProxyGroup instance still exists") {
		t.Errorf("terminating message = %q", condition.Message)
	}

	// Removing the last instance lets the controller release the finalizer.
	if err := f.client.Delete(ctx, "proxygroups", "tennismatch", 0); err != nil {
		t.Fatalf("delete ProxyGroup: %v", err)
	}
	if _, err := reconciler.Reconcile(ctx, Request{Name: name}); err != nil {
		t.Fatalf("Reconcile (release finalizer): %v", err)
	}
	if _, err := f.client.Get(ctx, v1alpha1.KindResourceDefinition, name); !errors.Is(err, storage.ErrNotFound) {
		t.Errorf("definition after finalizer release error = %v, want ErrNotFound", err)
	}
	if _, err := f.client.Registry().Resolve("proxygroups"); !errors.Is(err, registry.ErrUnknownKind) {
		t.Errorf("kind still served after finalization: %v", err)
	}
}

func TestDefinitionReconcilerDeletesEmptyDefinitions(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	const name = "proxygroups.networking.io.github.sodinq.territory"
	f.definition(t, name, 0)
	reconciler := &DefinitionReconciler{Resources: f.client}
	if _, err := reconciler.Reconcile(ctx, Request{Name: name}); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	if err := f.client.Delete(ctx, v1alpha1.KindResourceDefinition, name, 0); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, err := reconciler.Reconcile(ctx, Request{Name: name}); err != nil {
		t.Fatalf("Reconcile after delete: %v", err)
	}
	if _, err := f.client.Get(ctx, v1alpha1.KindResourceDefinition, name); !errors.Is(err, storage.ErrNotFound) {
		t.Errorf("empty definition after finalization error = %v, want ErrNotFound", err)
	}

	// A definition that vanished before the controller saw it is not an error.
	if result, err := reconciler.Reconcile(ctx, Request{Name: "never.existed"}); err != nil || result.RequeueAfter != 0 {
		t.Errorf("Reconcile of a missing definition = %+v, %v", result, err)
	}
}
