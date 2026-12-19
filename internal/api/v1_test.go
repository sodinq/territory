package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sodinq/territory/api/v1"
	"github.com/sodinq/territory/internal/registry"
	"github.com/sodinq/territory/internal/resource"
	"github.com/sodinq/territory/internal/storage"
)

func legacyWorkloadBody(t *testing.T, name string) []byte {
	t.Helper()
	var body map[string]any
	if err := json.Unmarshal(workloadBody(t, name), &body); err != nil {
		t.Fatalf("decode workload body: %v", err)
	}
	body["apiVersion"] = v1.GroupName + "/v1alpha1"
	encoded, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("encode workload body: %v", err)
	}
	return encoded
}

func testServerWithoutLegacy(t *testing.T) (*Server, *resource.Client) {
	t.Helper()
	store := storage.NewMemStore()
	t.Cleanup(func() { _ = store.Close() })
	client := resource.NewClient(store).WithRegistry(registry.NewWithoutLegacy())
	server, err := New(Options{Addr: "127.0.0.1:0", Resources: client, Insecure: true})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return server, client
}

func TestDiscoveryAdvertisesV1PreferredAndV1alpha1Deprecated(t *testing.T) {
	server, _ := testServer(t)
	rec := do(t, server.Handler(), http.MethodGet, "/apis", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /apis = %d", rec.Code)
	}
	var groups apiGroupList
	if err := json.Unmarshal(rec.Body.Bytes(), &groups); err != nil {
		t.Fatalf("decode groups: %v", err)
	}
	var group *apiGroup
	for i := range groups.Groups {
		if groups.Groups[i].Name == v1.GroupName {
			group = &groups.Groups[i]
		}
	}
	if group == nil {
		t.Fatalf("built-in group %s missing from discovery", v1.GroupName)
	}
	if group.PreferredVersion.GroupVersion != v1.GroupVersion {
		t.Fatalf("preferredVersion = %+v, want %s", group.PreferredVersion, v1.GroupVersion)
	}
	legacySeen := false
	for _, version := range group.Versions {
		if version.GroupVersion == v1.GroupName+"/v1alpha1" {
			legacySeen = true
			if !version.Deprecated {
				t.Fatalf("v1alpha1 version is not marked deprecated")
			}
		}
		if version.Version == "v1" && version.Deprecated {
			t.Fatalf("v1 version marked deprecated")
		}
	}
	if !legacySeen {
		t.Fatalf("v1alpha1 missing from group versions: %+v", group.Versions)
	}
}

func TestDualServingV1AndV1alpha1(t *testing.T) {
	server, resources := testServer(t)
	handler := server.Handler()
	legacyPrefix := "/apis/" + v1.GroupName + "/v1alpha1"

	// Write through the deprecated endpoint.
	rec := do(t, handler, http.MethodPost, legacyPrefix+"/workloads", legacyWorkloadBody(t, "survival"))
	if rec.Code != http.StatusCreated {
		t.Fatalf("create via v1alpha1 = %d: %s", rec.Code, rec.Body.String())
	}
	var created struct {
		APIVersion string `json:"apiVersion"`
		Kind       string `json:"kind"`
		Metadata   struct {
			Name            string `json:"name"`
			ResourceVersion int64  `json:"resourceVersion"`
		} `json:"metadata"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatalf("decode created: %v", err)
	}
	if created.APIVersion != v1.GroupName+"/v1alpha1" {
		t.Errorf("v1alpha1 create response apiVersion = %q", created.APIVersion)
	}

	// The stored record is canonical v1.
	raw, err := resources.Store().Get(t.Context(), storage.Ref{Kind: v1.KindWorkload, Name: "survival", Section: storage.SectionObject})
	if err != nil {
		t.Fatalf("read raw record: %v", err)
	}
	var stored struct {
		APIVersion string `json:"apiVersion"`
	}
	if err := json.Unmarshal(raw.Data, &stored); err != nil {
		t.Fatalf("decode raw record: %v", err)
	}
	if stored.APIVersion != v1.GroupVersion {
		t.Fatalf("stored apiVersion = %q, want %q", stored.APIVersion, v1.GroupVersion)
	}

	// Read through both endpoints.
	for _, tc := range []struct {
		path string
		want string
	}{
		{apiPrefix + "/workloads/survival", v1.GroupVersion},
		{legacyPrefix + "/workloads/survival", v1.GroupName + "/v1alpha1"},
	} {
		rec := do(t, handler, http.MethodGet, tc.path, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s = %d: %s", tc.path, rec.Code, rec.Body.String())
		}
		var got struct {
			APIVersion string `json:"apiVersion"`
			Kind       string `json:"kind"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatalf("decode GET %s: %v", tc.path, err)
		}
		if got.APIVersion != tc.want || got.Kind != v1.KindWorkload {
			t.Errorf("GET %s = %s/%s, want %s/%s", tc.path, got.APIVersion, got.Kind, tc.want, v1.KindWorkload)
		}
	}
	rec = do(t, handler, http.MethodGet, legacyPrefix+"/workloads", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("list via v1alpha1 = %d", rec.Code)
	}
	var listed struct {
		APIVersion string `json:"apiVersion"`
		Kind       string `json:"kind"`
		Items      []struct {
			APIVersion string `json:"apiVersion"`
		} `json:"items"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &listed); err != nil {
		t.Fatalf("decode list: %v", err)
	}
	if listed.APIVersion != v1.GroupName+"/v1alpha1" || len(listed.Items) != 1 || listed.Items[0].APIVersion != v1.GroupName+"/v1alpha1" {
		t.Fatalf("v1alpha1 list versions wrong: %+v", listed)
	}

	// Update through the deprecated endpoint: accepted, stored as v1.
	var body map[string]any
	if err := json.Unmarshal(workloadBody(t, "survival"), &body); err != nil {
		t.Fatalf("decode update body: %v", err)
	}
	body["apiVersion"] = v1.GroupName + "/v1alpha1"
	body["metadata"].(map[string]any)["resourceVersion"] = created.Metadata.ResourceVersion
	update, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("encode update: %v", err)
	}
	rec = do(t, handler, http.MethodPut, legacyPrefix+"/workloads/survival", update)
	if rec.Code != http.StatusOK {
		t.Fatalf("update via v1alpha1 = %d: %s", rec.Code, rec.Body.String())
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &stored); err != nil {
		t.Fatalf("decode update response: %v", err)
	}
	if stored.APIVersion != v1.GroupName+"/v1alpha1" {
		t.Fatalf("v1alpha1 update response apiVersion = %q", stored.APIVersion)
	}
	raw, err = resources.Store().Get(t.Context(), storage.Ref{Kind: v1.KindWorkload, Name: "survival", Section: storage.SectionObject})
	if err != nil {
		t.Fatalf("read raw record after update: %v", err)
	}
	if err := json.Unmarshal(raw.Data, &stored); err != nil {
		t.Fatalf("decode raw record: %v", err)
	}
	if stored.APIVersion != v1.GroupVersion {
		t.Fatalf("update stored apiVersion = %q, want %q", stored.APIVersion, v1.GroupVersion)
	}

	// Status writes through the deprecated endpoint land in the canonical
	// version too.
	statusBody := []byte(`{"apiVersion":"` + v1.GroupName + `/v1alpha1","kind":"Workload","metadata":{"name":"survival"},"status":{"phase":"Running","observedGeneration":1,"replicas":1,"readyReplicas":1}}`)
	rec = do(t, handler, http.MethodPut, legacyPrefix+"/workloads/survival/status", statusBody)
	if rec.Code != http.StatusOK {
		t.Fatalf("status via v1alpha1 = %d: %s", rec.Code, rec.Body.String())
	}
	rawStatus, err := resources.Store().Get(t.Context(), storage.Ref{Kind: v1.KindWorkload, Name: "survival", Section: storage.SectionStatus})
	if err != nil {
		t.Fatalf("read status record: %v", err)
	}
	if err := json.Unmarshal(rawStatus.Data, &stored); err != nil {
		t.Fatalf("decode status record: %v", err)
	}
	if stored.APIVersion != v1.GroupVersion {
		t.Fatalf("status stored apiVersion = %q, want %q", stored.APIVersion, v1.GroupVersion)
	}
}

func TestLegacyVersionCanBeRemoved(t *testing.T) {
	server, _ := testServerWithoutLegacy(t)
	handler := server.Handler()
	legacyPrefix := "/apis/" + v1.GroupName + "/v1alpha1"

	rec := do(t, handler, http.MethodGet, "/apis", nil)
	if strings.Contains(rec.Body.String(), "v1alpha1") {
		t.Fatalf("discovery still advertises v1alpha1 without the legacy view: %s", rec.Body.String())
	}
	if rec := do(t, handler, http.MethodGet, legacyPrefix+"/workloads", nil); rec.Code != http.StatusNotFound {
		t.Fatalf("legacy list = %d, want 404", rec.Code)
	}
	if rec := do(t, handler, http.MethodPost, legacyPrefix+"/workloads", legacyWorkloadBody(t, "survival")); rec.Code != http.StatusNotFound {
		t.Fatalf("legacy create = %d, want 404", rec.Code)
	}
	if rec := do(t, handler, http.MethodGet, legacyPrefix, nil); rec.Code != http.StatusNotFound {
		t.Fatalf("legacy discovery = %d, want 404", rec.Code)
	}
	if rec := do(t, handler, http.MethodPost, legacyPrefix+"/extensions/foo/package", nil); rec.Code != http.StatusNotFound {
		t.Fatalf("legacy package route = %d, want 404", rec.Code)
	}
	if rec := do(t, handler, http.MethodPost, apiPrefix+"/workloads", workloadBody(t, "survival")); rec.Code != http.StatusCreated {
		t.Fatalf("canonical create = %d: %s", rec.Code, rec.Body.String())
	}
}

func TestMigrateRewritesLegacyRecordsIdempotently(t *testing.T) {
	server, resources := testServer(t)
	handler := server.Handler()

	if rec := do(t, handler, http.MethodPost, apiPrefix+"/nodes", []byte(`{"apiVersion":"`+v1.GroupVersion+`","kind":"Node","metadata":{"name":"node-01"},"spec":{"capacity":{"cpuMillicores":1000}}}`)); rec.Code != http.StatusCreated {
		t.Fatalf("create node = %d: %s", rec.Code, rec.Body.String())
	}
	backupStore, ok := resources.Store().(storage.BackupStore)
	if !ok {
		t.Fatalf("memstore does not implement BackupStore")
	}
	legacyObject := []byte(`{"apiVersion":"` + v1.GroupName + `/v1alpha1","kind":"Workload","metadata":{"name":"legacy","uid":"uid-legacy"},"spec":{"runtime":"minecraft.paper","replicas":1,"server":{"version":"1.21.11","eula":true}}}`)
	legacyStatus := []byte(`{"apiVersion":"` + v1.GroupName + `/v1alpha1","kind":"Workload","metadata":{"name":"legacy","uid":"uid-legacy"},"status":{"phase":"Running","replicas":1,"readyReplicas":1,"allocations":["legacy-0"]}}`)
	if err := backupStore.PutRaw(t.Context(), "/territory/workloads/legacy", legacyObject); err != nil {
		t.Fatalf("seed legacy object: %v", err)
	}
	if err := backupStore.PutRaw(t.Context(), "/territory/workloads/legacy/status", legacyStatus); err != nil {
		t.Fatalf("seed legacy status: %v", err)
	}

	rec := do(t, handler, http.MethodPost, "/upgrade/migrate", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("migrate = %d: %s", rec.Code, rec.Body.String())
	}
	var report migrationReport
	if err := json.Unmarshal(rec.Body.Bytes(), &report); err != nil {
		t.Fatalf("decode report: %v", err)
	}
	if report.From != v1.GroupName+"/v1alpha1" || report.To != v1.GroupVersion {
		t.Fatalf("report versions = %+v", report)
	}
	if report.Migrated[v1.KindWorkload] != 2 {
		t.Fatalf("migrated counts = %+v, want 2 Workload records", report.Migrated)
	}
	// Mutating HTTP calls also enqueue audit records asynchronously, which
	// are already on v1; only the node object is guaranteed present at Dump
	// time, so require at least that.
	if report.AlreadyCurrent < 1 {
		t.Fatalf("alreadyCurrent = %d, want at least 1 (node object)", report.AlreadyCurrent)
	}

	for _, section := range []storage.Section{storage.SectionObject, storage.SectionStatus} {
		raw, err := resources.Store().Get(t.Context(), storage.Ref{Kind: v1.KindWorkload, Name: "legacy", Section: section})
		if err != nil {
			t.Fatalf("get %s section: %v", section, err)
		}
		var stored struct {
			APIVersion string `json:"apiVersion"`
		}
		if err := json.Unmarshal(raw.Data, &stored); err != nil {
			t.Fatalf("decode %s section: %v", section, err)
		}
		if stored.APIVersion != v1.GroupVersion {
			t.Errorf("%s section apiVersion = %q, want %q", section, stored.APIVersion, v1.GroupVersion)
		}
	}

	// Migrated data is readable through both versions and keeps its status.
	for _, path := range []string{
		apiPrefix + "/workloads/legacy",
		"/apis/" + v1.GroupName + "/v1alpha1/workloads/legacy",
	} {
		rec := do(t, handler, http.MethodGet, path, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s = %d: %s", path, rec.Code, rec.Body.String())
		}
		var got v1.Workload
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatalf("decode %s: %v", path, err)
		}
		if got.ObjectMeta.Name != "legacy" || got.Status.Phase != v1.WorkloadPhaseRunning || len(got.Status.Allocations) != 1 {
			t.Fatalf("GET %s lost migrated data: %+v", path, got)
		}
	}

	// Second run changes nothing.
	rec = do(t, handler, http.MethodPost, "/upgrade/migrate", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("second migrate = %d", rec.Code)
	}
	var second migrationReport
	if err := json.Unmarshal(rec.Body.Bytes(), &second); err != nil {
		t.Fatalf("decode second report: %v", err)
	}
	if len(second.Migrated) != 0 {
		t.Fatalf("second migration migrated %+v", second.Migrated)
	}
	if second.AlreadyCurrent < 3 {
		t.Fatalf("second alreadyCurrent = %d, want at least 3", second.AlreadyCurrent)
	}
}

func TestMigrationVerbIsAdminOnly(t *testing.T) {
	authorizer := NewRBACAuthorizer()
	operator := UserInfo{Name: "ops", Groups: []string{GroupOperator}}
	if err := authorizer.Authorize(t.Context(), Attributes{User: operator, Verb: VerbMigrate, Kind: "Storage", Name: "cluster"}); err == nil {
		t.Fatalf("operator was allowed to migrate storage")
	}
	admin := UserInfo{Name: "admin", Groups: []string{GroupClusterAdmin}}
	if err := authorizer.Authorize(t.Context(), Attributes{User: admin, Verb: VerbMigrate, Kind: "Storage", Name: "cluster"}); err != nil {
		t.Fatalf("cluster-admin was denied migrate: %v", err)
	}
}

func TestWatchThroughLegacyVersion(t *testing.T) {
	server, _ := testServer(t)
	httpServer := httptest.NewServer(server.Handler())
	defer httpServer.Close()

	legacyPrefix := "/apis/" + v1.GroupName + "/v1alpha1"
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, httpServer.URL+legacyPrefix+"/workloads?watch=true", nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("watch request: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("watch status = %d, want 200", resp.StatusCode)
	}

	create, err := http.Post(httpServer.URL+apiPrefix+"/workloads", "application/json", strings.NewReader(string(workloadBody(t, "survival"))))
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	defer create.Body.Close()

	var event watchEvent
	decoder := json.NewDecoder(resp.Body)
	if err := decoder.Decode(&event); err != nil {
		t.Fatalf("decode watch event: %v", err)
	}
	if event.Type != "ADDED" {
		t.Errorf("event type = %q, want ADDED", event.Type)
	}
	var watched struct {
		APIVersion string `json:"apiVersion"`
		Kind       string `json:"kind"`
		Metadata   struct {
			Name string `json:"name"`
		} `json:"metadata"`
	}
	if err := json.Unmarshal(event.Object, &watched); err != nil {
		t.Fatalf("decode watched object: %v", err)
	}
	if watched.APIVersion != v1.GroupName+"/v1alpha1" || watched.Kind != v1.KindWorkload || watched.Metadata.Name != "survival" {
		t.Fatalf("watched object via v1alpha1 = %+v", watched)
	}
}
