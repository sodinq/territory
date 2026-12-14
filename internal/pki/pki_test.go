package pki

import (
	"crypto/x509"
	"encoding/pem"
	"net"
	"os"
	"runtime"
	"testing"
	"time"
)

func newTestCA(t *testing.T) *CA {
	t.Helper()
	ca, err := NewCA("territory-test-ca")
	if err != nil {
		t.Fatalf("NewCA: %v", err)
	}
	return ca
}

func TestIssueServerCertificateWithSANs(t *testing.T) {
	ca := newTestCA(t)
	cert, err := ca.Issue(IssueOptions{
		CommonName:  "cp1",
		Usage:       x509.ExtKeyUsageServerAuth,
		DNSNames:    []string{"cp1", "localhost"},
		IPAddresses: []net.IP{net.ParseIP("127.0.0.1")},
	})
	if err != nil {
		t.Fatalf("Issue: %v", err)
	}
	if len(cert.Leaf.DNSNames) != 2 || cert.Leaf.DNSNames[1] != "localhost" {
		t.Errorf("DNS names = %v", cert.Leaf.DNSNames)
	}
	if cert.Leaf.ExtKeyUsage[0] != x509.ExtKeyUsageServerAuth {
		t.Errorf("usage = %v, want serverAuth", cert.Leaf.ExtKeyUsage)
	}
	if _, err := ca.Verify(cert.CertPEM, x509.ExtKeyUsageServerAuth, time.Now()); err != nil {
		t.Errorf("Verify: %v", err)
	}
}

func TestIssueClientCertificateCarriesGroups(t *testing.T) {
	ca := newTestCA(t)
	cert, err := ca.Issue(IssueOptions{
		CommonName:    "system:node:node-01",
		Organizations: []string{"system:nodes"},
		Usage:         x509.ExtKeyUsageClientAuth,
	})
	if err != nil {
		t.Fatalf("Issue: %v", err)
	}
	identity, err := ca.Verify(cert.CertPEM, x509.ExtKeyUsageClientAuth, time.Now())
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if identity.CommonName != "system:node:node-01" {
		t.Errorf("common name = %q", identity.CommonName)
	}
	if len(identity.Groups) != 1 || identity.Groups[0] != "system:nodes" {
		t.Errorf("groups = %v, want [system:nodes]", identity.Groups)
	}
}

func TestVerifyEnforcesUsage(t *testing.T) {
	ca := newTestCA(t)
	server, err := ca.Issue(IssueOptions{CommonName: "cp1", Usage: x509.ExtKeyUsageServerAuth})
	if err != nil {
		t.Fatalf("Issue: %v", err)
	}
	if _, err := ca.Verify(server.CertPEM, x509.ExtKeyUsageClientAuth, time.Now()); err == nil {
		t.Error("a serving certificate verified as a client identity")
	}
}

func TestVerifyRejectsExpiredCertificate(t *testing.T) {
	ca := newTestCA(t)
	cert, err := ca.Issue(IssueOptions{
		CommonName: "system:admin",
		Usage:      x509.ExtKeyUsageClientAuth,
		Validity:   time.Minute,
	})
	if err != nil {
		t.Fatalf("Issue: %v", err)
	}
	if _, err := ca.Verify(cert.CertPEM, x509.ExtKeyUsageClientAuth, time.Now().Add(2*time.Minute)); err == nil {
		t.Error("an expired certificate verified")
	}
}

func TestVerifyRejectsForeignCA(t *testing.T) {
	ca := newTestCA(t)
	other := newTestCA(t)
	cert, err := other.Issue(IssueOptions{CommonName: "system:admin", Usage: x509.ExtKeyUsageClientAuth})
	if err != nil {
		t.Fatalf("Issue: %v", err)
	}
	if _, err := ca.Verify(cert.CertPEM, x509.ExtKeyUsageClientAuth, time.Now()); err == nil {
		t.Error("a certificate from another CA verified")
	}
}

func TestIssueRejectsBadUsage(t *testing.T) {
	ca := newTestCA(t)
	if _, err := ca.Issue(IssueOptions{CommonName: "x", Usage: x509.ExtKeyUsageEmailProtection}); err == nil {
		t.Error("Issue accepted a non-TLS usage")
	}
	if _, err := ca.Issue(IssueOptions{Usage: x509.ExtKeyUsageClientAuth}); err == nil {
		t.Error("Issue accepted an empty common name")
	}
}

func TestSaveAndLoadCA(t *testing.T) {
	dir := t.TempDir()
	ca := newTestCA(t)
	if err := ca.SaveFiles(dir); err != nil {
		t.Fatalf("SaveFiles: %v", err)
	}
	loaded, err := LoadCAFromDir(dir)
	if err != nil {
		t.Fatalf("LoadCAFromDir: %v", err)
	}
	cert, err := loaded.Issue(IssueOptions{CommonName: "system:admin", Usage: x509.ExtKeyUsageClientAuth})
	if err != nil {
		t.Fatalf("Issue with loaded CA: %v", err)
	}
	if _, err := ca.Verify(cert.CertPEM, x509.ExtKeyUsageClientAuth, time.Now()); err != nil {
		t.Errorf("certificate from reloaded CA does not verify against the original: %v", err)
	}
}

func TestWriteFilesUsesPrivateKeyPermissions(t *testing.T) {
	dir := t.TempDir()
	cert, err := newTestCA(t).Issue(IssueOptions{CommonName: "system:admin", Usage: x509.ExtKeyUsageClientAuth})
	if err != nil {
		t.Fatalf("Issue: %v", err)
	}
	certPath, keyPath := dir+"/admin.crt", dir+"/admin.key"
	if err := cert.WriteFiles(certPath, keyPath); err != nil {
		t.Fatalf("WriteFiles: %v", err)
	}
	info, err := os.Stat(keyPath)
	if err != nil {
		t.Fatalf("stat key: %v", err)
	}
	// Windows has no Unix permission bits; the deployment target is Linux.
	if runtime.GOOS != "windows" {
		if mode := info.Mode().Perm(); mode != 0o600 {
			t.Errorf("key mode = %o, want 600", mode)
		}
	}
	block, _ := pem.Decode(cert.KeyPEM)
	if block == nil || block.Type != "EC PRIVATE KEY" {
		t.Errorf("key PEM type = %v", block)
	}
}
