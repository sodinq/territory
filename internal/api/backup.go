package api

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/sodinq/territory/internal/backup"
	"github.com/sodinq/territory/internal/storage"
	"go.uber.org/zap"
)

const maxBackupBytes = 64 << 20

// Only cluster-admin holds the backup verb.
func rollbackRestore(ctx context.Context, store storage.BackupStore, previous []storage.Record) error {
	if _, err := store.DeleteAll(ctx); err != nil {
		return fmt.Errorf("delete partial restore: %w", err)
	}
	for _, record := range previous {
		if err := store.PutRaw(ctx, record.Key, record.Data); err != nil {
			return fmt.Errorf("restore %s: %w", record.Key, err)
		}
	}
	return nil
}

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
	dryRun := r.URL.Query().Get("dryRun") == "true"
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
	if dryRun {
		writeJSON(w, http.StatusOK, map[string]any{
			"dryRun":       true,
			"valid":        true,
			"records":      len(document.Records),
			"existing":     len(existing),
			"wouldForce":   len(existing) > 0 && !force,
			"wouldReplace": len(existing) > 0 && force,
		})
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
			rollbackCtx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 30*time.Second)
			rollbackErr := rollbackRestore(rollbackCtx, backupStore, existing)
			cancel()
			if rollbackErr != nil {
				writeError(w, newError(http.StatusInternalServerError, reasonInternal,
					fmt.Sprintf("restore stopped at %s: %v; rollback failed: %v", record.Key, err, rollbackErr), err))
				return
			}
			message := fmt.Sprintf("restore stopped at %s: %v; the previous cluster records were restored", record.Key, err)
			writeError(w, newError(http.StatusInternalServerError, reasonInternal, message, err))
			return
		}
	}
	if err := s.syncDefinitions(r.Context()); err != nil {
		s.log.Warn("sync definitions after restore", zap.Error(err))
	}
	writeJSON(w, http.StatusOK, map[string]any{"restored": len(document.Records)})
}
