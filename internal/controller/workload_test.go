package controller

import (
	"errors"
	"testing"
	"time"

	"github.com/sodinq/territory/api/v1alpha1"
	"github.com/sodinq/territory/internal/events"
	"github.com/sodinq/territory/internal/resource"
	"github.com/sodinq/territory/internal/scheduler"
	"github.com/sodinq/territory/internal/storage"
)

type fixture struct {
	client *resource.Client
	sched  *scheduler.Scheduler
	store  storage.Store
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	store := storage.NewMemStore()
	t.Cleanup(func() { _ = store.Close() })
	client := resource.NewClient(store)
	return &fixture{client: client, sched: scheduler.New(scheduler.Options{Resources: client}), store: store}
}

func (f *fixture) workloadReconciler() *WorkloadReconciler {
	return NewWorkloadReconciler(f.client, f.sched)
}

// addNode creates a Ready node with capacity and a fresh heartbeat.
func (f *fixture) addNode(t *testing.T, name string, cpuMillicores int64, labels map[string]string) {
	t.Helper()
	node := &v1alpha1.Node{}
	node.ObjectMeta.Name = name
	node.ObjectMeta.Labels = labels
	node.Spec.Capacity = v1alpha1.NodeCapacity{CPUMillicores: cpuMillicores}
	node.Status.LastHeartbeatTime = v1alpha1.Now()
	if _, err := f.client.Create(t.Context(), node); err != nil {
		t.Fatalf("create node %s: %v", name, err)
	}
	node.Status.Phase = v1alpha1.NodePhaseReady
	node.Status.Allocatable = node.Spec.Capacity
	node.Status.LastHeartbeatTime = v1alpha1.Now()
	if _, err := f.client.UpdateStatus(t.Context(), node, 0); err != nil {
		t.Fatalf("ready node %s: %v", name, err)
	}
}

func (f *fixture) workload(t *testing.T, replicas int32, resources v1alpha1.ResourceRequirements) *v1alpha1.Workload {
	t.Helper()
	workload := &v1alpha1.Workload{}
	workload.ObjectMeta.Name = "survival"
	workload.Spec.Runtime = "minecraft.paper"
	workload.Spec.Replicas = replicas
	workload.Spec.Server = v1alpha1.ServerSpec{Version: "1.21.11", EULA: true}
	workload.Spec.Resources = resources
	if _, err := f.client.Create(t.Context(), workload); err != nil {
		t.Fatalf("create workload: %v", err)
	}
	return workload
}

func (f *fixture) allocations(t *testing.T) []*v1alpha1.Allocation {
	t.Helper()
	snapshots, err := f.client.List(t.Context(), v1alpha1.KindAllocation, resource.ListOptions{})
	if err != nil {
		t.Fatalf("list allocations: %v", err)
	}
	out := make([]*v1alpha1.Allocation, 0, len(snapshots))
	for _, snapshot := range snapshots {
		out = append(out, snapshot.Object.(*v1alpha1.Allocation))
	}
	return out
}

func (f *fixture) workloadStatus(t *testing.T) v1alpha1.WorkloadStatus {
	t.Helper()
	snapshot, err := f.client.Get(t.Context(), v1alpha1.KindWorkload, "survival")
	if err != nil {
		t.Fatalf("get workload: %v", err)
	}
	return snapshot.Object.(*v1alpha1.Workload).Status
}

func TestWorkloadReconcileCreatesAllocations(t *testing.T) {
	f := newFixture(t)
	f.addNode(t, "node-a", 8000, nil)
	f.workload(t, 2, v1alpha1.ResourceRequirements{CPU: "1", Memory: "1Gi"})

	reconciler := f.workloadReconciler()
	for range 2 {
		if _, err := reconciler.Reconcile(t.Context(), Request{Kind: v1alpha1.KindWorkload, Name: "survival"}); err != nil {
			t.Fatalf("reconcile: %v", err)
		}
	}

	allocations := f.allocations(t)
	if len(allocations) != 2 {
		t.Fatalf("created %d allocations, want 2 (reconcile must be idempotent)", len(allocations))
	}
	names := map[string]bool{}
	for _, allocation := range allocations {
		names[allocation.GetObjectMeta().Name] = true
		if allocation.Spec.NodeName != "node-a" {
			t.Errorf("allocation %s bound to %q, want node-a", allocation.GetObjectMeta().Name, allocation.Spec.NodeName)
		}
	}
	for _, want := range []string{"survival-0", "survival-1"} {
		if !names[want] {
			t.Errorf("missing allocation %s", want)
		}
	}

	status := f.workloadStatus(t)
	if status.Phase != v1alpha1.WorkloadPhaseScheduling {
		t.Errorf("phase = %q, want Scheduling (allocations exist, nothing is Running)", status.Phase)
	}
	if len(status.Allocations) != 2 {
		t.Errorf("status.allocations = %v, want 2 names", status.Allocations)
	}
	if !v1alpha1.IsConditionTrue(status.Conditions, v1alpha1.ConditionScheduled) {
		t.Errorf("Scheduled condition not true: %+v", status.Conditions)
	}
}

func TestWorkloadReconcileScaleDownRemovesHighestOrdinals(t *testing.T) {
	f := newFixture(t)
	f.addNode(t, "node-a", 16000, nil)
	f.workload(t, 3, v1alpha1.ResourceRequirements{CPU: "1"})

	reconciler := f.workloadReconciler()
	if _, err := reconciler.Reconcile(t.Context(), Request{Kind: v1alpha1.KindWorkload, Name: "survival"}); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	if got := len(f.allocations(t)); got != 3 {
		t.Fatalf("created %d allocations, want 3", got)
	}

	snapshot, err := f.client.Get(t.Context(), v1alpha1.KindWorkload, "survival")
	if err != nil {
		t.Fatalf("get workload: %v", err)
	}
	workload := snapshot.Object.(*v1alpha1.Workload)
	workload.Spec.Replicas = 1
	if _, err := f.client.Update(t.Context(), workload, snapshot.Revision); err != nil {
		t.Fatalf("scale down: %v", err)
	}
	if _, err := reconciler.Reconcile(t.Context(), Request{Kind: v1alpha1.KindWorkload, Name: "survival"}); err != nil {
		t.Fatalf("reconcile after scale down: %v", err)
	}
	// The first pass marks the extra replicas for a graceful stop.
	remaining := map[string]bool{}
	for _, allocation := range f.allocations(t) {
		remaining[allocation.GetObjectMeta().Name] = true
	}
	if !remaining["survival-0"] {
		t.Error("survival-0 was removed, want it kept")
	}
	if remaining["survival-2"] && !f.stopping(t, "survival-2") {
		t.Error("survival-2 survived scale-down without being stopped")
	}
}

// stopping reports whether the allocation has been asked to stop.
func (f *fixture) stopping(t *testing.T, name string) bool {
	t.Helper()
	snapshot, err := f.client.Get(t.Context(), v1alpha1.KindAllocation, name)
	if err != nil {
		t.Fatalf("get allocation %s: %v", name, err)
	}
	return snapshot.Object.(*v1alpha1.Allocation).Spec.Stop
}

func TestWorkloadReconcileReportsUnschedulable(t *testing.T) {
	f := newFixture(t)
	f.addNode(t, "node-a", 8000, map[string]string{"region": "eu"})
	workload := f.workload(t, 1, v1alpha1.ResourceRequirements{CPU: "1"})
	workload.Spec.Scheduling.NodeSelector = map[string]string{"region": "cn"}
	snapshot, err := f.client.Get(t.Context(), v1alpha1.KindWorkload, "survival")
	if err != nil {
		t.Fatalf("get workload: %v", err)
	}
	stored := snapshot.Object.(*v1alpha1.Workload)
	stored.Spec.Scheduling.NodeSelector = map[string]string{"region": "cn"}
	if _, err := f.client.Update(t.Context(), stored, snapshot.Revision); err != nil {
		t.Fatalf("set selector: %v", err)
	}

	if _, err := f.workloadReconciler().Reconcile(t.Context(), Request{Kind: v1alpha1.KindWorkload, Name: "survival"}); err != nil {
		t.Fatalf("reconcile: %v", err)
	}

	if got := len(f.allocations(t)); got != 0 {
		t.Errorf("created %d allocations, want 0", got)
	}
	status := f.workloadStatus(t)
	if status.Phase != v1alpha1.WorkloadPhasePending {
		t.Errorf("phase = %q, want Pending", status.Phase)
	}
	condition, ok := v1alpha1.GetCondition(status.Conditions, v1alpha1.ConditionScheduled)
	if !ok || condition.Status != v1alpha1.ConditionFalse {
		t.Fatalf("Scheduled condition = %+v, want False", condition)
	}
	if condition.Reason != "Unschedulable" {
		t.Errorf("reason = %q, want Unschedulable", condition.Reason)
	}
	if want := "no node fits: node-a rejected by [NodeSelector]"; condition.Message != want {
		t.Errorf("message = %q, want %q", condition.Message, want)
	}
}

func TestWorkloadReconcileStatusAggregation(t *testing.T) {
	f := newFixture(t)
	f.addNode(t, "node-a", 8000, nil)
	f.workload(t, 1, v1alpha1.ResourceRequirements{CPU: "1"})

	reconciler := f.workloadReconciler()
	if _, err := reconciler.Reconcile(t.Context(), Request{Kind: v1alpha1.KindWorkload, Name: "survival"}); err != nil {
		t.Fatalf("reconcile: %v", err)
	}

	allocation := f.allocations(t)[0]
	allocation.Status.Phase = v1alpha1.AllocationPhaseRunning
	allocation.Status.PID = 42
	if _, err := f.client.UpdateStatus(t.Context(), allocation, resource.AnyStatusRevision); err != nil {
		t.Fatalf("mark running: %v", err)
	}
	if _, err := reconciler.Reconcile(t.Context(), Request{Kind: v1alpha1.KindWorkload, Name: "survival"}); err != nil {
		t.Fatalf("reconcile: %v", err)
	}

	status := f.workloadStatus(t)
	if status.Phase != v1alpha1.WorkloadPhaseRunning || status.ReadyReplicas != 1 {
		t.Errorf("status = %+v, want Running 1/1", status)
	}
	if !v1alpha1.IsConditionTrue(status.Conditions, v1alpha1.ConditionReady) {
		t.Errorf("Ready condition not true: %+v", status.Conditions)
	}
}

func TestWorkloadReconcileDeletionRemovesAllocations(t *testing.T) {
	f := newFixture(t)
	f.addNode(t, "node-a", 8000, nil)
	f.workload(t, 1, v1alpha1.ResourceRequirements{CPU: "1"})

	reconciler := f.workloadReconciler()
	if _, err := reconciler.Reconcile(t.Context(), Request{Kind: v1alpha1.KindWorkload, Name: "survival"}); err != nil {
		t.Fatalf("reconcile: %v", err)
	}

	snapshot, err := f.client.Get(t.Context(), v1alpha1.KindWorkload, "survival")
	if err != nil {
		t.Fatalf("get workload: %v", err)
	}
	workload := snapshot.Object.(*v1alpha1.Workload)
	if !workload.ObjectMeta.HasFinalizer(resource.FinalizerWorkloadOrphans) {
		t.Fatal("workload has no orphans finalizer")
	}
	// Delete marks the object first: the finalizer has to clear the
	// allocations before the record can go.
	if err := f.client.Delete(t.Context(), v1alpha1.KindWorkload, "survival", 0); err != nil {
		t.Fatalf("request deletion: %v", err)
	}
	if snapshot, err := f.client.Get(t.Context(), v1alpha1.KindWorkload, "survival"); err != nil || snapshot.Meta().DeletionTimestamp == nil {
		t.Fatalf("delete did not mark the workload for deletion (err=%v)", err)
	}
	if _, err := reconciler.Reconcile(t.Context(), Request{Kind: v1alpha1.KindWorkload, Name: "survival"}); err != nil {
		t.Fatalf("reconcile deletion: %v", err)
	}

	if got := len(f.allocations(t)); got != 0 {
		t.Errorf("%d allocations survived workload deletion", got)
	}
	if _, err := f.client.Get(t.Context(), v1alpha1.KindWorkload, "survival"); !errors.Is(err, storage.ErrNotFound) {
		t.Errorf("workload survived its finalizer: %v", err)
	}
}

func TestControllerRecordsEvents(t *testing.T) {
	f := newFixture(t)
	f.addNode(t, "node-a", 8000, map[string]string{"region": "eu"})
	f.workload(t, 1, v1alpha1.ResourceRequirements{CPU: "1"})

	reconciler := f.workloadReconciler()
	reconciler.Events = events.NewRecorder(f.client, nil)
	if _, err := reconciler.Reconcile(t.Context(), Request{Kind: v1alpha1.KindWorkload, Name: "survival"}); err != nil {
		t.Fatalf("reconcile unschedulable: %v", err)
	}
	snapshot, err := f.client.Get(t.Context(), v1alpha1.KindEvent, "survival.scheduled")
	if err != nil {
		t.Fatalf("no Scheduled event: %v", err)
	}
	if event := snapshot.Object.(*v1alpha1.Event); event.Count != 1 || event.InvolvedObject.Name != "survival" {
		t.Errorf("scheduled event = %+v", event)
	}

	// Drop the selector: a second reconcile schedules and records that too.
	snapshot, err = f.client.Get(t.Context(), v1alpha1.KindWorkload, "survival")
	if err != nil {
		t.Fatalf("get workload: %v", err)
	}
	workload := snapshot.Object.(*v1alpha1.Workload)
	workload.Spec.Scheduling.NodeSelector = nil
	if _, err := f.client.Update(t.Context(), workload, snapshot.Revision); err != nil {
		t.Fatalf("clear selector: %v", err)
	}
	if _, err := reconciler.Reconcile(t.Context(), Request{Kind: v1alpha1.KindWorkload, Name: "survival"}); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	snapshot, err = f.client.Get(t.Context(), v1alpha1.KindEvent, "survival.scheduled")
	if err != nil {
		t.Fatalf("no Scheduled event after scheduling: %v", err)
	}
	if event := snapshot.Object.(*v1alpha1.Event); event.Reason != "Scheduled" || event.Type != v1alpha1.EventNormal {
		t.Errorf("event = %+v, want a normal Scheduled event", event)
	}
}

func TestAllocationReconcileMarksNodeLost(t *testing.T) {
	f := newFixture(t)
	f.addNode(t, "node-a", 8000, nil)
	f.workload(t, 1, v1alpha1.ResourceRequirements{CPU: "1"})
	if _, err := f.workloadReconciler().Reconcile(t.Context(), Request{Kind: v1alpha1.KindWorkload, Name: "survival"}); err != nil {
		t.Fatalf("reconcile workload: %v", err)
	}

	// Mark the node NotReady the way the node controller would.
	nodeSnapshot, err := f.client.Get(t.Context(), v1alpha1.KindNode, "node-a")
	if err != nil {
		t.Fatalf("get node: %v", err)
	}
	node := nodeSnapshot.Object.(*v1alpha1.Node)
	node.Status.Phase = v1alpha1.NodePhaseNotReady
	if _, err := f.client.UpdateStatus(t.Context(), node, nodeSnapshot.StatusRevision); err != nil {
		t.Fatalf("mark node not ready: %v", err)
	}

	reconciler := NewAllocationReconciler(f.client)
	if _, err := reconciler.Reconcile(t.Context(), Request{Kind: v1alpha1.KindNode, Name: "node-a"}); err != nil {
		t.Fatalf("reconcile node: %v", err)
	}

	allocation := f.allocations(t)[0]
	if allocation.Status.Phase != v1alpha1.AllocationPhaseFailed {
		t.Fatalf("allocation phase = %q, want Failed", allocation.Status.Phase)
	}
	condition, ok := v1alpha1.GetCondition(allocation.Status.Conditions, v1alpha1.ConditionReady)
	if !ok || condition.Reason != "NodeLost" {
		t.Errorf("Ready condition = %+v, want reason NodeLost", condition)
	}

	// A second pass must not rewrite a terminal allocation.
	before := allocation.Status
	if _, err := reconciler.Reconcile(t.Context(), Request{Kind: v1alpha1.KindAllocation, Name: allocation.GetObjectMeta().Name}); err != nil {
		t.Fatalf("reconcile allocation: %v", err)
	}
	if after := f.allocations(t)[0].Status; after.AgentMessage != before.AgentMessage || after.Phase != before.Phase {
		t.Errorf("terminal allocation changed: %+v -> %+v", before, after)
	}
}

func TestAllocationReconcileLeavesHealthyNodeAlone(t *testing.T) {
	f := newFixture(t)
	f.addNode(t, "node-a", 8000, nil)
	f.workload(t, 1, v1alpha1.ResourceRequirements{CPU: "1"})
	if _, err := f.workloadReconciler().Reconcile(t.Context(), Request{Kind: v1alpha1.KindWorkload, Name: "survival"}); err != nil {
		t.Fatalf("reconcile workload: %v", err)
	}

	allocation := f.allocations(t)[0]
	if _, err := NewAllocationReconciler(f.client).Reconcile(t.Context(), Request{Kind: v1alpha1.KindAllocation, Name: allocation.GetObjectMeta().Name}); err != nil {
		t.Fatalf("reconcile allocation: %v", err)
	}
	got := f.allocations(t)[0]
	if got.Status.Phase != v1alpha1.AllocationPhasePending {
		t.Errorf("phase = %q, want Pending (the agent owns a live allocation)", got.Status.Phase)
	}
}

func TestAllocationReconcileStoppedDuringNodeLoss(t *testing.T) {
	f := newFixture(t)
	f.addNode(t, "node-a", 8000, nil)
	f.workload(t, 1, v1alpha1.ResourceRequirements{CPU: "1"})
	if _, err := f.workloadReconciler().Reconcile(t.Context(), Request{Kind: v1alpha1.KindWorkload, Name: "survival"}); err != nil {
		t.Fatalf("reconcile workload: %v", err)
	}

	allocation := f.allocations(t)[0]
	allocation.Spec.Stop = true
	if _, err := f.client.Update(t.Context(), allocation, allocation.GetObjectMeta().ResourceVersion); err != nil {
		t.Fatalf("request stop: %v", err)
	}
	if err := f.client.Delete(t.Context(), v1alpha1.KindNode, "node-a", 0); err != nil {
		t.Fatalf("delete node: %v", err)
	}
	if _, err := NewAllocationReconciler(f.client).Reconcile(t.Context(), Request{Kind: v1alpha1.KindAllocation, Name: allocation.GetObjectMeta().Name}); err != nil {
		t.Fatalf("reconcile allocation: %v", err)
	}

	got := f.allocations(t)[0]
	if got.Status.Phase != v1alpha1.AllocationPhaseSucceeded {
		t.Errorf("phase = %q, want Succeeded (stop was requested before the node vanished)", got.Status.Phase)
	}
	if !errors.Is(nil, nil) {
		t.Fatal("unreachable")
	}
}

func TestWorkloadReconcileRequeuesWhilePending(t *testing.T) {
	f := newFixture(t)
	f.addNode(t, "node-a", 8000, nil)
	f.workload(t, 1, v1alpha1.ResourceRequirements{CPU: "1"})

	result, err := f.workloadReconciler().Reconcile(t.Context(), Request{Kind: v1alpha1.KindWorkload, Name: "survival"})
	if err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	if result.RequeueAfter == 0 || result.RequeueAfter > time.Minute {
		t.Errorf("RequeueAfter = %s, want a bounded retry while replicas are not running", result.RequeueAfter)
	}
}
