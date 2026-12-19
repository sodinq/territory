package api

import (
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sodinq/territory/api/v1"
	"github.com/sodinq/territory/internal/resource"
	"github.com/sodinq/territory/internal/storage"
)

func certRequest(method, path string, body []byte, commonName string, orgs ...string) *http.Request {
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req := httptest.NewRequest(method, path, reader)
	req.RemoteAddr = "192.0.2.10:4321"
	if commonName != "" {
		cert := &x509.Certificate{Subject: pkix.Name{CommonName: commonName, Organization: orgs}}
		req.TLS = &tls.ConnectionState{PeerCertificates: []*x509.Certificate{cert}}
	}
	return req
}

func waitAuditCount(t *testing.T, resources *resource.Client, want int) []*v1.AuditRecord {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		snapshots, err := resources.List(t.Context(), v1.KindAuditRecord, resource.ListOptions{})
		if err != nil {
			t.Fatalf("list audit records: %v", err)
		}
		records := make([]*v1.AuditRecord, 0, len(snapshots))
		for _, snap := range snapshots {
			records = append(records, snap.Object.(*v1.AuditRecord))
		}
		if len(records) >= want {
			return records
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %d audit records; have %d", want, len(records))
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestAuditMiddlewareRecordsEveryMutation(t *testing.T) {
	server, resources := testServer(t)
	t.Cleanup(server.Audit().Close)
	handler := server.Handler()

	serve := func(req *http.Request) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}
	// Seed one object directly (no HTTP) so the backup document is valid and
	// carries no audit records; restore then runs before the mutation batch
	// so its force replace cannot erase audited requests.
	seed := &v1.Workload{TypeMeta: v1.TypeMeta{APIVersion: v1.GroupVersion, Kind: v1.KindWorkload}}
	seed.ObjectMeta.Name = "seed"
	seed.Spec.Runtime = "minecraft.paper"
	seed.Spec.Replicas = 1
	seed.Spec.Server.Version = "1.21.11"
	seed.Spec.Server.EULA = true
	if _, err := resources.Create(t.Context(), seed); err != nil {
		t.Fatalf("create seed: %v", err)
	}
	backupRec := serve(certRequest(http.MethodGet, "/backup", nil, "admin", GroupClusterAdmin))
	if backupRec.Code != http.StatusOK {
		t.Fatalf("backup = %d: %s", backupRec.Code, backupRec.Body.String())
	}
	if rec := serve(certRequest(http.MethodPost, "/backup/restore?force=true", backupRec.Body.Bytes(), "admin", GroupClusterAdmin)); rec.Code != http.StatusOK {
		t.Fatalf("restore = %d: %s", rec.Code, rec.Body.String())
	}
	if rec := serve(certRequest(http.MethodPost, apiPrefix+"/workloads", workloadBody(t, "survival"), "ops", GroupOperator)); rec.Code != http.StatusCreated {
		t.Fatalf("create = %d: %s", rec.Code, rec.Body.String())
	}
	var workload v1.Workload
	workload.ObjectMeta.Name = "survival"
	workload.Spec.Runtime = "minecraft.paper"
	workload.Spec.Replicas = 1
	workload.Spec.Server.Version = "1.21.11"
	workload.Spec.Server.EULA = true
	createdRec := serve(certRequest(http.MethodGet, apiPrefix+"/workloads/survival", nil, "ops", GroupOperator))
	if err := json.Unmarshal(createdRec.Body.Bytes(), &workload); err != nil {
		t.Fatalf("decode workload: %v", err)
	}
	workload.Spec.Replicas = 2
	updateBody, _ := json.Marshal(&workload)
	if rec := serve(certRequest(http.MethodPut, apiPrefix+"/workloads/survival", updateBody, "ops", GroupOperator)); rec.Code != http.StatusOK {
		t.Fatalf("update = %d: %s", rec.Code, rec.Body.String())
	}
	statusBody := []byte(`{"apiVersion":"` + v1.GroupVersion + `","kind":"Workload","metadata":{"name":"survival"},"status":{"phase":"Running","observedGeneration":1,"replicas":2,"readyReplicas":2}}`)
	if rec := serve(certRequest(http.MethodPut, apiPrefix+"/workloads/survival/status", statusBody, "ops", GroupOperator)); rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	if rec := serve(certRequest(http.MethodDelete, apiPrefix+"/workloads/survival", nil, "ops", GroupOperator)); rec.Code != http.StatusOK {
		t.Fatalf("delete = %d: %s", rec.Code, rec.Body.String())
	}
	if rec := serve(certRequest(http.MethodPost, "/upgrade/migrate", nil, "admin", GroupClusterAdmin)); rec.Code != http.StatusOK {
		t.Fatalf("migrate = %d: %s", rec.Code, rec.Body.String())
	}

	records := waitAuditCount(t, resources, 6)
	byVerb := map[string]int{}
	for _, record := range records {
		byVerb[record.Spec.Verb]++
		if record.TypeMeta.APIVersion != v1.GroupVersion || record.TypeMeta.Kind != v1.KindAuditRecord {
			t.Errorf("record type = %s/%s", record.TypeMeta.APIVersion, record.TypeMeta.Kind)
		}
		if record.Spec.Code == 0 || record.Spec.Outcome == "" || record.Spec.Time.Time.IsZero() {
			t.Errorf("record lacks fields: %+v", record.Spec)
		}
	}
	for _, verb := range []string{"create", "update", "update-status", "restore", "delete", "migrate"} {
		if byVerb[verb] == 0 {
			t.Errorf("no audit record for verb %q; got %v", verb, byVerb)
		}
	}
	create := findAudit(records, "create", v1.KindWorkload)
	if create == nil {
		t.Fatalf("missing create audit record")
	}
	if create.Spec.User != "ops" || create.Spec.Name != "survival" || create.Spec.Code != 201 || create.Spec.Outcome != v1.AuditOutcomeSuccess || create.Spec.Source != "192.0.2.10" || create.Spec.RequestID == "" {
		t.Errorf("create record = %+v", create.Spec)
	}
	deniedReq := certRequest(http.MethodDelete, apiPrefix+"/nodes/node-01", nil, "viewer", GroupViewer)
	_ = serve(deniedReq)
	// The AllowAll test server accepts that delete (404 NotFound); make a
	// real failure with an invalid body and check the failure outcome.
	badBody := []byte(`{"metadata":{"name":"BAD NAME"},"spec":{}}`)
	_ = serve(certRequest(http.MethodPost, apiPrefix+"/workloads", badBody, "ops", GroupOperator))
	failed := waitAuditCount(t, resources, 8)
	foundFailure := false
	for _, record := range failed {
		if record.Spec.Verb == "delete" && record.Spec.Code == 404 && record.Spec.Outcome == v1.AuditOutcomeFailure {
			foundFailure = true
		}
	}
	if !foundFailure {
		t.Errorf("no failure audit record for a 404 delete")
	}

	// GETs are not audited and do not change the record count.
	before := len(failed)
	if rec := serve(certRequest(http.MethodGet, apiPrefix+"/workloads", nil, "ops", GroupOperator)); rec.Code != http.StatusOK {
		t.Fatalf("list = %d", rec.Code)
	}
	time.Sleep(50 * time.Millisecond)
	after, err := resources.List(t.Context(), v1.KindAuditRecord, resource.ListOptions{})
	if err != nil {
		t.Fatalf("list audit: %v", err)
	}
	if len(after) != before {
		t.Errorf("GET added an audit record: %d -> %d", before, len(after))
	}
}

func findAudit(records []*v1.AuditRecord, verb, kind string) *v1.AuditRecord {
	for _, record := range records {
		if record.Spec.Verb == verb && record.Spec.Kind == kind {
			return record
		}
	}
	return nil
}

func TestAuditQueryFiltersAndAppendOnly(t *testing.T) {
	server, resources := testServer(t)
	t.Cleanup(server.Audit().Close)
	handler := server.Handler()

	for _, name := range []string{"one", "two"} {
		if rec := do(t, handler, http.MethodPost, apiPrefix+"/workloads", workloadBody(t, name)); rec.Code != http.StatusCreated {
			t.Fatalf("create %s = %d: %s", name, rec.Code, rec.Body.String())
		}
	}
	if rec := do(t, handler, http.MethodPost, apiPrefix+"/nodes", []byte(`{"apiVersion":"`+v1.GroupVersion+`","kind":"Node","metadata":{"name":"node-01"},"spec":{"capacity":{"cpuMillicores":1000}}}`)); rec.Code != http.StatusCreated {
		t.Fatalf("create node = %d: %s", rec.Code, rec.Body.String())
	}
	waitAuditCount(t, resources, 3)

	rec := do(t, handler, http.MethodGet, apiPrefix+"/audit?kind=Workload", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("audit query = %d: %s", rec.Code, rec.Body.String())
	}
	var list struct {
		Items []v1.AuditRecord `json:"items"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatalf("decode audit list: %v", err)
	}
	if len(list.Items) != 2 {
		t.Fatalf("kind=Workload returned %d records, want 2", len(list.Items))
	}
	for _, item := range list.Items {
		if item.Spec.Kind != v1.KindWorkload {
			t.Errorf("filter leaked %s", item.Spec.Kind)
		}
	}

	rec = do(t, handler, http.MethodGet, apiPrefix+"/audit?since=1h", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("audit since=1h = %d", rec.Code)
	}
	rec = do(t, handler, http.MethodGet, apiPrefix+"/audit?since=notaduration", nil)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("audit bad since = %d, want 422", rec.Code)
	}
	rec = do(t, handler, http.MethodGet, apiPrefix+"/audit?user=system:anonymous&kind=Node", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("audit user filter = %d", rec.Code)
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatalf("decode filtered list: %v", err)
	}
	if len(list.Items) != 1 || list.Items[0].Spec.Kind != v1.KindNode {
		t.Fatalf("user/kind filter returned %d records", len(list.Items))
	}

	for _, test := range []struct {
		method string
		path   string
		body   []byte
	}{
		{http.MethodPost, apiPrefix + "/audit", []byte(`{"metadata":{"name":"x"},"spec":{}}`)},
		{http.MethodPut, apiPrefix + "/audit/x", []byte(`{"metadata":{"name":"x","resourceVersion":1},"spec":{}}`)},
		{http.MethodDelete, apiPrefix + "/audit/x", nil},
	} {
		rec := do(t, handler, test.method, test.path, test.body)
		if rec.Code != http.StatusMethodNotAllowed {
			t.Errorf("%s %s = %d, want 405 append-only", test.method, test.path, rec.Code)
		}
	}
}

func TestAuditQueryIsAdminOnly(t *testing.T) {
	store := storage.NewMemStore()
	t.Cleanup(func() { _ = store.Close() })
	resources := resource.NewClient(store)
	server, err := New(Options{
		Addr:       "127.0.0.1:0",
		Resources:  resources,
		Authorizer: NewRBACAuthorizerWithResources(resources),
		Insecure:   true,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(server.Audit().Close)
	handler := server.Handler()

	operator := httptest.NewRecorder()
	handler.ServeHTTP(operator, certRequest(http.MethodGet, apiPrefix+"/audit", nil, "ops", GroupOperator))
	if operator.Code != http.StatusForbidden {
		t.Fatalf("operator audit query = %d, want 403: %s", operator.Code, operator.Body.String())
	}
	admin := httptest.NewRecorder()
	handler.ServeHTTP(admin, certRequest(http.MethodGet, apiPrefix+"/audit", nil, "admin", GroupClusterAdmin))
	if admin.Code != http.StatusOK {
		t.Fatalf("admin audit query = %d: %s", admin.Code, admin.Body.String())
	}
	metrics := do(t, handler, http.MethodGet, "/metrics", nil)
	if metrics.Code != http.StatusOK || !strings.Contains(metrics.Body.String(), "territory_apiserver_audit_dropped_total") {
		t.Errorf("/metrics lacks audit drop counter")
	}
}

func TestConfigRateLimitAndAuditValidation(t *testing.T) {
	// Covered through config package; here ensure rate limiter works with
	// a controllable clock.
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	limiter := newRateLimiter(&RateLimit{RequestsPerSecond: 1, Burst: 1}, func() time.Time { return now })
	if ok, _ := limiter.allow(limiter.api, "user", 1, 1); !ok {
		t.Fatal("first request denied")
	}
	if ok, retry := limiter.allow(limiter.api, "user", 1, 1); ok || retry <= 0 {
		t.Fatalf("second request allowed=%v retry=%v", ok, retry)
	}
	now = now.Add(time.Second)
	if ok, _ := limiter.allow(limiter.api, "user", 1, 1); !ok {
		t.Fatal("request after refill denied")
	}
}
