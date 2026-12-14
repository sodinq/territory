package apiserver

import (
	"crypto/x509"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sodinq/territory/api/v1alpha1"
	"github.com/sodinq/territory/internal/bootstrap"
	"github.com/sodinq/territory/internal/pki"
	"github.com/sodinq/territory/internal/resource"
	"github.com/sodinq/territory/internal/storage"
)

type joinFixture struct {
	server *Server
	client *resource.Client
	ca     *pki.CA
}

func newJoinFixture(t *testing.T) *joinFixture {
	t.Helper()
	store := storage.NewMemStore()
	t.Cleanup(func() { _ = store.Close() })
	client := resource.NewClient(store)
	ca, err := pki.NewCA("territory-test")
	if err != nil {
		t.Fatalf("NewCA: %v", err)
	}
	server, err := New(Options{
		Addr:      "127.0.0.1:0",
		Resources: client,
		Insecure:  true,
		PKI:       ca,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return &joinFixture{server: server, client: client, ca: ca}
}

// issueToken stores a BootstrapToken and returns its plaintext.
func (f *joinFixture) issueToken(t *testing.T, mutate func(*v1alpha1.BootstrapToken)) string {
	t.Helper()
	plaintext, name, hash, err := bootstrap.New()
	if err != nil {
		t.Fatalf("bootstrap.New: %v", err)
	}
	token := &v1alpha1.BootstrapToken{}
	token.ObjectMeta.Name = name
	token.Spec.TokenHash = hash
	token.Spec.Usages = []v1alpha1.BootstrapTokenUsage{v1alpha1.UsageJoinAgent}
	token.Spec.ExpiresAt = v1alpha1.NewTimestamp(time.Now().Add(time.Hour))
	if mutate != nil {
		mutate(token)
	}
	if _, err := f.client.Create(t.Context(), token); err != nil {
		t.Fatalf("create token: %v", err)
	}
	return plaintext
}

func (f *joinFixture) join(t *testing.T, body string) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequest(http.MethodPost, "/bootstrap/join", strings.NewReader(body))
	recorder := httptest.NewRecorder()
	f.server.Handler().ServeHTTP(recorder, request)
	return recorder
}

func TestJoinIssuesWorkingCertificate(t *testing.T) {
	f := newJoinFixture(t)
	token := f.issueToken(t, nil)

	recorder := f.join(t, `{"token":"`+token+`","nodeName":"node-01","labels":{"region":"cn"},"region":"cn"}`)
	if recorder.Code != http.StatusCreated {
		t.Fatalf("join = %d, want 201: %s", recorder.Code, recorder.Body.String())
	}
	var response joinResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if response.NodeName != "node-01" || response.Certificate == "" || response.Key == "" || response.CACert == "" {
		t.Fatalf("response = %+v", response)
	}

	identity, err := f.ca.Verify([]byte(response.Certificate), x509.ExtKeyUsageClientAuth, time.Now())
	if err != nil {
		t.Fatalf("verify issued certificate: %v", err)
	}
	if identity.CommonName != "system:node:node-01" {
		t.Errorf("common name = %q", identity.CommonName)
	}
	if len(identity.Groups) != 1 || identity.Groups[0] != "system:nodes" {
		t.Errorf("groups = %v", identity.Groups)
	}

	node, err := f.client.Get(t.Context(), v1alpha1.KindNode, "node-01")
	if err != nil {
		t.Fatalf("node was not registered: %v", err)
	}
	registered := node.Object.(*v1alpha1.Node)
	if registered.ObjectMeta.Labels["region"] != "cn" {
		t.Errorf("labels = %v", registered.ObjectMeta.Labels)
	}
	if registered.Spec.Region != "cn" {
		t.Errorf("region = %q", registered.Spec.Region)
	}

	used, err := f.client.Get(t.Context(), v1alpha1.KindBootstrapToken, strings.Split(token, ".")[0])
	if err != nil {
		t.Fatalf("token: %v", err)
	}
	if uses := used.Object.(*v1alpha1.BootstrapToken).Status.Uses; uses != 1 {
		t.Errorf("uses = %d, want 1", uses)
	}
}

func TestJoinRejectsBadTokens(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*v1alpha1.BootstrapToken)
		token  func(string) string
		body   string
		want   int
	}{
		{
			name:  "unknown token",
			token: func(string) string { return "abcdef.0123456789abcdef" },
			body:  `{"token":"%s","nodeName":"node-01"}`,
			want:  http.StatusUnauthorized,
		},
		{
			name:  "malformed token",
			token: func(string) string { return "nope" },
			body:  `{"token":"%s","nodeName":"node-01"}`,
			want:  http.StatusUnauthorized,
		},
		{
			name: "expired",
			mutate: func(tok *v1alpha1.BootstrapToken) {
				tok.Spec.ExpiresAt = v1alpha1.NewTimestamp(time.Now().Add(-time.Minute))
			},
			body: `{"token":"%s","nodeName":"node-01"}`,
			want: http.StatusUnauthorized,
		},
		{
			name:   "revoked",
			mutate: func(tok *v1alpha1.BootstrapToken) { tok.Spec.Revoked = true },
			body:   `{"token":"%s","nodeName":"node-01"}`,
			want:   http.StatusUnauthorized,
		},
		{
			name:   "bound to another node",
			mutate: func(tok *v1alpha1.BootstrapToken) { tok.Spec.NodeName = "node-02" },
			body:   `{"token":"%s","nodeName":"node-01"}`,
			want:   http.StatusUnauthorized,
		},
		{
			name:  "missing node name",
			token: func(token string) string { return token },
			body:  `{"token":"%s"}`,
			want:  http.StatusUnprocessableEntity,
		},
		{
			name:  "invalid node name",
			token: func(token string) string { return token },
			body:  `{"token":"%s","nodeName":"Node_01"}`,
			want:  http.StatusUnprocessableEntity,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f := newJoinFixture(t)
			token := f.issueToken(t, tc.mutate)
			if tc.token != nil {
				token = tc.token(token)
			}
			recorder := f.join(t, strings.Replace(tc.body, "%s", token, 1))
			if recorder.Code != tc.want {
				t.Fatalf("join = %d, want %d: %s", recorder.Code, tc.want, recorder.Body.String())
			}
			if _, err := f.client.Get(t.Context(), v1alpha1.KindNode, "node-01"); err == nil {
				t.Error("a rejected join registered a node")
			}
		})
	}
}

func TestJoinRequiresPKI(t *testing.T) {
	store := storage.NewMemStore()
	t.Cleanup(func() { _ = store.Close() })
	server, err := New(Options{Addr: "127.0.0.1:0", Resources: resource.NewClient(store), Insecure: true})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	request := httptest.NewRequest(http.MethodPost, "/bootstrap/join", strings.NewReader(`{"token":"abcdef.0123456789abcdef","nodeName":"node-01"}`))
	recorder := httptest.NewRecorder()
	server.Handler().ServeHTTP(recorder, request)
	if recorder.Code != http.StatusServiceUnavailable {
		t.Errorf("join = %d, want 503 when no CA is configured", recorder.Code)
	}
}
