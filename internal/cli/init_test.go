package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSystemdUnitLooksLikeAUnit(t *testing.T) {
	unit := unitFile("territory control plane", "territory-server --listen :9443")
	for _, want := range []string{
		"[Unit]\n",
		"Description=territory control plane",
		"[Service]\n",
		"ExecStart=territory-server --listen :9443",
		"Restart=always\n",
		"[Install]\n",
		"WantedBy=multi-user.target",
	} {
		if !strings.Contains(unit, want) {
			t.Errorf("unit lacks %q:\n%s", want, unit)
		}
	}
}

func TestWriteUnitCreatesDirectory(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "systemd")
	path, err := writeUnit(dir, "territory-agent.service", unitFile("agent", "territory-agent"))
	if err != nil {
		t.Fatalf("writeUnit: %v", err)
	}
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read unit: %v", err)
	}
	if !strings.Contains(string(content), "ExecStart=territory-agent") {
		t.Errorf("unit content = %q", content)
	}
}

func TestInitReadsClusterConfig(t *testing.T) {
	pkiDir := filepath.Join(t.TempDir(), "pki")
	configPath := filepath.Join(t.TempDir(), "cluster.hcl")
	content := fmt.Sprintf(`cluster "from-config" {
  control_plane {
    endpoints = ["cp1:9443"]
  }
  server {
    listen   = ":9443"
    tls_cert = %q
    tls_key  = %q
  }
}
`, filepath.Join(pkiDir, "server.crt"), filepath.Join(pkiDir, "server.key"))
	if err := os.WriteFile(configPath, []byte(content), 0o644); err != nil {
		t.Fatalf("write config: %v", err)
	}

	var out strings.Builder
	root := New(Options{Out: &out, ErrOut: &out})
	root.SetArgs([]string{"init", "--config", configPath})
	if err := root.ExecuteContext(t.Context()); err != nil {
		t.Fatalf("init --config: %v", err)
	}
	if _, err := os.Stat(filepath.Join(pkiDir, "ca.crt")); err != nil {
		t.Errorf("CA was not written to the directory named by the config: %v", err)
	}
	// The printed commands use the config's cluster name and endpoint.
	if !strings.Contains(out.String(), `cluster "from-config"`) || !strings.Contains(out.String(), "https://cp1:9443") {
		t.Errorf("output does not reflect the config:\n%s", out.String())
	}
}

func TestInitWritesCertificateMaterialAndUnit(t *testing.T) {
	pkiDir := filepath.Join(t.TempDir(), "pki")
	unitDir := filepath.Join(t.TempDir(), "systemd")
	var out strings.Builder
	root := New(Options{Out: &out, ErrOut: &out})
	root.SetArgs([]string{"init", "--pki-dir", pkiDir, "--cluster-name", "demo", "--unit-dir", unitDir, "--endpoint", "cp1:9443"})
	if err := root.ExecuteContext(t.Context()); err != nil {
		t.Fatalf("init: %v", err)
	}
	for _, name := range []string{"ca.crt", "ca.key", "server.crt", "server.key", "admin.crt", "admin.key"} {
		if _, err := os.Stat(filepath.Join(pkiDir, name)); err != nil {
			t.Errorf("missing %s: %v", name, err)
		}
	}
	unit, err := os.ReadFile(filepath.Join(unitDir, "territory-server.service"))
	if err != nil {
		t.Fatalf("read unit: %v", err)
	}
	if !strings.Contains(string(unit), "--pki-dir "+pkiDir) || !strings.Contains(string(unit), "--listen :9443") {
		t.Errorf("unit does not describe the server that was initialised:\n%s", unit)
	}

	// A second run must refuse rather than silently replace the cluster CA.
	root = New(Options{Out: &out, ErrOut: &out})
	root.SetArgs([]string{"init", "--pki-dir", pkiDir, "--cluster-name", "demo"})
	if err := root.ExecuteContext(t.Context()); err == nil {
		t.Error("init replaced an existing CA without --force")
	}
}

func TestInitCheckReportsWithoutWriting(t *testing.T) {
	pkiDir := filepath.Join(t.TempDir(), "pki")
	var out strings.Builder
	root := New(Options{Out: &out, ErrOut: &out})
	root.SetArgs([]string{"init", "--check", "--pki-dir", pkiDir, "--cluster-name", "demo", "--endpoint", "cp1:9443"})
	if err := root.ExecuteContext(t.Context()); err != nil {
		t.Fatalf("init --check: %v\n%s", err, out.String())
	}
	report := out.String()
	for _, want := range []string{"ok  cluster name", "ok  pki directory", "will be created", "ok  existing CA", "ok  endpoints"} {
		if !strings.Contains(report, want) {
			t.Errorf("check output lacks %q:\n%s", want, report)
		}
	}
	if _, err := os.Stat(pkiDir); !os.IsNotExist(err) {
		t.Errorf("init --check wrote the PKI directory: %v", err)
	}
}

func TestInitCheckReportsFailures(t *testing.T) {
	pkiDir := filepath.Join(t.TempDir(), "pki")
	if err := os.MkdirAll(pkiDir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(pkiDir, "ca.crt"), []byte("existing CA"), 0o600); err != nil {
		t.Fatalf("write CA: %v", err)
	}
	var out strings.Builder
	root := New(Options{Out: &out, ErrOut: &out})
	root.SetArgs([]string{"init", "--check", "--pki-dir", pkiDir, "--cluster-name", "demo", "--endpoint", "no-port"})
	err := root.ExecuteContext(t.Context())
	if err == nil || !strings.Contains(err.Error(), "preflight failed: 2 check(s) failed") {
		t.Fatalf("init --check error = %v, want two failed checks\n%s", err, out.String())
	}
	for _, want := range []string{"FAIL  existing CA", "FAIL  endpoints", "not host:port: no-port"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("check output lacks %q:\n%s", want, out.String())
		}
	}
	if _, err := os.Stat(filepath.Join(pkiDir, "server.crt")); !os.IsNotExist(err) {
		t.Errorf("a failing init --check wrote files: %v", err)
	}
}

func TestInitRollsBackNewDirectory(t *testing.T) {
	pkiDir := filepath.Join(t.TempDir(), "pki")
	unitDir := filepath.Join(t.TempDir(), "systemd")
	// A regular file where the unit directory should be makes the final
	// write fail after the PKI files were already written.
	if err := os.WriteFile(unitDir, []byte("not a directory"), 0o600); err != nil {
		t.Fatalf("write file: %v", err)
	}
	var out strings.Builder
	root := New(Options{Out: &out, ErrOut: &out})
	root.SetArgs([]string{"init", "--pki-dir", pkiDir, "--cluster-name", "demo", "--unit-dir", unitDir})
	if err := root.ExecuteContext(t.Context()); err == nil {
		t.Fatalf("init succeeded despite an unusable unit directory:\n%s", out.String())
	}
	if _, err := os.Stat(pkiDir); !os.IsNotExist(err) {
		t.Errorf("failed init left the PKI directory behind: %v", err)
	}
}

func TestInitRollsBackExistingDirectory(t *testing.T) {
	pkiDir := filepath.Join(t.TempDir(), "pki")
	// server.crt as a directory makes issuing the server certificate fail
	// after the CA files were written.
	if err := os.MkdirAll(filepath.Join(pkiDir, "server.crt"), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	var out strings.Builder
	root := New(Options{Out: &out, ErrOut: &out})
	root.SetArgs([]string{"init", "--pki-dir", pkiDir, "--cluster-name", "demo"})
	if err := root.ExecuteContext(t.Context()); err == nil {
		t.Fatalf("init succeeded despite server.crt being a directory:\n%s", out.String())
	}
	for _, name := range []string{"ca.crt", "ca.key", "server.key", "admin.crt", "admin.key"} {
		if _, err := os.Stat(filepath.Join(pkiDir, name)); !os.IsNotExist(err) {
			t.Errorf("failed init left %s behind: %v", name, err)
		}
	}
	if info, err := os.Stat(filepath.Join(pkiDir, "server.crt")); err != nil || !info.IsDir() {
		t.Errorf("rollback disturbed the pre-existing server.crt directory: %v", err)
	}
}
