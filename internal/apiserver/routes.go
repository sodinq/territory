package apiserver

import (
	"net/http"

	"github.com/sodinq/territory/api/v1alpha1"
)

const apiPrefix = "/apis/" + v1alpha1.GroupName + "/" + v1alpha1.Version

func (s *Server) routes() {
	s.mux.HandleFunc("GET /healthz", s.handleHealthz)
	s.mux.HandleFunc("GET /readyz", s.handleReadyz)
	s.mux.HandleFunc("GET /version", s.handleVersion)
	s.mux.Handle("GET /metrics", s.metrics.handler())

	s.mux.HandleFunc("POST /bootstrap/join", s.handleJoin)

	s.mux.HandleFunc("GET /apis", s.handleAPIGroupList)
	s.mux.HandleFunc("GET /apis/"+v1alpha1.GroupName, s.handleAPIGroup)
	s.mux.HandleFunc("GET "+apiPrefix, s.handleAPIResourceList)

	s.mux.HandleFunc("GET "+apiPrefix+"/{plural}", s.handleList)
	s.mux.HandleFunc("POST "+apiPrefix+"/{plural}", s.handleCreate)
	s.mux.HandleFunc("GET "+apiPrefix+"/{plural}/{name}", s.handleGet)
	s.mux.HandleFunc("PUT "+apiPrefix+"/{plural}/{name}", s.handleUpdate)
	s.mux.HandleFunc("DELETE "+apiPrefix+"/{plural}/{name}", s.handleDelete)
	s.mux.HandleFunc("GET "+apiPrefix+"/{plural}/{name}/status", s.handleGet)
	s.mux.HandleFunc("GET "+apiPrefix+"/{plural}/{name}/logs", s.handleLogs)
	s.mux.HandleFunc("PUT "+apiPrefix+"/{plural}/{name}/status", s.handlePutStatus)

	s.mux.HandleFunc("/", s.handleNotFound)
}

func (s *Server) handleNotFound(w http.ResponseWriter, _ *http.Request) {
	writeError(w, newError(http.StatusNotFound, reasonNotFound, "the server could not find the requested resource", nil))
}
