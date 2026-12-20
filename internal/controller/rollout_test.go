package controller

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/sodinq/territory/api/v1"
	"github.com/sodinq/territory/internal/events"
	"github.com/sodinq/territory/internal/resource"
)

func (f *fixture) setAllocationPhase(t *testing.T, name string, phase v1.AllocationPhase, conditions ...v1.Condition) {
	t.Helper()
	snapshot, err := f.client.Get(t.Context(), v1.KindAllocation, name)
	if err != nil {
		t.Fatalf("get allocation %s: %v", name, err)
	}
	allocation := snapshot.Object.(*v1.Allocation)
	allocation.Status.Phase = phase
	allocation.Status.Conditions = conditions
	if _, err := f.client.UpdateStatus(t.Context(), allocation, resource.AnyStatusRevision); err != nil {
		t.Fatalf("set allocation %s phase %s: %v", name, phase, err)
	}
}

func (f *fixture) markRunningReady(t *testing.T, names ...string) {
	t.Helper()
	for _, name := range names {
		f.setAllocationPhase(t, name, v1.AllocationPhaseRunning)
	}
}

func (f *fixture) allocationByName(t *testing.T, name string) *v1.Allocation {
	t.Helper()
	snapshot, err := f.client.Get(t.Context(), v1.KindAllocation, name)
	if err != nil {
		t.Fatalf("get allocation %s: %v", name, err)
	}
	return snapshot.Object.(*v1.Allocation)
}

func (f *fixture) updateWorkloadMOTD(t *testing.T, motd string) {
	t.Helper()
	snapshot, err := f.client.Get(t.Context(), v1.KindWorkload, "survival")
	if err != nil {
		t.Fatalf("get workload: %v", err)
	}
	workload := snapshot.Object.(*v1.Workload)
	workload.Spec.Server.MOTD = motd
	if _, err := f.client.Update(t.Context(), workload, snapshot.Revision); err != nil {
		t.Fatalf("update workload: %v", err)
	}
}

func (f *fixture) updateWorkloadContent(t *testing.T, files []v1.ContentFile) {
	t.Helper()
	snapshot, err := f.client.Get(t.Context(), v1.KindWorkload, "survival")
	if err != nil {
		t.Fatalf("get workload: %v", err)
	}
	workload := snapshot.Object.(*v1.Workload)
	workload.Spec.Files = files
	if _, err := f.client.Update(t.Context(), workload, snapshot.Revision); err != nil {
		t.Fatalf("update workload content: %v", err)
	}
}

func (f *fixture) setWorkloadStrategy(t *testing.T, strategy *v1.RolloutStrategy) {
	t.Helper()
	snapshot, err := f.client.Get(t.Context(), v1.KindWorkload, "survival")
	if err != nil {
		t.Fatalf("get workload: %v", err)
	}
	workload := snapshot.Object.(*v1.Workload)
	workload.Spec.Strategy = strategy
	if _, err := f.client.Update(t.Context(), workload, snapshot.Revision); err != nil {
		t.Fatalf("set strategy: %v", err)
	}
}

func (f *fixture) reconcileWorkload(t *testing.T, reconciler *WorkloadReconciler) Result {
	t.Helper()
	result, err := reconciler.Reconcile(t.Context(), Request{Kind: v1.KindWorkload, Name: "survival"})
	if err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	return result
}

func (f *fixture) activeReady(t *testing.T) int {
	t.Helper()
	ready := 0
	for _, allocation := range f.allocations(t) {
		if allocation.Spec.Stop || allocation.Status.Phase == v1.AllocationPhaseSucceeded || allocation.Status.Phase == v1.AllocationPhaseFailed {
			continue
		}
		if allocation.Status.Phase == v1.AllocationPhaseRunning {
			ready++
		}
	}
	return ready
}

func (f *fixture) simulateAgent(t *testing.T) {
	t.Helper()
	for _, allocation := range f.allocations(t) {
		name := allocation.ObjectMeta.Name
		if allocation.Spec.Stop && allocation.Status.Phase != v1.AllocationPhaseSucceeded {
			f.setAllocationPhase(t, name, v1.AllocationPhaseSucceeded)
			continue
		}
		if !allocation.Spec.Stop && allocation.Spec.Server.MOTD == "rolled" && allocation.Status.Phase == v1.AllocationPhasePending {
			f.setAllocationPhase(t, name, v1.AllocationPhaseRunning)
		}
	}
}

func TestDefaultRolloutStopsOneAtATimeAndCompletes(t *testing.T) {
	f := newFixture(t)
	f.addNode(t, "node-a", 16000, nil)
	f.workload(t, 3, v1.ResourceRequirements{CPU: "1"})
	reconciler := f.workloadReconciler()
	f.reconcileWorkload(t, reconciler)
	f.markRunningReady(t, "survival-0", "survival-1", "survival-2")
	f.reconcileWorkload(t, reconciler)

	f.updateWorkloadMOTD(t, "rolled")
	f.reconcileWorkload(t, reconciler)
	if !f.allocationByName(t, "survival-0").Spec.Stop {
		t.Fatalf("first stale ordinal not stopped")
	}
	if f.allocationByName(t, "survival-1").Spec.Stop || f.allocationByName(t, "survival-2").Spec.Stop {
		t.Fatalf("default maxUnavailable=1 stopped more than one replica")
	}
	for step := range 30 {
		done := true
		for _, ordinal := range []string{"0", "1", "2"} {
			allocation := f.allocationByName(t, "survival-"+ordinal)
			if allocation.Spec.Server.MOTD != "rolled" || allocation.Spec.Stop || allocation.Status.Phase != v1.AllocationPhaseRunning {
				done = false
			}
		}
		if done {
			break
		}
		f.simulateAgent(t)
		f.reconcileWorkload(t, reconciler)
		if ready := f.activeReady(t); ready < 2 {
			t.Fatalf("step %d dropped available replicas to %d with maxUnavailable=1", step, ready)
		}
	}
	for _, ordinal := range []string{"0", "1", "2"} {
		allocation := f.allocationByName(t, "survival-"+ordinal)
		if allocation.Spec.Server.MOTD != "rolled" || allocation.Spec.Stop || allocation.Status.Phase != v1.AllocationPhaseRunning {
			t.Fatalf("rollout did not converge: %+v", allocation)
		}
	}
	status := f.workloadStatus(t)
	if status.Phase != v1.WorkloadPhaseRunning || status.ReadyReplicas != 3 {
		t.Errorf("final status = %+v", status)
	}
}

func TestMaxSurgeZeroUnavailableRollsWithoutDroppingCapacity(t *testing.T) {
	f := newFixture(t)
	f.addNode(t, "node-a", 16000, nil)
	zero, one := int32(0), int32(1)
	f.workload(t, 2, v1.ResourceRequirements{CPU: "1"})
	reconciler := f.workloadReconciler()
	f.reconcileWorkload(t, reconciler)
	f.markRunningReady(t, "survival-0", "survival-1")
	f.reconcileWorkload(t, reconciler)
	f.setWorkloadStrategy(t, &v1.RolloutStrategy{MaxUnavailable: &zero, MaxSurge: &one})

	f.updateWorkloadMOTD(t, "rolled")
	f.reconcileWorkload(t, reconciler)
	if f.allocationByName(t, "survival-0").Spec.Stop || f.allocationByName(t, "survival-1").Spec.Stop {
		t.Fatalf("stopped old allocations with maxUnavailable=0 before surge was ready")
	}
	surge := f.allocationByName(t, "survival-2")
	if surge.Spec.Server.MOTD != "rolled" || surge.Status.Phase != v1.AllocationPhasePending {
		t.Fatalf("surge allocation = %+v", surge)
	}
	if got := len(f.allocations(t)); got != 3 {
		t.Fatalf("allocations with surge = %d, want 3", got)
	}
	f.setAllocationPhase(t, "survival-2", v1.AllocationPhaseRunning)
	f.reconcileWorkload(t, reconciler)
	if !f.allocationByName(t, "survival-0").Spec.Stop || f.allocationByName(t, "survival-1").Spec.Stop {
		t.Fatalf("expected exactly one old allocation stopped once surge ready")
	}
	if ready := f.activeReady(t); ready < 2 {
		t.Fatalf("available replicas dropped to %d with maxUnavailable=0", ready)
	}

	for step := range 30 {
		done := false
		if len(f.allocations(t)) == 2 {
			if _, err := f.client.Get(t.Context(), v1.KindAllocation, "survival-2"); err != nil {
				done = true
			}
		}
		if done {
			break
		}
		f.simulateAgent(t)
		f.reconcileWorkload(t, reconciler)
		if ready := f.activeReady(t); ready < 2 {
			t.Fatalf("step %d dropped available replicas to %d with maxUnavailable=0", step, ready)
		}
		if _, err := f.client.Get(t.Context(), v1.KindAllocation, "survival-2"); err == nil {
			if surge := f.allocationByName(t, "survival-2"); surge.Spec.Stop {
				f.setAllocationPhase(t, "survival-2", v1.AllocationPhaseSucceeded)
			}
		}
	}
	allocations := f.allocations(t)
	if len(allocations) != 2 {
		t.Fatalf("after rollout have %d allocations, want surge removed: %v", len(allocations), allocationNames(allocations))
	}
	for _, allocation := range allocations {
		if allocation.Spec.Server.MOTD != "rolled" || allocation.Spec.Stop || allocation.Status.Phase != v1.AllocationPhaseRunning {
			t.Fatalf("final allocation = %+v", allocation)
		}
	}
}

func TestMinReadySecondsDelaysNextStop(t *testing.T) {
	f := newFixture(t)
	f.addNode(t, "node-a", 16000, nil)
	now := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	one := int32(1)
	f.workload(t, 2, v1.ResourceRequirements{CPU: "1"})
	reconciler := f.workloadReconciler()
	reconciler.Now = func() time.Time { return now }
	f.setWorkloadStrategy(t, &v1.RolloutStrategy{MaxUnavailable: &one, MinReadySeconds: 10})
	f.reconcileWorkload(t, reconciler)
	for _, name := range []string{"survival-0", "survival-1"} {
		f.setAllocationPhase(t, name, v1.AllocationPhaseRunning, v1.Condition{
			Type: v1.ConditionReady, Status: v1.ConditionTrue, LastTransitionTime: v1.NewTimestamp(now.Add(-time.Hour)),
		})
	}
	f.reconcileWorkload(t, reconciler)
	f.updateWorkloadMOTD(t, "minready")
	now = now.Add(time.Second)
	f.reconcileWorkload(t, reconciler)
	if !f.allocationByName(t, "survival-0").Spec.Stop {
		t.Fatalf("first old allocation not stopped")
	}
	f.setAllocationPhase(t, "survival-0", v1.AllocationPhaseSucceeded)
	f.reconcileWorkload(t, reconciler)
	f.setAllocationPhase(t, "survival-0", v1.AllocationPhaseRunning, v1.Condition{
		Type: v1.ConditionReady, Status: v1.ConditionTrue, LastTransitionTime: v1.NewTimestamp(now),
	})
	f.reconcileWorkload(t, reconciler)
	if f.allocationByName(t, "survival-1").Spec.Stop {
		t.Fatalf("old allocation stopped before replacement met minReadySeconds")
	}
	result := f.reconcileWorkload(t, reconciler)
	if result.RequeueAfter == 0 {
		t.Errorf("minReady rollout did not requeue")
	}
	now = now.Add(5 * time.Second)
	f.reconcileWorkload(t, reconciler)
	if f.allocationByName(t, "survival-1").Spec.Stop {
		t.Fatalf("old allocation stopped after only 5s of 10s minReady")
	}
	now = now.Add(5 * time.Second)
	f.reconcileWorkload(t, reconciler)
	if !f.allocationByName(t, "survival-1").Spec.Stop {
		t.Fatalf("old allocation not stopped after minReadySeconds elapsed")
	}
}

func TestFailedAllocationIsReplacedOnAnotherNode(t *testing.T) {
	f := newFixture(t)
	f.addNode(t, "node-a", 16000, nil)
	f.addNode(t, "node-b", 16000, nil)
	f.workload(t, 1, v1.ResourceRequirements{CPU: "1"})
	reconciler := f.workloadReconciler()
	reconciler.Events = events.NewRecorder(f.client, nil)
	f.reconcileWorkload(t, reconciler)
	first := f.allocationByName(t, "survival-0")
	f.setAllocationPhase(t, "survival-0", v1.AllocationPhaseFailed, v1.Condition{
		Type: v1.ConditionReady, Status: v1.ConditionFalse, Reason: "NodeLost", Message: "node node-a is not ready",
	})
	// Node-a not ready, as after a node loss.
	snapshot, err := f.client.Get(t.Context(), v1.KindNode, "node-a")
	if err != nil {
		t.Fatalf("get node: %v", err)
	}
	node := snapshot.Object.(*v1.Node)
	node.Status.Phase = v1.NodePhaseNotReady
	if _, err := f.client.UpdateStatus(t.Context(), node, snapshot.StatusRevision); err != nil {
		t.Fatalf("mark node not ready: %v", err)
	}
	f.reconcileWorkload(t, reconciler)
	replacement := f.allocationByName(t, "survival-0")
	if replacement.Spec.NodeName == "node-a" || replacement.Spec.NodeName != "node-b" {
		t.Fatalf("replacement node = %q (first %q), want node-b", replacement.Spec.NodeName, first.Spec.NodeName)
	}
	if replacement.Status.Phase != v1.AllocationPhasePending {
		t.Fatalf("replacement phase = %q, want Pending", replacement.Status.Phase)
	}
	eventSnapshots, err := f.client.List(t.Context(), v1.KindEvent, resource.ListOptions{})
	if err != nil {
		t.Fatalf("list events: %v", err)
	}
	foundFreshWorld := false
	for _, snapshot := range eventSnapshots {
		event, ok := snapshot.Object.(*v1.Event)
		if ok && event.Reason == "FreshWorld" && event.Type == v1.EventWarning && event.InvolvedObject.Name == "survival" {
			foundFreshWorld = true
		}
	}
	if !foundFreshWorld {
		t.Fatalf("replacement without a snapshot did not record a FreshWorld warning event")
	}
}

func TestRestoreAnnotationsFlowFromWorkloadToAllocation(t *testing.T) {
	f := newFixture(t)
	f.addNode(t, "node-a", 16000, nil)
	f.workload(t, 1, v1.ResourceRequirements{CPU: "1"})
	reconciler := f.workloadReconciler()
	f.reconcileWorkload(t, reconciler)
	f.markRunningReady(t, "survival-0")
	f.reconcileWorkload(t, reconciler)
	snapshot, err := f.client.Get(t.Context(), v1.KindWorkload, "survival")
	if err != nil {
		t.Fatalf("get workload: %v", err)
	}
	workload := snapshot.Object.(*v1.Workload)
	workload.ObjectMeta.Annotations = map[string]string{
		v1.AnnotationRestoreSnapshot: "survival-0-old",
		v1.AnnotationRestoreOrdinal:  "0",
	}
	if _, err := f.client.Update(t.Context(), workload, workload.ObjectMeta.ResourceVersion); err != nil {
		t.Fatalf("annotate workload: %v", err)
	}
	f.reconcileWorkload(t, reconciler)
	if allocation := f.allocationByName(t, "survival-0"); !allocation.Spec.Stop {
		t.Fatalf("restore request did not stop the replica")
	}
	f.setAllocationPhase(t, "survival-0", v1.AllocationPhaseSucceeded, v1.Condition{
		Type: v1.ConditionReady, Status: v1.ConditionFalse, Reason: "StopRequested", Message: "stopped",
	})
	f.reconcileWorkload(t, reconciler)
	replacement := f.allocationByName(t, "survival-0")
	if replacement.ObjectMeta.Annotations[v1.AnnotationRestoreSnapshot] != "survival-0-old" || replacement.ObjectMeta.Annotations[v1.AnnotationRestoreOrdinal] != "0" {
		t.Fatalf("replacement annotations = %v, want restore survival-0-old ordinal 0", replacement.ObjectMeta.Annotations)
	}
	snapshot, err = f.client.Get(t.Context(), v1.KindWorkload, "survival")
	if err != nil {
		t.Fatalf("reget workload: %v", err)
	}
	if got := snapshot.Object.(*v1.Workload).Annotations[v1.AnnotationRestoreSnapshot]; got != "" {
		t.Fatalf("workload restore annotation not cleared: %q", got)
	}
	f.markRunningReady(t, "survival-0")
	f.reconcileWorkload(t, reconciler)
	if got := f.allocationByName(t, "survival-0").Annotations[v1.AnnotationRestoreSnapshot]; got != "" {
		t.Fatalf("running allocation restore annotation not cleared: %q", got)
	}
}

func TestContentChangeRollsReplica(t *testing.T) {
	f := newFixture(t)
	f.addNode(t, "node-a", 8000, nil)
	f.workload(t, 1, v1.ResourceRequirements{CPU: "1"})
	reconciler := f.workloadReconciler()
	f.reconcileWorkload(t, reconciler)
	f.markRunningReady(t, "survival-0")
	f.reconcileWorkload(t, reconciler)
	first := f.allocationByName(t, "survival-0")
	f.updateWorkloadContent(t, []v1.ContentFile{{Path: "server.properties", Text: "motd=content\\n"}})

	f.reconcileWorkload(t, reconciler)
	if !f.allocationByName(t, "survival-0").Spec.Stop {
		t.Fatalf("old allocation not stopped after content change")
	}
	f.setAllocationPhase(t, "survival-0", v1.AllocationPhaseSucceeded)
	f.reconcileWorkload(t, reconciler)
	replacement := f.allocationByName(t, "survival-0")
	if replacement.ObjectMeta.UID == first.ObjectMeta.UID {
		t.Fatalf("allocation was not replaced after content change")
	}
	if replacement.Spec.WorkloadGeneration != 2 {
		t.Fatalf("replacement generation = %d, want 2", replacement.Spec.WorkloadGeneration)
	}
	if len(replacement.Spec.Files) != 1 || replacement.Spec.Files[0].Text != "motd=content\\n" {
		t.Fatalf("replacement files = %+v", replacement.Spec.Files)
	}
	f.markRunningReady(t, "survival-0")
	f.reconcileWorkload(t, reconciler)
	status := f.workloadStatus(t)
	if status.Phase != v1.WorkloadPhaseRunning || status.ReadyReplicas != 1 {
		t.Fatalf("workload status = %+v", status)
	}
}

func TestContentRequirementWaitsForProviderAndRollsOutResolvedFile(t *testing.T) {
	f := newFixture(t)
	f.addNode(t, "node-a", 8000, nil)
	workload := f.workload(t, 1, v1.ResourceRequirements{CPU: "1"})
	snapshot, err := f.client.Get(t.Context(), v1.KindWorkload, "survival")
	if err != nil {
		t.Fatal(err)
	}
	current := snapshot.Object.(*v1.Workload)
	current.Spec.Content = []v1.ContentRequirement{{Provider: "content.modrinth", Kind: v1.ContentKindPlugin, Name: "huskhomes", Version: "4.11.2"}}
	if _, err := f.client.Update(t.Context(), current, snapshot.Revision); err != nil {
		t.Fatalf("update workload content: %v", err)
	}
	reconciler := f.workloadReconciler()
	result, err := reconciler.Reconcile(t.Context(), Request{Kind: v1.KindWorkload, Name: "survival"})
	if err != nil {
		t.Fatalf("reconcile unresolved: %v", err)
	}
	if len(f.allocations(t)) != 0 || result.RequeueAfter == 0 {
		t.Fatalf("unresolved content scheduled allocations=%+v result=%+v", f.allocations(t), result)
	}
	snapshot, err = f.client.Get(t.Context(), v1.KindWorkload, "survival")
	if err != nil {
		t.Fatal(err)
	}
	current = snapshot.Object.(*v1.Workload)
	generation := current.ObjectMeta.Generation
	annotation, _ := json.Marshal([]v1.ResolvedContentEntry{{
		Kind: v1.ContentKindPlugin, Name: "huskhomes", Version: "4.11.2",
		Path: "plugins/HuskHomes.jar", URL: "https://cdn.modrinth.com/data/x/HuskHomes.jar",
		SHA512: strings.Repeat("a", 128),
	}})
	current.ObjectMeta.Annotations = map[string]string{v1.ContentAnnotationKey("content.modrinth"): string(annotation)}
	if _, err := f.client.Update(t.Context(), current, snapshot.Revision); err != nil {
		t.Fatalf("patch resolved annotation: %v", err)
	}
	f.reconcileWorkload(t, reconciler)
	allocations := f.allocations(t)
	if len(allocations) != 1 || len(allocations[0].Spec.Files) != 1 || allocations[0].Spec.Files[0].Path != "plugins/HuskHomes.jar" {
		t.Fatalf("resolved allocations = %+v", allocations)
	}
	snapshot, err = f.client.Get(t.Context(), v1.KindWorkload, "survival")
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.Object.(*v1.Workload).ObjectMeta.Generation != generation {
		t.Fatalf("annotation update changed workload generation %d -> %d", generation, snapshot.Object.(*v1.Workload).ObjectMeta.Generation)
	}
	_ = workload
}
