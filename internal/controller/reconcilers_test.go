package controller

import (
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/sodinq/territory/api/v1alpha1"
	"github.com/sodinq/territory/internal/metrics"
)

// nodeWithLease builds a node and the lease that was last renewed ago, both
// relative to now. Passing now in keeps the tests deterministic: a lease built
// from one time.Now() and evaluated against another loses a few hundred
// nanoseconds and an exact duration assertion would flake.
func nodeWithLease(now time.Time, ago time.Duration, leaseSeconds int32) (*v1alpha1.Node, *v1alpha1.Lease) {
	node := &v1alpha1.Node{}
	node.ObjectMeta.Name = "node-01"
	node.Spec.LeaseDurationSeconds = leaseSeconds
	if ago < 0 {
		return node, nil
	}
	lease := &v1alpha1.Lease{
		HolderIdentity:  "node-01",
		RenewTime:       v1alpha1.NewTimestamp(now.Add(-ago)),
		DurationSeconds: leaseSeconds,
	}
	return node, lease
}

func TestEvaluateNodePhases(t *testing.T) {
	now := time.Now()
	tests := []struct {
		name        string
		make        func() (*v1alpha1.Node, *v1alpha1.Lease)
		want        v1alpha1.NodePhase
		wantReady   v1alpha1.ConditionStatus
		wantReason  string
		wantAgentUp v1alpha1.ConditionStatus
	}{
		{
			name:        "no lease yet",
			make:        func() (*v1alpha1.Node, *v1alpha1.Lease) { return nodeWithLease(now, -1, 40) },
			want:        v1alpha1.NodePhasePending,
			wantReady:   v1alpha1.ConditionFalse,
			wantReason:  "NoHeartbeat",
			wantAgentUp: v1alpha1.ConditionFalse,
		},
		{
			name:        "fresh lease",
			make:        func() (*v1alpha1.Node, *v1alpha1.Lease) { return nodeWithLease(now, 5*time.Second, 40) },
			want:        v1alpha1.NodePhaseReady,
			wantReady:   v1alpha1.ConditionTrue,
			wantReason:  "HeartbeatFresh",
			wantAgentUp: v1alpha1.ConditionTrue,
		},
		{
			name:        "expired lease",
			make:        func() (*v1alpha1.Node, *v1alpha1.Lease) { return nodeWithLease(now, 2*time.Minute, 40) },
			want:        v1alpha1.NodePhaseNotReady,
			wantReady:   v1alpha1.ConditionFalse,
			wantReason:  "LeaseExpired",
			wantAgentUp: v1alpha1.ConditionFalse,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			node, lease := tc.make()
			phase, conditions := EvaluateNode(node, lease, now)
			if phase != tc.want {
				t.Errorf("phase = %q, want %q", phase, tc.want)
			}
			ready, ok := v1alpha1.GetCondition(conditions, v1alpha1.ConditionReady)
			if !ok {
				t.Fatal("no Ready condition")
			}
			if ready.Status != tc.wantReady || ready.Reason != tc.wantReason {
				t.Errorf("Ready = %s/%s, want %s/%s", ready.Status, ready.Reason, tc.wantReady, tc.wantReason)
			}
			connected, ok := v1alpha1.GetCondition(conditions, v1alpha1.ConditionAgentConnected)
			if !ok || connected.Status != tc.wantAgentUp {
				t.Errorf("AgentConnected = %+v, want %s", connected, tc.wantAgentUp)
			}
		})
	}
}

func TestEvaluateNodeUsesDefaultLease(t *testing.T) {
	now := time.Now()
	node, lease := nodeWithLease(now, 50*time.Second, 0)
	phase, _ := EvaluateNode(node, lease, now)
	if phase != v1alpha1.NodePhaseNotReady {
		t.Errorf("phase = %q, want NotReady with a 40s default lease", phase)
	}
}

func TestEvaluateNodeDeleting(t *testing.T) {
	now := time.Now()
	node, lease := nodeWithLease(now, 5*time.Second, 40)
	node.Status.Phase = v1alpha1.NodePhaseReady
	node.ObjectMeta.DeletionTimestamp = v1alpha1.NewTimestamp(now)

	phase, conditions := EvaluateNode(node, lease, now)
	if phase != v1alpha1.NodePhaseReady {
		t.Errorf("phase = %q, want the phase to be left alone while deleting", phase)
	}
	ready, _ := v1alpha1.GetCondition(conditions, v1alpha1.ConditionReady)
	if ready.Reason != "Deleting" {
		t.Errorf("Ready reason = %q, want Deleting", ready.Reason)
	}
}

func TestRequeueBeforeExpiry(t *testing.T) {
	now := time.Now()
	node, lease := nodeWithLease(now, 10*time.Second, 40)
	delay := requeueBeforeExpiry(node, lease, now, v1alpha1.NodePhaseReady)
	if delay != 15*time.Second {
		t.Errorf("requeue = %s, want 15s (half the remaining lease)", delay)
	}

	// A node with no lease or a non-Ready phase waits the full validity.
	node, lease = nodeWithLease(now, -1, 40)
	if delay := requeueBeforeExpiry(node, lease, now, v1alpha1.NodePhasePending); delay != 40*time.Second {
		t.Errorf("pending requeue = %s, want 40s", delay)
	}
}

// The session renews the lease without touching Node.status, so the controller
// remains the only writer of that document.
func TestLeaseRenewalDoesNotTouchStatus(t *testing.T) {
	f := newFixture(t)
	f.addNode(t, "node-a", 8000, nil)
	snapshot, err := f.client.Get(t.Context(), v1alpha1.KindNode, "node-a")
	if err != nil {
		t.Fatalf("get node: %v", err)
	}
	before := snapshot.StatusRevision

	if _, err := f.client.PutLease(t.Context(), "node-a", &v1alpha1.Lease{
		HolderIdentity:  "node-a/session",
		RenewTime:       v1alpha1.Now(),
		DurationSeconds: 40,
	}); err != nil {
		t.Fatalf("PutLease: %v", err)
	}
	after, err := f.client.Get(t.Context(), v1alpha1.KindNode, "node-a")
	if err != nil {
		t.Fatalf("get node: %v", err)
	}
	if after.StatusRevision != before {
		t.Errorf("status revision moved on a lease renewal: %d -> %d", before, after.StatusRevision)
	}
}

func TestNodeReconcilerRecordsReadyMetric(t *testing.T) {
	f := newFixture(t)
	f.addNode(t, "node-a", 8000, nil)
	if _, err := f.client.PutLease(t.Context(), "node-a", &v1alpha1.Lease{HolderIdentity: "node-a", RenewTime: v1alpha1.Now(), DurationSeconds: 40}); err != nil {
		t.Fatalf("put lease: %v", err)
	}
	instruments := metrics.New()
	reconciler := NewNodeReconciler(f.client)
	reconciler.Metrics = instruments
	if _, err := reconciler.Reconcile(t.Context(), Request{Name: "node-a"}); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	if got := testutil.ToFloat64(instruments.NodeReady.WithLabelValues("node-a")); got != 1 {
		t.Errorf("territory_node_ready{node=node-a} = %v, want 1", got)
	}

	if err := f.client.Delete(t.Context(), v1alpha1.KindNode, "node-a", 0); err != nil {
		t.Fatalf("delete node: %v", err)
	}
	if _, err := reconciler.Reconcile(t.Context(), Request{Name: "node-a"}); err != nil {
		t.Fatalf("Reconcile after delete: %v", err)
	}
	families, err := instruments.Registry.Gather()
	if err != nil {
		t.Fatalf("Gather: %v", err)
	}
	for _, family := range families {
		if family.GetName() != "territory_node_ready" {
			continue
		}
		for _, metric := range family.GetMetric() {
			for _, label := range metric.GetLabel() {
				if label.GetValue() == "node-a" {
					t.Error("territory_node_ready kept the deleted node's label")
				}
			}
		}
	}
}
