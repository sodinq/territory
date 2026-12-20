package api

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"github.com/sodinq/territory/api/v1"
	"github.com/sodinq/territory/internal/resource"
	"github.com/sodinq/territory/internal/storage"
	"github.com/sodinq/territory/internal/worlds"
)

func TestWorldSnapshotImportEndpoint(t *testing.T) {
	store := storage.NewMemStore()
	t.Cleanup(func() { _ = store.Close() })
	resources := resource.NewClient(store)
	worldStore, err := worlds.New(t.TempDir())
	if err != nil {
		t.Fatalf("worlds.New: %v", err)
	}
	server, err := New(Options{Addr: "127.0.0.1:0", Resources: resources, Insecure: true, Worlds: worldStore})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(server.Audit().Close)
	data := []byte("imported-world-archive")
	sum := sha256.Sum256(data)
	digest := hex.EncodeToString(sum[:])
	upload := func(sha string, size int64, body []byte) *httptest.ResponseRecorder {
		request := httptest.NewRequest(http.MethodPost, apiPrefix+"/worldsnapshots/archive?workload=survival&ordinal=0&reason=import", bytes.NewReader(body))
		request.Header.Set("X-Snapshot-Sha256", sha)
		request.Header.Set("X-Snapshot-Size", strconv.FormatInt(size, 10))
		recorder := httptest.NewRecorder()
		server.Handler().ServeHTTP(recorder, request)
		return recorder
	}
	recorder := upload(digest, int64(len(data)), data)
	if recorder.Code != http.StatusCreated {
		t.Fatalf("import = %d: %s", recorder.Code, recorder.Body.String())
	}
	var report struct {
		Name         string `json:"name"`
		SHA256       string `json:"sha256"`
		Deduplicated bool   `json:"deduplicated"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &report); err != nil {
		t.Fatalf("decode report: %v", err)
	}
	if report.Name == "" || report.SHA256 != digest || report.Deduplicated {
		t.Fatalf("import report = %+v", report)
	}
	snapshot, err := resources.Get(t.Context(), v1.KindWorldSnapshot, report.Name)
	if err != nil {
		t.Fatalf("get imported snapshot: %v", err)
	}
	if got := snapshot.Object.(*v1.WorldSnapshot).Spec; got.WorkloadName != "survival" || got.Ordinal != 0 || got.SizeBytes != int64(len(data)) || got.Reason != "import" {
		t.Fatalf("imported spec = %+v", got)
	}
	if again := upload(digest, int64(len(data)), data); again.Code != http.StatusCreated {
		t.Fatalf("second import = %d", again.Code)
	}
	tampered := []byte("tampered")
	if bad := upload(digest, int64(len(tampered)), tampered); bad.Code != http.StatusUnprocessableEntity {
		t.Fatalf("tampered import = %d, want 422: %s", bad.Code, bad.Body.String())
	}
}
