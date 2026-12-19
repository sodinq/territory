package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sodinq/territory/api/v1"
	"github.com/sodinq/territory/internal/resource"
	"github.com/sodinq/territory/internal/storage"
)

type failingRestoreStore struct {
	*storage.MemStore
	failKey string
	armed   bool
}

func (f *failingRestoreStore) PutRaw(ctx context.Context, key string, data []byte) error {
	if f.armed && key == f.failKey {
		return errors.New("disk full")
	}
	return f.MemStore.PutRaw(ctx, key, data)
}

func TestRestoreRollsBackOnWriteFailure(t *testing.T) {
	store := &failingRestoreStore{MemStore: storage.NewMemStore()}
	t.Cleanup(func() { _ = store.Close() })
	resources := resource.NewClient(store)
	server, err := New(Options{Addr: "127.0.0.1:0", Resources: resources, Insecure: true})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(server.Audit().Close)
	existing := &v1.Workload{TypeMeta: v1.TypeMeta{APIVersion: v1.GroupVersion, Kind: v1.KindWorkload}}
	existing.ObjectMeta.Name = "existing"
	existing.Spec.Runtime = "minecraft.paper"
	existing.Spec.Replicas = 1
	existing.Spec.Server = v1.ServerSpec{Version: "1.21.11", EULA: true}
	if _, err := resources.Create(t.Context(), existing); err != nil {
		t.Fatalf("seed existing: %v", err)
	}
	body := map[string]any{
		"formatVersion": 1,
		"recordCount":   2,
		"records": []any{
			map[string]any{"key": "/territory/workloads/restored-new", "data": map[string]any{
				"apiVersion": v1.GroupVersion, "kind": v1.KindWorkload, "metadata": map[string]any{"name": "restored-new"},
				"spec": map[string]any{"runtime": "minecraft.paper", "replicas": 1, "server": map[string]any{"version": "1.21.11", "eula": true}},
			}},
			map[string]any{"key": "/territory/workloads/boom", "data": map[string]any{
				"apiVersion": v1.GroupVersion, "kind": v1.KindWorkload, "metadata": map[string]any{"name": "boom"},
				"spec": map[string]any{"runtime": "minecraft.paper", "replicas": 1, "server": map[string]any{"version": "1.21.11", "eula": true}},
			}},
		},
	}
	payload, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	store.failKey = "/territory/workloads/boom"
	store.armed = true
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, "/backup/restore?force=true", strings.NewReader(string(payload)))
	server.Handler().ServeHTTP(recorder, request)
	if recorder.Code != http.StatusInternalServerError {
		t.Fatalf("restore = %d, want 500: %s", recorder.Code, recorder.Body.String())
	}
	if !strings.Contains(recorder.Body.String(), "previous cluster records were restored") {
		t.Fatalf("error body = %s", recorder.Body.String())
	}
	if _, err := resources.Get(t.Context(), v1.KindWorkload, "existing"); err != nil {
		t.Fatalf("existing workload lost after rollback: %v", err)
	}
	if _, err := resources.Get(t.Context(), v1.KindWorkload, "restored-new"); err == nil {
		t.Fatal("partial restored record survived rollback")
	}
}
