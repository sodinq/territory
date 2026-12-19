package proxygroup

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/sodinq/territory/api/v1"
	"github.com/sodinq/territory/internal/controllerhost"
)

type fakeHost struct {
	objects   map[string]json.RawMessage
	workloads []json.RawMessage
}

func fakeKey(kind, name string) string { return kind + "/" + name }

func (f *fakeHost) Read(_ context.Context, kind, name string) (json.RawMessage, int64, error) {
	raw, ok := f.objects[fakeKey(kind, name)]
	if !ok {
		return nil, 0, status.Error(codes.NotFound, kind+" "+name+" not found")
	}
	return raw, 1, nil
}

func (f *fakeHost) List(_ context.Context, kind, _ string) ([]json.RawMessage, error) {
	if kind == "Workload" {
		return f.workloads, nil
	}
	return nil, nil
}

func allocationRaw(t *testing.T, workloadName, endpoint string, ready bool) json.RawMessage {
	t.Helper()
	allocation := &v1.Allocation{TypeMeta: v1.TypeMeta{APIVersion: v1.GroupVersion, Kind: v1.KindAllocation}}
	allocation.ObjectMeta.Name = workloadName + "-0"
	allocation.Spec.WorkloadName = workloadName
	allocation.Spec.NodeName = "node-01"
	allocation.Spec.Runtime = "minecraft.paper"
	allocation.Status.Phase = v1.AllocationPhaseRunning
	allocation.Status.Endpoint = endpoint
	allocation.Status.Conditions = []v1.Condition{{Type: v1.ConditionReady, Status: v1.ConditionFalse, Reason: "NotReady"}}
	if ready {
		allocation.Status.Conditions = []v1.Condition{{Type: v1.ConditionReady, Status: v1.ConditionTrue, Reason: "Ready"}}
	}
	raw, err := json.Marshal(allocation)
	if err != nil {
		t.Fatalf("marshal allocation: %v", err)
	}
	return raw
}

func rawGroup(t *testing.T, name, spec string) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(map[string]any{
		"apiVersion": "networking.io.github.sodinq.territory/v1",
		"kind":       "ProxyGroup",
		"metadata":   map[string]any{"name": name},
		"spec":       json.RawMessage(spec),
	})
	if err != nil {
		t.Fatalf("marshal group: %v", err)
	}
	return raw
}

func proxyBackends(t *testing.T, writes []controllerhost.Write) (map[string]any, []any) {
	t.Helper()
	for _, write := range writes {
		object := decodeWrite(t, write)
		if object["metadata"].(map[string]any)["name"] != ProxyWorkloadName("tennismatch") {
			continue
		}
		extension := object["spec"].(map[string]any)["extensions"].(map[string]any)[VelocityExtension].(map[string]any)
		config := extension["config"].(map[string]any)
		return config["backends"].(map[string]any), config["try"].([]any)
	}
	t.Fatalf("no proxy write in %d writes", len(writes))
	return nil, nil
}

func TestCrossNodeBackendsUseEndpointsAndReadiness(t *testing.T) {
	groupRaw := rawGroup(t, "tennismatch", `{"members":["alice","bob"]}`)
	alias := &v1.Workload{TypeMeta: v1.TypeMeta{APIVersion: v1.GroupVersion, Kind: v1.KindWorkload}}
	alias.ObjectMeta.Name = "tennismatch-alice"
	alias.ObjectMeta.OwnerReferences = []v1.OwnerReference{{APIVersion: "networking.io.github.sodinq.territory/v1", Kind: "ProxyGroup", Name: "tennismatch"}}
	aliasRaw, _ := json.Marshal(alias)
	host := &fakeHost{objects: map[string]json.RawMessage{
		fakeKey("ProxyGroup", "tennismatch"):         groupRaw,
		fakeKey("Allocation", "tennismatch-alice-0"): allocationRaw(t, "tennismatch-alice", "10.0.0.2:25566", true),
		fakeKey("Allocation", "tennismatch-bob-0"):   allocationRaw(t, "tennismatch-bob", "10.0.0.3:25567", true),
		fakeKey("Workload", "tennismatch-alice"):     aliasRaw,
	}}
	object := controllerhost.Object{Kind: "ProxyGroup", Name: "tennismatch", Raw: groupRaw}
	result, err := ReconcileWithHost(t.Context(), object, host)
	if err != nil {
		t.Fatalf("ReconcileWithHost: %v", err)
	}
	if !strings.Contains(result.Message, "2 backend(s) ready") {
		t.Errorf("message = %q", result.Message)
	}
	backends, try := proxyBackends(t, result.Writes)
	if backends["alice"] != "10.0.0.2:25566" || backends["bob"] != "10.0.0.3:25567" {
		t.Errorf("backends = %v, want cross-node endpoints", backends)
	}
	if len(try) != 2 || try[0] != "alice" || try[1] != "bob" {
		t.Errorf("try = %v", try)
	}

	host.objects[fakeKey("Allocation", "tennismatch-alice-0")] = allocationRaw(t, "tennismatch-alice", "10.0.0.2:25566", false)
	result, err = ReconcileWithHost(t.Context(), object, host)
	if err != nil {
		t.Fatalf("Reconcile unready: %v", err)
	}
	backends, try = proxyBackends(t, result.Writes)
	if _, ok := backends["alice"]; ok || backends["bob"] != "10.0.0.3:25567" {
		t.Errorf("unready member still in backends: %v", backends)
	}
	if len(try) != 1 || try[0] != "bob" {
		t.Errorf("try = %v, want only bob", try)
	}

	host.objects[fakeKey("Allocation", "tennismatch-bob-0")] = allocationRaw(t, "tennismatch-bob", "", false)
	result, err = ReconcileWithHost(t.Context(), object, host)
	if err != nil {
		t.Fatalf("Reconcile none ready: %v", err)
	}
	backends, try = proxyBackends(t, result.Writes)
	if len(backends) != 0 || len(try) != 0 {
		t.Errorf("backends/try = %v/%v, want empty", backends, try)
	}
}

func TestAllocationEventRefreshesOwningGroup(t *testing.T) {
	groupRaw := rawGroup(t, "tennismatch", `{"members":["alice","bob"]}`)
	workload := &v1.Workload{TypeMeta: v1.TypeMeta{APIVersion: v1.GroupVersion, Kind: v1.KindWorkload}}
	workload.ObjectMeta.Name = "tennismatch-alice"
	workload.ObjectMeta.OwnerReferences = []v1.OwnerReference{{APIVersion: "networking.io.github.sodinq.territory/v1", Kind: "ProxyGroup", Name: "tennismatch"}}
	workloadRaw, _ := json.Marshal(workload)
	allocation := allocationRaw(t, "tennismatch-alice", "10.0.0.2:25566", true)
	host := &fakeHost{objects: map[string]json.RawMessage{
		fakeKey("ProxyGroup", "tennismatch"):         groupRaw,
		fakeKey("Workload", "tennismatch-alice"):     workloadRaw,
		fakeKey("Allocation", "tennismatch-alice-0"): allocation,
		fakeKey("Allocation", "tennismatch-bob-0"):   allocationRaw(t, "tennismatch-bob", "", false),
	}}
	object := controllerhost.Object{Kind: "Allocation", Name: "tennismatch-alice-0", Raw: allocation}
	result, err := ReconcileWithHost(t.Context(), object, host)
	if err != nil {
		t.Fatalf("Reconcile Allocation: %v", err)
	}
	backends, _ := proxyBackends(t, result.Writes)
	if backends["alice"] != "10.0.0.2:25566" {
		t.Errorf("backends = %v, want alice endpoint from allocation event", backends)
	}
}

func TestRemovedMemberWorkloadIsDeleted(t *testing.T) {
	groupRaw := rawGroup(t, "tennismatch", `{"members":["alice","bob"]}`)
	stale := &v1.Workload{TypeMeta: v1.TypeMeta{APIVersion: v1.GroupVersion, Kind: v1.KindWorkload}}
	stale.ObjectMeta.Name = "tennismatch-carol"
	stale.ObjectMeta.OwnerReferences = []v1.OwnerReference{{Kind: "ProxyGroup", Name: "tennismatch"}}
	staleRaw, _ := json.Marshal(stale)
	other := &v1.Workload{TypeMeta: v1.TypeMeta{APIVersion: v1.GroupVersion, Kind: v1.KindWorkload}}
	other.ObjectMeta.Name = "tennismatch-carol"
	other.ObjectMeta.OwnerReferences = []v1.OwnerReference{{Kind: "ProxyGroup", Name: "other"}}
	otherRaw, _ := json.Marshal(other)
	host := &fakeHost{
		objects:   map[string]json.RawMessage{fakeKey("ProxyGroup", "tennismatch"): groupRaw},
		workloads: []json.RawMessage{staleRaw, otherRaw},
	}
	object := controllerhost.Object{Kind: "ProxyGroup", Name: "tennismatch", Raw: groupRaw}
	result, err := ReconcileWithHost(t.Context(), object, host)
	if err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	deleted := map[string]bool{}
	for _, write := range result.Writes {
		if write.Operation == controllerhost.OperationDelete {
			deleted[decodeWrite(t, write)["metadata"].(map[string]any)["name"].(string)] = true
		}
	}
	if !deleted["tennismatch-carol"] {
		t.Errorf("stale member workload not deleted: writes=%v", writeNames(t, result.Writes))
	}
}

func TestUnchangedWorkloadsAreNotRewritten(t *testing.T) {
	groupRaw := rawGroup(t, "tennismatch", `{"members":["alice"]}`)
	host := &fakeHost{objects: map[string]json.RawMessage{
		fakeKey("ProxyGroup", "tennismatch"):         groupRaw,
		fakeKey("Allocation", "tennismatch-alice-0"): allocationRaw(t, "tennismatch-alice", "10.0.0.2:25566", true),
	}}
	object := controllerhost.Object{Kind: "ProxyGroup", Name: "tennismatch", Raw: groupRaw}
	first, err := ReconcileWithHost(t.Context(), object, host)
	if err != nil || len(first.Writes) != 2 {
		t.Fatalf("first reconcile writes=%d err=%v", len(first.Writes), err)
	}
	for _, write := range first.Writes {
		if write.Operation != controllerhost.OperationApply {
			continue
		}
		object := decodeWrite(t, write)
		raw, _ := json.Marshal(object)
		host.workloads = append(host.workloads, raw)
	}
	second, err := ReconcileWithHost(t.Context(), object, host)
	if err != nil {
		t.Fatalf("second reconcile: %v", err)
	}
	if len(second.Writes) != 0 {
		t.Fatalf("unchanged reconcile rewrote %d objects: %v", len(second.Writes), writeNames(t, second.Writes))
	}
}
