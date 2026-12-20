package scheduler

import (
	"testing"

	"github.com/sodinq/territory/api/v1"
)

func readyNode(name string, cpuMillicores, memoryGiB int64, labels map[string]string) NodeInfo {
	node := &v1.Node{}
	node.ObjectMeta.Name = name
	node.ObjectMeta.Labels = labels
	node.Spec.Capacity = v1.NodeCapacity{CPUMillicores: cpuMillicores, MemoryBytes: memoryGiB << 30}
	node.Status.Phase = v1.NodePhaseReady
	node.Status.Allocatable = node.Spec.Capacity
	return NodeInfo{Node: node}
}

func workload(replicas int32, cpu, memory string) *v1.Workload {
	wl := &v1.Workload{}
	wl.ObjectMeta.Name = "survival"
	wl.Spec.Runtime = "minecraft.paper"
	wl.Spec.Replicas = replicas
	wl.Spec.Resources = v1.ResourceRequirements{CPU: v1.Quantity(cpu), Memory: v1.Quantity(memory)}
	return wl
}

func TestPlanSkipsNotReadyAndCordonedNodes(t *testing.T) {
	scheduler := New(Options{})
	notReady := readyNode("not-ready", 4000, 8, nil)
	notReady.Node.Status.Phase = v1.NodePhaseNotReady
	cordoned := readyNode("cordoned", 4000, 8, nil)
	cordoned.Node.Spec.Unschedulable = true
	healthy := readyNode("healthy", 4000, 8, nil)
	result, err := scheduler.Plan(&Frame{
		Workload: workload(1, "1", "1Gi"),
		Nodes:    []NodeInfo{notReady, cordoned, healthy},
	})
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	if len(result.Decisions) != 1 {
		t.Fatalf("Plan returned %d decisions, want 1", len(result.Decisions))
	}
	if got := result.Decisions[0].Node.GetObjectMeta().Name; got != "healthy" {
		t.Errorf("placed on %q, want healthy", got)
	}
}

func TestPlanHonoursNodeSelector(t *testing.T) {
	scheduler := New(Options{})
	cn := readyNode("cn-1", 8000, 16, map[string]string{"region": "cn"})
	eu := readyNode("eu-1", 8000, 16, map[string]string{"region": "eu"})
	wl := workload(1, "1", "1Gi")
	wl.Spec.Scheduling.NodeSelector = map[string]string{"region": "cn"}
	result, err := scheduler.Plan(&Frame{Workload: wl, Nodes: []NodeInfo{eu, cn}})
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	if len(result.Decisions) != 1 || result.Decisions[0].Node.GetObjectMeta().Name != "cn-1" {
		t.Fatalf("Plan = %+v, want one decision on cn-1", result)
	}
}

func TestPlanRespectsCapacity(t *testing.T) {
	scheduler := New(Options{})
	small := readyNode("small", 2000, 4, nil)
	result, err := scheduler.Plan(&Frame{Workload: workload(2, "2", "1Gi"), Nodes: []NodeInfo{small}})
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	if len(result.Decisions) != 1 {
		t.Fatalf("Plan returned %d decisions, want 1 (node fits one replica)", len(result.Decisions))
	}
}

func TestPlanSpreadsReplicasAcrossNodes(t *testing.T) {
	scheduler := New(Options{})
	nodes := []NodeInfo{
		readyNode("node-a", 8000, 16, nil),
		readyNode("node-b", 8000, 16, nil),
	}
	result, err := scheduler.Plan(&Frame{Workload: workload(2, "2", "2Gi"), Nodes: nodes})
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	if len(result.Decisions) != 2 {
		t.Fatalf("Plan returned %d decisions, want 2", len(result.Decisions))
	}
	first := result.Decisions[0].Node.GetObjectMeta().Name
	second := result.Decisions[1].Node.GetObjectMeta().Name
	if first == second {
		t.Errorf("both replicas were placed on %q, want spread", first)
	}
}

func TestPlanIsDeterministic(t *testing.T) {
	scheduler := New(Options{})
	nodes := []NodeInfo{
		readyNode("node-b", 8000, 16, nil),
		readyNode("node-a", 8000, 16, nil),
	}
	frame := &Frame{Workload: workload(1, "1", "1Gi"), Nodes: nodes}
	first, err := scheduler.Plan(frame)
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	second, err := scheduler.Plan(frame)
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	if first.Decisions[0].Node.GetObjectMeta().Name != second.Decisions[0].Node.GetObjectMeta().Name {
		t.Errorf("plans differ: %q vs %q", first.Decisions[0].Node.GetObjectMeta().Name, second.Decisions[0].Node.GetObjectMeta().Name)
	}
	if first.Decisions[0].Node.GetObjectMeta().Name != "node-a" {
		t.Errorf("tie break chose %q, want node-a (lowest name)", first.Decisions[0].Node.GetObjectMeta().Name)
	}
}

func TestPlanKeepsExistingOrdinals(t *testing.T) {
	scheduler := New(Options{})
	node := readyNode("node-a", 8000, 16, nil)
	existing := &v1.Allocation{Spec: v1.AllocationSpec{Ordinal: 0, WorkloadName: "survival"}}
	result, err := scheduler.Plan(&Frame{
		Workload:            workload(2, "1", "1Gi"),
		Nodes:               []NodeInfo{node},
		ExistingAllocations: []*v1.Allocation{existing},
	})
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	if len(result.Decisions) != 1 {
		t.Fatalf("Plan returned %d decisions, want 1 (ordinal 0 already placed)", len(result.Decisions))
	}
	if result.Decisions[0].Ordinal != 1 {
		t.Errorf("planned ordinal = %d, want 1", result.Decisions[0].Ordinal)
	}
}

func TestNewAllocationCopiesWorkloadSpec(t *testing.T) {
	wl := workload(1, "4", "8Gi")
	wl.ObjectMeta.UID = "uid-1"
	wl.ObjectMeta.Generation = 3
	wl.Spec.Server = v1.ServerSpec{Version: "1.21.11", Port: 25565, EULA: true}
	wl.Spec.Files = []v1.ContentFile{{Path: "server.properties", Text: "view-distance=8\n"}}
	wl.Spec.Plugins = []v1.ContentFile{{Path: "LuckPerms.jar", URL: "https://example.invalid/LuckPerms.jar", SHA256: "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"}}
	node := readyNode("node-a", 8000, 16, nil)
	allocation := NewAllocation(wl, Decision{Ordinal: 1, Node: node.Node})
	if allocation.ObjectMeta.Name != "survival-1" {
		t.Errorf("name = %q, want survival-1", allocation.ObjectMeta.Name)
	}
	if allocation.Spec.NodeName != "node-a" || allocation.Spec.WorkloadName != "survival" {
		t.Errorf("spec binding = %+v", allocation.Spec)
	}
	if allocation.Spec.Server.Version != "1.21.11" {
		t.Errorf("server version = %q, want 1.21.11", allocation.Spec.Server.Version)
	}
	if len(allocation.Spec.Files) != 1 || allocation.Spec.Files[0].Path != "server.properties" {
		t.Errorf("files = %+v", allocation.Spec.Files)
	}
	if len(allocation.Spec.Plugins) != 1 || allocation.Spec.Plugins[0].Path != "LuckPerms.jar" {
		t.Errorf("plugins = %+v", allocation.Spec.Plugins)
	}
	allocation.Spec.Files[0].Path = "changed"
	if wl.Spec.Files[0].Path != "server.properties" {
		t.Error("allocation files alias workload files")
	}
	if allocation.Spec.WorkloadGeneration != 3 {
		t.Errorf("workloadGeneration = %d, want 3", allocation.Spec.WorkloadGeneration)
	}
	if len(allocation.ObjectMeta.OwnerReferences) != 1 || allocation.ObjectMeta.OwnerReferences[0].UID != "uid-1" {
		t.Errorf("owner references = %+v, want one pointing at uid-1", allocation.ObjectMeta.OwnerReferences)
	}
}
