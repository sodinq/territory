package config

import (
	"fmt"
	"strings"
	"time"

	"github.com/hashicorp/hcl/v2/hclsimple"
	"github.com/sodinq/territory/api/v1"
)

type Cluster struct {
	Cluster ClusterBlock `hcl:"cluster,block"`
}

type ClusterBlock struct {
	Name         string             `hcl:"name,label"`
	APIVersion   string             `hcl:"api_version,optional"`
	ControlPlane *ControlPlaneBlock `hcl:"control_plane,block"`
	Storage      *StorageBlock      `hcl:"storage,block"`
	Server       *ServerBlock       `hcl:"server,block"`
	Agent        *AgentBlock        `hcl:"agent,block"`
	Extensions   *ExtensionsBlock   `hcl:"extensions,block"`
	Defaults     *DefaultsBlock     `hcl:"defaults,block"`
	Audit        *AuditBlock        `hcl:"audit,block"`
	Worlds       *WorldsBlock       `hcl:"worlds,block"`
}

type WorldsBlock struct {
	Dir  string `hcl:"dir,optional"`
	Keep *int   `hcl:"keep,optional"`
}

func (c *ClusterBlock) WorldKeep() int {
	if c == nil || c.Worlds == nil || c.Worlds.Keep == nil {
		return 3
	}
	return *c.Worlds.Keep
}

func (c *ClusterBlock) WorldsDir() string {
	if c == nil || c.Worlds == nil {
		return ""
	}
	return c.Worlds.Dir
}

type AuditBlock struct {
	Retention string `hcl:"retention,optional"`
}

func (c *ClusterBlock) AuditRetention() (time.Duration, error) {
	if c == nil || c.Audit == nil || c.Audit.Retention == "" {
		return 168 * time.Hour, nil
	}
	duration, err := time.ParseDuration(c.Audit.Retention)
	if err != nil {
		return 0, fmt.Errorf("audit.retention %q must be a duration like 168h: %w", c.Audit.Retention, err)
	}
	if duration < 0 {
		return 0, fmt.Errorf("audit.retention %q must not be negative", c.Audit.Retention)
	}
	return duration, nil
}

type ExtensionsBlock struct {
	Dir              string   `hcl:"dir,optional"`
	RunAs            string   `hcl:"run_as,optional"`
	RequireSignature bool     `hcl:"require_signature,optional"`
	TrustedKeys      []string `hcl:"trusted_keys,optional"`
}

type ControlPlaneBlock struct {
	Endpoints      []string `hcl:"endpoints,optional"`
	LeaderElection *bool    `hcl:"leader_election,optional"`
}

type StorageBlock struct {
	EtcdEndpoints []string `hcl:"etcd_endpoints,optional"`
	Embedded      *bool    `hcl:"embedded,optional"`
	DataDir       string   `hcl:"data_dir,optional"`
	CACert        string   `hcl:"ca_cert,optional"`
	Cert          string   `hcl:"cert,optional"`
	Key           string   `hcl:"key,optional"`
}

type ServerBlock struct {
	Listen                   string          `hcl:"listen,optional"`
	TLSCert                  string          `hcl:"tls_cert,optional"`
	TLSKey                   string          `hcl:"tls_key,optional"`
	ClientCA                 string          `hcl:"client_ca,optional"`
	ReadHeaderTimeoutSeconds *int            `hcl:"read_header_timeout_seconds,optional"`
	RateLimit                *RateLimitBlock `hcl:"rate_limit,block"`
}

type RateLimitBlock struct {
	RequestsPerSecond     float64 `hcl:"requests_per_second,optional"`
	Burst                 int     `hcl:"burst,optional"`
	JoinRequestsPerSecond float64 `hcl:"join_requests_per_second,optional"`
	JoinBurst             int     `hcl:"join_burst,optional"`
}

type AgentBlock struct {
	DataDir                  string            `hcl:"data_dir,optional"`
	Address                  string            `hcl:"address,optional"`
	WorldsDir                string            `hcl:"worlds_dir,optional"`
	Labels                   map[string]string `hcl:"labels,optional"`
	HeartbeatIntervalSeconds *int              `hcl:"heartbeat_interval_seconds,optional"`
	LeaseDurationSeconds     *int              `hcl:"lease_duration_seconds,optional"`
	CPU                      string            `hcl:"cpu,optional"`
	Memory                   string            `hcl:"memory,optional"`
	MaxWorkloads             *int              `hcl:"max_workloads,optional"`
}

type DefaultsBlock struct {
	JavaVersion      string `hcl:"java_version,optional"`
	MinecraftVersion string `hcl:"minecraft_version,optional"`
	Memory           string `hcl:"memory,optional"`
	CPU              string `hcl:"cpu,optional"`
}

func Load(path string) (*Cluster, error) {
	var parsed Cluster
	if err := hclsimple.DecodeFile(path, nil, &parsed); err != nil {
		return nil, fmt.Errorf("config: parse %s: %w", path, err)
	}
	if err := parsed.Validate(); err != nil {
		return nil, fmt.Errorf("config: %s: %w", path, err)
	}
	return &parsed, nil
}

func Default() *Cluster {
	embedded := true
	return &Cluster{Cluster: ClusterBlock{
		Name:       "dev",
		APIVersion: v1.GroupVersion,
		ControlPlane: &ControlPlaneBlock{
			Endpoints: []string{"127.0.0.1:9443"},
		},
		Storage: &StorageBlock{
			EtcdEndpoints: []string{"127.0.0.1:2379"},
			Embedded:      &embedded,
			DataDir:       "./.territory/etcd",
		},
		Server: &ServerBlock{Listen: "127.0.0.1:9443"},
		Worlds: &WorldsBlock{Dir: "/var/lib/territory/worlds"},
	}}
}

func (c *Cluster) Validate() error {
	name := c.Cluster.Name
	if name == "" {
		return fmt.Errorf("cluster name is required")
	}
	if c.Cluster.Storage != nil && c.Cluster.Storage.Embedded != nil && *c.Cluster.Storage.Embedded {
		if len(c.Cluster.Storage.EtcdEndpoints) == 0 {
			return fmt.Errorf("cluster %q: storage.embedded needs at least one etcd_endpoints entry", name)
		}
	}
	if c.Cluster.Server != nil {
		cfg := c.Cluster.Server
		hasCert := cfg.TLSCert != "" && cfg.TLSKey != ""
		if cfg.Listen != "" && !hasCert && !isLoopbackListen(cfg.Listen) {
			return fmt.Errorf("cluster %q: server %q needs tls_cert and tls_key unless it only listens on loopback", name, cfg.Listen)
		}
		if rl := cfg.RateLimit; rl != nil {
			if rl.RequestsPerSecond <= 0 {
				return fmt.Errorf("cluster %q: server.rate_limit.requests_per_second must be > 0", name)
			}
			if rl.Burst <= 0 {
				return fmt.Errorf("cluster %q: server.rate_limit.burst must be > 0", name)
			}
			if rl.JoinRequestsPerSecond < 0 || rl.JoinBurst < 0 {
				return fmt.Errorf("cluster %q: server.rate_limit join values must not be negative", name)
			}
		}
	}
	if _, err := c.Cluster.AuditRetention(); err != nil {
		return fmt.Errorf("cluster %q: %w", name, err)
	}
	if c.Cluster.Worlds != nil && c.Cluster.Worlds.Keep != nil && *c.Cluster.Worlds.Keep < 0 {
		return fmt.Errorf("cluster %q: worlds.keep must not be negative", name)
	}
	if ext := c.Cluster.Extensions; ext != nil {
		if ext.RequireSignature && len(ext.TrustedKeys) == 0 {
			return fmt.Errorf("cluster %q: extensions.require_signature needs at least one extensions.trusted_keys entry", name)
		}
		for _, key := range ext.TrustedKeys {
			if strings.TrimSpace(key) == "" {
				return fmt.Errorf("cluster %q: extensions.trusted_keys must not contain empty entries", name)
			}
		}
	}
	if c.Cluster.Agent != nil {
		lease := c.Cluster.Agent.LeaseDurationSeconds
		interval := c.Cluster.Agent.HeartbeatIntervalSeconds
		if lease != nil && interval != nil && *lease < 3**interval {
			return fmt.Errorf("cluster %q: agent.lease_duration_seconds (%d) must be at least 3x heartbeat_interval_seconds (%d)", name, *lease, *interval)
		}
	}
	return nil
}

func isLoopbackListen(addr string) bool {
	for _, prefix := range []string{"127.0.0.1:", "localhost:", "[::1]:"} {
		if strings.HasPrefix(addr, prefix) {
			return true
		}
	}
	return false
}

func (c *ClusterBlock) EtcdEndpoints() []string {
	if c == nil || c.Storage == nil {
		return nil
	}
	return c.Storage.EtcdEndpoints
}

func (a *AgentBlock) HeartbeatInterval() time.Duration {
	if a != nil && a.HeartbeatIntervalSeconds != nil && *a.HeartbeatIntervalSeconds > 0 {
		return time.Duration(*a.HeartbeatIntervalSeconds) * time.Second
	}
	return 10 * time.Second
}

func (a *AgentBlock) LeaseDuration() time.Duration {
	if a != nil && a.LeaseDurationSeconds != nil && *a.LeaseDurationSeconds > 0 {
		return time.Duration(*a.LeaseDurationSeconds) * time.Second
	}
	return 40 * time.Second
}
