package apiserver

import (
	"crypto/tls"
	"crypto/x509"
	"net/http"
	"testing"
	"time"

	"github.com/sodinq/territory/internal/pki"
)

// Identity comes from the client certificate, and RBAC composes with it. This
// is the pair the TLS layer relies on: VerifyClientCertIfGiven admits the
// connection, the authoriser decides.
func TestIdentityFromClientCertificate(t *testing.T) {
	ca, err := pki.NewCA("territory-test")
	if err != nil {
		t.Fatalf("NewCA: %v", err)
	}
	agent, err := ca.Issue(pki.IssueOptions{
		CommonName:    "system:node:node-01",
		Organizations: []string{GroupNodes},
		Usage:         x509.ExtKeyUsageClientAuth,
	})
	if err != nil {
		t.Fatalf("Issue: %v", err)
	}
	request := &http.Request{TLS: &tls.ConnectionState{PeerCertificates: []*x509.Certificate{agent.Leaf}}}

	user := userFromRequest(request)
	if user.Name != "system:node:node-01" {
		t.Fatalf("identity = %q, want system:node:node-01", user.Name)
	}
	if len(user.Groups) != 1 || user.Groups[0] != GroupNodes {
		t.Fatalf("groups = %v, want [%s]", user.Groups, GroupNodes)
	}

	authorizer := NewRBACAuthorizer()
	if err := authorizer.Authorize(t.Context(), Attributes{
		User: user, Verb: VerbUpdate, Kind: "Node", Name: "node-01", Subresource: "status",
	}); err != nil {
		t.Errorf("agent cannot write its own status: %v", err)
	}
	if err := authorizer.Authorize(t.Context(), Attributes{
		User: user, Verb: VerbUpdate, Kind: "Node", Name: "node-01",
	}); err == nil {
		t.Error("agent may write its own node spec")
	}
	if err := authorizer.Authorize(t.Context(), Attributes{
		User: user, Verb: VerbGet, Kind: "Node", Name: "node-02",
	}); err == nil {
		t.Error("agent may read another node")
	}
}

func TestPlaintextRequestsAreAnonymous(t *testing.T) {
	if user := userFromRequest(&http.Request{}); user.Name != Anonymous.Name {
		t.Errorf("identity = %q, want %q", user.Name, Anonymous.Name)
	}
}

// A serving certificate must never be usable as a client identity.
func TestServerCertificateCannotAuthenticate(t *testing.T) {
	ca, err := pki.NewCA("territory-test")
	if err != nil {
		t.Fatalf("NewCA: %v", err)
	}
	server, err := ca.Issue(pki.IssueOptions{CommonName: "cp1", Usage: x509.ExtKeyUsageServerAuth})
	if err != nil {
		t.Fatalf("Issue: %v", err)
	}
	if _, err := ca.Verify(server.CertPEM, x509.ExtKeyUsageClientAuth, time.Now()); err == nil {
		t.Error("a serving certificate verified as a client identity")
	}
}
