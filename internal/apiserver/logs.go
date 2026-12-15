package apiserver

import (
	"context"
	"net/http"
	"strconv"

	"github.com/sodinq/territory/api/v1alpha1"
)

// LogSource is the API server's view of the agents' log buffers. The agent
// session implements it; tests substitute their own.
type LogSource interface {
	// Tail returns up to lines of recent output for an allocation.
	Tail(allocation string, lines int) []byte
	// Follow streams output as it arrives until the returned stop is called.
	Follow(allocation string) (<-chan []byte, func())
}

// handleLogs streams one allocation's output:
//
//	GET .../allocations/<name>/logs?tail=200&follow=true
//
// Plain text, one line per line of server output. `tail` defaults to 200
// lines; `follow=true` keeps the response open and streams new output.
func (s *Server) handleLogs(w http.ResponseWriter, r *http.Request) {
	info, ok := s.resolveKind(w, r)
	if !ok {
		return
	}
	if info.Kind != v1alpha1.KindAllocation {
		writeError(w, newError(http.StatusNotFound, reasonNotFound, "logs exist for allocations only", nil))
		return
	}
	name := r.PathValue("name")
	if !s.authorize(w, r, Attributes{User: userFromRequest(r), Verb: VerbGet, Kind: info.Kind, Name: name, Subresource: "logs"}) {
		return
	}
	if s.opts.Logs == nil {
		writeError(w, newError(http.StatusServiceUnavailable, "LogsDisabled", "this control plane has no agent log buffer; nothing has connected yet", nil))
		return
	}
	if _, err := s.opts.Resources.Get(r.Context(), v1alpha1.KindAllocation, name); err != nil {
		writeError(w, err)
		return
	}

	query := r.URL.Query()
	lines := 200
	if raw := query.Get("tail"); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 0 {
			writeError(w, ErrInvalid("tail must be a non-negative integer"))
			return
		}
		lines = parsed
	}
	follow := query.Get("follow") == "true"

	flusher := flusherWriter(w)
	header := w.Header()
	header.Set("Content-Type", "text/plain; charset=utf-8")
	header.Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	if _, err := w.Write(s.opts.Logs.Tail(name, lines)); err != nil {
		return
	}
	if flusher != nil {
		flusher.Flush()
	}
	if !follow {
		return
	}

	chunks, stop := s.opts.Logs.Follow(name)
	defer stop()
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	for {
		select {
		case <-ctx.Done():
			return
		case chunk, ok := <-chunks:
			if !ok {
				return
			}
			if _, err := w.Write(chunk); err != nil {
				return
			}
			if flusher != nil {
				flusher.Flush()
			}
		}
	}
}
