package audit

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sodinq/territory/api/v1"
	"github.com/sodinq/territory/internal/resource"
	"github.com/sodinq/territory/internal/storage"
)

type blockingStore struct {
	storage.Store
	entered chan struct{}
	gate    chan struct{}
	once    sync.Once
}

func (b *blockingStore) Put(ctx context.Context, ref storage.Ref, data []byte, opts storage.PutOptions) (*storage.Record, error) {
	if ref.Kind == v1.KindAuditRecord {
		b.once.Do(func() { close(b.entered) })
		<-b.gate
	}
	return b.Store.Put(ctx, ref, data, opts)
}

func TestRecorderWritesAuditRecord(t *testing.T) {
	store := storage.NewMemStore()
	t.Cleanup(func() { _ = store.Close() })
	resources := resource.NewClient(store)
	r := NewRecorder(resources, Options{QueueSize: 8})
	t.Cleanup(r.Close)

	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	if !r.Record(NewRecord(now, "ops", "create", v1.KindWorkload, "survival", 201, "10.0.0.5", "req-1", "/apis/x/workloads")) {
		t.Fatal("Record rejected on an empty queue")
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		snapshots, err := resources.List(t.Context(), v1.KindAuditRecord, resource.ListOptions{})
		if err != nil {
			t.Fatalf("list audit: %v", err)
		}
		if len(snapshots) == 1 {
			record := snapshots[0].Object.(*v1.AuditRecord)
			if record.Spec.User != "ops" || record.Spec.Verb != "create" || record.Spec.Outcome != v1.AuditOutcomeSuccess || record.Spec.Code != 201 {
				t.Fatalf("record = %+v", record.Spec)
			}
			if record.Name == "" || record.Spec.Time.Time != now {
				t.Fatalf("record identity = %q time = %v", record.Name, record.Spec.Time.Time)
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("audit record was not written; got %d records", len(snapshots))
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestRecorderDropsWhenQueueFull(t *testing.T) {
	store := storage.NewMemStore()
	t.Cleanup(func() { _ = store.Close() })
	blocking := &blockingStore{Store: store, entered: make(chan struct{}), gate: make(chan struct{})}
	r := NewRecorder(resource.NewClient(blocking), Options{QueueSize: 1})
	var hooks atomic.Int64
	r.AddDropHook(func() { hooks.Add(1) })

	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	if !r.Record(NewRecord(now, "ops", "create", v1.KindWorkload, "one", 201, "", "", "")) {
		t.Fatal("first record should queue")
	}
	select {
	case <-blocking.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("worker never started writing the first record")
	}
	if !r.Record(NewRecord(now, "ops", "create", v1.KindWorkload, "two", 201, "", "", "")) {
		t.Fatal("second record should fill the queue")
	}
	if r.Record(NewRecord(now, "ops", "create", v1.KindWorkload, "three", 201, "", "", "")) {
		t.Fatal("third record should be dropped while the queue is full")
	}
	if got := r.Dropped(); got != 1 {
		t.Fatalf("Dropped = %d, want 1", got)
	}
	if got := hooks.Load(); got != 1 {
		t.Fatalf("drop hooks called %d times, want 1", got)
	}
	close(blocking.gate)
	r.Close()
}

func TestNewRecordOutcomeAndName(t *testing.T) {
	now := time.Date(2026, 12, 18, 12, 0, 0, 123, time.UTC)
	failed := NewRecord(now, "u", "delete", v1.KindNode, "node-01", 403, "10.0.0.5", "id", "detail")
	if failed.Spec.Outcome != v1.AuditOutcomeFailure {
		t.Fatalf("403 outcome = %q", failed.Spec.Outcome)
	}
	if err := v1.ValidateName(failed.Name); err != nil {
		t.Fatalf("record name %q is not a valid object name: %v", failed.Name, err)
	}
	other := NewRecord(now, "u", "delete", v1.KindNode, "node-01", 403, "", "", "")
	if other.Name == failed.Name {
		t.Fatalf("two records at the same instant got the same name")
	}
	if failed.Name > other.Name && failed.Name[:19] != other.Name[:19] {
		t.Fatalf("names do not share the timestamp prefix: %q %q", failed.Name, other.Name)
	}
}
