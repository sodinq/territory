package api

import (
	"fmt"
	"io"
	"net/http"
	"time"

	"go.uber.org/zap"

	"github.com/sodinq/territory/internal/backup"
	"github.com/sodinq/territory/internal/storage"
)

const maxBackupBytes = 64 << 20

// handleBackup exports every record under /territory as a portable JSON
// document. Only cluster-admin holds the backup verb.
func (s *Server) handleBackup(w http.ResponseWriter, r *http.Request) {
	if !s.authorize(w, r, Attributes{User: userFromRequest(r), Verb: VerbBackup, Kind: "Backup", Name: "cluster"}) {
		return
	}
	backupStore, ok := s.opts.Resources.Store().(storage.BackupStore)
	if !ok {
		writeError(w, newError(http.StatusNotImplemented, "BackupUnsupported", "this storage backend cannot be backed up", nil))
		return
	}
	records, err := backupStore.Dump(r.Context())
	if err != nil {
		writeError(w, err)
		return
	}
	document, err := backup.New(records, time.Now())
	if err != nil {
		writeError(w, ErrInvalid(err.Error()))
		return
	}
	writeJSON(w, http.StatusOK, document)
}

// handleRestore replaces the cluster's records with a backup document. It
// refuses a non-empty cluster unless ?force=true, in which case existing
// records are deleted first. Records are written in order; a failure part way
// leaves a partial restore, so take a fresh backup before forcing one.
func (s *Server) handleRestore(w http.ResponseWriter, r *http.Request) {
	if !s.authorize(w, r, Attributes{User: userFromRequest(r), Verb: VerbRestore, Kind: "Backup", Name: "cluster"}) {
		return
	}
	backupStore, ok := s.opts.Resources.Store().(storage.BackupStore)
	if !ok {
		writeError(w, newError(http.StatusNotImplemented, "BackupUnsupported", "this storage backend cannot be restored", nil))
		return
	}
	force := r.URL.Query().Get("force") == "true"
	r.Body = http.MaxBytesReader(w, r.Body, maxBackupBytes)
	body, err := io.ReadAll(r.Body)
	if err != nil {
		writeError(w, ErrInvalid("cannot read backup document: "+err.Error()))
		return
	}
	document, err := backup.Parse(body)
	if err != nil {
		writeError(w, ErrInvalid(err.Error()))
		return
	}
	existing, err := backupStore.Dump(r.Context())
	if err != nil {
		writeError(w, err)
		return
	}
	if len(existing) > 0 && !force {
		writeError(w, newError(http.StatusConflict, reasonConflict,
			fmt.Sprintf("the cluster is not empty (%d records); pass force to replace its state with the backup", len(existing)), nil))
		return
	}
	if force {
		if _, err := backupStore.DeleteAll(r.Context()); err != nil {
			writeError(w, err)
			return
		}
	}
	for _, record := range document.Records {
		if err := backupStore.PutRaw(r.Context(), record.Key, record.Data); err != nil {
			writeError(w, newError(http.StatusInternalServerError, reasonInternal,
				fmt.Sprintf("restore stopped at %s: %v", record.Key, err), err))
			return
		}
	}
	// Restored ResourceDefinitions must be served right away on this replica;
	// the watcher keeps other replicas in step.
	if err := s.syncDefinitions(r.Context()); err != nil {
		s.log.Warn("sync definitions after restore", zap.Error(err))
	}
	writeJSON(w, http.StatusOK, map[string]any{"restored": len(document.Records)})
}
