//go:build etcdtest

package etcd_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/sodinq/territory/internal/storage"
	"github.com/sodinq/territory/internal/storage/etcd"
)

// The integration test needs a real etcd: point ETCD_ENDPOINT at one, or use
// `just test-etcd` which starts a throwaway container.
func endpoint(t *testing.T) string {
	t.Helper()
	if value := os.Getenv("ETCD_ENDPOINT"); value != "" {
		return value
	}
	return "127.0.0.1:2379"
}

// newStore connects and clears the territory prefix, so every run starts on a
// clean cluster.
func newStore(t *testing.T) *etcd.Store {
	t.Helper()
	store, err := etcd.New(etcd.Config{Endpoints: []string{endpoint(t)}})
	if err != nil {
		t.Fatalf("etcd.New: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := store.KeyCount(ctx); err != nil {
		t.Fatalf("no etcd at %s: %v", endpoint(t), err)
	}
	return store
}

// recordKey resolves the etcd key of a ref, failing the test if it is invalid.
func recordKey(t *testing.T, ref storage.Ref) string {
	t.Helper()
	key, err := ref.Key()
	if err != nil {
		t.Fatalf("Key(%+v): %v", ref, err)
	}
	return key
}

func TestIntegrationCRUDAndPreconditions(t *testing.T) {
	store := newStore(t)
	ctx := t.Context()
	ref := storage.Ref{Kind: "Workload", Name: "survival", Section: storage.SectionObject}
	_ = store.Delete(ctx, ref, storage.DeleteOptions{})

	created, err := store.Put(ctx, ref, []byte(`{"spec":1}`), storage.PutOptions{CreateOnly: true})
	if err != nil {
		t.Fatalf("create-only put: %v", err)
	}
	if _, err := store.Put(ctx, ref, []byte(`{"spec":2}`), storage.PutOptions{CreateOnly: true}); !errors.Is(err, storage.ErrAlreadyExists) {
		t.Fatalf("second create-only error = %v, want ErrAlreadyExists", err)
	}
	if _, err := store.Put(ctx, ref, []byte(`{"spec":2}`), storage.PutOptions{ExpectRevision: created.Revision + 99}); !errors.Is(err, storage.ErrConflict) {
		t.Fatalf("stale update error = %v, want ErrConflict", err)
	}
	updated, err := store.Put(ctx, ref, []byte(`{"spec":2}`), storage.PutOptions{ExpectRevision: created.Revision})
	if err != nil {
		t.Fatalf("update: %v", err)
	}
	got, err := store.Get(ctx, ref)
	if err != nil || string(got.Data) != `{"spec":2}` {
		t.Fatalf("get = %q, %v", got.Data, err)
	}

	if err := store.Delete(ctx, ref, storage.DeleteOptions{ExpectRevision: created.Revision}); !errors.Is(err, storage.ErrConflict) {
		t.Fatalf("stale delete error = %v, want ErrConflict", err)
	}
	if err := store.Delete(ctx, ref, storage.DeleteOptions{ExpectRevision: updated.Revision}); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if _, err := store.Get(ctx, ref); !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("get after delete error = %v, want ErrNotFound", err)
	}
}

func TestIntegrationSectionsAreIsolated(t *testing.T) {
	store := newStore(t)
	ctx := t.Context()
	name := fmt.Sprintf("iso-%d", time.Now().UnixNano())
	object := storage.Ref{Kind: "Allocation", Name: name, Section: storage.SectionObject}
	status := storage.Ref{Kind: "Allocation", Name: name, Section: storage.SectionStatus}
	if _, err := store.Put(ctx, object, []byte(`{"spec":1}`), storage.PutOptions{}); err != nil {
		t.Fatalf("put object: %v", err)
	}
	if _, err := store.Put(ctx, status, []byte(`{"status":1}`), storage.PutOptions{}); err != nil {
		t.Fatalf("put status: %v", err)
	}
	objects, err := store.List(ctx, storage.ListRef{Kind: "Allocation", Section: storage.SectionObject})
	if err != nil {
		t.Fatalf("list objects: %v", err)
	}
	for _, record := range objects {
		if record.Key == recordKey(t, status) {
			t.Fatalf("object list included the status record: %s", record.Key)
		}
	}
	t.Cleanup(func() {
		background := context.Background()
		_ = store.Delete(background, object, storage.DeleteOptions{})
		_ = store.Delete(background, status, storage.DeleteOptions{})
	})
}

func TestIntegrationCreateAllIsAtomic(t *testing.T) {
	store := newStore(t)
	ctx := t.Context()
	suffix := fmt.Sprintf("%d", time.Now().UnixNano())
	first := storage.TxnPut{Ref: storage.Ref{Kind: "Allocation", Name: "a-" + suffix, Section: storage.SectionObject}, Data: []byte(`{"n":0}`)}
	second := storage.TxnPut{Ref: storage.Ref{Kind: "Allocation", Name: "b-" + suffix, Section: storage.SectionObject}, Data: []byte(`{"n":1}`)}
	if _, err := store.CreateAll(ctx, []storage.TxnPut{first, second}); err != nil {
		t.Fatalf("CreateAll: %v", err)
	}
	third := storage.TxnPut{Ref: storage.Ref{Kind: "Allocation", Name: "c-" + suffix, Section: storage.SectionObject}, Data: []byte(`{"n":2}`)}
	if _, err := store.CreateAll(ctx, []storage.TxnPut{first, third}); !errors.Is(err, storage.ErrAlreadyExists) {
		t.Fatalf("colliding batch error = %v, want ErrAlreadyExists", err)
	}
	if _, err := store.Get(ctx, third.Ref); !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("failed batch wrote its second record: %v", err)
	}
	for _, put := range []storage.TxnPut{first, second} {
		_ = store.Delete(ctx, put.Ref, storage.DeleteOptions{})
	}
}

func TestIntegrationWatchResumesAndReportsDeletes(t *testing.T) {
	store := newStore(t)
	ctx := t.Context()
	name := fmt.Sprintf("watch-%d", time.Now().UnixNano())
	ref := storage.Ref{Kind: "Allocation", Name: name, Section: storage.SectionObject}

	watcher, err := store.Watch(ctx, storage.ListRef{Kind: "Allocation", Section: storage.SectionObject}, 0)
	if err != nil {
		t.Fatalf("Watch: %v", err)
	}
	created, err := store.Put(ctx, ref, []byte(`{"v":1}`), storage.PutOptions{})
	if err != nil {
		t.Fatalf("put: %v", err)
	}
	if err := store.Delete(ctx, ref, storage.DeleteOptions{}); err != nil {
		t.Fatalf("delete: %v", err)
	}
	// Drain until the delete for our key arrives; other tests share the
	// cluster and may interleave.
	deadline := time.After(10 * time.Second)
	sawDelete := false
	for !sawDelete {
		select {
		case event := <-watcher.Events():
			if event.Record.Key == recordKey(t, ref) && event.Type == storage.EventDeleted {
				if string(event.PrevData) != `{"v":1}` {
					t.Errorf("delete PrevData = %q, want the last value", event.PrevData)
				}
				sawDelete = true
			}
		case <-deadline:
			t.Fatal("no delete event")
		}
	}
	watcher.Stop()

	// A watch started from an old revision replays what it missed.
	replay, err := store.Watch(ctx, storage.ListRef{Kind: "Allocation", Section: storage.SectionObject}, created.Revision-1)
	if err != nil {
		t.Fatalf("replay Watch: %v", err)
	}
	defer replay.Stop()
	select {
	case event := <-replay.Events():
		if event.Record.Key != recordKey(t, ref) {
			t.Errorf("replayed %s, want %s", event.Record.Key, recordKey(t, ref))
		}
	case <-time.After(10 * time.Second):
		t.Fatal("no replayed event")
	}
}

func TestIntegrationWatchClosesOnCompaction(t *testing.T) {
	store := newStore(t)
	ctx := t.Context()
	ref := storage.Ref{Kind: "Allocation", Name: fmt.Sprintf("compact-%d", time.Now().UnixNano()), Section: storage.SectionObject}
	first, err := store.Put(ctx, ref, []byte(`{"v":1}`), storage.PutOptions{})
	if err != nil {
		t.Fatalf("put: %v", err)
	}
	var latest int64
	for i := range 3 {
		record, err := store.Put(ctx, ref, []byte(fmt.Sprintf(`{"v":%d}`, i+2)), storage.PutOptions{})
		if err != nil {
			t.Fatalf("put %d: %v", i, err)
		}
		latest = record.Revision
	}
	if err := store.Compact(ctx, latest); err != nil {
		t.Fatalf("Compact: %v", err)
	}

	// Watching from the compacted history must close the stream rather than
	// hang or skip events silently: a closed channel is the caller's signal to
	// re-list.
	watcher, err := store.Watch(ctx, storage.ListRef{Kind: "Allocation", Section: storage.SectionObject}, first.Revision)
	if err != nil {
		t.Fatalf("Watch: %v", err)
	}
	defer watcher.Stop()
	deadline := time.After(10 * time.Second)
	for {
		select {
		case _, open := <-watcher.Events():
			if !open {
				_ = store.Delete(ctx, ref, storage.DeleteOptions{})
				return
			}
		case <-deadline:
			t.Fatal("watch over a compacted revision never closed")
		}
	}
}

func TestIntegrationLeaseTTL(t *testing.T) {
	store := newStore(t)
	ctx := t.Context()
	ref := storage.Ref{Kind: "Node", Name: fmt.Sprintf("lease-%d", time.Now().UnixNano()), Section: storage.SectionLease}
	if _, err := store.Put(ctx, ref, []byte(`{"holder":"x"}`), storage.PutOptions{TTL: time.Second}); err != nil {
		t.Fatalf("put with ttl: %v", err)
	}
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := store.Get(ctx, ref); errors.Is(err, storage.ErrNotFound) {
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
	t.Fatal("record with a 1s TTL was still present after 8s")
}
