package scheduler

import (
	"errors"
	"testing"

	"github.com/sodinq/territory/api/v1alpha1"
	"github.com/sodinq/territory/internal/resource"
	"github.com/sodinq/territory/internal/storage"
)

func bindFixture(t *testing.T) (*Scheduler, *resource.Client) {
	t.Helper()
	store := storage.NewMemStore()
	t.Cleanup(func() { _ = store.Close() })
	client := resource.NewClient(store)
	return New(Options{Resources: client}), client
}

func TestBindCreatesAllAllocationsInOneBatch(t *testing.T) {
	scheduler, client := bindFixture(t)
	workload := workload(3, "1", "1Gi")
	node := readyNode("node-a", 8000, 16, nil).Node

	created, err := scheduler.Bind(t.Context(), workload, []Decision{
		{Ordinal: 0, Node: node},
		{Ordinal: 1, Node: node},
		{Ordinal: 2, Node: node},
	})
	if err != nil {
		t.Fatalf("Bind: %v", err)
	}
	if len(created) != 3 {
		t.Fatalf("created %d allocations, want 3", len(created))
	}
	for _, allocation := range created {
		if allocation.GetObjectMeta().ResourceVersion == 0 {
			t.Errorf("%s was created without a revision", allocation.GetObjectMeta().Name)
		}
	}
	snapshots, err := client.List(t.Context(), v1alpha1.KindAllocation, resource.ListOptions{})
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(snapshots) != 3 {
		t.Errorf("stored %d allocations, want 3", len(snapshots))
	}
}

// A batch that collides on one ordinal must leave nothing behind: no partial
// replica set, and the existing allocation untouched.
func TestBindIsAllOrNothing(t *testing.T) {
	scheduler, client := bindFixture(t)
	workload := workload(2, "1", "1Gi")
	node := readyNode("node-a", 8000, 16, nil).Node
	if _, err := scheduler.Bind(t.Context(), workload, []Decision{{Ordinal: 0, Node: node}}); err != nil {
		t.Fatalf("first Bind: %v", err)
	}

	_, err := scheduler.Bind(t.Context(), workload, []Decision{
		{Ordinal: 0, Node: node}, // already exists
		{Ordinal: 1, Node: node},
	})
	if !errors.Is(err, storage.ErrAlreadyExists) {
		t.Fatalf("colliding Bind error = %v, want ErrAlreadyExists", err)
	}

	snapshots, err := client.List(t.Context(), v1alpha1.KindAllocation, resource.ListOptions{})
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(snapshots) != 1 {
		t.Errorf("stored %d allocations after a failed batch, want 1", len(snapshots))
	}
	if snapshots[0].Name() != "survival-0" {
		t.Errorf("survivor = %q, want survival-0", snapshots[0].Name())
	}
}

func TestBindSplitsLargeBatches(t *testing.T) {
	scheduler, client := bindFixture(t)
	workload := workload(int32(bindBatchSize+4), "1", "1Gi")
	node := readyNode("node-a", 8000, 16, nil).Node
	decisions := make([]Decision, 0, bindBatchSize+4)
	for ordinal := range int32(bindBatchSize + 4) {
		decisions = append(decisions, Decision{Ordinal: ordinal, Node: node})
	}
	created, err := scheduler.Bind(t.Context(), workload, decisions)
	if err != nil {
		t.Fatalf("Bind: %v", err)
	}
	if len(created) != bindBatchSize+4 {
		t.Fatalf("created %d allocations, want %d", len(created), bindBatchSize+4)
	}
	snapshots, err := client.List(t.Context(), v1alpha1.KindAllocation, resource.ListOptions{})
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(snapshots) != bindBatchSize+4 {
		t.Errorf("stored %d allocations, want %d", len(snapshots), bindBatchSize+4)
	}
}
