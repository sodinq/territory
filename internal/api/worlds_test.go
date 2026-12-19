package api

import (
	"net/http"
	"testing"
)

func TestWorldSnapshotHTTPWritesAreRefused(t *testing.T) {
	server, _ := testServer(t)
	handler := server.Handler()
	for _, tc := range []struct {
		method string
		path   string
		body   []byte
	}{
		{http.MethodPost, apiPrefix + "/worldsnapshots", []byte(`{"metadata":{"name":"x"},"spec":{}}`)},
		{http.MethodPut, apiPrefix + "/worldsnapshots/x", []byte(`{"metadata":{"name":"x","resourceVersion":1},"spec":{}}`)},
		{http.MethodDelete, apiPrefix + "/worldsnapshots/x", nil},
	} {
		rec := do(t, handler, tc.method, tc.path, tc.body)
		if rec.Code != http.StatusMethodNotAllowed {
			t.Errorf("%s %s = %d, want 405: %s", tc.method, tc.path, rec.Code, rec.Body.String())
		}
	}
	if rec := do(t, handler, http.MethodGet, apiPrefix+"/worldsnapshots", nil); rec.Code != http.StatusOK {
		t.Fatalf("list worldsnapshots = %d: %s", rec.Code, rec.Body.String())
	}
}
