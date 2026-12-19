package api

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"go.uber.org/zap"

	"github.com/sodinq/territory/api/v1"
	"github.com/sodinq/territory/internal/registry"
	"github.com/sodinq/territory/internal/resource"
	"github.com/sodinq/territory/internal/storage"
)

const maxBodyBytes = 4 << 20

func (s *Server) handleHealthz(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "uptimeSeconds": int64(time.Since(s.started).Seconds())})
}

func (s *Server) handleReadyz(w http.ResponseWriter, r *http.Request) {
	if prober, ok := s.opts.Resources.Store().(interface {
		KeyCount(ctx context.Context) (int64, error)
	}); ok {
		ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
		defer cancel()
		if _, err := prober.KeyCount(ctx); err != nil {
			writeError(w, newError(http.StatusServiceUnavailable, "StorageUnavailable", "storage is not reachable", err))
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok"})
}

func (s *Server) handleVersion(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, buildServerVersion())
}

// stampServedVersion marks a response object with the version of the URL the
// client called. Reads always decode the canonical v1 shape; answering a
// v1alpha1 caller with the alpha apiVersion is the read half of conversion.
func stampServedVersion(info registry.Kind, obj v1.Object) {
	if obj == nil {
		return
	}
	obj.GetTypeMeta().APIVersion = info.GroupVersion()
}

func (s *Server) handleList(w http.ResponseWriter, r *http.Request) {
	info, ok := s.resolveKind(w, r)
	if !ok {
		return
	}
	var auditQuery auditFilter
	if info.Kind == v1.KindAuditRecord {
		parsed, err := parseAuditFilter(r.URL.Query(), s.now())
		if err != nil {
			writeError(w, err)
			return
		}
		auditQuery = parsed
	}
	verb := VerbList
	if r.URL.Query().Get("watch") == "true" {
		verb = VerbWatch
	}
	if !s.authorize(w, r, Attributes{User: userFromRequest(r), Verb: verb, Kind: info.Kind}) {
		return
	}
	if verb == VerbWatch {
		s.handleWatch(w, r, info)
		return
	}

	selector, err := parseLabelSelector(r.URL.Query().Get("labelSelector"))
	if err != nil {
		writeError(w, err)
		return
	}
	snapshots, err := s.opts.Resources.List(r.Context(), info.Kind, resource.ListOptions{LabelSelector: selector})
	if err != nil {
		writeError(w, err)
		return
	}
	involvedObject := r.URL.Query().Get("involvedObject")
	reason := r.URL.Query().Get("reason")
	page, err := parsePage(r.URL.Query())
	if err != nil {
		writeError(w, err)
		return
	}

	filtered := make([]*resource.Snapshot, 0, len(snapshots))
	for _, snap := range snapshots {
		if !matchesEventFilter(info.Kind, snap.Object, involvedObject, reason) {
			continue
		}
		if info.Kind == v1.KindAuditRecord && !auditQuery.matches(snap.Object) {
			continue
		}
		filtered = append(filtered, snap)
	}
	// Pagination slices the name-ordered list: resume strictly after the last
	// name of the previous page, so inserts and deletes between pages cannot
	// duplicate or skip a row that still exists.
	filtered, next := page.apply(filtered)

	out := listResponse{
		Kind:       info.Kind + "List",
		APIVersion: info.GroupVersion(),
		Items:      make([]json.RawMessage, 0, len(filtered)),
	}
	out.Metadata.Continue = next
	for _, snap := range filtered {
		stampServedVersion(info, snap.Object)
		raw, err := json.Marshal(snap.Object)
		if err != nil {
			writeError(w, newError(http.StatusInternalServerError, reasonInternal, "encode list item", err))
			return
		}
		out.Items = append(out.Items, raw)
		if snap.Revision > out.Metadata.ResourceVersion {
			out.Metadata.ResourceVersion = snap.Revision
		}
	}
	writeJSON(w, http.StatusOK, out)
}

// pageSizeCap bounds ?limit so one request cannot ask for the whole cluster.
const pageSizeCap = 500

// page is the parsed ?limit / ?continue pair of a list request.
type page struct {
	limit int
	after string
}

func parsePage(query url.Values) (page, error) {
	var parsed page
	if raw := query.Get("limit"); raw != "" {
		limit, err := strconv.Atoi(raw)
		if err != nil || limit <= 0 {
			return page{}, ErrInvalid("limit must be a positive integer")
		}
		if limit > pageSizeCap {
			limit = pageSizeCap
		}
		parsed.limit = limit
	}
	if raw := query.Get("continue"); raw != "" {
		decoded, err := base64.RawURLEncoding.DecodeString(raw)
		if err != nil || len(decoded) == 0 {
			return page{}, ErrInvalid("continue is not a token this server issued")
		}
		parsed.after = string(decoded)
	}
	return parsed, nil
}

// apply returns the page of snapshots and the token for the next one ("" when
// this was the last page). Snapshots must be sorted by name.
func (p page) apply(snapshots []*resource.Snapshot) ([]*resource.Snapshot, string) {
	if p.after != "" {
		cut := 0
		for cut < len(snapshots) && snapshots[cut].Name() <= p.after {
			cut++
		}
		snapshots = snapshots[cut:]
	}
	if p.limit == 0 || len(snapshots) <= p.limit {
		return snapshots, ""
	}
	last := snapshots[p.limit-1].Name()
	return snapshots[:p.limit], base64.RawURLEncoding.EncodeToString([]byte(last))
}

// matchesEventFilter applies the events-only query filters: involvedObject
// ("Workload/survival") and reason. Other kinds ignore them.
func matchesEventFilter(kind string, object v1.Object, involvedObject, reason string) bool {
	if kind != v1.KindEvent || (involvedObject == "" && reason == "") {
		return true
	}
	event, ok := object.(*v1.Event)
	if !ok {
		return false
	}
	if involvedObject != "" && event.InvolvedObject.Kind+"/"+event.InvolvedObject.Name != involvedObject {
		return false
	}
	if reason != "" && event.Reason != reason {
		return false
	}
	return true
}
func (s *Server) handleWatch(w http.ResponseWriter, r *http.Request, info registry.Kind) {
	query := r.URL.Query()
	afterRevision, err := parseRevision(query.Get("resourceVersion"))
	if err != nil {
		writeError(w, err)
		return
	}
	section := storage.SectionObject
	switch query.Get("section") {
	case "", "object":
	case "status":
		section = storage.SectionStatus
	case "lease":
		section = storage.SectionLease
	default:
		writeError(w, ErrInvalid("section must be object, status or lease"))
		return
	}

	events, stop, err := s.opts.Resources.Watch(r.Context(), info.Kind, resource.WatchOptions{
		Section:       section,
		AfterRevision: afterRevision,
	})
	if err != nil {
		writeError(w, err)
		return
	}
	defer stop()

	header := w.Header()
	header.Set("Content-Type", "application/json")
	header.Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	encoder := json.NewEncoder(w)
	flusher := flusherWriter(w)
	if flusher != nil {
		flusher.Flush()
	}
	s.metrics.watchStarted()
	defer s.metrics.watchFinished()

	heartbeat := time.NewTicker(watchDeadline)
	defer heartbeat.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-heartbeat.C:
			if _, err := w.Write([]byte("\n")); err != nil {
				return
			}
			if flusher != nil {
				flusher.Flush()
			}
		case ev, ok := <-events:
			if !ok {
				return
			}
			object := ev.Snapshot
			if object == nil {
				continue
			}
			stampServedVersion(info, object.Object)
			raw, err := json.Marshal(object.Object)
			if err != nil {
				continue
			}
			if err := encoder.Encode(watchEvent{Type: string(ev.Type), Object: raw}); err != nil {
				return
			}
			if flusher != nil {
				flusher.Flush()
			}
		}
	}
}

func (s *Server) handleGet(w http.ResponseWriter, r *http.Request) {
	info, ok := s.resolveKind(w, r)
	if !ok {
		return
	}
	name := r.PathValue("name")
	subresource := subresourceOf(r)
	attrs := Attributes{User: userFromRequest(r), Verb: VerbGet, Kind: info.Kind, Name: name, Subresource: subresource}
	if !s.authorize(w, r, attrs) {
		return
	}
	snap, err := s.opts.Resources.Get(r.Context(), info.Kind, name)
	if err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			err = notFound(info.Kind, name)
		}
		writeError(w, err)
		return
	}
	stampServedVersion(info, snap.Object)
	writeJSON(w, http.StatusOK, snap.Object)
}

func (s *Server) handleCreate(w http.ResponseWriter, r *http.Request) {
	info, ok := s.resolveKind(w, r)
	if !ok {
		return
	}
	if s.refuseAuditWrite(w, info) {
		return
	}
	obj, ok := s.decodeBody(w, r, info)
	if !ok {
		return
	}
	if !s.authorize(w, r, Attributes{User: userFromRequest(r), Verb: VerbCreate, Kind: info.Kind, Name: obj.GetObjectMeta().GetName()}) {
		return
	}
	snap, err := s.opts.Resources.Create(r.Context(), obj)
	if err != nil {
		writeError(w, err)
		return
	}
	if !s.afterObjectWrite(w, r, info) {
		return
	}
	stampServedVersion(info, snap.Object)
	writeJSON(w, http.StatusCreated, snap.Object)
}

func (s *Server) handleUpdate(w http.ResponseWriter, r *http.Request) {
	info, ok := s.resolveKind(w, r)
	if !ok {
		return
	}
	if s.refuseAuditWrite(w, info) {
		return
	}
	obj, ok := s.decodeBody(w, r, info)
	if !ok {
		return
	}
	name := r.PathValue("name")
	if obj.GetObjectMeta().GetName() == "" {
		obj.GetObjectMeta().Name = name
	}
	if obj.GetObjectMeta().GetName() != name {
		writeError(w, ErrInvalid("metadata.name does not match the request path"))
		return
	}
	if !s.authorize(w, r, Attributes{User: userFromRequest(r), Verb: VerbUpdate, Kind: info.Kind, Name: name}) {
		return
	}
	expected := obj.GetObjectMeta().ResourceVersion
	if expected == 0 {
		// Optimistic concurrency is mandatory for spec writes: otherwise
		// a stale CLI silently reverts a scheduler or controller change.
		writeError(w, newError(http.StatusConflict, reasonConflict,
			"metadata.resourceVersion is required for updates; read the object and retry", nil))
		return
	}
	snap, err := s.opts.Resources.Update(r.Context(), obj, expected)
	if err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			err = notFound(info.Kind, name)
		}
		writeError(w, err)
		return
	}
	if !s.afterObjectWrite(w, r, info) {
		return
	}
	stampServedVersion(info, snap.Object)
	writeJSON(w, http.StatusOK, snap.Object)
}

func (s *Server) handlePutStatus(w http.ResponseWriter, r *http.Request) {
	info, ok := s.resolveKind(w, r)
	if !ok {
		return
	}
	if s.refuseAuditWrite(w, info) {
		return
	}
	if !info.StatusSubresource {
		writeError(w, newError(http.StatusMethodNotAllowed, reasonMethodNotAllow, info.Kind+" has no status subresource", nil))
		return
	}
	obj, ok := s.decodeBody(w, r, info)
	if !ok {
		return
	}
	name := r.PathValue("name")
	obj.GetObjectMeta().Name = name
	if !s.authorize(w, r, Attributes{User: userFromRequest(r), Verb: VerbUpdate, Kind: info.Kind, Name: name, Subresource: "status"}) {
		return
	}
	snap, err := s.opts.Resources.UpdateStatus(r.Context(), obj, resource.AnyStatusRevision)
	if err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			err = notFound(info.Kind, name)
		}
		writeError(w, err)
		return
	}
	stampServedVersion(info, snap.Object)
	writeJSON(w, http.StatusOK, snap.Object)
}

func (s *Server) handleDelete(w http.ResponseWriter, r *http.Request) {
	info, ok := s.resolveKind(w, r)
	if !ok {
		return
	}
	if s.refuseAuditWrite(w, info) {
		return
	}
	name := r.PathValue("name")
	if !s.authorize(w, r, Attributes{User: userFromRequest(r), Verb: VerbDelete, Kind: info.Kind, Name: name}) {
		return
	}
	expected, err := parseRevision(r.URL.Query().Get("resourceVersion"))
	if err != nil {
		writeError(w, err)
		return
	}
	if info.Builtin && info.Kind == v1.KindResourceDefinition {
		if err := s.refuseDefinitionDelete(r.Context(), name); err != nil {
			writeError(w, err)
			return
		}
	}
	if info.Builtin && info.Kind == v1.KindExtension {
		if err := s.refuseExtensionDelete(r.Context(), name); err != nil {
			writeError(w, err)
			return
		}
	}
	if err := s.opts.Resources.Delete(r.Context(), info.Kind, name, expected); err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			err = notFound(info.Kind, name)
		}
		writeError(w, err)
		return
	}
	// The files go with the object that records them. A crash between the
	// two leaves unreferenced directories, never an object without a package.
	if info.Builtin && info.Kind == v1.KindExtension && s.opts.Extensions != nil {
		if err := s.opts.Extensions.Remove(name); err != nil {
			s.log.Warn("could not remove extension package directory", zap.String("extension", name), zap.Error(err))
		}
	}
	if !s.afterObjectWrite(w, r, info) {
		return
	}
	writeJSON(w, http.StatusOK, statusResponse{
		Kind:       "Status",
		APIVersion: info.GroupVersion(),
		Status:     "Success",
		Code:       http.StatusOK,
		Message:    info.Kind + " " + name + " deleted",
	})
}

func (s *Server) resolveKind(w http.ResponseWriter, r *http.Request) (registry.Kind, bool) {
	group, version, plural := r.PathValue("group"), r.PathValue("version"), r.PathValue("plural")
	kind, err := s.opts.Resources.Registry().ByResource(group, version, plural)
	if err != nil {
		writeError(w, newError(http.StatusNotFound, reasonNotFound, fmt.Sprintf("unknown resource %q", plural), nil))
		return registry.Kind{}, false
	}
	return kind, true
}

// afterObjectWrite keeps the served kinds and definition statuses in step
// with the objects that just changed. It reports whether the response may
// still be written.
func (s *Server) afterObjectWrite(w http.ResponseWriter, r *http.Request, info registry.Kind) bool {
	var err error
	switch {
	case info.Builtin && info.Kind == v1.KindResourceDefinition:
		err = s.syncDefinitions(r.Context())
	case !info.Builtin:
		err = s.refreshDefinitionsFor(r.Context(), info)
	}
	if err != nil {
		writeError(w, newError(http.StatusInternalServerError, reasonInternal, "update resource definitions", err))
		return false
	}
	return true
}

func (s *Server) decodeBody(w http.ResponseWriter, r *http.Request, info registry.Kind) (v1.Object, bool) {
	r.Body = http.MaxBytesReader(w, r.Body, maxBodyBytes)
	obj := info.NewObject()
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(obj); err != nil {
		writeError(w, ErrInvalid("cannot decode request body: "+err.Error()))
		return nil, false
	}
	obj.GetTypeMeta().Kind = info.Kind
	obj.GetTypeMeta().APIVersion = info.GroupVersion()
	return obj, true
}

func (s *Server) authorize(w http.ResponseWriter, r *http.Request, attrs Attributes) bool {
	if err := s.authz.Authorize(r.Context(), attrs); err != nil {
		writeError(w, err)
		return false
	}
	return true
}

func subresourceOf(r *http.Request) string {
	if strings.HasSuffix(r.URL.Path, "/status") {
		return "status"
	}
	return ""
}

func parseLabelSelector(raw string) (*v1.LabelSelector, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	selector := &v1.LabelSelector{MatchLabels: map[string]string{}}
	for term := range strings.SplitSeq(raw, ",") {
		key, value, found := strings.Cut(term, "=")
		if !found || key == "" {
			return nil, ErrInvalid("labelSelector must be key=value pairs, got " + strconv.Quote(term))
		}
		selector.MatchLabels[key] = value
	}
	return selector, nil
}
