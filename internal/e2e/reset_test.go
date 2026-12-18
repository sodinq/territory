package e2e

import (
	"errors"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sodinq/territory/api/v1alpha1"
	"github.com/sodinq/territory/internal/api"
	"github.com/sodinq/territory/internal/resource"
	"github.com/sodinq/territory/internal/storage"
)

func resetFixture(t *testing.T) (*resource.Client, string) {
	t.Helper()
	store := storage.NewMemStore()
	t.Cleanup(func() { _ = store.Close() })
	resources := resource.NewClient(store)
	server, err := api.New(api.Options{Addr: "127.0.0.1:0", Resources: resources, Insecure: true})
	if err != nil {
		t.Fatalf("api.New: %v", err)
	}
	httpServer := httptest.NewServer(server.Handler())
	t.Cleanup(httpServer.Close)
	return resources, httpServer.URL
}

func createResetNode(t *testing.T, resources *resource.Client, name string) {
	t.Helper()
	node := &v1alpha1.Node{TypeMeta: v1alpha1.TypeMeta{APIVersion: v1alpha1.GroupVersion, Kind: v1alpha1.KindNode}}
	node.ObjectMeta.Name = name
	if _, err := resources.Create(t.Context(), node); err != nil {
		t.Fatalf("create node %s: %v", name, err)
	}
	if _, err := resources.PutLease(t.Context(), name, &v1alpha1.Lease{HolderIdentity: name + "/session", RenewTime: v1alpha1.Now(), DurationSeconds: 40}); err != nil {
		t.Fatalf("put lease %s: %v", name, err)
	}
}

func createResetAllocation(t *testing.T, resources *resource.Client, name, nodeName string, phase v1alpha1.AllocationPhase) {
	t.Helper()
	allocation := &v1alpha1.Allocation{TypeMeta: v1alpha1.TypeMeta{APIVersion: v1alpha1.GroupVersion, Kind: v1alpha1.KindAllocation}}
	allocation.ObjectMeta.Name = name
	allocation.Spec = v1alpha1.AllocationSpec{WorkloadName: "alpha", NodeName: nodeName, Runtime: "minecraft.paper"}
	snapshot, err := resources.Create(t.Context(), allocation)
	if err != nil {
		t.Fatalf("create allocation %s: %v", name, err)
	}
	if phase == "" {
		return
	}
	object := snapshot.Object.(*v1alpha1.Allocation)
	object.Status.Phase = phase
	if _, err := resources.UpdateStatus(t.Context(), object, 0); err != nil {
		t.Fatalf("set phase of %s: %v", name, err)
	}
}

func TestResetNodeThroughTrctl(t *testing.T) {
	resources, server := resetFixture(t)
	ctx := t.Context()
	dir := t.TempDir()

	createResetNode(t, resources, "node-01")
	createResetNode(t, resources, "node-02")
	createResetAllocation(t, resources, "alpha-0", "node-01", v1alpha1.AllocationPhaseRunning)
	createResetAllocation(t, resources, "alpha-2", "node-01", v1alpha1.AllocationPhasePreparing)
	createResetAllocation(t, resources, "alpha-1", "node-01", v1alpha1.AllocationPhaseSucceeded)
	createResetAllocation(t, resources, "beta-0", "node-02", v1alpha1.AllocationPhaseRunning)

	// Active allocations block a reset without --force, and stay put.
	_, err := runCLI(t, server, dir, "reset", "node", "node-01")
	if err == nil {
		t.Fatal("reset succeeded with active allocations")
	}
	for _, want := range []string{`node "node-01"`, "2 active allocation(s): alpha-0, alpha-2", "--force"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error = %q, want it to contain %q", err, want)
		}
	}
	if _, err := resources.Get(ctx, v1alpha1.KindNode, "node-01"); err != nil {
		t.Errorf("node disappeared on a refused reset: %v", err)
	}
	if _, err := resources.Get(ctx, v1alpha1.KindAllocation, "alpha-0"); err != nil {
		t.Errorf("allocation disappeared on a refused reset: %v", err)
	}

	// --force deletes the node's allocations, the node and its lease; other
	// nodes are untouched.
	out, err := runCLI(t, server, dir, "reset", "node", "node-01", "--force")
	if err != nil {
		t.Fatalf("reset --force: %v\n%s", err, out)
	}
	if !strings.Contains(out, `reset node "node-01": deleted 3 allocation(s), removed the node and its lease`) {
		t.Errorf("reset output = %q", out)
	}
	if _, err := resources.Get(ctx, v1alpha1.KindNode, "node-01"); !errors.Is(err, storage.ErrNotFound) {
		t.Errorf("node-01 after reset error = %v, want ErrNotFound", err)
	}
	if _, _, err := resources.GetLease(ctx, "node-01"); !errors.Is(err, storage.ErrNotFound) {
		t.Errorf("node-01 lease after reset error = %v, want ErrNotFound", err)
	}
	for _, name := range []string{"alpha-0", "alpha-1", "alpha-2"} {
		if _, err := resources.Get(ctx, v1alpha1.KindAllocation, name); !errors.Is(err, storage.ErrNotFound) {
			t.Errorf("allocation %s after reset error = %v, want ErrNotFound", name, err)
		}
	}
	if _, err := resources.Get(ctx, v1alpha1.KindNode, "node-02"); err != nil {
		t.Errorf("node-02 was touched by node-01's reset: %v", err)
	}
	if _, _, err := resources.GetLease(ctx, "node-02"); err != nil {
		t.Errorf("node-02 lease was touched: %v", err)
	}
	if _, err := resources.Get(ctx, v1alpha1.KindAllocation, "beta-0"); err != nil {
		t.Errorf("beta-0 on node-02 was touched: %v", err)
	}

	// A node with only finished allocations resets without --force.
	createResetNode(t, resources, "node-03")
	createResetAllocation(t, resources, "done-0", "node-03", v1alpha1.AllocationPhaseFailed)
	out, err = runCLI(t, server, dir, "reset", "node", "node-03")
	if err != nil {
		t.Fatalf("reset node with terminal allocation: %v\n%s", err, out)
	}
	if !strings.Contains(out, `reset node "node-03": deleted 1 allocation(s)`) {
		t.Errorf("reset output = %q", out)
	}

	// Resetting a node that is not registered is a clear error.
	_, err = runCLI(t, server, dir, "reset", "node", "ghost")
	if err == nil || !strings.Contains(err.Error(), `node "ghost" not found`) {
		t.Errorf("reset of an unknown node error = %v", err)
	}
}
