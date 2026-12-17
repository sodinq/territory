package api

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sodinq/territory/internal/backup"
	"github.com/sodinq/territory/internal/resource"
	"github.com/sodinq/territory/internal/storage"
)

func TestBackupAndRestore(t *testing.T) {
	serverA, _ := testServer(t)
	handlerA := serverA.Handler()
	if rec := do(t, handlerA, http.MethodPost, apiPrefix+"/workloads", workloadBody(t, "survival")); rec.Code != http.StatusCreated {
		t.Fatalf("create workload = %d: %s", rec.Code, rec.Body.String())
	}

	rec := do(t, handlerA, http.MethodGet, "/backup", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("backup = %d: %s", rec.Code, rec.Body.String())
	}
	document, err := backup.Parse(rec.Body.Bytes())
	if err != nil {
		t.Fatalf("backup document does not parse: %v", err)
	}
	if document.FormatVersion != backup.FormatVersion || document.CreatedAt == "" {
		t.Errorf("document header = %+v", document)
	}
	found := false
	for _, record := range document.Records {
		if record.Key == "/territory/workloads/survival" {
			found = true
		}
	}
	if !found {
		t.Fatalf("backup has no workload record: %d records", len(document.Records))
	}
	documentBytes := rec.Body.Bytes()

	// Restore into an empty cluster.
	serverB, _ := testServer(t)
	handlerB := serverB.Handler()
	rec = do(t, handlerB, http.MethodPost, "/backup/restore", documentBytes)
	if rec.Code != http.StatusOK {
		t.Fatalf("restore = %d: %s", rec.Code, rec.Body.String())
	}
	status := decodeBodyInto[map[string]any](t, rec.Body.Bytes())
	if status["restored"] != float64(len(document.Records)) {
		t.Errorf("restore response = %v", status)
	}
	if rec := do(t, handlerB, http.MethodGet, apiPrefix+"/workloads/survival", nil); rec.Code != http.StatusOK {
		t.Errorf("restored workload = %d: %s", rec.Code, rec.Body.String())
	}

	// A non-empty cluster refuses a restore without force.
	rec = do(t, handlerB, http.MethodPost, "/backup/restore", documentBytes)
	if rec.Code != http.StatusConflict {
		t.Fatalf("restore over a non-empty cluster = %d, want 409", rec.Code)
	}
	if !strings.Contains(decodeBodyInto[statusResponse](t, rec.Body.Bytes()).Message, "not empty") {
		t.Errorf("conflict message = %s", rec.Body.String())
	}

	// force replaces whatever is there.
	if rec := do(t, handlerB, http.MethodPost, apiPrefix+"/workloads", workloadBody(t, "extra")); rec.Code != http.StatusCreated {
		t.Fatalf("create extra workload = %d", rec.Code)
	}
	if rec := do(t, handlerB, http.MethodPost, "/backup/restore?force=true", documentBytes); rec.Code != http.StatusOK {
		t.Fatalf("force restore = %d: %s", rec.Code, rec.Body.String())
	}
	if rec := do(t, handlerB, http.MethodGet, apiPrefix+"/workloads/extra", nil); rec.Code != http.StatusNotFound {
		t.Errorf("extra workload survived a force restore: %d", rec.Code)
	}
	if rec := do(t, handlerB, http.MethodGet, apiPrefix+"/workloads/survival", nil); rec.Code != http.StatusOK {
		t.Errorf("survival missing after force restore: %d", rec.Code)
	}
}

func TestRestoreRejectsBadDocuments(t *testing.T) {
	server, _ := testServer(t)
	handler := server.Handler()
	if rec := do(t, handler, http.MethodPost, apiPrefix+"/workloads", workloadBody(t, "survival")); rec.Code != http.StatusCreated {
		t.Fatalf("create workload = %d", rec.Code)
	}
	documentBytes := do(t, handler, http.MethodGet, "/backup", nil).Body.Bytes()

	tests := []struct {
		name string
		body []byte
		want string
	}{
		{"not json", []byte("{not json"), "not a backup document"},
		{"unknown format", []byte(strings.Replace(string(documentBytes), `"formatVersion":1`, `"formatVersion":99`, 1)), "format version 99 is not supported"},
		{"key outside root", []byte(strings.Replace(string(documentBytes), `"/territory/workloads/survival"`, `"/elsewhere/survival"`, 1)), "outside /territory"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			rec := do(t, handler, http.MethodPost, "/backup/restore?force=true", tc.body)
			if rec.Code != http.StatusUnprocessableEntity {
				t.Fatalf("restore = %d, want 422: %s", rec.Code, rec.Body.String())
			}
			if message := decodeBodyInto[statusResponse](t, rec.Body.Bytes()).Message; !strings.Contains(message, tc.want) {
				t.Errorf("message = %q, want it to contain %q", message, tc.want)
			}
		})
	}
}

// plainStore hides MemStore's BackupStore capability.
type plainStore struct {
	storage.Store
}

func TestBackupUnsupportedStorage(t *testing.T) {
	store := plainStore{Store: storage.NewMemStore()}
	t.Cleanup(func() { _ = store.Close() })
	server, err := New(Options{Addr: "127.0.0.1:0", Resources: resource.NewClient(store), Insecure: true})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	handler := server.Handler()
	if rec := do(t, handler, http.MethodGet, "/backup", nil); rec.Code != http.StatusNotImplemented {
		t.Errorf("backup without a BackupStore = %d, want 501", rec.Code)
	}
	if rec := do(t, handler, http.MethodPost, "/backup/restore", []byte(`{}`)); rec.Code != http.StatusNotImplemented {
		t.Errorf("restore without a BackupStore = %d, want 501", rec.Code)
	}
}
