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
