package apiserver

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/sodinq/territory/internal/resource"
	"github.com/sodinq/territory/internal/storage"
)

const (
	reasonNotFound       = "NotFound"
	reasonAlreadyExists  = "AlreadyExists"
	reasonConflict       = "Conflict"
	reasonBadRequest     = "BadRequest"
	reasonInvalid        = "Invalid"
	reasonForbidden      = "Forbidden"
	reasonUnauthorized   = "Unauthorized"
	reasonInternal       = "InternalError"
	reasonMethodNotAllow = "MethodNotAllowed"
)

type apiError struct {
	Code     int
	Reason   string
	Message  string
	original error
}

func (e *apiError) Error() string {
	if e.original != nil {
		return fmt.Sprintf("%s: %v", e.Message, e.original)
	}
	return e.Message
}

func (e *apiError) Unwrap() error { return e.original }

func newError(code int, reason, message string, original error) *apiError {
	return &apiError{Code: code, Reason: reason, Message: message, original: original}
}

func ErrForbidden(message string) error {
	return newError(http.StatusForbidden, reasonForbidden, message, nil)
}

func ErrUnauthorized(message string) error {
	return newError(http.StatusUnauthorized, reasonUnauthorized, message, nil)
}

func ErrInvalid(message string) error {
	return newError(http.StatusUnprocessableEntity, reasonInvalid, message, nil)
}

type statusResponse struct {
	Kind       string `json:"kind"`
	APIVersion string `json:"apiVersion"`
	Status     string `json:"status"`
	Message    string `json:"message"`
	Reason     string `json:"reason,omitempty"`
	Code       int    `json:"code"`
}

type listMetadata struct {
	ResourceVersion int64 `json:"resourceVersion,omitempty"`
}

type listResponse struct {
	Kind       string            `json:"kind"`
	APIVersion string            `json:"apiVersion"`
	Metadata   listMetadata      `json:"metadata"`
	Items      []json.RawMessage `json:"items"`
}

// watchEvent is one item of a watch stream, following the Kubernetes wire
// shape so that client tooling is familiar.
type watchEvent struct {
	Type   string          `json:"type"`
	Object json.RawMessage `json:"object"`
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	body, err := json.Marshal(v)
	if err != nil {
		// Encoding our own types should never fail; if it does, there is
		// nothing better to send than a plain 500.
		http.Error(w, `{"kind":"Status","status":"Failure","code":500,"message":"encode response"}`, http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Length", fmt.Sprint(len(body)))
	w.WriteHeader(code)
	_, _ = w.Write(body)
	_, _ = w.Write([]byte("\n"))
}

func writeError(w http.ResponseWriter, err error) {
	code, reason, message := http.StatusInternalServerError, reasonInternal, err.Error()
	var apiErr *apiError
	switch {
	case errors.As(err, &apiErr):
		code, reason, message = apiErr.Code, apiErr.Reason, apiErr.Message
	case errors.Is(err, storage.ErrNotFound):
		code, reason = http.StatusNotFound, reasonNotFound
	case errors.Is(err, storage.ErrAlreadyExists):
		code, reason = http.StatusConflict, reasonAlreadyExists
	case errors.Is(err, storage.ErrConflict):
		code, reason = http.StatusConflict, reasonConflict
		message = "the object was modified by someone else; re-read and retry"
	case errors.Is(err, resource.ErrInvalid):
		code, reason = http.StatusUnprocessableEntity, reasonInvalid
	}
	writeJSON(w, code, statusResponse{
		Kind:       "Status",
		APIVersion: "territory.io/v1alpha1",
		Status:     "Failure",
		Message:    message,
		Reason:     reason,
		Code:       code,
	})
}

func notFound(kind, name string) error {
	return newError(http.StatusNotFound, reasonNotFound, fmt.Sprintf("%s %q not found", kind, name), nil)
}

func parseRevision(raw string) (int64, error) {
	if raw == "" {
		return 0, nil
	}
	var value int64
	parsed, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		return 0, ErrInvalid(fmt.Sprintf("invalid resourceVersion %q: must be a non-negative integer", raw))
	}
	value = parsed
	if value < 0 {
		return 0, ErrInvalid(fmt.Sprintf("invalid resourceVersion %q: must not be negative", raw))
	}
	return value, nil
}

func flusherWriter(w http.ResponseWriter) http.Flusher {
	if f, ok := w.(http.Flusher); ok {
		return f
	}
	return nil
}

// watchDeadline is how long a watch may stay silent before the server sends
// a heartbeat comment so that proxies keep the connection open.
const watchDeadline = 30 * time.Second
