package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestLoadExample(t *testing.T) {
	path := filepath.Join("..", "..", "configs", "cluster.example.hcl")
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load(%s): %v", path, err)
	}
	if cfg.Cluster.Name != "prod" {
		t.Errorf("cluster name = %q, want prod", cfg.Cluster.Name)
	}
	if endpoints := cfg.Cluster.EtcdEndpoints(); len(endpoints) != 1 || endpoints[0] != "127.0.0.1:2379" {
		t.Errorf("etcd endpoints = %v", endpoints)
	}
	if cfg.Cluster.Server == nil || cfg.Cluster.Server.Listen != ":9443" {
		t.Errorf("server listen = %+v, want :9443", cfg.Cluster.Server)
	}
	if cfg.Cluster.Agent == nil {
		t.Fatal("agent block was not parsed")
	}
	if got := cfg.Cluster.Agent.LeaseDuration(); got.Seconds() != 40 {
		t.Errorf("lease duration = %s, want 40s", got)
	}
	if got := cfg.Cluster.Agent.HeartbeatInterval(); got.Seconds() != 10 {
		t.Errorf("heartbeat interval = %s, want 10s", got)
	}
	if cfg.Cluster.Defaults == nil || cfg.Cluster.Defaults.JavaVersion != "21" {
		t.Errorf("defaults = %+v, want java_version 21", cfg.Cluster.Defaults)
	}
}

func TestDefaultIsValid(t *testing.T) {
	cfg := Default()
	if err := cfg.Validate(); err != nil {
		t.Fatalf("Default() does not validate: %v", err)
	}
}

func TestValidateRejects(t *testing.T) {
	tests := []struct {
		name  string
		cfg   *Cluster
		field string
	}{
		{
			name: "no cluster name",
			cfg: &Cluster{Cluster: ClusterBlock{
				Server: &ServerBlock{Listen: "127.0.0.1:9443"},
			}},
			field: "name",
		},
		{
			name: "cleartext listen on a routable address",
			cfg: &Cluster{Cluster: ClusterBlock{
				Name:   "prod",
				Server: &ServerBlock{Listen: ":9443"},
			}},
			field: "tls",
		},
		{
			name: "lease shorter than three heartbeats",
			cfg: &Cluster{Cluster: ClusterBlock{
				Name:   "prod",
				Server: &ServerBlock{Listen: "127.0.0.1:9443"},
				Agent: &AgentBlock{
					HeartbeatIntervalSeconds: new(10),
					LeaseDurationSeconds:     new(20),
				},
			}},
			field: "lease",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if err := tc.cfg.Validate(); err == nil {
				t.Fatalf("Validate accepted an invalid config (want a %s error)", tc.field)
			}
		})
	}
}

func TestValidateAllowsLoopbackCleartext(t *testing.T) {
	cfg := &Cluster{Cluster: ClusterBlock{
		Name:   "dev",
		Server: &ServerBlock{Listen: "127.0.0.1:9443"},
	}}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("loopback cleartext should be allowed: %v", err)
	}
}

func intPtr(v int) *int { return new(v) }

func TestShippedExamplesLoad(t *testing.T) {
	configs, err := filepath.Glob(filepath.Join("..", "..", "configs", "*.hcl"))
	if err != nil || len(configs) == 0 {
		t.Fatalf("no config examples found: %v", err)
	}
	for _, path := range configs {
		cfg, err := Load(path)
		if err != nil {
			t.Errorf("%s: %v", path, err)
			continue
		}
		if cfg.Cluster.Name == "" {
			t.Errorf("%s: cluster has no name", path)
		}
	}
	workloads, err := filepath.Glob(filepath.Join("..", "..", "examples", "workload-*.hcl"))
	if err != nil || len(workloads) < 2 {
		t.Fatalf("expected at least two workload examples, found %v (%v)", workloads, err)
	}
	for _, path := range workloads {
		parsed, err := LoadWorkloads(path)
		if err != nil {
			t.Errorf("%s: %v", path, err)
			continue
		}
		for _, workload := range parsed {
			if err := workload.Validate(); err != nil {
				t.Errorf("%s: %v", path, err)
			}
		}
	}
}

func TestAuditAndRateLimitConfig(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "cluster.hcl")
	src := `cluster "c" {
  audit {
    retention = "24h"
  }
  server {
    rate_limit {
      requests_per_second      = 10
      burst                    = 20
      join_requests_per_second = 1
      join_burst               = 2
    }
  }
}
`
	if err := os.WriteFile(path, []byte(src), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	retention, err := cfg.Cluster.AuditRetention()
	if err != nil || retention != 24*time.Hour {
		t.Fatalf("AuditRetention = %s, %v", retention, err)
	}
	rl := cfg.Cluster.Server.RateLimit
	if rl == nil || rl.RequestsPerSecond != 10 || rl.Burst != 20 || rl.JoinRequestsPerSecond != 1 || rl.JoinBurst != 2 {
		t.Fatalf("rate limit = %+v", rl)
	}
	def := &ClusterBlock{}
	if got, err := def.AuditRetention(); err != nil || got != 168*time.Hour {
		t.Fatalf("default retention = %s, %v", got, err)
	}
	badRetention := filepath.Join(dir, "bad-retention.hcl")
	_ = os.WriteFile(badRetention, []byte("cluster \"c\" {\n  audit {\n    retention = \"forever\"\n  }\n}\n"), 0o600)
	if _, err := Load(badRetention); err == nil || !strings.Contains(err.Error(), "audit.retention") {
		t.Fatalf("invalid retention error = %v", err)
	}
	badRate := filepath.Join(dir, "bad-rate.hcl")
	_ = os.WriteFile(badRate, []byte("cluster \"c\" {\n  server {\n    rate_limit {\n      requests_per_second = 0\n      burst = 1\n    }\n  }\n}\n"), 0o600)
	if _, err := Load(badRate); err == nil || !strings.Contains(err.Error(), "requests_per_second") {
		t.Fatalf("invalid rate limit error = %v", err)
	}
}

func TestExtensionsRunAsConfig(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "cluster.hcl")
	src := "cluster \"c\" {\n  extensions {\n    dir = \"/var/lib/territory/extensions\"\n    run_as = \"territory\"\n  }\n}\n"
	if err := os.WriteFile(path, []byte(src), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Cluster.Extensions == nil || cfg.Cluster.Extensions.RunAs != "territory" {
		t.Fatalf("extensions = %+v", cfg.Cluster.Extensions)
	}
}

func TestWorldsConfig(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "cluster.hcl")
	src := "cluster \"c\" {\n  worlds {\n    dir = \"/var/lib/territory/worlds\"\n  }\n}\n"
	if err := os.WriteFile(path, []byte(src), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got := cfg.Cluster.WorldsDir(); got != "/var/lib/territory/worlds" {
		t.Fatalf("WorldsDir = %q", got)
	}
	if def := Default(); def.Cluster.WorldsDir() == "" {
		t.Fatal("Default config has no worlds dir")
	}
	if got := cfg.Cluster.WorldKeep(); got != 3 {
		t.Fatalf("default WorldKeep = %d, want 3", got)
	}
	withKeep := filepath.Join(dir, "keep.hcl")
	if err := os.WriteFile(withKeep, []byte("cluster \"c\" {\n  worlds {\n    keep = 2\n  }\n}\n"), 0o600); err != nil {
		t.Fatalf("write keep config: %v", err)
	}
	cfg, err = Load(withKeep)
	if err != nil || cfg.Cluster.WorldKeep() != 2 {
		t.Fatalf("WorldKeep = %d, err=%v", cfg.Cluster.WorldKeep(), err)
	}
	badKeep := filepath.Join(dir, "bad-keep.hcl")
	_ = os.WriteFile(badKeep, []byte("cluster \"c\" {\n  worlds {\n    keep = -1\n  }\n}\n"), 0o600)
	if _, err := Load(badKeep); err == nil {
		t.Fatal("negative worlds.keep accepted")
	}
	if got := (&ClusterBlock{}).WorldsDir(); got != "" {
		t.Fatalf("empty cluster WorldsDir = %q", got)
	}
}

func TestExtensionsSignatureConfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), "extensions.hcl")
	if err := os.WriteFile(path, []byte(`
cluster "c" {
  extensions {
    require_signature = true
    trusted_keys      = ["base64:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=", "/etc/territory/release.pub"]
  }
}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if cfg.Cluster.Extensions == nil || !cfg.Cluster.Extensions.RequireSignature {
		t.Fatalf("extensions = %+v", cfg.Cluster.Extensions)
	}
	if len(cfg.Cluster.Extensions.TrustedKeys) != 2 {
		t.Fatalf("trusted_keys = %v", cfg.Cluster.Extensions.TrustedKeys)
	}
	invalid := &Cluster{Cluster: ClusterBlock{
		Name:       "c",
		Extensions: &ExtensionsBlock{RequireSignature: true},
	}}
	if err := invalid.Validate(); err == nil || !strings.Contains(err.Error(), "require_signature") {
		t.Fatalf("missing trusted_keys error = %v", err)
	}
}
