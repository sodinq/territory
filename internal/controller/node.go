package controller

import (
	"context"
	"errors"
	"time"

	"github.com/sodinq/territory/api/v1alpha1"
	"github.com/sodinq/territory/internal/metrics"
	"github.com/sodinq/territory/internal/resource"
	"github.com/sodinq/territory/internal/storage"
)

// NodeReconciler keeps each Node's phase in step with its heartbeat. Everything
// else about a node is written by the agent at registration.
type NodeReconciler struct {
	Resources *resource.Client
	Now       func() time.Time
	// Metrics, when set, records territory_node_ready per node.
	Metrics *metrics.Set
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
		if n.Metrics != nil {
			n.Metrics.NodeReady.DeleteLabelValues(req.Name)
		}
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
	lease, _, err := n.Resources.GetLease(ctx, req.Name)
	if err != nil && !errors.Is(err, storage.ErrNotFound) {
		return Result{}, err
	}
	if errors.Is(err, storage.ErrNotFound) {
		lease = nil
	}

	phase, conditions := EvaluateNode(node, lease, now())
	if n.Metrics != nil {
		ready := 0.0
		if phase == v1alpha1.NodePhaseReady {
			ready = 1
		}
		n.Metrics.NodeReady.WithLabelValues(req.Name).Set(ready)
	}
	heartbeat := node.Status.LastHeartbeatTime
	if lease != nil && lease.RenewTime != nil {
		heartbeat = lease.RenewTime
	}
	unchanged := phase == node.Status.Phase &&
		conditionsEqual(node.Status.Conditions, conditions) &&
		timestampsEqual(node.Status.LastHeartbeatTime, heartbeat)
	if unchanged {
		return Result{RequeueAfter: requeueBeforeExpiry(node, lease, now(), phase)}, nil
	}

	node.Status.Phase = phase
	node.Status.Conditions = conditions
	node.Status.LastHeartbeatTime = heartbeat
	node.Status.ObservedGeneration = node.ObjectMeta.Generation
	if _, err := n.Resources.UpdateStatus(ctx, node, snapshot.StatusRevision); err != nil {
		return Result{}, err
	}
	return Result{RequeueAfter: requeueBeforeExpiry(node, lease, now(), phase)}, nil
}

// EvaluateNode derives a node's phase and conditions from its lease. The
// lease is the only liveness signal: the session writes it, the controller
// turns it into status, so the two never race for the same document.
func EvaluateNode(node *v1alpha1.Node, lease *v1alpha1.Lease, now time.Time) (v1alpha1.NodePhase, []v1alpha1.Condition) {
	validity := time.Duration(node.Spec.LeaseDurationSeconds) * time.Second
	if validity <= 0 {
		validity = 40 * time.Second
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

	if lease == nil || lease.RenewTime == nil {
		conditions = v1alpha1.SetCondition(conditions, v1alpha1.Condition{
			Type:    v1alpha1.ConditionAgentConnected,
			Status:  v1alpha1.ConditionFalse,
			Reason:  "NoLease",
			Message: "the agent has registered but never renewed its lease",
		})
		return v1alpha1.NodePhasePending, v1alpha1.SetCondition(conditions, v1alpha1.Condition{
			Type:    v1alpha1.ConditionReady,
			Status:  v1alpha1.ConditionFalse,
			Reason:  "NoHeartbeat",
			Message: "the agent has registered but never reported a heartbeat",
		})
	}

	silence := now.Sub(lease.RenewTime.Time)
	if silence > validity {
		conditions = v1alpha1.SetCondition(conditions, v1alpha1.Condition{
			Type:    v1alpha1.ConditionAgentConnected,
			Status:  v1alpha1.ConditionFalse,
			Reason:  "LeaseExpired",
			Message: "no heartbeat for " + silence.Round(time.Second).String(),
		})
		return v1alpha1.NodePhaseNotReady, v1alpha1.SetCondition(conditions, v1alpha1.Condition{
			Type:    v1alpha1.ConditionReady,
			Status:  v1alpha1.ConditionFalse,
			Reason:  "LeaseExpired",
			Message: "no heartbeat from the agent for " + silence.Round(time.Second).String(),
		})
	}

	conditions = v1alpha1.SetCondition(conditions, v1alpha1.Condition{
		Type:    v1alpha1.ConditionAgentConnected,
		Status:  v1alpha1.ConditionTrue,
		Reason:  "SessionOpen",
		Message: "the agent is renewing its lease",
	})
	return v1alpha1.NodePhaseReady, v1alpha1.SetCondition(conditions, v1alpha1.Condition{
		Type:    v1alpha1.ConditionReady,
		Status:  v1alpha1.ConditionTrue,
		Reason:  "HeartbeatFresh",
		Message: "the agent is reporting",
	})
}

func timestampsEqual(left, right *v1alpha1.Timestamp) bool {
	if left == nil || right == nil {
		return left == right
	}
	return left.Time.Equal(right.Time)
}

// requeueBeforeExpiry checks at half the remaining lease, so a node is marked
// NotReady promptly without polling continuously.
func requeueBeforeExpiry(node *v1alpha1.Node, lease *v1alpha1.Lease, now time.Time, phase v1alpha1.NodePhase) time.Duration {
	validity := time.Duration(node.Spec.LeaseDurationSeconds) * time.Second
	if validity <= 0 {
		validity = 40 * time.Second
	}
	if phase != v1alpha1.NodePhaseReady || lease == nil || lease.RenewTime == nil {
		return validity
	}
	remaining := validity - now.Sub(lease.RenewTime.Time)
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
