package session

import (
	"strings"
	"testing"

	"github.com/sodinq/territory/api/v1"
	agentv1 "github.com/sodinq/territory/gen/go/territory/agent/v1"
)

func TestAllocationStatusReadyCondition(t *testing.T) {
	cases := []struct {
		name       string
		phase      v1.AllocationPhase
		ready      *bool
		wantStatus v1.ConditionStatus
		wantReason string
	}{
		{"running ready probe true", v1.AllocationPhaseRunning, new(true), v1.ConditionTrue, "Ready"},
		{"running ready probe false", v1.AllocationPhaseRunning, new(false), v1.ConditionFalse, "NotReady"},
		{"running legacy 1.0 agent without field", v1.AllocationPhaseRunning, nil, v1.ConditionTrue, "Ready"},
		{"preparing", v1.AllocationPhasePreparing, new(true), v1.ConditionFalse, "Preparing"},
		{"failed", v1.AllocationPhaseFailed, new(false), v1.ConditionFalse, "Failed"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			status := allocationStatus(&agentv1.AllocationStatus{Phase: string(tc.phase), Ready: tc.ready, Message: "note"})
			condition, ok := v1.GetCondition(status.Conditions, v1.ConditionReady)
			if !ok {
				t.Fatalf("no Ready condition in %+v", status.Conditions)
			}
			if condition.Status != tc.wantStatus || condition.Reason != tc.wantReason {
				t.Errorf("condition = %+v, want status=%s reason=%s", condition, tc.wantStatus, tc.wantReason)
			}
		})
	}
}

func TestApplyStatusWritesEndpointAndReady(t *testing.T) {
	f := newSessionFixture(t)
	request := registerRequest("node-01")
	request.Address = "10.0.0.12"
	if _, err := f.dial(t, "node-01").Register(t.Context(), request); err != nil {
		t.Fatalf("Register: %v", err)
	}
	node, err := f.client.Get(t.Context(), v1.KindNode, "node-01")
	if err != nil {
		t.Fatalf("get node: %v", err)
	}
	if got := node.Object.(*v1.Node).Spec.Address; got != "10.0.0.12" {
		t.Fatalf("Node.Spec.Address = %q", got)
	}
	allocation := testAllocation(t, "survival-0", "node-01")
	allocation.Spec.Server.Port = 25566
	if _, err := f.client.Create(t.Context(), allocation); err != nil {
		t.Fatalf("create allocation: %v", err)
	}
	apply := func(phase string, ready *bool) *v1.Allocation {
		t.Helper()
		f.service.applyStatus(t.Context(), "node-01", &agentv1.StatusReport{Allocations: []*agentv1.AllocationStatus{{
			AllocationName: "survival-0", Phase: phase, Ready: ready,
		}}})
		snapshot, err := f.client.Get(t.Context(), v1.KindAllocation, "survival-0")
		if err != nil {
			t.Fatalf("get allocation: %v", err)
		}
		return snapshot.Object.(*v1.Allocation)
	}
	running := apply("Running", new(true))
	if running.Status.Endpoint != "10.0.0.12:25566" {
		t.Errorf("Endpoint = %q, want 10.0.0.12:25566", running.Status.Endpoint)
	}
	if condition, ok := v1.GetCondition(running.Status.Conditions, v1.ConditionReady); !ok || condition.Status != v1.ConditionTrue {
		t.Errorf("Ready condition = %+v (ok=%v), want True", condition, ok)
	}
	notReady := apply("Running", new(false))
	if condition, _ := v1.GetCondition(notReady.Status.Conditions, v1.ConditionReady); condition.Status != v1.ConditionFalse || condition.Reason != "NotReady" {
		t.Errorf("probe-false condition = %+v", condition)
	}
	if notReady.Status.Endpoint != "10.0.0.12:25566" {
		t.Errorf("endpoint lost while not ready: %q", notReady.Status.Endpoint)
	}

	defaulted := testAllocation(t, "survival-1", "node-01")
	if _, err := f.client.Create(t.Context(), defaulted); err != nil {
		t.Fatalf("create defaulted allocation: %v", err)
	}
	f.service.applyStatus(t.Context(), "node-01", &agentv1.StatusReport{Allocations: []*agentv1.AllocationStatus{{
		AllocationName: "survival-1", Phase: "Running",
	}}})
	snapshot, err := f.client.Get(t.Context(), v1.KindAllocation, "survival-1")
	if err != nil {
		t.Fatalf("get defaulted allocation: %v", err)
	}
	if got := snapshot.Object.(*v1.Allocation).Status.Endpoint; got != "10.0.0.12:25565" {
		t.Errorf("default port endpoint = %q, want 10.0.0.12:25565", got)
	}
	f.service.applyStatus(t.Context(), "node-01", &agentv1.StatusReport{Allocations: []*agentv1.AllocationStatus{{
		AllocationName: "survival-0", Phase: "Running", Ready: new(true),
		RestoredSnapshot: "snap-1", RestoredSnapshotSource: "node-01",
	}}})
	snapshot, err = f.client.Get(t.Context(), v1.KindAllocation, "survival-0")
	if err != nil {
		t.Fatalf("get restored allocation: %v", err)
	}
	restored := snapshot.Object.(*v1.Allocation).Status
	if restored.RestoredSnapshot != "snap-1" || restored.RestoredSnapshotSource != "node-01" || restored.FreshWorld {
		t.Errorf("restored snapshot status = %+v", restored)
	}
	f.service.applyStatus(t.Context(), "node-01", &agentv1.StatusReport{Allocations: []*agentv1.AllocationStatus{{
		AllocationName: "survival-0", Phase: "Running", Ready: new(true), FreshWorld: true,
	}}})
	snapshot, err = f.client.Get(t.Context(), v1.KindAllocation, "survival-0")
	if err != nil {
		t.Fatalf("get fresh allocation: %v", err)
	}
	if !snapshot.Object.(*v1.Allocation).Status.FreshWorld {
		t.Errorf("fresh world flag not recorded in status: %+v", snapshot.Object.(*v1.Allocation).Status)
	}
}

func TestRegisterRejectsInvalidAddress(t *testing.T) {
	f := newSessionFixture(t)
	request := registerRequest("node-01")
	request.Address = "http://10.0.0.5"
	if _, err := f.dial(t, "node-01").Register(t.Context(), request); err == nil || !strings.Contains(err.Error(), "address") {
		t.Fatalf("invalid address error = %v", err)
	}
	if _, err := f.client.Get(t.Context(), v1.KindNode, "node-01"); err == nil {
		t.Error("invalid address still registered the node")
	}
}

func TestApplyRegistrationKeepsAddressWhenAgentOmitsIt(t *testing.T) {
	node := &v1.Node{}
	node.ObjectMeta.Name = "node-01"
	node.Spec.Address = "10.0.0.5"
	applyRegistration(node, &agentv1.RegisterRequest{})
	if node.Spec.Address != "10.0.0.5" {
		t.Fatalf("legacy agent cleared address: %q", node.Spec.Address)
	}
	applyRegistration(node, &agentv1.RegisterRequest{Address: "10.0.0.6"})
	if node.Spec.Address != "10.0.0.6" {
		t.Fatalf("new agent address = %q", node.Spec.Address)
	}
}
