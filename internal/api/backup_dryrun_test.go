package api

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/sodinq/territory/api/v1"
)

func TestRestoreDryRunValidatesWithoutWriting(t *testing.T) {
	server, resources := testServer(t)
	handler := server.Handler()
	if rec := do(t, handler, http.MethodPost, apiPrefix+"/workloads", workloadBody(t, "existing")); rec.Code != http.StatusCreated {
		t.Fatalf("seed workload = %d: %s", rec.Code, rec.Body.String())
	}
	record := map[string]any{
		"key": "/territory/workloads/dryrun",
		"data": map[string]any{
			"apiVersion": v1.GroupVersion,
			"kind":       v1.KindWorkload,
			"metadata":   map[string]any{"name": "dryrun"},
			"spec": map[string]any{
				"runtime":  "minecraft.paper",
				"replicas": 1,
				"server":   map[string]any{"version": "1.21.11", "eula": true},
			},
		},
	}
	body, err := json.Marshal(map[string]any{
		"formatVersion": 1,
		"recordCount":   1,
		"records":       []any{record},
	})
	if err != nil {
		t.Fatalf("marshal backup: %v", err)
	}
	rec := do(t, handler, http.MethodPost, "/backup/restore?dryRun=true", body)
	if rec.Code != http.StatusOK {
		t.Fatalf("dry-run = %d: %s", rec.Code, rec.Body.String())
	}
	var report struct {
		DryRun       bool `json:"dryRun"`
		Valid        bool `json:"valid"`
		Records      int  `json:"records"`
		Existing     int  `json:"existing"`
		WouldForce   bool `json:"wouldForce"`
		WouldReplace bool `json:"wouldReplace"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &report); err != nil {
		t.Fatalf("decode report: %v", err)
	}
	if !report.DryRun || !report.Valid || report.Records != 1 || report.Existing < 1 || !report.WouldForce || report.WouldReplace {
		t.Fatalf("report = %+v", report)
	}
	if _, err := resources.Get(t.Context(), v1.KindWorkload, "dryrun"); err == nil {
		t.Fatal("dry-run wrote a record")
	}
	if _, err := resources.Get(t.Context(), v1.KindWorkload, "existing"); err != nil {
		t.Fatalf("dry-run removed existing state: %v", err)
	}
	if rec := do(t, handler, http.MethodPost, "/backup/restore?dryRun=true", []byte(`{"formatVersion":99}`)); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("invalid dry-run = %d, want 422", rec.Code)
	}
}
