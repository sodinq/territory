package controller

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/sodinq/territory/api/v1"
	"github.com/sodinq/territory/internal/events"
	"github.com/sodinq/territory/internal/resource"
	"github.com/sodinq/territory/internal/scheduler"
	"github.com/sodinq/territory/internal/storage"
)

type WorkloadReconciler struct {
	Resources *resource.Client
	Scheduler *scheduler.Scheduler
	Events    *events.Recorder
	Now       func() time.Time
}

func NewWorkloadReconciler(client *resource.Client, sched *scheduler.Scheduler) *WorkloadReconciler {
	return &WorkloadReconciler{Resources: client, Scheduler: sched, Now: time.Now}
}

func (w *WorkloadReconciler) Name() string { return "workload" }

func (w *WorkloadReconciler) Watches() []Watch {
	return []Watch{
		{Kind: v1.KindWorkload, Section: storage.SectionObject},
		{
			Kind:    v1.KindNode,
			Section: storage.SectionStatus,
			MapEvents: func(ctx context.Context, _ resource.Event) []Request {
				return w.allWorkloads(ctx)
			},
		},
		{
			Kind:    v1.KindAllocation,
			Section: storage.SectionStatus,
			MapEvents: func(_ context.Context, ev resource.Event) []Request {
				allocation, ok := objectOf(ev).(*v1.Allocation)
				if !ok {
					return nil
				}
				name := allocation.Spec.WorkloadName
				if name == "" {
					name = allocation.ObjectMeta.Labels["io.github.sodinq.territory/workload"]
				}
				if name == "" {
					return nil
				}
				return []Request{{Kind: v1.KindWorkload, Name: name}}
			},
		},
	}
}

func (w *WorkloadReconciler) allWorkloads(ctx context.Context) []Request {
	snapshots, err := w.Resources.List(ctx, v1.KindWorkload, resource.ListOptions{})
	if err != nil {
		return nil
	}
	requests := make([]Request, 0, len(snapshots))
	for _, snapshot := range snapshots {
		requests = append(requests, Request{Kind: v1.KindWorkload, Name: snapshot.Name()})
	}
	return requests
}

func (w *WorkloadReconciler) Reconcile(ctx context.Context, req Request) (Result, error) {
	snapshot, err := w.Resources.Get(ctx, v1.KindWorkload, req.Name)
	if errors.Is(err, storage.ErrNotFound) {
		return Result{}, nil
	}
	if err != nil {
		return Result{}, err
	}
	workload := snapshot.Object.(*v1.Workload)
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
		workload = snapshot.Object.(*v1.Workload)
	}
	if _, missing, err := v1.WorkloadFiles(workload); err != nil {
		return Result{}, err
	} else if len(missing) > 0 {
		parts := make([]string, 0, len(missing))
		for _, requirement := range missing {
			parts = append(parts, fmt.Sprintf("%s %s %s@%s", requirement.Provider, requirement.Kind, requirement.Name, requirement.Version))
		}
		message := "waiting for content provider: " + strings.Join(parts, ", ")
		if w.Events != nil {
			w.Events.Warning(ctx, "workload-controller", workload, "ContentPending", message)
		}
		return Result{RequeueAfter: time.Second}, nil
	}
	now := time.Now()
	if w.Now != nil {
		now = w.Now()
	}
	remaining, created, rejected, candidates, pending, err := w.rollout(ctx, workload, allocations, now)
	if err != nil {
		return Result{}, err
	}
	status := EvaluateWorkload(workload, remaining, rejected, candidates)
	if !statusEqual(workload.Status, status) {
		w.recordStatusEvents(ctx, workload, status, created, rejected, candidates)
		workload.Status = status
		if _, err := w.Resources.UpdateStatus(ctx, workload, snapshot.StatusRevision); err != nil {
			return Result{}, err
		}
	}
	requeue := requeueWorkload(workload, status)
	if pending && (requeue == 0 || requeue > time.Second) {
		requeue = time.Second
	}
	return Result{RequeueAfter: requeue}, nil
}

func (w *WorkloadReconciler) rollout(ctx context.Context, workload *v1.Workload, allocations []*v1.Allocation, now time.Time) (remaining, created []*v1.Allocation, rejected []scheduler.Rejection, candidates int, pending bool, err error) {
	replicas := workload.Spec.Replicas
	hadAllocations := len(allocations) > 0
	maxUnavailable, maxSurge, minReady := workload.RolloutSettings()
	byName := make(map[string]*v1.Allocation, len(allocations))
	for _, allocation := range allocations {
		byName[allocation.ObjectMeta.Name] = allocation
	}
	sorted := func() []*v1.Allocation {
		out := make([]*v1.Allocation, 0, len(byName))
		for _, allocation := range byName {
			out = append(out, allocation)
		}
		sort.Slice(out, func(i, j int) bool {
			if out[i].Spec.Ordinal != out[j].Spec.Ordinal {
				return out[i].Spec.Ordinal < out[j].Spec.Ordinal
			}
			return out[i].ObjectMeta.Name < out[j].ObjectMeta.Name
		})
		return out
	}
	stop := func(allocation *v1.Allocation) error {
		if allocation.Spec.Stop {
			return nil
		}
		allocation.Spec.Stop = true
		updated, err := w.Resources.Update(ctx, allocation, allocation.ObjectMeta.ResourceVersion)
		if errors.Is(err, storage.ErrNotFound) {
			delete(byName, allocation.ObjectMeta.Name)
			return nil
		}
		if err != nil {
			return err
		}
		if object, ok := updated.Object.(*v1.Allocation); ok {
			allocation.ObjectMeta.ResourceVersion = object.ObjectMeta.ResourceVersion
		}
		return nil
	}
	remove := func(allocation *v1.Allocation) error {
		if err := w.Resources.Delete(ctx, v1.KindAllocation, allocation.ObjectMeta.Name, 0); err != nil && !errors.Is(err, storage.ErrNotFound) {
			return err
		}
		delete(byName, allocation.ObjectMeta.Name)
		return nil
	}
	addCreated := func(list []*v1.Allocation) error {
		for _, allocation := range list {
			allocation.Status.Phase = v1.AllocationPhasePending
			if _, err := w.Resources.UpdateStatus(ctx, allocation, 0); err != nil {
				return err
			}
			byName[allocation.ObjectMeta.Name] = allocation
			created = append(created, allocation)
			pending = true
		}
		return nil
	}
	for _, allocation := range sorted() {
		if allocation.Spec.Ordinal >= replicas || !allocationMatchesWorkload(allocation, workload) || allocation.Status.Phase != v1.AllocationPhaseFailed || allocation.Spec.Stop {
			continue
		}
		condition, ok := v1.GetCondition(allocation.Status.Conditions, v1.ConditionReady)
		if !ok || condition.Reason != "NodeLost" {
			continue
		}
		if err := remove(allocation); err != nil {
			return nil, nil, nil, 0, false, err
		}
		pending = true
	}
	for _, allocation := range sorted() {
		if allocation.ObjectMeta.Annotations[v1.AnnotationRestoreSnapshot] == "" || allocation.Status.Phase != v1.AllocationPhaseRunning {
			continue
		}
		delete(allocation.ObjectMeta.Annotations, v1.AnnotationRestoreSnapshot)
		delete(allocation.ObjectMeta.Annotations, v1.AnnotationRestoreOrdinal)
		updated, updateErr := w.Resources.Update(ctx, allocation, allocation.ObjectMeta.ResourceVersion)
		if updateErr != nil && !errors.Is(updateErr, storage.ErrNotFound) {
			return nil, nil, nil, 0, false, updateErr
		}
		if updated != nil {
			if object, ok := updated.Object.(*v1.Allocation); ok {
				allocation.ObjectMeta.ResourceVersion = object.ObjectMeta.ResourceVersion
			}
		}
	}
	restoreName := workload.ObjectMeta.Annotations[v1.AnnotationRestoreSnapshot]
	var restoreOrdinal int32 = -1
	if restoreName != "" {
		parsed, parseErr := strconv.ParseInt(workload.ObjectMeta.Annotations[v1.AnnotationRestoreOrdinal], 10, 32)
		if parseErr != nil || parsed < 0 || parsed >= int64(replicas) {
			return nil, nil, nil, 0, false, fmt.Errorf("workload restore annotation has invalid ordinal")
		}
		restoreOrdinal = int32(parsed)
	}
	clearRestore := func() error {
		if restoreName == "" {
			return nil
		}
		delete(workload.ObjectMeta.Annotations, v1.AnnotationRestoreSnapshot)
		delete(workload.ObjectMeta.Annotations, v1.AnnotationRestoreOrdinal)
		updated, updateErr := w.Resources.Update(ctx, workload, workload.ObjectMeta.ResourceVersion)
		if updateErr != nil && !errors.Is(updateErr, storage.ErrNotFound) {
			return updateErr
		}
		if updated != nil {
			if object, ok := updated.Object.(*v1.Workload); ok {
				workload.ObjectMeta.ResourceVersion = object.ObjectMeta.ResourceVersion
			}
		}
		restoreName = ""
		return nil
	}
	if restoreName != "" {
		if existing, ok := byName[fmt.Sprintf("%s-%d", workload.ObjectMeta.Name, restoreOrdinal)]; ok && existing.ObjectMeta.Annotations[v1.AnnotationRestoreSnapshot] == restoreName {
			if err := clearRestore(); err != nil {
				return nil, nil, nil, 0, false, err
			}
		} else if existing != nil && !existing.Spec.Stop {
			if err := stop(existing); err != nil {
				return nil, nil, nil, 0, false, err
			}
			pending = true
		} else if existing != nil && !existing.Status.Phase.Terminal() {
			pending = true
		}
	}
	for _, allocation := range sorted() {
		if allocation.Spec.Ordinal >= replicas || !allocationMatchesWorkload(allocation, workload) || !allocation.Spec.Stop || !allocation.Status.Phase.Terminal() {
			continue
		}
		if err := remove(allocation); err != nil {
			return nil, nil, nil, 0, false, err
		}
		pending = true
	}
	hasOldInRange := func() bool {
		for _, allocation := range byName {
			if allocation.Spec.Ordinal < replicas && !allocationMatchesWorkload(allocation, workload) {
				return true
			}
		}
		return false
	}
	for _, allocation := range sorted() {
		if allocation.Spec.Ordinal < replicas {
			continue
		}
		if allocationMatchesWorkload(allocation, workload) && hasOldInRange() {
			continue
		}
		if allocation.Spec.Stop {
			if allocation.Status.Phase.Terminal() {
				if err := remove(allocation); err != nil {
					return nil, nil, nil, 0, false, err
				}
			} else {
				pending = true
			}
			continue
		}
		if err := stop(allocation); err != nil {
			return nil, nil, nil, 0, false, err
		}
		pending = true
	}
	for _, allocation := range sorted() {
		if allocation.Spec.Ordinal >= replicas || allocationMatchesWorkload(allocation, workload) || !allocation.Spec.Stop {
			continue
		}
		if allocation.Status.Phase.Terminal() {
			if err := remove(allocation); err != nil {
				return nil, nil, nil, 0, false, err
			}
		} else {
			pending = true
		}
	}
	available := 0
	for _, allocation := range sorted() {
		if !allocation.Spec.Stop && readyForRollout(allocation, now, minReady) {
			available++
		}
	}
	minAvailable := max(int(replicas-maxUnavailable), 0)
	for _, allocation := range sorted() {
		if allocation.Spec.Ordinal >= replicas || allocation.Spec.Stop || allocationMatchesWorkload(allocation, workload) {
			continue
		}
		ready := readyForRollout(allocation, now, minReady)
		if !ready || available > minAvailable {
			if err := stop(allocation); err != nil {
				return nil, nil, nil, 0, false, err
			}
			if ready {
				available--
			}
			pending = true
		}
	}
	decisions, planRejected, planCandidates, err := w.plan(ctx, workload, sorted())
	if err != nil {
		return nil, nil, nil, 0, false, err
	}
	rejected = planRejected
	candidates = planCandidates
	if len(decisions) > 0 {
		bound, bindErr := w.Scheduler.Bind(ctx, workload, decisions)
		if errors.Is(bindErr, storage.ErrAlreadyExists) {
			pending = true
		} else if bindErr != nil {
			return nil, nil, nil, 0, false, bindErr
		} else if err := addCreated(bound); err != nil {
			return nil, nil, nil, 0, false, err
		} else {
			restored := false
			for _, allocation := range bound {
				if allocation.ObjectMeta.Annotations[v1.AnnotationRestoreSnapshot] != "" {
					restored = true
				}
			}
			if restored {
				if err := clearRestore(); err != nil {
					return nil, nil, nil, 0, false, err
				}
			}
			if hadAllocations && w.Events != nil {
				for _, allocation := range bound {
					if allocation.Spec.Ordinal >= replicas {
						continue
					}
					if hasSnapshotFor(ctx, w.Resources, workload.ObjectMeta.Name, allocation.Spec.Ordinal) {
						continue
					}
					w.Events.Warning(ctx, "workload-controller", workload, "FreshWorld",
						fmt.Sprintf("%s started with a fresh world: no world snapshot exists for ordinal %d", allocation.ObjectMeta.Name, allocation.Spec.Ordinal))
				}
			}
		}
	}
	if maxSurge > 0 && hasOldInRange() {
		desiredOccupied := true
		for ordinal := range replicas {
			found := false
			for _, allocation := range byName {
				if allocation.Spec.Ordinal == ordinal {
					found = true
					break
				}
			}
			if !found {
				desiredOccupied = false
				break
			}
		}
		surgeCount := 0
		for _, allocation := range byName {
			if allocation.Spec.Ordinal >= replicas && allocationMatchesWorkload(allocation, workload) && !allocation.Spec.Stop {
				surgeCount++
			}
		}
		if desiredOccupied && surgeCount < int(maxSurge) {
			temp := workload.DeepCopy()
			temp.Spec.Replicas = replicas + maxSurge
			frame, err := w.frame(ctx, temp, sorted())
			if err != nil {
				return nil, nil, nil, 0, false, err
			}
			planned, err := w.Scheduler.Plan(frame)
			if err != nil {
				return nil, nil, nil, 0, false, err
			}
			needed := int(maxSurge) - surgeCount
			surgeDecisions := make([]scheduler.Decision, 0, needed)
			for _, decision := range planned.Decisions {
				if decision.Ordinal >= replicas && len(surgeDecisions) < needed {
					surgeDecisions = append(surgeDecisions, decision)
				}
			}
			if len(surgeDecisions) > 0 {
				bound, bindErr := w.Scheduler.Bind(ctx, temp, surgeDecisions)
				if errors.Is(bindErr, storage.ErrAlreadyExists) {
					pending = true
				} else if bindErr != nil {
					return nil, nil, nil, 0, false, bindErr
				} else if err := addCreated(bound); err != nil {
					return nil, nil, nil, 0, false, err
				}
			}
		}
	}
	if !hasOldInRange() {
		desiredReady := true
		for ordinal := range replicas {
			found := false
			for _, allocation := range byName {
				if allocation.Spec.Ordinal == ordinal && allocationMatchesWorkload(allocation, workload) && allocationIsReady(allocation) {
					found = true
					break
				}
			}
			if !found {
				desiredReady = false
				break
			}
		}
		for _, allocation := range sorted() {
			if allocation.Spec.Ordinal < replicas || !allocationMatchesWorkload(allocation, workload) {
				continue
			}
			if allocation.Spec.Stop {
				if allocation.Status.Phase.Terminal() {
					if err := remove(allocation); err != nil {
						return nil, nil, nil, 0, false, err
					}
				} else {
					pending = true
				}
				continue
			}
			if desiredReady {
				if err := stop(allocation); err != nil {
					return nil, nil, nil, 0, false, err
				}
			}
			pending = true
		}
	}
	if minReady > 0 {
		for _, allocation := range sorted() {
			if allocation.Spec.Ordinal < replicas && allocationMatchesWorkload(allocation, workload) && allocationIsReady(allocation) && !readyForRollout(allocation, now, minReady) {
				pending = true
			}
		}
	}
	active := make([]*v1.Allocation, 0, len(byName))
	for _, allocation := range sorted() {
		if !allocation.Spec.Stop {
			active = append(active, allocation)
		}
	}
	return active, created, rejected, candidates, pending, nil
}

func (w *WorkloadReconciler) recordStatusEvents(ctx context.Context, workload *v1.Workload, status v1.WorkloadStatus, created []*v1.Allocation, rejected []scheduler.Rejection, candidates int) {
	if w.Events == nil {
		return
	}
	if len(created) > 0 {
		w.Events.Normal(ctx, "workload-controller", workload, "Scheduled",
			fmt.Sprintf("bound %d replica(s) as %s", len(created), strings.Join(allocationNames(created), ", ")))
	}
	if condition, ok := v1.GetCondition(status.Conditions, v1.ConditionScheduled); ok && condition.Status == v1.ConditionFalse {
		w.Events.Warning(ctx, "workload-controller", workload, "Unschedulable", describeRejections(rejected, candidates))
	}
}

func allocationNames(allocations []*v1.Allocation) []string {
	names := make([]string, 0, len(allocations))
	for _, allocation := range allocations {
		names = append(names, allocation.GetObjectMeta().Name)
	}
	return names
}

// finalize deletes the workload's allocations before releasing the finalizer.
func (w *WorkloadReconciler) finalize(ctx context.Context, workload *v1.Workload, allocations []*v1.Allocation) (Result, error) {
	for _, allocation := range allocations {
		if err := w.Resources.Delete(ctx, v1.KindAllocation, allocation.GetObjectMeta().Name, 0); err != nil && !errors.Is(err, storage.ErrNotFound) {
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

func (w *WorkloadReconciler) plan(ctx context.Context, workload *v1.Workload, existing []*v1.Allocation) ([]scheduler.Decision, []scheduler.Rejection, int, error) {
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

func (w *WorkloadReconciler) frame(ctx context.Context, workload *v1.Workload, existing []*v1.Allocation) (*scheduler.Frame, error) {
	nodeSnapshots, err := w.Resources.List(ctx, v1.KindNode, resource.ListOptions{})
	if err != nil {
		return nil, err
	}
	allocationSnapshots, err := w.Resources.List(ctx, v1.KindAllocation, resource.ListOptions{})
	if err != nil {
		return nil, err
	}
	byNode := make(map[string][]*v1.Allocation, len(nodeSnapshots))
	for _, snapshot := range allocationSnapshots {
		allocation := snapshot.Object.(*v1.Allocation)
		if allocation.Status.Phase.Terminal() {
			continue
		}
		byNode[allocation.Spec.NodeName] = append(byNode[allocation.Spec.NodeName], allocation)
	}
	nodes := make([]scheduler.NodeInfo, 0, len(nodeSnapshots))
	for _, snapshot := range nodeSnapshots {
		node := snapshot.Object.(*v1.Node)
		nodes = append(nodes, scheduler.NodeInfo{Node: node, Allocations: byNode[node.GetObjectMeta().Name]})
	}
	return &scheduler.Frame{Workload: workload, Nodes: nodes, ExistingAllocations: existing}, nil
}

func (w *WorkloadReconciler) allocations(ctx context.Context, name string) ([]*v1.Allocation, error) {
	snapshots, err := w.Resources.List(ctx, v1.KindAllocation, resource.ListOptions{
		LabelSelector: &v1.LabelSelector{MatchLabels: map[string]string{"io.github.sodinq.territory/workload": name}},
	})
	if err != nil {
		return nil, err
	}
	out := make([]*v1.Allocation, 0, len(snapshots))
	for _, snapshot := range snapshots {
		allocation := snapshot.Object.(*v1.Allocation)
		if allocation.Spec.WorkloadName != name {
			continue
		}
		out = append(out, allocation)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Spec.Ordinal < out[j].Spec.Ordinal })
	return out, nil
}

func allocationMatchesWorkload(allocation *v1.Allocation, workload *v1.Workload) bool {
	files, _, err := v1.WorkloadFiles(workload)
	if err != nil {
		files = workload.Spec.Files
	}
	desired := v1.AllocationSpec{
		Runtime:        workload.Spec.Runtime,
		RuntimeVersion: workload.Spec.RuntimeVersion,
		Java:           workload.Spec.Java,
		Server:         workload.Spec.Server,
		Resources:      workload.Spec.Resources,
		Network:        workload.Spec.Network,
		Restart:        workload.Spec.Restart,
		Extensions:     workload.Spec.Extensions,
		Files:          files,
		Plugins:        workload.Spec.Plugins,
	}
	actual := allocation.Spec
	actual.WorkloadName = ""
	actual.NodeName = ""
	actual.Ordinal = 0
	actual.WorkloadGeneration = 0
	actual.Stop = false
	return reflect.DeepEqual(actual, desired)
}

func allocationIsReady(allocation *v1.Allocation) bool {
	if allocation.Spec.Stop || allocation.Status.Phase != v1.AllocationPhaseRunning {
		return false
	}
	if condition, ok := v1.GetCondition(allocation.Status.Conditions, v1.ConditionReady); ok {
		return condition.Status == v1.ConditionTrue
	}
	return true
}

func readyForRollout(allocation *v1.Allocation, now time.Time, minReadySeconds int32) bool {
	if !allocationIsReady(allocation) {
		return false
	}
	if minReadySeconds <= 0 {
		return true
	}
	anchor := time.Time{}
	if condition, ok := v1.GetCondition(allocation.Status.Conditions, v1.ConditionReady); ok && condition.LastTransitionTime != nil {
		anchor = condition.LastTransitionTime.Time
	} else if allocation.Status.StartedAt != nil {
		anchor = allocation.Status.StartedAt.Time
	} else if allocation.ObjectMeta.CreationTimestamp != nil {
		anchor = allocation.ObjectMeta.CreationTimestamp.Time
	}
	if anchor.IsZero() {
		return false
	}
	return !now.Before(anchor.Add(time.Duration(minReadySeconds) * time.Second))
}

func EvaluateWorkload(workload *v1.Workload, allocations []*v1.Allocation, rejected []scheduler.Rejection, candidates int) v1.WorkloadStatus {
	status := v1.WorkloadStatus{
		ObservedGeneration: workload.GetObjectMeta().Generation,
		Replicas:           workload.Spec.Replicas,
		Allocations:        make([]string, 0, len(allocations)),
		Conditions:         append([]v1.Condition(nil), workload.Status.Conditions...),
	}
	ready, failed := 0, 0
	for _, allocation := range allocations {
		status.Allocations = append(status.Allocations, allocation.GetObjectMeta().Name)
		switch {
		case allocationIsReady(allocation):
			ready++
		case allocation.Status.Phase == v1.AllocationPhaseFailed:
			failed++
		}
	}
	sort.Strings(status.Allocations)
	if int32(ready) > workload.Spec.Replicas {
		ready = int(workload.Spec.Replicas)
	}
	status.ReadyReplicas = int32(ready)
	scheduled := int32(len(allocations)) >= workload.Spec.Replicas
	scheduledReason, scheduledMessage := "AllReplicasPlaced", ""
	if !scheduled {
		scheduledReason = "Unschedulable"
		scheduledMessage = describeRejections(rejected, candidates)
	}
	status.Conditions = v1.SetCondition(status.Conditions, v1.Condition{
		Type:    v1.ConditionScheduled,
		Status:  conditionStatus(scheduled),
		Reason:  scheduledReason,
		Message: scheduledMessage,
	})
	switch {
	case workload.Spec.Replicas == 0:
		status.Phase = v1.WorkloadPhaseStopped
	case int32(len(allocations)) < workload.Spec.Replicas:
		status.Phase = v1.WorkloadPhasePending
	case failed > 0:
		status.Phase = v1.WorkloadPhaseDegraded
	case status.ReadyReplicas == workload.Spec.Replicas:
		status.Phase = v1.WorkloadPhaseRunning
	default:
		status.Phase = v1.WorkloadPhaseScheduling
	}
	status.Conditions = v1.SetCondition(status.Conditions, v1.Condition{
		Type:    v1.ConditionReady,
		Status:  conditionStatus(status.Phase == v1.WorkloadPhaseRunning),
		Reason:  string(status.Phase),
		Message: fmt.Sprintf("%d/%d replicas ready", status.ReadyReplicas, workload.Spec.Replicas),
	})
	return status
}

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

func conditionStatus(ok bool) v1.ConditionStatus {
	if ok {
		return v1.ConditionTrue
	}
	return v1.ConditionFalse
}

func statusEqual(left, right v1.WorkloadStatus) bool {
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

func requeueWorkload(workload *v1.Workload, status v1.WorkloadStatus) time.Duration {
	if status.Phase == v1.WorkloadPhaseRunning || workload.Spec.Replicas == 0 {
		return 0
	}
	return 30 * time.Second
}

type AllocationReconciler struct {
	Resources *resource.Client
	Events    *events.Recorder
}

func NewAllocationReconciler(client *resource.Client) *AllocationReconciler {
	return &AllocationReconciler{Resources: client}
}

func (a *AllocationReconciler) Name() string { return "allocation" }

func (a *AllocationReconciler) Watches() []Watch {
	return []Watch{
		{Kind: v1.KindAllocation, Section: storage.SectionObject},
		{
			Kind:    v1.KindNode,
			Section: storage.SectionStatus,
			MapEvents: func(_ context.Context, ev resource.Event) []Request {
				node, ok := objectOf(ev).(*v1.Node)
				if !ok {
					return nil
				}
				return []Request{{Kind: v1.KindNode, Name: node.GetObjectMeta().Name}}
			},
		},
	}
}

func (a *AllocationReconciler) Reconcile(ctx context.Context, req Request) (Result, error) {
	if req.Kind == v1.KindNode {
		return a.reconcileNode(ctx, req.Name)
	}
	snapshot, err := a.Resources.Get(ctx, v1.KindAllocation, req.Name)
	if errors.Is(err, storage.ErrNotFound) {
		return Result{}, nil
	}
	if err != nil {
		return Result{}, err
	}
	return a.reconcileAllocation(ctx, snapshot)
}

func (a *AllocationReconciler) reconcileNode(ctx context.Context, nodeName string) (Result, error) {
	snapshots, err := a.Resources.List(ctx, v1.KindAllocation, resource.ListOptions{
		LabelSelector: &v1.LabelSelector{MatchLabels: map[string]string{"io.github.sodinq.territory/node": nodeName}},
	})
	if err != nil {
		return Result{}, err
	}
	for _, snapshot := range snapshots {
		allocation := snapshot.Object.(*v1.Allocation)
		allocationSnapshot, err := a.Resources.Get(ctx, v1.KindAllocation, allocation.GetObjectMeta().Name)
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
	allocation := snapshot.Object.(*v1.Allocation)
	if allocation.Status.Phase.Terminal() {
		return Result{}, nil
	}
	node, err := a.Resources.Get(ctx, v1.KindNode, allocation.Spec.NodeName)
	nodeReady := err == nil && node.Object.(*v1.Node).Status.Phase == v1.NodePhaseReady
	if err != nil && !errors.Is(err, storage.ErrNotFound) {
		return Result{}, err
	}
	switch {
	case allocation.Spec.Stop && !nodeReady:
		return a.finish(ctx, snapshot, v1.AllocationPhaseSucceeded, "StopRequested", "stopped before the node went away")
	case !nodeReady:
		return a.finish(ctx, snapshot, v1.AllocationPhaseFailed, "NodeLost",
			fmt.Sprintf("node %s is %s", allocation.Spec.NodeName, nodePhase(err)))
	}
	return Result{}, nil
}

func (a *AllocationReconciler) finish(ctx context.Context, snapshot *resource.Snapshot, phase v1.AllocationPhase, reason, message string) (Result, error) {
	allocation := snapshot.Object.(*v1.Allocation)
	if a.Events != nil {
		if phase == v1.AllocationPhaseFailed {
			a.Events.Warning(ctx, "allocation-controller", allocation, reason, message)
		} else {
			a.Events.Normal(ctx, "allocation-controller", allocation, reason, message)
		}
	}
	allocation.Status.Phase = phase
	allocation.Status.AgentMessage = message
	allocation.Status.Conditions = v1.SetCondition(allocation.Status.Conditions, v1.Condition{
		Type:    v1.ConditionReady,
		Status:  v1.ConditionFalse,
		Reason:  reason,
		Message: message,
	})
	if _, err := a.Resources.UpdateStatus(ctx, allocation, snapshot.StatusRevision); err != nil && !errors.Is(err, storage.ErrNotFound) {
		return Result{}, err
	}
	return Result{}, nil
}

func nodePhase(err error) string {
	if errors.Is(err, storage.ErrNotFound) {
		return "gone"
	}
	return "not ready"
}

func objectOf(ev resource.Event) v1.Object {
	if ev.Snapshot != nil {
		return ev.Snapshot.Object
	}
	return ev.Prev
}

func hasSnapshotFor(ctx context.Context, resources *resource.Client, workloadName string, ordinal int32) bool {
	snapshots, err := resources.List(ctx, v1.KindWorldSnapshot, resource.ListOptions{})
	if err != nil {
		return true
	}
	for _, snapshot := range snapshots {
		object, ok := snapshot.Object.(*v1.WorldSnapshot)
		if ok && object.Spec.WorkloadName == workloadName && object.Spec.Ordinal == ordinal {
			return true
		}
	}
	return false
}
