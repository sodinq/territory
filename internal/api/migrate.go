package api

import (
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/sodinq/territory/api/v1"
	"github.com/sodinq/territory/api/v1alpha1"
	"github.com/sodinq/territory/internal/storage"
)

type migrationReport struct {
	From           string         `json:"from"`
	To             string         `json:"to"`
	Migrated       map[string]int `json:"migrated"`
	AlreadyCurrent int            `json:"alreadyCurrent"`
	Skipped        int            `json:"skipped"`
}

// handleMigrate rewrites stored records from the deprecated v1alpha1
// format to the canonical v1 format. It is idempotent: records already in
// v1 are counted and left untouched. Records without a built-in apiVersion
// (system keys, dynamic kinds) are skipped. PutRaw per record means a
// failure part way leaves the migrated prefix in v1 and the rest in
// v1alpha1; both stay readable, and a rerun finishes the job.
func (s *Server) handleMigrate(w http.ResponseWriter, r *http.Request) {
	if !s.authorize(w, r, Attributes{User: userFromRequest(r), Verb: VerbMigrate, Kind: "Storage", Name: "cluster"}) {
		return
	}
	backupStore, ok := s.opts.Resources.Store().(storage.BackupStore)
	if !ok {
		writeError(w, newError(http.StatusNotImplemented, "BackupUnsupported", "this storage backend cannot be migrated", nil))
		return
	}
	records, err := backupStore.Dump(r.Context())
	if err != nil {
		writeError(w, err)
		return
	}
	report := migrationReport{
		From:     v1alpha1.GroupVersion,
		To:       v1.GroupVersion,
		Migrated: map[string]int{},
	}
	for _, record := range records {
		var header struct {
			APIVersion string `json:"apiVersion"`
		}
		if err := json.Unmarshal(record.Data, &header); err != nil {
			// Not every record under the root is a JSON API document; leave
			// anything that does not decode alone and report it as skipped.
			report.Skipped++
			continue
		}
		switch header.APIVersion {
		case "":
			report.Skipped++
			continue
		case v1.GroupVersion:
			report.AlreadyCurrent++
			continue
		case v1alpha1.GroupVersion:
		default:
			report.Skipped++
			continue
		}
		converted, changed, err := v1alpha1.ConvertDocument(record.Data)
		if err != nil {
			writeError(w, newError(http.StatusInternalServerError, reasonInternal,
				fmt.Sprintf("migration stopped at %s: %v", record.Key, err), err))
			return
		}
		if !changed {
			report.AlreadyCurrent++
			continue
		}
		if err := backupStore.PutRaw(r.Context(), record.Key, converted); err != nil {
			writeError(w, newError(http.StatusInternalServerError, reasonInternal,
				fmt.Sprintf("migration stopped at %s: %v", record.Key, err), err))
			return
		}
		report.Migrated[convertedKind(converted)]++
	}
	writeJSON(w, http.StatusOK, report)
}

func convertedKind(document []byte) string {
	var header struct {
		Kind string `json:"kind"`
	}
	if err := json.Unmarshal(document, &header); err != nil || header.Kind == "" {
		return "Unknown"
	}
	return header.Kind
}
