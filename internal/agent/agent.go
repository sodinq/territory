// Package agent is the node side: register with the control plane, watch this
// node's allocations, supervise their processes, report status.
//
// The agent dials out, never accepts inbound control, and keeps running
// servers alive while the control plane is unreachable.
package agent

import (
	"context"
	"errors"
	"fmt"
	"os"
	goruntime "runtime"
	"time"

	"go.uber.org/zap"

	"github.com/sodinq/territory/api/v1alpha1"
	"github.com/sodinq/territory/internal/agent/runtime"
	"github.com/sodinq/territory/internal/agent/supervisor"
	"github.com/sodinq/territory/internal/version"
)

var ErrTransportNotImplemented = errors.New(
	"agent: the control-plane transport is not implemented in this milestone; " +
		"see docs/explanation/roadmap.md (T10)")

// Defaults for agent behaviour.
const (
	// DefaultControlPlanePort is the API server's port.
	DefaultControlPlanePort = "9443"
	// DefaultDataDir is the node's data root.
	DefaultDataDir = "/var/lib/territory"
	// DefaultHeartbeatInterval is how often the lease is renewed.
	DefaultHeartbeatInterval = 10 * time.Second
	// DefaultLeaseDuration is how long the control plane tolerates silence.
	DefaultLeaseDuration = 40 * time.Second
)

type Config struct {
	// NodeName is the node's identity in the cluster. Defaults to the
	// hostname.
	NodeName     string
	ControlPlane string
	DataDir      string
	Labels       map[string]string
	Region       string
	Zone         string
	// Capacity is what the node advertises. Zero fields fall back to
	// detected hardware.
	Capacity          v1alpha1.NodeCapacity
	HeartbeatInterval time.Duration
	LeaseDuration     time.Duration
	// Insecure disables TLS to the control plane. Dev mode only.
	Insecure   bool
	CACertFile string
	CertFile   string
	KeyFile    string
}

type Options struct {
	Runtimes   *runtime.Registry
	Supervisor *supervisor.Supervisor
	Logger     *zap.Logger
	Now        func() time.Time
}

type Agent struct {
	cfg      Config
	runtimes *runtime.Registry
	super    *supervisor.Supervisor
	log      *zap.Logger
	now      func() time.Time
	started  time.Time
}

func New(cfg Config, opts Options) (*Agent, error) {
	if cfg.ControlPlane == "" {
		return nil, errors.New("agent: ControlPlane is required")
	}
	if cfg.NodeName == "" {
		hostname, err := os.Hostname()
		if err != nil {
			return nil, fmt.Errorf("agent: determine node name: %w", err)
		}
		cfg.NodeName = hostname
	}
	if cfg.DataDir == "" {
		cfg.DataDir = DefaultDataDir
	}
	if cfg.HeartbeatInterval == 0 {
		cfg.HeartbeatInterval = DefaultHeartbeatInterval
	}
	if cfg.LeaseDuration == 0 {
		cfg.LeaseDuration = DefaultLeaseDuration
	}
	if cfg.LeaseDuration < 3*cfg.HeartbeatInterval {
		return nil, fmt.Errorf("agent: LeaseDuration (%s) must be at least 3x HeartbeatInterval (%s)", cfg.LeaseDuration, cfg.HeartbeatInterval)
	}
	if !cfg.Insecure && (cfg.CertFile == "" || cfg.KeyFile == "") {
		return nil, errors.New("agent: TLS credentials are required unless Insecure is set")
	}

	runtimes := opts.Runtimes
	if runtimes == nil {
		return nil, errors.New("agent: no runtimes configured")
	}
	log := opts.Logger
	if log == nil {
		log = zap.NewNop()
	}
	sup := opts.Supervisor
	if sup == nil {
		built, err := supervisor.New(supervisor.Options{
			Runtimes: runtimes,
			DataDir:  cfg.DataDir,
			Logger:   log,
		})
		if err != nil {
			return nil, err
		}
		sup = built
	}
	now := opts.Now
	if now == nil {
		now = time.Now
	}
	return &Agent{
		cfg:      cfg,
		runtimes: runtimes,
		super:    sup,
		log:      log,
		now:      now,
		started:  now(),
	}, nil
}

func (a *Agent) Info() v1alpha1.AgentInfo {
	info := v1alpha1.AgentInfo{
		Version:  version.Version,
		OS:       goruntime.GOOS,
		Arch:     goruntime.GOARCH,
		Runtimes: a.runtimes.Names(),
	}
	info.StartedAt = v1alpha1.NewTimestamp(a.started)
	if major := detectJavaMajor(); major != "" {
		info.JavaVersions = []string{major}
	}
	return info
}

// Node returns the Node spec this agent registers, so that the join flow and
// tests agree on what is advertised.
func (a *Agent) Node() *v1alpha1.Node {
	node := &v1alpha1.Node{
		TypeMeta: v1alpha1.TypeMeta{
			APIVersion: v1alpha1.GroupVersion,
			Kind:       v1alpha1.KindNode,
		},
	}
	node.ObjectMeta.Name = a.cfg.NodeName
	node.ObjectMeta.Labels = a.cfg.Labels
	node.Spec = v1alpha1.NodeSpec{
		Region:               a.cfg.Region,
		Zone:                 a.cfg.Zone,
		Capacity:             a.Capacity(),
		Address:              a.cfg.ControlPlane,
		LeaseDurationSeconds: int32(a.cfg.LeaseDuration.Seconds()),
	}
	node.Status = v1alpha1.NodeStatus{
		Phase: v1alpha1.NodePhaseReady,
		Agent: a.Info(),
	}
	return node
}

func (a *Agent) Capacity() v1alpha1.NodeCapacity {
	capacity := a.cfg.Capacity
	if capacity.CPUMillicores == 0 {
		capacity.CPUMillicores = int64(goruntime.NumCPU()) * 1000
	}
	return capacity
}

// Run serves until ctx is cancelled.
//
// TODO(T10): open the gRPC session, register the Node, stream
// AllocationEvents for this node into Supervisor.Ensure, send status and
// lease renewals every HeartbeatInterval, and reconnect with jittered
// backoff when the control plane is unreachable. Until that transport
// exists Run reports the gap instead of pretending to work.
func (a *Agent) Run(ctx context.Context) error {
	a.log.Info("agent starting",
		zap.String("node", a.cfg.NodeName),
		zap.String("controlPlane", a.cfg.ControlPlane),
		zap.String("dataDir", a.cfg.DataDir),
		zap.Strings("runtimes", a.runtimes.Names()),
		zap.String("version", version.Version),
	)
	if err := ctx.Err(); err != nil {
		return nil
	}
	return ErrTransportNotImplemented
}

// detectJavaMajor probes the local java executable and returns its major
// version, or "" when none is installed.
//
// TODO(T11): support multiple installed JDKs and report the full list.
func detectJavaMajor() string {
	// Probing is deliberately not implemented yet: shelling out during
	// registration must be bounded and cancellable, which arrives with the
	// Java locator in T11.
	return ""
}
