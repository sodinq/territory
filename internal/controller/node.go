package controller

import (
	"context"
	"errors"
	"time"

	"github.com/sodinq/territory/api/v1alpha1"
	"github.com/sodinq/territory/internal/resource"
	"github.com/sodinq/territory/internal/storage"
)

// NodeReconciler keeps each Node's phase in step with its heartbeat. Everything
// else about a node is written by the agent at registration.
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
	if errors.Is(err, storage.ErrNotFound) {
		return Result{}, nil
	}
	if err != nil {
		return Result{}, err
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

// EvaluateNode derives a node's phase and readiness condition from its last
// heartbeat.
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

// requeueBeforeExpiry checks at half the remaining lease, so a node is marked
// NotReady promptly without polling continuously.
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
