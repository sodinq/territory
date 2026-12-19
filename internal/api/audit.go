package api

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/sodinq/territory/api/v1"
	"github.com/sodinq/territory/internal/audit"
	"github.com/sodinq/territory/internal/registry"
)

const auditBodyCaptureLimit = 16 << 10

// auditResponseRecorder captures the status and a bounded body copy while
// keeping streaming interfaces intact.
type auditResponseRecorder struct {
	http.ResponseWriter
	status      int
	wroteHeader bool
	body        bytes.Buffer
}

func (a *auditResponseRecorder) WriteHeader(code int) {
	if !a.wroteHeader {
		a.status = code
		a.wroteHeader = true
	}
	a.ResponseWriter.WriteHeader(code)
}

func (a *auditResponseRecorder) Write(p []byte) (int, error) {
	if !a.wroteHeader {
		a.wroteHeader = true
	}
	if a.body.Len() < auditBodyCaptureLimit {
		remaining := auditBodyCaptureLimit - a.body.Len()
		if len(p) <= remaining {
			a.body.Write(p)
		} else {
			a.body.Write(p[:remaining])
		}
	}
	return a.ResponseWriter.Write(p)
}

func (a *auditResponseRecorder) Flush() {
	if flusher, ok := a.ResponseWriter.(http.Flusher); ok {
		flusher.Flush()
	}
}

func (a *auditResponseRecorder) Unwrap() http.ResponseWriter { return a.ResponseWriter }

// auditMiddleware writes one AuditRecord per mutating HTTP request. GET,
// HEAD and OPTIONS are skipped; the handler has already answered when the
// record is queued, so auditing never changes the response.
func (s *Server) auditMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet || r.Method == http.MethodHead || r.Method == http.MethodOptions {
			next.ServeHTTP(w, r)
			return
		}
		recorder := &auditResponseRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(recorder, r)
		verb, kind, name := s.classifyMutation(r, recorder.body.Bytes())
		if verb == "" {
			return
		}
		record := audit.NewRecord(
			s.now(),
			userFromRequest(r).Name,
			verb,
			kind,
			name,
			recorder.status,
			sourceAddress(r.RemoteAddr),
			requestID(r),
			r.URL.Path,
		)
		s.audit.Record(record)
	})
}

func requestID(r *http.Request) string {
	if value := r.Header.Get("X-Request-Id"); value != "" && len(value) <= 64 {
		return value
	}
	var buf [4]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return ""
	}
	return hex.EncodeToString(buf[:])
}

func sourceAddress(remote string) string {
	host, _, err := net.SplitHostPort(remote)
	if err != nil {
		return remote
	}
	return host
}

func (s *Server) classifyMutation(r *http.Request, responseBody []byte) (verb, kind, name string) {
	switch r.Pattern {
	case "POST /backup/restore":
		return "restore", "Backup", "cluster"
	case "POST /upgrade/migrate":
		return "migrate", "Storage", "cluster"
	case "POST /bootstrap/join":
		var joined struct {
			NodeName string `json:"nodeName"`
		}
		_ = json.Unmarshal(responseBody, &joined)
		return "join", v1.KindNode, joined.NodeName
	}
	if strings.Contains(r.Pattern, "/extensions/{name}/package") {
		return "install-extension", v1.KindExtension, r.PathValue("name")
	}
	if strings.HasPrefix(r.Pattern, "/apis/") || strings.HasPrefix(r.Pattern, "POST /apis/") || strings.HasPrefix(r.Pattern, "PUT /apis/") || strings.HasPrefix(r.Pattern, "DELETE /apis/") {
		group, version, plural := r.PathValue("group"), r.PathValue("version"), r.PathValue("plural")
		kindName := plural
		if info, err := s.opts.Resources.Registry().ByResource(group, version, plural); err == nil {
			kindName = info.Kind
		} else if info, err := s.opts.Resources.Registry().Resolve(plural); err == nil {
			kindName = info.Kind
		}
		switch r.Method {
		case http.MethodPost:
			verb = "create"
		case http.MethodPut:
			verb = "update"
			if strings.HasSuffix(r.Pattern, "/status") {
				verb = "update-status"
			}
		case http.MethodDelete:
			verb = "delete"
		default:
			verb = strings.ToLower(r.Method)
		}
		name = r.PathValue("name")
		if name == "" && r.Method == http.MethodPost {
			var object struct {
				Metadata struct {
					Name string `json:"name"`
				} `json:"metadata"`
			}
			if json.Unmarshal(responseBody, &object) == nil {
				name = object.Metadata.Name
			}
		}
		return verb, kindName, name
	}
	return "", "", ""
}

// refuseAuditWrite enforces that AuditRecord is append-only over HTTP. Records
// are written by the control plane itself, never by a client.
func (s *Server) refuseAuditWrite(w http.ResponseWriter, info registry.Kind) bool {
	if info.Kind != v1.KindAuditRecord {
		return false
	}
	writeError(w, newError(http.StatusMethodNotAllowed, reasonMethodNotAllow,
		"audit records are append-only: they are written by the control plane, not by clients", nil))
	return true
}

type auditFilter struct {
	user  string
	kind  string
	since time.Time
}

func parseAuditFilter(query url.Values, now time.Time) (auditFilter, error) {
	var filter auditFilter
	filter.user = query.Get("user")
	filter.kind = query.Get("kind")
	if raw := query.Get("since"); raw != "" {
		if duration, err := time.ParseDuration(raw); err == nil {
			if duration < 0 {
				return auditFilter{}, ErrInvalid("since duration must not be negative")
			}
			filter.since = now.Add(-duration)
		} else if parsed, err := time.Parse(time.RFC3339, raw); err == nil {
			filter.since = parsed
		} else {
			return auditFilter{}, ErrInvalid(fmt.Sprintf("since %q must be RFC3339 (2026-12-18T12:00:00Z) or a duration like 1h", raw))
		}
	}
	return filter, nil
}

func (f auditFilter) matches(obj v1.Object) bool {
	record, ok := obj.(*v1.AuditRecord)
	if !ok {
		return false
	}
	if f.user != "" && record.Spec.User != f.user {
		return false
	}
	if f.kind != "" && record.Spec.Kind != f.kind {
		return false
	}
	if !f.since.IsZero() && record.Spec.Time.Time.Before(f.since) {
		return false
	}
	return true
}
