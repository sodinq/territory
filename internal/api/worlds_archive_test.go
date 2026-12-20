package api

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sodinq/territory/api/v1"
	"github.com/sodinq/territory/internal/resource"
	"github.com/sodinq/territory/internal/storage"
	"github.com/sodinq/territory/internal/worlds"
)

func TestWorldSnapshotArchiveDownload(t *testing.T) {
	store := storage.NewMemStore()
	t.Cleanup(func() { _ = store.Close() })
	resources := resource.NewClient(store)
	worldStore, err := worlds.New(t.TempDir())
	if err != nil {
		t.Fatalf("worlds.New: %v", err)
	}
	data := []byte("world-archive-bytes")
	sum := sha256.Sum256(data)
	digest := hex.EncodeToString(sum[:])
	if _, err := worldStore.Put(t.Context(), digest, int64(len(data)), bytes.NewReader(data)); err != nil {
		t.Fatalf("put blob: %v", err)
	}
	snapshot := &v1.WorldSnapshot{TypeMeta: v1.TypeMeta{APIVersion: v1.GroupVersion, Kind: v1.KindWorldSnapshot}}
	snapshot.ObjectMeta.Name = "survival-0-snap"
	snapshot.Spec = v1.WorldSnapshotSpec{WorkloadName: "survival", Ordinal: 0, SHA256: digest, SizeBytes: int64(len(data)), Format: "tar"}
	if _, err := resources.Create(t.Context(), snapshot); err != nil {
		t.Fatalf("create snapshot: %v", err)
	}
	server, err := New(Options{Addr: "127.0.0.1:0", Resources: resources, Insecure: true, Worlds: worldStore})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(server.Audit().Close)
	handler := server.Handler()
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, apiPrefix+"/worldsnapshots/survival-0-snap/archive", nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("archive download = %d: %s", recorder.Code, recorder.Body.String())
	}
	if recorder.Header().Get("Content-Type") != "application/x-tar" || !bytes.Equal(recorder.Body.Bytes(), data) {
		t.Fatalf("archive response headers=%v body=%q", recorder.Header(), recorder.Body.String())
	}
	if rec := do(t, handler, http.MethodGet, apiPrefix+"/worldsnapshots/missing/archive", nil); rec.Code != http.StatusNotFound {
		t.Fatalf("missing snapshot archive = %d, want 404", rec.Code)
	}
	noStoreServer, _ := testServer(t)
	if rec := do(t, noStoreServer.Handler(), http.MethodGet, apiPrefix+"/worldsnapshots/survival-0-snap/archive", nil); rec.Code != http.StatusNotImplemented {
		t.Fatalf("archive without world store = %d, want 501", rec.Code)
	}
}
