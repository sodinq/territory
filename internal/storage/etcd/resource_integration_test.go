//go:build etcdtest

package etcd_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/sodinq/territory/api/v1"
	"github.com/sodinq/territory/internal/resource"
)

func TestIntegrationWatchRelistsAfterCompaction(t *testing.T) {
	store := newStore(t)
	ctx := t.Context()
	resources := resource.NewClient(store)
	name := fmt.Sprintf("compact-resume-%d", time.Now().UnixNano())

	workload := &v1.Workload{TypeMeta: v1.TypeMeta{APIVersion: v1.GroupVersion, Kind: v1.KindWorkload}}
	workload.ObjectMeta.Name = name
	workload.Spec.Runtime = "minecraft.paper"
	workload.Spec.Replicas = 1
	workload.Spec.Server.Version = "1.21.11"
	workload.Spec.Server.EULA = true
	created, err := resources.Create(ctx, workload)
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	oldRevision := created.Revision
	latest := created.Revision
	for i := range 3 {
		current, err := resources.Get(ctx, v1.KindWorkload, name)
		if err != nil {
			t.Fatalf("get %d: %v", i, err)
		}
		object := current.Object.(*v1.Workload)
		object.Spec.Server.MOTD = fmt.Sprintf("rev-%d", i)
		updated, err := resources.Update(ctx, object, current.Revision)
		if err != nil {
			t.Fatalf("update %d: %v", i, err)
		}
		latest = updated.Revision
	}
	if err := store.Compact(ctx, latest); err != nil {
		t.Fatalf("Compact: %v", err)
	}

	// A watcher resumed from the compacted history closes instead of hanging;
	// the documented recovery is to re-list and watch from the newest revision.
	events, stop, err := resources.Watch(ctx, v1.KindWorkload, resource.WatchOptions{AfterRevision: oldRevision})
	if err != nil {
		t.Fatalf("Watch from old revision: %v", err)
	}
	closed := false
	deadline := time.After(10 * time.Second)
	for !closed {
		select {
		case _, open := <-events:
			if !open {
				closed = true
			}
		case <-deadline:
			stop()
			t.Fatal("watch from a compacted revision never closed")
		}
	}
	stop()

	snapshots, err := resources.List(ctx, v1.KindWorkload, resource.ListOptions{})
	if err != nil {
		t.Fatalf("re-list: %v", err)
	}
	var newest int64
	found := false
	for _, snapshot := range snapshots {
		if snapshot.Name() == name {
			found = true
		}
		if snapshot.Revision > newest {
			newest = snapshot.Revision
		}
	}
	if !found {
		t.Fatalf("re-list did not include %s", name)
	}
	events, stop, err = resources.Watch(ctx, v1.KindWorkload, resource.WatchOptions{AfterRevision: newest})
	if err != nil {
		t.Fatalf("Watch after re-list: %v", err)
	}
	defer stop()
	current, err := resources.Get(ctx, v1.KindWorkload, name)
	if err != nil {
		t.Fatalf("get for update: %v", err)
	}
	object := current.Object.(*v1.Workload)
	object.Spec.Server.MOTD = "after-compaction"
	if _, err := resources.Update(ctx, object, current.Revision); err != nil {
		t.Fatalf("update after re-list: %v", err)
	}
	select {
	case event := <-events:
		if event.Snapshot == nil || event.Snapshot.Name() != name {
			t.Fatalf("event after resume = %+v", event)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("no event after re-list and watch")
	}
}
