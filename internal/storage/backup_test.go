package storage

import (
	"strings"
	"testing"
	"time"
)

func TestMemStoreDumpPutRawDeleteAll(t *testing.T) {
	ctx := t.Context()
	store := NewMemStore()
	t.Cleanup(func() { _ = store.Close() })
	if _, err := store.Put(ctx, Ref{Kind: "Workload", Name: "survival", Section: SectionObject}, []byte(`{"kind":"Workload"}`), PutOptions{}); err != nil {
		t.Fatalf("put workload: %v", err)
	}
	if _, err := store.Put(ctx, Ref{Kind: "Node", Name: "node-01", Section: SectionLease}, []byte(`{"holder":"node-01"}`), PutOptions{}); err != nil {
		t.Fatalf("put lease: %v", err)
	}

	records, err := store.Dump(ctx)
	if err != nil {
		t.Fatalf("Dump: %v", err)
	}
	if len(records) != 2 {
		t.Fatalf("Dump returned %d records, want 2", len(records))
	}
	if records[0].Key != "/territory/nodes/node-01/lease" || records[1].Key != "/territory/workloads/survival" {
		t.Errorf("dump order = %q, %q", records[0].Key, records[1].Key)
	}

	// Watchers see the wipe and the restored writes.
	watcher, err := store.Watch(ctx, ListRef{Kind: "Workload", Section: SectionObject}, 0)
	if err != nil {
		t.Fatalf("Watch: %v", err)
	}
	defer watcher.Stop()
	removed, err := store.DeleteAll(ctx)
	if err != nil {
		t.Fatalf("DeleteAll: %v", err)
	}
	if removed != 2 {
		t.Errorf("DeleteAll removed %d, want 2", removed)
	}
	if records, _ := store.Dump(ctx); len(records) != 0 {
		t.Errorf("dump after DeleteAll = %+v, want empty", records)
	}
	expectEvent(t, watcher, func(ev Event) bool {
		return ev.Type == EventDeleted && ev.Record.Key == "/territory/workloads/survival" && strings.Contains(string(ev.PrevData), "Workload")
	})

	if err := store.PutRaw(ctx, "/territory/workloads/restored", []byte(`{"kind":"Workload"}`)); err != nil {
		t.Fatalf("PutRaw: %v", err)
	}
	expectEvent(t, watcher, func(ev Event) bool {
		return ev.Type == EventAdded && ev.Record.Key == "/territory/workloads/restored"
	})
	if err := store.PutRaw(ctx, "/territory/workloads/restored", []byte(`{"kind":"Workload","x":1}`)); err != nil {
		t.Fatalf("PutRaw replace: %v", err)
	}
	expectEvent(t, watcher, func(ev Event) bool {
		return ev.Type == EventModified && ev.Record.Key == "/territory/workloads/restored"
	})

	if err := store.PutRaw(ctx, "/outside/key", []byte(`{}`)); err == nil || !strings.Contains(err.Error(), "outside /territory") {
		t.Errorf("PutRaw outside root error = %v", err)
	}
	if records, _ := store.Dump(ctx); len(records) != 1 || records[0].Key != "/territory/workloads/restored" {
		t.Errorf("dump after restore = %+v", records)
	}
}

func expectEvent(t *testing.T, watcher Watcher, match func(Event) bool) {
	t.Helper()
	deadline := time.After(2 * time.Second)
	for {
		select {
		case ev := <-watcher.Events():
			if match(ev) {
				return
			}
		case <-deadline:
			t.Fatal("expected watch event did not arrive")
		}
	}
}
