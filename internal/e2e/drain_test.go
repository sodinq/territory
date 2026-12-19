package e2e

import (
	"strings"
	"testing"
	"time"

	"github.com/sodinq/territory/api/v1"
	"github.com/sodinq/territory/internal/resource"
	"github.com/sodinq/territory/internal/storage"
)

func createDrainNode(t *testing.T, resources *resource.Client, name string) {
	t.Helper()
	node := &v1.Node{TypeMeta: v1.TypeMeta{APIVersion: v1.GroupVersion, Kind: v1.KindNode}}
	node.ObjectMeta.Name = name
	node.Spec.Capacity = v1.NodeCapacity{CPUMillicores: 8000, MemoryBytes: 16 << 30}
	if _, err := resources.Create(t.Context(), node); err != nil {
		t.Fatalf("create node %s: %v", name, err)
	}
}

func createDrainWorkload(t *testing.T, resources *resource.Client, name string, replicas int32) {
	t.Helper()
	workload := &v1.Workload{TypeMeta: v1.TypeMeta{APIVersion: v1.GroupVersion, Kind: v1.KindWorkload}}
	workload.ObjectMeta.Name = name
	workload.Spec.Runtime = "minecraft.paper"
	workload.Spec.Replicas = replicas
	workload.Spec.Server = v1.ServerSpec{Version: "1.21.11", EULA: true}
	if _, err := resources.Create(t.Context(), workload); err != nil {
		t.Fatalf("create workload %s: %v", name, err)
	}
}

func createRunningAllocation(t *testing.T, resources *resource.Client, allocationName, workloadName, nodeName string) {
	t.Helper()
	allocation := &v1.Allocation{TypeMeta: v1.TypeMeta{APIVersion: v1.GroupVersion, Kind: v1.KindAllocation}}
	allocation.ObjectMeta.Name = allocationName
	allocation.Spec.WorkloadName = workloadName
	allocation.Spec.NodeName = nodeName
	allocation.Spec.Ordinal = 0
	allocation.Spec.Runtime = "minecraft.paper"
	snapshot, err := resources.Create(t.Context(), allocation)
	if err != nil {
		t.Fatalf("create allocation %s: %v", allocationName, err)
	}
	created := snapshot.Object.(*v1.Allocation)
	created.Status.Phase = v1.AllocationPhaseRunning
	created.Status.Conditions = []v1.Condition{{Type: v1.ConditionReady, Status: v1.ConditionTrue, Reason: "Ready"}}
	if _, err := resources.UpdateStatus(t.Context(), created, 0); err != nil {
		t.Fatalf("mark allocation %s running: %v", allocationName, err)
	}
}

func nodeCordoned(t *testing.T, resources *resource.Client, name string) bool {
	t.Helper()
	snapshot, err := resources.Get(t.Context(), v1.KindNode, name)
	if err != nil {
		t.Fatalf("get node %s: %v", name, err)
	}
	return snapshot.Object.(*v1.Node).Spec.Unschedulable
}

func TestCordonAndUncordon(t *testing.T) {
	resources, server := resetFixture(t)
	createDrainNode(t, resources, "node-01")
	dir := t.TempDir()

	out, err := runCLI(t, server, dir, "cordon", "node", "node-01")
	if err != nil || !strings.Contains(out, `node "node-01" cordoned`) {
		t.Fatalf("cordon: err=%v out=%s", err, out)
	}
	if !nodeCordoned(t, resources, "node-01") {
		t.Fatal("node not cordoned")
	}
	out, err = runCLI(t, server, dir, "cordon", "node-01")
	if err != nil || !strings.Contains(out, "already cordoned") {
		t.Fatalf("second cordon: err=%v out=%s", err, out)
	}
	out, err = runCLI(t, server, dir, "uncordon", "node-01")
	if err != nil || !strings.Contains(out, `node "node-01" uncordoned`) {
		t.Fatalf("uncordon: err=%v out=%s", err, out)
	}
	if nodeCordoned(t, resources, "node-01") {
		t.Fatal("node still cordoned")
	}
	out, err = runCLI(t, server, dir, "uncordon", "node-01")
	if err != nil || !strings.Contains(out, "already uncordoned") {
		t.Fatalf("second uncordon: err=%v out=%s", err, out)
	}
	if _, err := runCLI(t, server, dir, "cordon", "missing"); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("cordon missing node error = %v", err)
	}
}

func TestDrainWaitsForReplacement(t *testing.T) {
	resources, server := resetFixture(t)
	createDrainNode(t, resources, "node-01")
	createDrainNode(t, resources, "node-02")
	createDrainWorkload(t, resources, "survival", 1)
	createRunningAllocation(t, resources, "survival-0", "survival", "node-01")
	dir := t.TempDir()

	replaced := make(chan struct{})
	go func() {
		defer close(replaced)
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			if _, err := resources.Get(t.Context(), v1.KindAllocation, "survival-0"); err == storage.ErrNotFound {
				createRunningAllocation(t, resources, "survival-0", "survival", "node-02")
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
	}()
	out, err := runCLI(t, server, dir, "drain", "node", "node-01", "--timeout", "3s")
	if err != nil {
		t.Fatalf("drain: %v\n%s", err, out)
	}
	if !strings.Contains(out, "evicted 1 allocation") || !strings.Contains(out, "all replacements ready off-node") {
		t.Errorf("drain output = %s", out)
	}
	if !nodeCordoned(t, resources, "node-01") {
		t.Error("drained node is not cordoned")
	}
	<-replaced
	snapshot, err := resources.Get(t.Context(), v1.KindAllocation, "survival-0")
	if err != nil {
		t.Fatalf("get replacement: %v", err)
	}
	if snapshot.Object.(*v1.Allocation).Spec.NodeName != "node-02" {
		t.Errorf("replacement node = %q", snapshot.Object.(*v1.Allocation).Spec.NodeName)
	}
}

func TestDrainTimesOutReportsPendingAndStaysCordoned(t *testing.T) {
	resources, server := resetFixture(t)
	createDrainNode(t, resources, "node-03")
	createDrainWorkload(t, resources, "other", 1)
	createRunningAllocation(t, resources, "other-0", "other", "node-03")
	dir := t.TempDir()

	_, err := runCLI(t, server, dir, "drain", "node-03", "--timeout", "150ms")
	if err == nil {
		t.Fatal("drain without a replacement succeeded")
	}
	for _, want := range []string{"timed out", "node remains cordoned", "other 0/1 ready off-node"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("timeout error %q lacks %q", err, want)
		}
	}
	if !nodeCordoned(t, resources, "node-03") {
		t.Error("timed-out node lost its cordon")
	}
	if _, err := resources.Get(t.Context(), v1.KindAllocation, "other-0"); err != storage.ErrNotFound {
		t.Errorf("evicted allocation still present: %v", err)
	}
	out, err := runCLI(t, server, dir, "drain", "node-03")
	if err != nil || !strings.Contains(out, "no allocations on it") {
		t.Fatalf("idempotent drain rerun: err=%v out=%s", err, out)
	}
}

func TestDrainForceDoesNotWait(t *testing.T) {
	resources, server := resetFixture(t)
	createDrainNode(t, resources, "node-04")
	createDrainWorkload(t, resources, "forced", 1)
	createRunningAllocation(t, resources, "forced-0", "forced", "node-04")
	dir := t.TempDir()

	out, err := runCLI(t, server, dir, "drain", "node", "node-04", "--force")
	if err != nil || !strings.Contains(out, "forced") || !strings.Contains(out, "evicted 1 allocation") {
		t.Fatalf("forced drain: err=%v out=%s", err, out)
	}
	if !nodeCordoned(t, resources, "node-04") {
		t.Error("forced drain did not cordon the node")
	}
}
