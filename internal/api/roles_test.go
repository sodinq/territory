package api

import (
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sodinq/territory/api/v1"
	"github.com/sodinq/territory/internal/resource"
	"github.com/sodinq/territory/internal/storage"
)

func createRole(t *testing.T, resources *resource.Client, name string, rules []v1.RoleRule) *v1.Role {
	t.Helper()
	role := &v1.Role{TypeMeta: v1.TypeMeta{APIVersion: v1.GroupVersion, Kind: v1.KindRole}}
	role.ObjectMeta.Name = name
	role.Spec.Rules = rules
	if _, err := resources.Create(t.Context(), role); err != nil {
		t.Fatalf("create role %s: %v", name, err)
	}
	return role
}

func TestUserDefinedRoleAllowsExactlyItsRules(t *testing.T) {
	store := storage.NewMemStore()
	t.Cleanup(func() { _ = store.Close() })
	resources := resource.NewClient(store)
	createRole(t, resources, "release-manager", []v1.RoleRule{
		{Verbs: []string{"get", "list", "watch", "create", "update"}, Kinds: []string{v1.KindWorkload, v1.KindAllocation}},
		{Verbs: []string{"get", "list", "watch"}, Kinds: []string{v1.KindNode}},
	})
	authorizer := NewRBACAuthorizerWithResources(resources)
	user := UserInfo{Name: "ops-box", Groups: []string{v1.RoleGroup("release-manager")}}

	cases := []struct {
		name    string
		attrs   Attributes
		wantErr bool
	}{
		{"create workload", Attributes{Verb: VerbCreate, Kind: v1.KindWorkload, Name: "survival"}, false},
		{"update workload", Attributes{Verb: VerbUpdate, Kind: v1.KindWorkload, Name: "survival"}, false},
		{"list workloads", Attributes{Verb: VerbList, Kind: v1.KindWorkload}, false},
		{"read node", Attributes{Verb: VerbGet, Kind: v1.KindNode, Name: "node-01"}, false},
		{"list nodes", Attributes{Verb: VerbList, Kind: v1.KindNode}, false},
		{"create allocation", Attributes{Verb: VerbCreate, Kind: v1.KindAllocation, Name: "survival-0"}, false},
		{"delete node refused", Attributes{Verb: VerbDelete, Kind: v1.KindNode, Name: "node-01"}, true},
		{"create token refused", Attributes{Verb: VerbCreate, Kind: v1.KindBootstrapToken}, true},
		{"delete workload refused", Attributes{Verb: VerbDelete, Kind: v1.KindWorkload, Name: "survival"}, true},
		{"list extensions refused", Attributes{Verb: VerbList, Kind: v1.KindExtension}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := authorizer.Authorize(t.Context(), Attributes{
				User: user, Verb: tc.attrs.Verb, Kind: tc.attrs.Kind, Name: tc.attrs.Name,
			})
			if tc.wantErr && err == nil {
				t.Fatalf("expected denial")
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("expected allow, got %v", err)
			}
			if tc.wantErr && err != nil && !strings.Contains(err.Error(), "may not") {
				t.Fatalf("denial error = %v, want a may-not message", err)
			}
		})
	}
}

func TestRoleNamePatterns(t *testing.T) {
	store := storage.NewMemStore()
	t.Cleanup(func() { _ = store.Close() })
	resources := resource.NewClient(store)
	createRole(t, resources, "survival-only", []v1.RoleRule{
		{Verbs: []string{"get", "create", "update"}, Kinds: []string{v1.KindWorkload}, Names: []string{"survival*"}},
	})
	authorizer := NewRBACAuthorizerWithResources(resources)
	user := UserInfo{Name: "limited", Groups: []string{v1.RoleGroup("survival-only")}}
	if err := authorizer.Authorize(t.Context(), Attributes{User: user, Verb: VerbCreate, Kind: v1.KindWorkload, Name: "survival-2"}); err != nil {
		t.Fatalf("matching name pattern denied: %v", err)
	}
	if err := authorizer.Authorize(t.Context(), Attributes{User: user, Verb: VerbCreate, Kind: v1.KindWorkload, Name: "other"}); err == nil {
		t.Fatalf("non-matching name pattern allowed")
	}
	if err := authorizer.Authorize(t.Context(), Attributes{User: user, Verb: VerbList, Kind: v1.KindWorkload}); err == nil {
		t.Fatalf("collection verb allowed on a name-restricted rule")
	}
}

func TestRoleChangesTakeEffectWithoutRestart(t *testing.T) {
	store := storage.NewMemStore()
	t.Cleanup(func() { _ = store.Close() })
	resources := resource.NewClient(store)
	createRole(t, resources, "mutable", []v1.RoleRule{
		{Verbs: []string{"get"}, Kinds: []string{v1.KindNode}},
	})
	authorizer := NewRBACAuthorizerWithResources(resources)
	user := UserInfo{Name: "ops", Groups: []string{v1.RoleGroup("mutable")}}
	deleteNode := Attributes{User: user, Verb: VerbDelete, Kind: v1.KindNode, Name: "node-01"}
	if err := authorizer.Authorize(t.Context(), deleteNode); err == nil {
		t.Fatalf("delete allowed before Role update")
	}

	snapshot, err := resources.Get(t.Context(), v1.KindRole, "mutable")
	if err != nil {
		t.Fatalf("get role: %v", err)
	}
	role := snapshot.Object.(*v1.Role)
	role.Spec.Rules = []v1.RoleRule{{Verbs: []string{"get", "delete"}, Kinds: []string{v1.KindNode}}}
	if _, err := resources.Update(t.Context(), role, snapshot.Revision); err != nil {
		t.Fatalf("update role: %v", err)
	}
	if err := authorizer.Authorize(t.Context(), deleteNode); err != nil {
		t.Fatalf("Role update not visible without restart: %v", err)
	}

	if err := resources.Delete(t.Context(), v1.KindRole, "mutable", 0); err != nil {
		t.Fatalf("delete role: %v", err)
	}
	if err := authorizer.Authorize(t.Context(), deleteNode); err == nil {
		t.Fatalf("deleted Role still grants access")
	}
}

func TestAuditRecordsAreClusterAdminOnly(t *testing.T) {
	store := storage.NewMemStore()
	t.Cleanup(func() { _ = store.Close() })
	resources := resource.NewClient(store)
	createRole(t, resources, "auditor", []v1.RoleRule{
		{Verbs: []string{"get", "list", "watch"}, Kinds: []string{v1.KindAuditRecord, "*"}},
	})
	authorizer := NewRBACAuthorizerWithResources(resources)
	listAudit := Attributes{Verb: VerbList, Kind: v1.KindAuditRecord}
	for _, user := range []UserInfo{
		{Name: "viewer", Groups: []string{GroupViewer}},
		{Name: "operator", Groups: []string{GroupOperator}},
		{Name: "auditor", Groups: []string{v1.RoleGroup("auditor")}},
	} {
		if err := authorizer.Authorize(t.Context(), Attributes{User: user, Verb: listAudit.Verb, Kind: listAudit.Kind}); err == nil {
			t.Errorf("%s was allowed to read audit records", user.Name)
		}
	}
	admin := UserInfo{Name: "admin", Groups: []string{GroupClusterAdmin}}
	if err := authorizer.Authorize(t.Context(), Attributes{User: admin, Verb: listAudit.Verb, Kind: listAudit.Kind}); err != nil {
		t.Fatalf("cluster-admin denied audit query: %v", err)
	}
}

func TestRoleValidationRefusesEscalation(t *testing.T) {
	valid := func(rules []v1.RoleRule) *v1.Role {
		role := &v1.Role{TypeMeta: v1.TypeMeta{APIVersion: v1.GroupVersion, Kind: v1.KindRole}}
		role.ObjectMeta.Name = "some-role"
		role.Spec.Rules = rules
		return role
	}
	cases := []struct {
		name    string
		rules   []v1.RoleRule
		wantErr string
	}{
		{"wildcard kind with create", []v1.RoleRule{{Verbs: []string{"create"}, Kinds: []string{"*"}}}, "wildcard kind with write verbs"},
		{"wildcard verb over Role", []v1.RoleRule{{Verbs: []string{"*"}, Kinds: []string{v1.KindRole}}}, "Role objects"},
		{"write BootstrapToken", []v1.RoleRule{{Verbs: []string{"update"}, Kinds: []string{v1.KindBootstrapToken}}}, "BootstrapToken"},
		{"write AuditRecord", []v1.RoleRule{{Verbs: []string{"delete"}, Kinds: []string{v1.KindAuditRecord}}}, "append-only"},
		{"admin verb migrate", []v1.RoleRule{{Verbs: []string{"migrate"}, Kinds: []string{v1.KindWorkload}}}, "not one of"},
		{"admin verb backup", []v1.RoleRule{{Verbs: []string{"backup"}, Kinds: []string{v1.KindWorkload}}}, "not one of"},
		{"unknown verb", []v1.RoleRule{{Verbs: []string{"patch"}, Kinds: []string{v1.KindWorkload}}}, "not one of"},
		{"empty verbs", []v1.RoleRule{{Verbs: nil, Kinds: []string{v1.KindWorkload}}}, "verbs must not be empty"},
		{"empty kinds", []v1.RoleRule{{Verbs: []string{"get"}, Kinds: nil}}, "kinds must not be empty"},
		{"empty rules", nil, "at least one rule"},
		{"bad name pattern", []v1.RoleRule{{Verbs: []string{"get"}, Kinds: []string{v1.KindWorkload}, Names: []string{"["}}}, "invalid pattern"},
		{"read wildcard allowed", []v1.RoleRule{{Verbs: []string{"get", "list", "watch"}, Kinds: []string{"*"}}}, ""},
		{"write explicit kinds allowed", []v1.RoleRule{{Verbs: []string{"create", "update"}, Kinds: []string{v1.KindWorkload}}}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := valid(tc.rules).Validate()
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("unexpected validation error: %v", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("expected validation error containing %q", tc.wantErr)
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("error = %q, want it to contain %q", err, tc.wantErr)
			}
		})
	}
}

func TestJoinBindsRoleGroupIntoCertificate(t *testing.T) {
	f := newJoinFixture(t)
	createRole(t, f.client, "release-manager", []v1.RoleRule{
		{Verbs: []string{"create"}, Kinds: []string{v1.KindWorkload}},
	})
	token := f.issueToken(t, func(token *v1.BootstrapToken) { token.Spec.Role = "release-manager" })
	recorder := f.join(t, `{"token":"`+token+`","nodeName":"ops-box"}`)
	if recorder.Code != http.StatusCreated {
		t.Fatalf("join with role token = %d: %s", recorder.Code, recorder.Body.String())
	}
	var response joinResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
		t.Fatalf("decode join response: %v", err)
	}
	block, _ := pem.Decode([]byte(response.Certificate))
	if block == nil {
		t.Fatalf("issued certificate is not PEM")
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatalf("parse certificate: %v", err)
	}
	if cert.Subject.CommonName != "system:node:ops-box" {
		t.Errorf("common name = %q", cert.Subject.CommonName)
	}
	if !slices.Contains(cert.Subject.Organization, "system:nodes") || !slices.Contains(cert.Subject.Organization, v1.RoleGroup("release-manager")) {
		t.Errorf("organizations = %v, want system:nodes and %s", cert.Subject.Organization, v1.RoleGroup("release-manager"))
	}

	missing := f.issueToken(t, func(token *v1.BootstrapToken) { token.Spec.Role = "ghost" })
	recorder = f.join(t, `{"token":"`+missing+`","nodeName":"ops-box-2"}`)
	if recorder.Code != http.StatusUnprocessableEntity {
		t.Fatalf("join with missing role = %d, want 422: %s", recorder.Code, recorder.Body.String())
	}
	if !strings.Contains(recorder.Body.String(), "does not exist") {
		t.Errorf("missing role error = %s", recorder.Body.String())
	}
	records := waitAuditCount(t, f.client, 2)
	foundJoin := false
	for _, record := range records {
		if record.Spec.Verb == "join" && record.Spec.Kind == v1.KindNode && record.Spec.Name == "ops-box" && record.Spec.Code == http.StatusCreated {
			foundJoin = true
			if record.Spec.User != "system:anonymous" {
				t.Errorf("join audit user = %q", record.Spec.User)
			}
		}
	}
	if !foundJoin {
		t.Errorf("join was not audited: %+v", records)
	}
}

func TestReleaseManagerCertificateThroughAPI(t *testing.T) {
	server, resources := testServerWith(t, func(opts *Options) {
		opts.Authorizer = NewRBACAuthorizerWithResources(opts.Resources)
	})
	t.Cleanup(server.Audit().Close)
	handler := server.Handler()
	createRole(t, resources, "release-manager", []v1.RoleRule{
		{Verbs: []string{"get", "list", "watch", "create", "update"}, Kinds: []string{v1.KindWorkload, v1.KindAllocation}},
		{Verbs: []string{"get", "list", "watch"}, Kinds: []string{v1.KindNode}},
	})
	serve := func(req *http.Request) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}
	ops := func(method, path string, body []byte) *httptest.ResponseRecorder {
		return serve(certRequest(method, path, body, "system:node:ops-box", GroupNodes, v1.RoleGroup("release-manager")))
	}
	if rec := ops(http.MethodPost, apiPrefix+"/workloads", workloadBody(t, "survival")); rec.Code != http.StatusCreated {
		t.Fatalf("release-manager create workload = %d: %s", rec.Code, rec.Body.String())
	}
	if rec := ops(http.MethodGet, apiPrefix+"/nodes/node-01", nil); rec.Code == http.StatusForbidden {
		t.Fatalf("release-manager read node was forbidden")
	}
	if rec := ops(http.MethodDelete, apiPrefix+"/nodes/node-01", nil); rec.Code != http.StatusForbidden {
		t.Fatalf("release-manager delete node = %d, want 403: %s", rec.Code, rec.Body.String())
	}
	if rec := ops(http.MethodPost, apiPrefix+"/bootstraptokens", []byte(`{"metadata":{"name":"tok"},"spec":{"tokenHash":"x"}}`)); rec.Code != http.StatusForbidden {
		t.Fatalf("release-manager create token = %d, want 403: %s", rec.Code, rec.Body.String())
	}
}
