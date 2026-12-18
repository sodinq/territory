package controller

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/sodinq/territory/api/v1alpha1"
	"github.com/sodinq/territory/internal/events"
	"github.com/sodinq/territory/internal/resource"
	"github.com/sodinq/territory/internal/scheduler"
	"github.com/sodinq/territory/internal/storage"
)

// WorkloadReconciler makes a workload's allocation set match its replica count
// and rolls the allocations' state up into WorkloadStatus.
type WorkloadReconciler struct {
	Resources *resource.Client
	Scheduler *scheduler.Scheduler
	// Events, when set, records Scheduled and Unschedulable.
	Events *events.Recorder
}

func NewWorkloadReconciler(client *resource.Client, sched *scheduler.Scheduler) *WorkloadReconciler {
	return &WorkloadReconciler{Resources: client, Scheduler: sched}
}

func (w *WorkloadReconciler) Name() string { return "workload" }

func (w *WorkloadReconciler) Watches() []Watch {
	return []Watch{
		{Kind: v1alpha1.KindWorkload, Section: storage.SectionObject},
		{
			// A node becoming Ready, or going away, changes what fits.
			Kind:    v1alpha1.KindNode,
			Section: storage.SectionStatus,
			MapEvents: func(ctx context.Context, _ resource.Event) []Request {
				return w.allWorkloads(ctx)
			},
		},
		{
			Kind:    v1alpha1.KindAllocation,
			Section: storage.SectionStatus,
			MapEvents: func(_ context.Context, ev resource.Event) []Request {
				allocation, ok := objectOf(ev).(*v1alpha1.Allocation)
				if !ok {
					return nil
				}
				return []Request{{Kind: v1alpha1.KindWorkload, Name: allocation.Spec.WorkloadName}}
			},
		},
	}
}

// allWorkloads fans a node event out to every workload, because any of them
// may now have replicas that fit.
func (w *WorkloadReconciler) allWorkloads(ctx context.Context) []Request {
	snapshots, err := w.Resources.List(ctx, v1alpha1.KindWorkload, resource.ListOptions{})
	if err != nil {
		return nil
	}
	requests := make([]Request, 0, len(snapshots))
	for _, snapshot := range snapshots {
		requests = append(requests, Request{Kind: v1alpha1.KindWorkload, Name: snapshot.Name()})
	}
	return requests
}

func (w *WorkloadReconciler) Reconcile(ctx context.Context, req Request) (Result, error) {
	snapshot, err := w.Resources.Get(ctx, v1alpha1.KindWorkload, req.Name)
	if errors.Is(err, storage.ErrNotFound) {
		return Result{}, nil
	}
	if err != nil {
		return Result{}, err
	}
	workload := snapshot.Object.(*v1alpha1.Workload)

	allocations, err := w.allocations(ctx, workload.GetObjectMeta().Name)
	if err != nil {
		return Result{}, err
	}

	if workload.GetObjectMeta().DeletionRequested() {
		return w.finalize(ctx, workload, allocations)
	}

	if !workload.GetObjectMeta().HasFinalizer(resource.FinalizerWorkloadOrphans) {
		meta := workload.GetObjectMeta()
		meta.AddFinalizer(resource.FinalizerWorkloadOrphans)
		snapshot, err = w.Resources.Update(ctx, workload, snapshot.Revision)
		if err != nil {
			return Result{}, err
		}
		workload = snapshot.Object.(*v1alpha1.Workload)
	}

	kept, rejected, err := w.prune(ctx, workload, allocations)
	if err != nil {
		return Result{}, err
	}

	decisions, rejectedNodes, candidates, err := w.plan(ctx, workload, kept)
	if err != nil {
		return Result{}, err
	}
	created, err := w.Scheduler.Bind(ctx, workload, decisions)
	if err != nil {
		// An ordinal appeared underneath us: the batch rolled back, and a
		// re-run plans around the existing allocation.
		if errors.Is(err, storage.ErrAlreadyExists) {
			return Result{Requeue: true}, nil
		}
		return Result{}, err
	}
	for _, allocation := range created {
		// The creator owns the first status write; from here the agent does.
		allocation.Status.Phase = v1alpha1.AllocationPhasePending
		if _, err := w.Resources.UpdateStatus(ctx, allocation, 0); err != nil {
			return Result{}, err
		}
		kept = append(kept, allocation)
	}
	rejected = append(rejected, rejectedNodes...)

	status := EvaluateWorkload(workload, kept, rejected, candidates)
	if !statusEqual(workload.Status, status) {
		w.recordStatusEvents(ctx, workload, status, created, rejected, candidates)
		workload.Status = status
		if _, err := w.Resources.UpdateStatus(ctx, workload, snapshot.StatusRevision); err != nil {
			return Result{}, err
		}
	}
	return Result{RequeueAfter: requeueWorkload(workload, status)}, nil
}

// recordStatusEvents writes one event per status transition: one per
// schedule, one per becoming unschedulable, not one per reconcile.
func (w *WorkloadReconciler) recordStatusEvents(ctx context.Context, workload *v1alpha1.Workload, status v1alpha1.WorkloadStatus, created []*v1alpha1.Allocation, rejected []scheduler.Rejection, candidates int) {
	if w.Events == nil {
		return
	}
	if len(created) > 0 {
		w.Events.Normal(ctx, "workload-controller", workload, "Scheduled",
			fmt.Sprintf("bound %d replica(s) as %s", len(created), strings.Join(allocationNames(created), ", ")))
	}
	if condition, ok := v1alpha1.GetCondition(status.Conditions, v1alpha1.ConditionScheduled); ok && condition.Status == v1alpha1.ConditionFalse {
		w.Events.Warning(ctx, "workload-controller", workload, "Unschedulable", describeRejections(rejected, candidates))
	}
}

func allocationNames(allocations []*v1alpha1.Allocation) []string {
	names := make([]string, 0, len(allocations))
	for _, allocation := range allocations {
		names = append(names, allocation.GetObjectMeta().Name)
	}
	return names
}

// finalize deletes the workload's allocations before releasing the finalizer.
func (w *WorkloadReconciler) finalize(ctx context.Context, workload *v1alpha1.Workload, allocations []*v1alpha1.Allocation) (Result, error) {
	for _, allocation := range allocations {
		if err := w.Resources.Delete(ctx, v1alpha1.KindAllocation, allocation.GetObjectMeta().Name, 0); err != nil && !errors.Is(err, storage.ErrNotFound) {
			return Result{}, err
		}
	}
	meta := workload.GetObjectMeta()
	if !meta.HasFinalizer(resource.FinalizerWorkloadOrphans) {
		return Result{}, nil
	}
	meta.RemoveFinalizer(resource.FinalizerWorkloadOrphans)
	if _, err := w.Resources.Update(ctx, workload, meta.ResourceVersion); err != nil && !errors.Is(err, storage.ErrNotFound) {
		return Result{}, err
	}
	return Result{}, nil
}

// prune deletes allocations whose ordinal is out of range or whose workload
// generation is stale, returning the ones that still stand.
func (w *WorkloadReconciler) prune(ctx context.Context, workload *v1alpha1.Workload, allocations []*v1alpha1.Allocation) ([]*v1alpha1.Allocation, []scheduler.Rejection, error) {
	replicas := workload.Spec.Replicas
	kept := make([]*v1alpha1.Allocation, 0, len(allocations))
	for _, allocation := range allocations {
		stale := allocation.Spec.WorkloadGeneration != workload.GetObjectMeta().Generation
		outOfRange := allocation.Spec.Ordinal >= replicas
		if !stale && !outOfRange {
			kept = append(kept, allocation)
			continue
		}
		if allocation.Status.Phase.Terminal() {
			// Already finished; deletion is all that is left.
		} else if !allocation.Spec.Stop {
			allocation.Spec.Stop = true
			if _, err := w.Resources.Update(ctx, allocation, allocation.GetObjectMeta().ResourceVersion); err != nil {
				return nil, nil, err
			}
			continue
		}
		if err := w.Resources.Delete(ctx, v1alpha1.KindAllocation, allocation.GetObjectMeta().Name, 0); err != nil && !errors.Is(err, storage.ErrNotFound) {
			return nil, nil, err
		}
	}
	return kept, nil, nil
}

// plan schedules the replicas that have no allocation yet.
func (w *WorkloadReconciler) plan(ctx context.Context, workload *v1alpha1.Workload, existing []*v1alpha1.Allocation) ([]scheduler.Decision, []scheduler.Rejection, int, error) {
	frame, err := w.frame(ctx, workload, existing)
	if err != nil {
		return nil, nil, 0, err
	}
	result, err := w.Scheduler.Plan(frame)
	if err != nil {
		return nil, nil, 0, err
	}
	return result.Decisions, result.Rejected, result.Candidates, nil
}

// frame collects the Ready-able nodes and their bound allocations.
func (w *WorkloadReconciler) frame(ctx context.Context, workload *v1alpha1.Workload, existing []*v1alpha1.Allocation) (*scheduler.Frame, error) {
	nodeSnapshots, err := w.Resources.List(ctx, v1alpha1.KindNode, resource.ListOptions{})
	if err != nil {
		return nil, err
	}
	allocationSnapshots, err := w.Resources.List(ctx, v1alpha1.KindAllocation, resource.ListOptions{})
	if err != nil {
		return nil, err
	}
	byNode := make(map[string][]*v1alpha1.Allocation, len(nodeSnapshots))
	for _, snapshot := range allocationSnapshots {
		allocation := snapshot.Object.(*v1alpha1.Allocation)
		if allocation.Status.Phase.Terminal() {
			continue
		}
		byNode[allocation.Spec.NodeName] = append(byNode[allocation.Spec.NodeName], allocation)
	}
	nodes := make([]scheduler.NodeInfo, 0, len(nodeSnapshots))
	for _, snapshot := range nodeSnapshots {
		node := snapshot.Object.(*v1alpha1.Node)
		nodes = append(nodes, scheduler.NodeInfo{Node: node, Allocations: byNode[node.GetObjectMeta().Name]})
	}
	return &scheduler.Frame{Workload: workload, Nodes: nodes, ExistingAllocations: existing}, nil
}

// allocations lists the allocations owned by a workload, by ordinal.
func (w *WorkloadReconciler) allocations(ctx context.Context, name string) ([]*v1alpha1.Allocation, error) {
	snapshots, err := w.Resources.List(ctx, v1alpha1.KindAllocation, resource.ListOptions{
		LabelSelector: &v1alpha1.LabelSelector{MatchLabels: map[string]string{"io.github.sodinq.territory/workload": name}},
	})
	if err != nil {
		return nil, err
	}
	out := make([]*v1alpha1.Allocation, 0, len(snapshots))
	for _, snapshot := range snapshots {
		allocation := snapshot.Object.(*v1alpha1.Allocation)
		if allocation.Spec.WorkloadName != name {
			continue
		}
		out = append(out, allocation)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Spec.Ordinal < out[j].Spec.Ordinal })
	return out, nil
}

// EvaluateWorkload derives workload status from its allocations. A workload
// whose replicas could not be placed says which filter rejected every node.
func EvaluateWorkload(workload *v1alpha1.Workload, allocations []*v1alpha1.Allocation, rejected []scheduler.Rejection, candidates int) v1alpha1.WorkloadStatus {
	status := v1alpha1.WorkloadStatus{
		ObservedGeneration: workload.GetObjectMeta().Generation,
		Replicas:           workload.Spec.Replicas,
		Allocations:        make([]string, 0, len(allocations)),
		Conditions:         append([]v1alpha1.Condition(nil), workload.Status.Conditions...),
	}
	ready, failed := 0, 0
	for _, allocation := range allocations {
		status.Allocations = append(status.Allocations, allocation.GetObjectMeta().Name)
		switch allocation.Status.Phase {
		case v1alpha1.AllocationPhaseRunning:
			ready++
		case v1alpha1.AllocationPhaseFailed:
			failed++
		}
	}
	sort.Strings(status.Allocations)
	status.ReadyReplicas = int32(ready)

	scheduled := int32(len(allocations)) >= workload.Spec.Replicas
	scheduledReason, scheduledMessage := "AllReplicasPlaced", ""
	if !scheduled {
		scheduledReason = "Unschedulable"
		scheduledMessage = describeRejections(rejected, candidates)
	}
	status.Conditions = v1alpha1.SetCondition(status.Conditions, v1alpha1.Condition{
		Type:    v1alpha1.ConditionScheduled,
		Status:  conditionStatus(scheduled),
		Reason:  scheduledReason,
		Message: scheduledMessage,
	})

	switch {
	case workload.Spec.Replicas == 0:
		status.Phase = v1alpha1.WorkloadPhaseStopped
	case int32(len(allocations)) < workload.Spec.Replicas:
		status.Phase = v1alpha1.WorkloadPhasePending
	case failed > 0:
		status.Phase = v1alpha1.WorkloadPhaseDegraded
	case status.ReadyReplicas == workload.Spec.Replicas:
		status.Phase = v1alpha1.WorkloadPhaseRunning
	default:
		status.Phase = v1alpha1.WorkloadPhaseScheduling
	}
	status.Conditions = v1alpha1.SetCondition(status.Conditions, v1alpha1.Condition{
		Type:    v1alpha1.ConditionReady,
		Status:  conditionStatus(status.Phase == v1alpha1.WorkloadPhaseRunning),
		Reason:  string(status.Phase),
		Message: fmt.Sprintf("%d/%d replicas ready", status.ReadyReplicas, workload.Spec.Replicas),
	})
	return status
}

// describeRejections names the filters that ruled nodes out, deterministically.
func describeRejections(rejected []scheduler.Rejection, candidates int) string {
	if len(rejected) == 0 {
		if candidates == 0 {
			return "no nodes are registered"
		}
		return "replicas fit; waiting for them to start"
	}
	sorted := append([]scheduler.Rejection(nil), rejected...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Node < sorted[j].Node })
	parts := make([]string, 0, len(sorted))
	for _, rejection := range sorted {
		parts = append(parts, fmt.Sprintf("%s rejected by %v", rejection.Node, rejection.Filters))
	}
	return "no node fits: " + strings.Join(parts, "; ")
}

func conditionStatus(ok bool) v1alpha1.ConditionStatus {
	if ok {
		return v1alpha1.ConditionTrue
	}
	return v1alpha1.ConditionFalse
}

// statusEqual compares the fields the controller owns.
func statusEqual(left, right v1alpha1.WorkloadStatus) bool {
	if left.Phase != right.Phase ||
		left.ObservedGeneration != right.ObservedGeneration ||
		left.Replicas != right.Replicas ||
		left.ReadyReplicas != right.ReadyReplicas ||
		len(left.Allocations) != len(right.Allocations) {
		return false
	}
	for i := range left.Allocations {
		if left.Allocations[i] != right.Allocations[i] {
			return false
		}
	}
	return conditionsEqual(left.Conditions, right.Conditions)
}

// requeueWorkload returns how long to wait before the next check: bound
// replicas need no polling, unbound ones retry on node events and a timer.
func requeueWorkload(workload *v1alpha1.Workload, status v1alpha1.WorkloadStatus) time.Duration {
	if status.Phase == v1alpha1.WorkloadPhaseRunning || workload.Spec.Replicas == 0 {
		return 0
	}
	return 30 * time.Second
}

// AllocationReconciler marks allocations lost with their node and finishes
// allocations the control plane asked to stop.
//
// The agent owns Allocation.status while its node is alive. When the node is
// gone nobody is left to report, so the control plane writes the final Failed
// state itself.
type AllocationReconciler struct {
	Resources *resource.Client
	// Events, when set, records NodeLost and Stopped.
	Events *events.Recorder
}

func NewAllocationReconciler(client *resource.Client) *AllocationReconciler {
	return &AllocationReconciler{Resources: client}
}

func (a *AllocationReconciler) Name() string { return "allocation" }

func (a *AllocationReconciler) Watches() []Watch {
	return []Watch{
		{Kind: v1alpha1.KindAllocation, Section: storage.SectionObject},
		{
			Kind:    v1alpha1.KindNode,
			Section: storage.SectionStatus,
			MapEvents: func(_ context.Context, ev resource.Event) []Request {
				node, ok := objectOf(ev).(*v1alpha1.Node)
				if !ok {
					return nil
				}
				return []Request{{Kind: v1alpha1.KindNode, Name: node.GetObjectMeta().Name}}
			},
		},
	}
}

func (a *AllocationReconciler) Reconcile(ctx context.Context, req Request) (Result, error) {
	if req.Kind == v1alpha1.KindNode {
		return a.reconcileNode(ctx, req.Name)
	}
	snapshot, err := a.Resources.Get(ctx, v1alpha1.KindAllocation, req.Name)
	if errors.Is(err, storage.ErrNotFound) {
		return Result{}, nil
	}
	if err != nil {
		return Result{}, err
	}
	return a.reconcileAllocation(ctx, snapshot)
}

// reconcileNode re-reconciles every allocation bound to the node.
func (a *AllocationReconciler) reconcileNode(ctx context.Context, nodeName string) (Result, error) {
	snapshots, err := a.Resources.List(ctx, v1alpha1.KindAllocation, resource.ListOptions{
		LabelSelector: &v1alpha1.LabelSelector{MatchLabels: map[string]string{"io.github.sodinq.territory/node": nodeName}},
	})
	if err != nil {
		return Result{}, err
	}
	for _, snapshot := range snapshots {
		allocation := snapshot.Object.(*v1alpha1.Allocation)
		allocationSnapshot, err := a.Resources.Get(ctx, v1alpha1.KindAllocation, allocation.GetObjectMeta().Name)
		if errors.Is(err, storage.ErrNotFound) {
			continue
		}
		if err != nil {
			return Result{}, err
		}
		if _, err := a.reconcileAllocation(ctx, allocationSnapshot); err != nil {
			return Result{}, err
		}
	}
	return Result{}, nil
}

func (a *AllocationReconciler) reconcileAllocation(ctx context.Context, snapshot *resource.Snapshot) (Result, error) {
	allocation := snapshot.Object.(*v1alpha1.Allocation)
	if allocation.Status.Phase.Terminal() {
		return Result{}, nil
	}

	node, err := a.Resources.Get(ctx, v1alpha1.KindNode, allocation.Spec.NodeName)
	nodeReady := err == nil && node.Object.(*v1alpha1.Node).Status.Phase == v1alpha1.NodePhaseReady
	if err != nil && !errors.Is(err, storage.ErrNotFound) {
		return Result{}, err
	}

	switch {
	case allocation.Spec.Stop && !nodeReady:
		// Nothing on the node can acknowledge the stop.
		return a.finish(ctx, snapshot, v1alpha1.AllocationPhaseSucceeded, "StopRequested", "stopped before the node went away")
	case !nodeReady:
		return a.finish(ctx, snapshot, v1alpha1.AllocationPhaseFailed, "NodeLost",
			fmt.Sprintf("node %s is %s", allocation.Spec.NodeName, nodePhase(err)))
	}
	return Result{}, nil
}

func (a *AllocationReconciler) finish(ctx context.Context, snapshot *resource.Snapshot, phase v1alpha1.AllocationPhase, reason, message string) (Result, error) {
	allocation := snapshot.Object.(*v1alpha1.Allocation)
	if a.Events != nil {
		if phase == v1alpha1.AllocationPhaseFailed {
			a.Events.Warning(ctx, "allocation-controller", allocation, reason, message)
		} else {
			a.Events.Normal(ctx, "allocation-controller", allocation, reason, message)
		}
	}
	allocation.Status.Phase = phase
	allocation.Status.AgentMessage = message
	allocation.Status.Conditions = v1alpha1.SetCondition(allocation.Status.Conditions, v1alpha1.Condition{
		Type:    v1alpha1.ConditionReady,
		Status:  v1alpha1.ConditionFalse,
		Reason:  reason,
		Message: message,
	})
	if _, err := a.Resources.UpdateStatus(ctx, allocation, snapshot.StatusRevision); err != nil && !errors.Is(err, storage.ErrNotFound) {
		return Result{}, err
	}
	return Result{}, nil
}

// nodePhase renders why the node is unusable.
func nodePhase(err error) string {
	if errors.Is(err, storage.ErrNotFound) {
		return "gone"
	}
	return "not ready"
}

// objectOf picks the object an event carries.
func objectOf(ev resource.Event) v1alpha1.Object {
	if ev.Snapshot != nil {
		return ev.Snapshot.Object
	}
	return ev.Prev
}
