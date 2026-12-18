package api

import (
	"net/http"

	"github.com/sodinq/territory/api/v1"
	"github.com/sodinq/territory/internal/registry"
)

// apiPrefix is the built-in group/version. Routes are generic over group and
// version, so a kind from a ResourceDefinition is served by the same handlers.
const apiPrefix = "/apis/" + v1.GroupName + "/" + v1.Version

func (s *Server) routes() {
	s.mux.HandleFunc("GET /healthz", s.handleHealthz)
	s.mux.HandleFunc("GET /readyz", s.handleReadyz)
	s.mux.HandleFunc("GET /version", s.handleVersion)
	s.mux.Handle("GET /metrics", s.metrics.handler())

	s.mux.HandleFunc("POST /bootstrap/join", s.handleJoin)
	s.mux.HandleFunc("GET /backup", s.handleBackup)
	s.mux.HandleFunc("POST /backup/restore", s.handleRestore)

	s.mux.HandleFunc("GET /apis", s.handleAPIGroupList)
	s.mux.HandleFunc("GET /apis/{group}", s.handleAPIGroup)
	s.mux.HandleFunc("GET /apis/{group}/{version}", s.handleAPIResourceList)

	s.mux.HandleFunc("GET /apis/{group}/{version}/{plural}", s.handleList)
	s.mux.HandleFunc("POST /apis/{group}/{version}/{plural}", s.handleCreate)
	s.mux.HandleFunc("GET /apis/{group}/{version}/{plural}/{name}", s.handleGet)
	s.mux.HandleFunc("PUT /apis/{group}/{version}/{plural}/{name}", s.handleUpdate)
	s.mux.HandleFunc("DELETE /apis/{group}/{version}/{plural}/{name}", s.handleDelete)
	s.mux.HandleFunc("GET /apis/{group}/{version}/{plural}/{name}/status", s.handleGet)
	s.mux.HandleFunc("PUT /apis/{group}/{version}/{plural}/{name}/status", s.handlePutStatus)
	s.mux.HandleFunc("GET /apis/{group}/{version}/{plural}/{name}/logs", s.handleLogs)

	s.mux.HandleFunc("POST "+apiPrefix+"/extensions/{name}/package", s.handleExtensionPackage)
	s.mux.HandleFunc("GET "+apiPrefix+"/extensions/{name}/package", s.handleExtensionPackageDownload)
	if s.opts.Resources.Registry().Legacy() {
		legacyPrefix := "/apis/" + v1.GroupName + "/" + registry.LegacyVersion
		s.mux.HandleFunc("POST "+legacyPrefix+"/extensions/{name}/package", s.handleExtensionPackage)
		s.mux.HandleFunc("GET "+legacyPrefix+"/extensions/{name}/package", s.handleExtensionPackageDownload)
	}

	s.mux.HandleFunc("POST /upgrade/migrate", s.handleMigrate)

	s.mux.HandleFunc("/", s.handleNotFound)
}

func (s *Server) handleNotFound(w http.ResponseWriter, _ *http.Request) {
	writeError(w, newError(http.StatusNotFound, reasonNotFound, "the server could not find the requested resource", nil))
}
