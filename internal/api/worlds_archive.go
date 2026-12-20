package api

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"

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
