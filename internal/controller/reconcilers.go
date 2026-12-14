package controller

import (
	"context"
	"time"

	"github.com/sodinq/territory/api/v1alpha1"
	"github.com/sodinq/territory/internal/resource"
	"github.com/sodinq/territory/internal/storage"
)

type NodeReconciler struct {
	Resources *resource.Client
	Now       func() time.Time
}

func NewNodeReconciler(client *resource.Client) *NodeReconciler {
	return &NodeReconciler{Resources: client}
}

func (n *NodeReconciler) Name() string { return "node" }

func (n *NodeReconciler) Watches() []Watch {
	return []Watch{{Kind: v1alpha1.KindNode, Section: storage.SectionObject}}
}

func (n *NodeReconciler) Reconcile(ctx context.Context, req Request) (Result, error) {
	snapshot, err := n.Resources.Get(ctx, v1alpha1.KindNode, req.Name)
	if err != nil {
		return Result{}, nil
	}
	node := snapshot.Object.(*v1alpha1.Node)
	now := time.Now
	if n.Now != nil {
		now = n.Now
	}
	phase, conditions := EvaluateNode(node, now())
	if phase == node.Status.Phase && conditionsEqual(node.Status.Conditions, conditions) {
		return Result{RequeueAfter: requeueBeforeExpiry(node, now(), phase)}, nil
	}
	node.Status.Phase = phase
	node.Status.Conditions = conditions
	node.Status.ObservedGeneration = node.ObjectMeta.Generation
	if _, err := n.Resources.UpdateStatus(ctx, node, snapshot.StatusRevision); err != nil {
		return Result{}, err
	}
	return Result{RequeueAfter: requeueBeforeExpiry(node, now(), phase)}, nil
}

func EvaluateNode(node *v1alpha1.Node, now time.Time) (v1alpha1.NodePhase, []v1alpha1.Condition) {
	lease := time.Duration(node.Spec.LeaseDurationSeconds) * time.Second
	if lease <= 0 {
		lease = 40 * time.Second
	}
	conditions := node.Status.Conditions

	if node.ObjectMeta.DeletionTimestamp != nil {
		return node.Status.Phase, v1alpha1.SetCondition(conditions, v1alpha1.Condition{
			Type:    v1alpha1.ConditionReady,
			Status:  v1alpha1.ConditionFalse,
			Reason:  "Deleting",
			Message: "the node is being removed from the cluster",
		})
	}

	last := node.Status.LastHeartbeatTime
	if last == nil {
		return v1alpha1.NodePhasePending, v1alpha1.SetCondition(conditions, v1alpha1.Condition{
			Type:    v1alpha1.ConditionReady,
			Status:  v1alpha1.ConditionFalse,
			Reason:  "NoHeartbeat",
			Message: "the agent has registered but never reported a heartbeat",
		})
	}

	silence := now.Sub(last.Time)
	if silence > lease {
		return v1alpha1.NodePhaseNotReady, v1alpha1.SetCondition(conditions, v1alpha1.Condition{
			Type:    v1alpha1.ConditionReady,
			Status:  v1alpha1.ConditionFalse,
			Reason:  "LeaseExpired",
			Message: "no heartbeat from the agent for " + silence.Round(time.Second).String(),
		})
	}

	return v1alpha1.NodePhaseReady, v1alpha1.SetCondition(conditions, v1alpha1.Condition{
		Type:    v1alpha1.ConditionReady,
		Status:  v1alpha1.ConditionTrue,
		Reason:  "HeartbeatFresh",
		Message: "the agent is reporting",
	})
}

func requeueBeforeExpiry(node *v1alpha1.Node, now time.Time, phase v1alpha1.NodePhase) time.Duration {
	lease := time.Duration(node.Spec.LeaseDurationSeconds) * time.Second
	if lease <= 0 {
		lease = 40 * time.Second
	}
	if phase != v1alpha1.NodePhaseReady || node.Status.LastHeartbeatTime == nil {
		return lease
	}
	remaining := lease - now.Sub(node.Status.LastHeartbeatTime.Time)
	if remaining <= 0 {
		return time.Second
	}
	return remaining / 2
}

func conditionsEqual(left, right []v1alpha1.Condition) bool {
	if len(left) != len(right) {
		return false
	}
	for _, l := range left {
		r, ok := v1alpha1.GetCondition(right, l.Type)
		if !ok || r.Status != l.Status || r.Reason != l.Reason {
			return false
		}
	}
	return true
}

// WorkloadReconciler turns a Workload's desired replica count into
// Allocations and aggregates their status back.
//
// TODO(T08): implement the reconcile loop:
//
//  1. list allocations owned by the workload;
//  2. delete allocations whose WorkloadGeneration is stale or whose ordinal
//     is beyond spec.replicas;
//  3. build a scheduler Frame from Ready nodes and existing allocations;
//  4. scheduler.Plan + Bind for the missing ordinals;
//  5. write WorkloadStatus (phase, readyReplicas, conditions) with
//     ObservedGeneration = metadata.generation.
//
// Until then the reconciler does nothing rather than writing a status it
// cannot justify.
type WorkloadReconciler struct {
	Resources *resource.Client
}

func NewWorkloadReconciler(client *resource.Client) *WorkloadReconciler {
	return &WorkloadReconciler{Resources: client}
}

func (w *WorkloadReconciler) Name() string { return "workload" }

func (w *WorkloadReconciler) Watches() []Watch {
	return []Watch{
		{Kind: v1alpha1.KindWorkload, Section: storage.SectionObject},
		{
			Kind:    v1alpha1.KindAllocation,
			Section: storage.SectionStatus,
			MapEvents: func(ev resource.Event) []Request {
				var object v1alpha1.Object
				switch {
				case ev.Snapshot != nil:
					object = ev.Snapshot.Object
				case ev.Prev != nil:
					object = ev.Prev
				default:
					return nil
				}
				allocation, ok := object.(*v1alpha1.Allocation)
				if !ok || allocation.Spec.WorkloadName == "" {
					return nil
				}
				return []Request{{Kind: v1alpha1.KindWorkload, Name: allocation.Spec.WorkloadName}}
			},
		},
	}
}

func (w *WorkloadReconciler) Reconcile(context.Context, Request) (Result, error) {
	return Result{}, nil
}

// AllocationReconciler aggregates allocation status and handles node loss.
//
// TODO(T09): implement the reconcile loop:
//
//  1. if the allocation's node is NotReady or gone, mark the allocation
//     Failed with reason "NodeLost" (the workload controller then reschedules);
//  2. if spec.stop is set, drive a graceful stop and mark Succeeded;
//  3. count running replicas per node so node status.allocated stays accurate.
type AllocationReconciler struct {
	Resources *resource.Client
}

func NewAllocationReconciler(client *resource.Client) *AllocationReconciler {
	return &AllocationReconciler{Resources: client}
}

func (a *AllocationReconciler) Name() string { return "allocation" }

func (a *AllocationReconciler) Watches() []Watch {
	return []Watch{
		{Kind: v1alpha1.KindAllocation, Section: storage.SectionStatus},
		{Kind: v1alpha1.KindNode, Section: storage.SectionStatus},
	}
}

func (a *AllocationReconciler) Reconcile(context.Context, Request) (Result, error) {
	return Result{}, nil
}
