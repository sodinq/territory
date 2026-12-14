// Package config parses the HCL a user writes: cluster.hcl and workload
// manifests. The result is the API's own types, so there is exactly one
// definition of what a workload means.
package config

import (
	"fmt"
	"time"

	"github.com/hashicorp/hcl/v2/hclsimple"
)

type Cluster struct {
	Cluster ClusterBlock `hcl:"cluster,block"`
}

type ClusterBlock struct {
	Name       string `hcl:"name,label"`
	APIVersion string `hcl:"api_version,optional"`

	ControlPlane *ControlPlaneBlock `hcl:"control_plane,block"`
	Storage      *StorageBlock      `hcl:"storage,block"`
	Server       *ServerBlock       `hcl:"server,block"`
	Agent        *AgentBlock        `hcl:"agent,block"`
	Defaults     *DefaultsBlock     `hcl:"defaults,block"`
}

type ControlPlaneBlock struct {
	Endpoints      []string `hcl:"endpoints,optional"`
	LeaderElection *bool    `hcl:"leader_election,optional"`
}

type StorageBlock struct {
	EtcdEndpoints []string `hcl:"etcd_endpoints,optional"`
	// Embedded runs a single-node etcd managed by territory (0.1 dev
	// only; production HA etcd is external).
	Embedded *bool  `hcl:"embedded,optional"`
	DataDir  string `hcl:"data_dir,optional"`
	CACert   string `hcl:"ca_cert,optional"`
	Cert     string `hcl:"cert,optional"`
	Key      string `hcl:"key,optional"`
}

type ServerBlock struct {
	Listen                   string `hcl:"listen,optional"`
	TLSCert                  string `hcl:"tls_cert,optional"`
	TLSKey                   string `hcl:"tls_key,optional"`
	ClientCA                 string `hcl:"client_ca,optional"`
	ReadHeaderTimeoutSeconds *int   `hcl:"read_header_timeout_seconds,optional"`
}

// AgentBlock holds node defaults, used both by `trctl join` and by
// territory-agent when it is started without flags.
type AgentBlock struct {
	// DataDir is the node's data root, default /var/lib/territory.
	DataDir                  string            `hcl:"data_dir,optional"`
	Labels                   map[string]string `hcl:"labels,optional"`
	HeartbeatIntervalSeconds *int              `hcl:"heartbeat_interval_seconds,optional"`
	LeaseDurationSeconds     *int              `hcl:"lease_duration_seconds,optional"`
	// CPU and Memory advertise capacity; empty means "detect".
	CPU          string `hcl:"cpu,optional"`
	Memory       string `hcl:"memory,optional"`
	MaxWorkloads *int   `hcl:"max_workloads,optional"`
}

// DefaultsBlock holds cluster-wide defaults for workloads.
type DefaultsBlock struct {
	// JavaVersion is the default JVM major version.
	JavaVersion string `hcl:"java_version,optional"`
	// MinecraftVersion is the default server version.
	MinecraftVersion string `hcl:"minecraft_version,optional"`
	// Memory is the default heap size for a workload.
	Memory string `hcl:"memory,optional"`
	// CPU is the default CPU request.
	CPU string `hcl:"cpu,optional"`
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

// Default returns a config suitable for a single-machine dev cluster.
func Default() *Cluster {
	embedded := true
	return &Cluster{Cluster: ClusterBlock{
		Name:       "dev",
		APIVersion: "territory.io/v1alpha1",
		ControlPlane: &ControlPlaneBlock{
			Endpoints: []string{"127.0.0.1:9443"},
		},
		Storage: &StorageBlock{
			EtcdEndpoints: []string{"127.0.0.1:2379"},
			Embedded:      &embedded,
			DataDir:       "./.territory/etcd",
		},
		Server: &ServerBlock{Listen: "127.0.0.1:9443"},
	}}
}

// Validate checks the invariants every component relies on.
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

// isLoopbackListen reports whether addr binds only to the loopback
// interface.
func isLoopbackListen(addr string) bool {
	for _, prefix := range []string{"127.0.0.1:", "localhost:", "[::1]:"} {
		if len(addr) >= len(prefix) && addr[:len(prefix)] == prefix {
			return true
		}
	}
	return false
}

// EtcdEndpoints returns the configured etcd endpoints, or nil when the
// config leaves storage to the caller's defaults.
func (c *ClusterBlock) EtcdEndpoints() []string {
	if c == nil || c.Storage == nil {
		return nil
	}
	return c.Storage.EtcdEndpoints
}

// HeartbeatInterval returns the configured heartbeat interval or its
// default.
func (a *AgentBlock) HeartbeatInterval() time.Duration {
	if a != nil && a.HeartbeatIntervalSeconds != nil && *a.HeartbeatIntervalSeconds > 0 {
		return time.Duration(*a.HeartbeatIntervalSeconds) * time.Second
	}
	return 10 * time.Second
}

// LeaseDuration returns the configured lease duration or its default.
func (a *AgentBlock) LeaseDuration() time.Duration {
	if a != nil && a.LeaseDurationSeconds != nil && *a.LeaseDurationSeconds > 0 {
		return time.Duration(*a.LeaseDurationSeconds) * time.Second
	}
	return 40 * time.Second
}
