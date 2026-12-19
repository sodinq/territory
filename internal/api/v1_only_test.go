package api

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/sodinq/territory/api/v1"
)

func TestServesOnlyV1MissingLegacyView(t *testing.T) {
	server, _ := testServer(t)
	handler := server.Handler()
	legacyPrefix := "/apis/" + v1.GroupName + "/v1alpha1"

	rec := do(t, handler, http.MethodGet, "/apis", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /apis = %d", rec.Code)
	}
	if strings.Contains(rec.Body.String(), "v1alpha1") {
		t.Fatalf("discovery advertises v1alpha1: %s", rec.Body.String())
	}
	var groups apiGroupList
	if err := json.Unmarshal(rec.Body.Bytes(), &groups); err != nil {
		t.Fatalf("decode discovery: %v", err)
	}
	var builtin *apiGroup
	for i := range groups.Groups {
		if groups.Groups[i].Name == v1.GroupName {
			builtin = &groups.Groups[i]
		}
	}
	if builtin == nil {
		t.Fatalf("built-in group missing from discovery")
	}
	if len(builtin.Versions) != 1 || builtin.Versions[0].Version != v1.Version {
		t.Fatalf("built-in group versions = %+v, want only %s", builtin.Versions, v1.Version)
	}
	if builtin.PreferredVersion.Version != v1.Version {
		t.Fatalf("preferred version = %+v, want %s", builtin.PreferredVersion, v1.Version)
	}

	for _, tc := range []struct {
		method string
		path   string
		body   []byte
	}{
		{http.MethodGet, legacyPrefix + "/workloads", nil},
		{http.MethodPost, legacyPrefix + "/workloads", workloadBody(t, "survival")},
		{http.MethodGet, legacyPrefix, nil},
		{http.MethodPost, legacyPrefix + "/extensions/foo/package", nil},
		{http.MethodPost, "/upgrade/migrate", nil},
	} {
		rec := do(t, handler, tc.method, tc.path, tc.body)
		if rec.Code != http.StatusNotFound {
			t.Errorf("%s %s = %d, want 404 (removed in 1.1): %s", tc.method, tc.path, rec.Code, rec.Body.String())
		}
	}

	if rec := do(t, handler, http.MethodPost, apiPrefix+"/workloads", workloadBody(t, "survival")); rec.Code != http.StatusCreated {
		t.Fatalf("canonical create = %d: %s", rec.Code, rec.Body.String())
	}
	if rec := do(t, handler, http.MethodGet, apiPrefix+"/workloads/survival", nil); rec.Code != http.StatusOK {
		t.Fatalf("canonical get = %d: %s", rec.Code, rec.Body.String())
	}
}
