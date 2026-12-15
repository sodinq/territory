package storage

import (
	"context"
	"errors"
	"testing"
)

func TestKeyForLayout(t *testing.T) {
	tests := []struct {
		kind    string
		name    string
		section Section
		want    string
	}{
		{"Node", "node-01", SectionObject, "/territory/nodes/node-01"},
		{"nodes", "node-01", SectionStatus, "/territory/nodes/node-01/status"},
		{"Node", "node-01", SectionLease, "/territory/nodes/node-01/lease"},
		{"Workload", "survival", SectionObject, "/territory/workloads/survival"},
		{"Allocation", "survival-0", SectionStatus, "/territory/allocations/survival-0/status"},
		{"BootstrapToken", "abc123", SectionObject, "/territory/bootstraptokens/abc123"},
	}
	for _, tc := range tests {
		got, err := KeyFor(tc.kind, tc.name, tc.section)
		if err != nil {
			t.Fatalf("KeyFor(%q, %q, %q): %v", tc.kind, tc.name, tc.section, err)
		}
		if got != tc.want {
			t.Errorf("KeyFor(%q, %q, %q) = %q, want %q", tc.kind, tc.name, tc.section, got, tc.want)
		}
	}
}

func TestKeyForRejectsBadInput(t *testing.T) {
	if _, err := KeyFor("Workload", "Not Valid", SectionObject); err == nil {
		t.Error("KeyFor accepted an invalid name")
	}
	if _, err := KeyFor("Nope", "survival", SectionObject); err == nil {
		t.Error("KeyFor accepted an unknown kind")
	}
}

func TestParseKeySeparatesSections(t *testing.T) {
	prefix, err := PrefixFor("Node", SectionObject)
	if err != nil {
		t.Fatalf("PrefixFor: %v", err)
	}
	tests := []struct {
		key     string
		name    string
		section Section
		ok      bool
	}{
		{"/territory/nodes/node-01", "node-01", SectionObject, true},
		{"/territory/nodes/node-01/status", "node-01", SectionStatus, true},
		{"/territory/nodes/node-01/lease", "node-01", SectionLease, true},
		{"/territory/nodes/", "", "", false},
		{"/territory/nodes/node-01/unknown", "", "", false},
		{"/territory/workloads/survival", "", "", false},
	}
	for _, tc := range tests {
		name, section, ok := ParseKey(prefix, tc.key)
		if ok != tc.ok || name != tc.name || section != tc.section {
			t.Errorf("ParseKey(%q) = (%q, %q, %v), want (%q, %q, %v)", tc.key, name, section, ok, tc.name, tc.section, tc.ok)
		}
	}
}

func TestMemStoreSectionsAreIsolated(t *testing.T) {
	ctx := t.Context()
	store := NewMemStore()
	defer store.Close()

	if _, err := store.Put(ctx, Ref{Kind: "Node", Name: "node-01", Section: SectionObject}, []byte(`{"spec":1}`), PutOptions{}); err != nil {
		t.Fatalf("Put object: %v", err)
	}
	if _, err := store.Put(ctx, Ref{Kind: "Node", Name: "node-01", Section: SectionStatus}, []byte(`{"status":1}`), PutOptions{}); err != nil {
		t.Fatalf("Put status: %v", err)
	}

	objects, err := store.List(ctx, ListRef{Kind: "Node", Section: SectionObject})
	if err != nil {
		t.Fatalf("List objects: %v", err)
	}
	if len(objects) != 1 {
		t.Fatalf("object list returned %d records, want 1", len(objects))
	}
	statuses, err := store.List(ctx, ListRef{Kind: "Node", Section: SectionStatus})
	if err != nil {
		t.Fatalf("List statuses: %v", err)
	}
	if len(statuses) != 1 {
		t.Fatalf("status list returned %d records, want 1", len(statuses))
	}
	if string(statuses[0].Data) != `{"status":1}` {
		t.Errorf("status record = %s", statuses[0].Data)
	}
}

func TestMemStoreOptimisticConcurrency(t *testing.T) {
	ctx := t.Context()
	store := NewMemStore()
	defer store.Close()
	ref := Ref{Kind: "Workload", Name: "survival", Section: SectionObject}

	first, err := store.Put(ctx, ref, []byte(`{"v":1}`), PutOptions{CreateOnly: true})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if _, err := store.Put(ctx, ref, []byte(`{"v":2}`), PutOptions{CreateOnly: true}); !errors.Is(err, ErrAlreadyExists) {
		t.Fatalf("create-only over existing record error = %v, want ErrAlreadyExists", err)
	}
	if _, err := store.Put(ctx, ref, []byte(`{"v":2}`), PutOptions{ExpectRevision: first.Revision + 1}); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale write error = %v, want ErrConflict", err)
	}
	second, err := store.Put(ctx, ref, []byte(`{"v":2}`), PutOptions{ExpectRevision: first.Revision})
	if err != nil {
		t.Fatalf("write with correct revision: %v", err)
	}
	if second.Revision <= first.Revision {
		t.Errorf("revision did not advance: %d -> %d", first.Revision, second.Revision)
	}
	if second.CreateRevision != first.CreateRevision {
		t.Errorf("create revision changed: %d -> %d", first.CreateRevision, second.CreateRevision)
	}
}

func TestMemStoreReportsMissingRecords(t *testing.T) {
	ctx := t.Context()
	store := NewMemStore()
	defer store.Close()

	ref := Ref{Kind: "Node", Name: "ghost", Section: SectionObject}
	if _, err := store.Get(ctx, ref); !errors.Is(err, ErrNotFound) {
		t.Errorf("Get error = %v, want ErrNotFound", err)
	}
	if err := store.Delete(ctx, ref, DeleteOptions{}); !errors.Is(err, ErrNotFound) {
		t.Errorf("Delete error = %v, want ErrNotFound", err)
	}
}

func TestMemStoreCreateAllIsAtomic(t *testing.T) {
	ctx := context.Background()
	store := NewMemStore()
	defer store.Close()

	first := TxnPut{Ref: Ref{Kind: "Allocation", Name: "survival-0", Section: SectionObject}, Data: []byte(`{"n":0}`)}
	second := TxnPut{Ref: Ref{Kind: "Allocation", Name: "survival-1", Section: SectionObject}, Data: []byte(`{"n":1}`)}
	records, err := store.CreateAll(ctx, []TxnPut{first, second})
	if err != nil {
		t.Fatalf("CreateAll: %v", err)
	}
	if len(records) != 2 || records[0].Revision == records[1].Revision {
		t.Fatalf("records = %+v, want two with distinct revisions", records)
	}

	// One pre-existing key fails the whole batch: nothing new appears.
	third := TxnPut{Ref: Ref{Kind: "Allocation", Name: "survival-2", Section: SectionObject}, Data: []byte(`{"n":2}`)}
	if _, err := store.CreateAll(ctx, []TxnPut{first, third}); !errors.Is(err, ErrAlreadyExists) {
		t.Fatalf("colliding batch error = %v, want ErrAlreadyExists", err)
	}
	if _, err := store.Get(ctx, third.Ref); !errors.Is(err, ErrNotFound) {
		t.Errorf("survival-2 was written by a failed batch: %v", err)
	}

	// A successful batch is visible to a watcher as individual ADDED events.
	watcher, err := store.Watch(ctx, ListRef{Kind: "Allocation", Section: SectionObject}, 0)
	if err != nil {
		t.Fatalf("Watch: %v", err)
	}
	defer watcher.Stop()
	fourth := TxnPut{Ref: Ref{Kind: "Allocation", Name: "survival-3", Section: SectionObject}, Data: []byte(`{"n":3}`)}
	if _, err := store.CreateAll(ctx, []TxnPut{fourth}); err != nil {
		t.Fatalf("CreateAll: %v", err)
	}
	select {
	case event := <-watcher.Events():
		if event.Type != EventAdded || event.Record.Key != "/territory/allocations/survival-3" {
			t.Errorf("event = %+v", event)
		}
	default:
		t.Error("no watch event for a batch create")
	}
}

func TestMemStoreWatch(t *testing.T) {
	ctx := t.Context()
	store := NewMemStore()
	defer store.Close()

	watcher, err := store.Watch(ctx, ListRef{Kind: "Workload", Section: SectionObject}, 0)
	if err != nil {
		t.Fatalf("Watch: %v", err)
	}
	defer watcher.Stop()

	ref := Ref{Kind: "Workload", Name: "survival", Section: SectionObject}
	if _, err := store.Put(ctx, ref, []byte(`{"v":1}`), PutOptions{}); err != nil {
		t.Fatalf("Put: %v", err)
	}
	if _, err := store.Put(ctx, ref, []byte(`{"v":2}`), PutOptions{}); err != nil {
		t.Fatalf("Put: %v", err)
	}
	if err := store.Delete(ctx, ref, DeleteOptions{}); err != nil {
		t.Fatalf("Delete: %v", err)
	}

	want := []EventType{EventAdded, EventModified, EventDeleted}
	for i, expected := range want {
		select {
		case ev := <-watcher.Events():
			if ev.Type != expected {
				t.Fatalf("event %d type = %q, want %q", i, ev.Type, expected)
			}
			if ev.Type == EventDeleted && string(ev.PrevData) != `{"v":2}` {
				t.Errorf("delete event PrevData = %s, want {\"v\":2}", ev.PrevData)
			}
		case <-ctx.Done():
			t.Fatal("timed out waiting for event")
		}
	}

	watcher.Stop()
	if _, open := <-watcher.Events(); open {
		t.Error("event channel still open after Stop")
	}
}
