//go:build etcdtest

package etcd_test

import (
	"strings"
	"testing"

	"github.com/sodinq/territory/internal/storage"
	"github.com/sodinq/territory/internal/storage/etcd"
)

func TestIntegrationBackupDumpRestore(t *testing.T) {
	store := newStore(t)
	ctx := t.Context()

	first := storage.Ref{Kind: "Workload", Name: "backup-survival", Section: storage.SectionObject}
	second := storage.Ref{Kind: "Node", Name: "backup-node", Section: storage.SectionLease}
	if _, err := store.Put(ctx, first, []byte(`{"kind":"Workload","metadata":{"name":"backup-survival"}}`), storage.PutOptions{}); err != nil {
		t.Fatalf("put workload: %v", err)
	}
	if _, err := store.Put(ctx, second, []byte(`{"holder":"backup-node"}`), storage.PutOptions{}); err != nil {
		t.Fatalf("put lease: %v", err)
	}

	records, err := store.Dump(ctx)
	if err != nil {
		t.Fatalf("Dump: %v", err)
	}
	byKey := map[string]storage.Record{}
	for _, record := range records {
		byKey[record.Key] = record
	}
	workloadRecord, ok := byKey["/territory/workloads/backup-survival"]
	if !ok || !strings.Contains(string(workloadRecord.Data), "backup-survival") {
		t.Fatalf("dump lacks the workload record: %+v", records)
	}
	if _, ok := byKey["/territory/nodes/backup-node/lease"]; !ok {
		t.Fatalf("dump lacks the lease record: %+v", records)
	}

	// Wipe everything under /territory, then write the records back raw.
	removed, err := store.DeleteAll(ctx)
	if err != nil {
		t.Fatalf("DeleteAll: %v", err)
	}
	if removed < 2 {
		t.Errorf("DeleteAll removed %d records, want at least 2", removed)
	}
	if after, _ := store.Dump(ctx); len(after) != 0 {
		t.Errorf("dump after DeleteAll = %+v, want empty", after)
	}
	for _, record := range records {
		if err := store.PutRaw(ctx, record.Key, record.Data); err != nil {
			t.Fatalf("PutRaw %s: %v", record.Key, err)
		}
	}
	got, err := store.Get(ctx, first)
	if err != nil {
		t.Fatalf("get restored workload: %v", err)
	}
	if string(got.Data) != string(workloadRecord.Data) {
		t.Errorf("restored data = %s, want %s", got.Data, workloadRecord.Data)
	}
	if err := store.PutRaw(ctx, "/elsewhere/key", []byte(`{}`)); err == nil {
		t.Error("PutRaw accepted a key outside /territory")
	}
	// Leave the cluster clean for the next integration test.
	if _, err := store.DeleteAll(ctx); err != nil {
		t.Fatalf("final DeleteAll: %v", err)
	}
}

var _ storage.BackupStore = (*etcd.Store)(nil)
