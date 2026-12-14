package controller

import (
	"testing"
	"time"

	"github.com/sodinq/territory/api/v1alpha1"
)

func nodeWithHeartbeat(ago time.Duration, leaseSeconds int32) *v1alpha1.Node {
	node := &v1alpha1.Node{}
	node.ObjectMeta.Name = "node-01"
	node.Spec.LeaseDurationSeconds = leaseSeconds
	if ago >= 0 {
		node.Status.LastHeartbeatTime = v1alpha1.NewTimestamp(time.Now().Add(-ago))
	}
	return node
}

func TestEvaluateNodePhases(t *testing.T) {
	tests := []struct {
		name      string
		node      *v1alpha1.Node
		want      v1alpha1.NodePhase
		wantReady v1alpha1.ConditionStatus
		reason    string
	}{
		{
			name:      "never reported",
			node:      nodeWithHeartbeat(-1, 40),
			want:      v1alpha1.NodePhasePending,
			wantReady: v1alpha1.ConditionFalse,
			reason:    "NoHeartbeat",
		},
		{
			name:      "fresh heartbeat",
			node:      nodeWithHeartbeat(5*time.Second, 40),
			want:      v1alpha1.NodePhaseReady,
			wantReady: v1alpha1.ConditionTrue,
			reason:    "HeartbeatFresh",
		},
		{
			name:      "expired lease",
			node:      nodeWithHeartbeat(2*time.Minute, 40),
			want:      v1alpha1.NodePhaseNotReady,
			wantReady: v1alpha1.ConditionFalse,
			reason:    "LeaseExpired",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			phase, conditions := EvaluateNode(tc.node, time.Now())
			if phase != tc.want {
				t.Errorf("phase = %q, want %q", phase, tc.want)
			}
			ready, ok := v1alpha1.GetCondition(conditions, v1alpha1.ConditionReady)
			if !ok {
				t.Fatal("no Ready condition")
			}
			if ready.Status != tc.wantReady {
				t.Errorf("Ready = %q, want %q", ready.Status, tc.wantReady)
			}
			if ready.Reason != tc.reason {
				t.Errorf("Ready reason = %q, want %q", ready.Reason, tc.reason)
			}
		})
	}
}

func TestEvaluateNodeUsesDefaultLease(t *testing.T) {
	node := nodeWithHeartbeat(50*time.Second, 0)
	phase, _ := EvaluateNode(node, time.Now())
	if phase != v1alpha1.NodePhaseNotReady {
		t.Errorf("phase = %q, want NotReady with a 40s default lease", phase)
	}
}

func TestEvaluateNodeDeleting(t *testing.T) {
	node := nodeWithHeartbeat(5*time.Second, 40)
	node.Status.Phase = v1alpha1.NodePhaseReady
	node.ObjectMeta.DeletionTimestamp = v1alpha1.Now()

	phase, conditions := EvaluateNode(node, time.Now())
	if phase != v1alpha1.NodePhaseReady {
		t.Errorf("phase = %q, want the phase to be left alone while deleting", phase)
	}
	ready, _ := v1alpha1.GetCondition(conditions, v1alpha1.ConditionReady)
	if ready.Reason != "Deleting" {
		t.Errorf("Ready reason = %q, want Deleting", ready.Reason)
	}
}

func TestRequeueBeforeExpiry(t *testing.T) {
	node := nodeWithHeartbeat(10*time.Second, 40)
	delay := requeueBeforeExpiry(node, time.Now(), v1alpha1.NodePhaseReady)
	if delay != 15*time.Second {
		t.Errorf("requeue = %s, want 15s (half the remaining lease)", delay)
	}
}
