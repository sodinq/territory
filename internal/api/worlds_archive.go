package api

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/sodinq/territory/api/v1"
	"github.com/sodinq/territory/internal/storage"
	"github.com/sodinq/territory/internal/worlds"
	"go.uber.org/zap"
)

func (s *Server) handleWorldSnapshotArchive(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if err := v1.ValidateName(name); err != nil {
		writeError(w, ErrInvalid("snapshot name: "+err.Error()))
		return
	}
	if !s.authorize(w, r, Attributes{User: userFromRequest(r), Verb: VerbBackup, Kind: v1.KindWorldSnapshot, Name: name}) {
		return
	}
	if s.opts.Worlds == nil {
		writeError(w, newError(http.StatusNotImplemented, "WorldStoreUnsupported", "this control plane has no world store configured", nil))
		return
	}
	snapshot, err := s.opts.Resources.Get(r.Context(), v1.KindWorldSnapshot, name)
	if errors.Is(err, storage.ErrNotFound) {
		writeError(w, notFound(v1.KindWorldSnapshot, name))
		return
	}
	if err != nil {
		writeError(w, err)
		return
	}
	object, ok := snapshot.Object.(*v1.WorldSnapshot)
	if !ok {
		writeError(w, newError(http.StatusInternalServerError, reasonInternal, "stored object is not a WorldSnapshot", nil))
		return
	}
	reader, size, err := s.opts.Worlds.Open(object.Spec.SHA256)
	if errors.Is(err, worlds.ErrNotFound) {
		writeError(w, newError(http.StatusNotFound, reasonNotFound,
			fmt.Sprintf("snapshot %q payload %s is missing from the world store", name, object.Spec.SHA256), err))
		return
	}
	if err != nil {
		writeError(w, newError(http.StatusInternalServerError, reasonInternal, "open snapshot archive", err))
		return
	}
	defer func() { _ = reader.Close() }()
	w.Header().Set("Content-Type", "application/x-tar")
	w.Header().Set("Content-Length", strconv.FormatInt(size, 10))
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", name+".tar"))
	w.WriteHeader(http.StatusOK)
	if _, err := io.Copy(w, reader); err != nil {
		s.log.Warn("stream world snapshot archive", zap.String("snapshot", name), zap.Error(err))
	}
}

func (s *Server) handleWorldSnapshotImport(w http.ResponseWriter, r *http.Request) {
	if !s.authorize(w, r, Attributes{User: userFromRequest(r), Verb: VerbRestore, Kind: v1.KindWorldSnapshot, Name: "import"}) {
		return
	}
	if s.opts.Worlds == nil {
		writeError(w, newError(http.StatusNotImplemented, "WorldStoreUnsupported", "this control plane has no world store configured", nil))
		return
	}
	query := r.URL.Query()
	workload := query.Get("workload")
	ordinal, err := strconv.ParseInt(query.Get("ordinal"), 10, 32)
	if err != nil || ordinal < 0 {
		writeError(w, ErrInvalid("ordinal must be a non-negative integer"))
		return
	}
	digest := strings.TrimSpace(r.Header.Get("X-Snapshot-Sha256"))
	size, err := strconv.ParseInt(r.Header.Get("X-Snapshot-Size"), 10, 64)
	if err != nil || size <= 0 {
		writeError(w, ErrInvalid("X-Snapshot-Size must be a positive integer header"))
		return
	}
	format := query.Get("format")
	if format == "" {
		format = "tar"
	}
	snapshot := &v1.WorldSnapshot{TypeMeta: v1.TypeMeta{APIVersion: v1.GroupVersion, Kind: v1.KindWorldSnapshot}}
	snapshot.Spec = v1.WorldSnapshotSpec{
		WorkloadName: workload,
		Ordinal:      int32(ordinal),
		SHA256:       digest,
		SizeBytes:    size,
		Format:       format,
		Reason:       query.Get("reason"),
	}
	var random [2]byte
	_, _ = rand.Read(random[:])
	snapshot.ObjectMeta.Name = fmt.Sprintf("%s-%d-%019d-%s", workload, ordinal, s.now().UnixNano(), hex.EncodeToString(random[:]))
	if len(workload) > 160 {
		writeError(w, ErrInvalid("workload name is too long for a snapshot name"))
		return
	}
	if err := snapshot.Validate(); err != nil {
		writeError(w, ErrInvalid(err.Error()))
		return
	}
	deduplicated, err := s.opts.Worlds.Put(r.Context(), digest, size, r.Body)
	if err != nil {
		if errors.Is(err, worlds.ErrDigest) || errors.Is(err, worlds.ErrSize) {
			writeError(w, ErrInvalid(err.Error()))
			return
		}
		writeError(w, newError(http.StatusInternalServerError, reasonInternal, "store imported snapshot", err))
		return
	}
	if _, err := s.opts.Resources.Create(r.Context(), snapshot); err != nil {
		writeError(w, newError(http.StatusInternalServerError, reasonInternal, "record imported snapshot", err))
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"name": snapshot.ObjectMeta.Name, "sha256": digest, "sizeBytes": size, "deduplicated": deduplicated,
	})
}
