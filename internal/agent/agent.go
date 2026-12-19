// Package agent is the node side: register with the control plane, watch this
// node's allocations, supervise their processes, report status.
//
// The agent dials out, never accepts inbound control, and keeps running
// servers alive while the control plane is unreachable.
package agent

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	goruntime "runtime"
	"strings"
	"sync"
	"time"

	"go.uber.org/zap"

	"github.com/sodinq/territory/api/v1"
	"github.com/sodinq/territory/internal/agent/runtime"
	"github.com/sodinq/territory/internal/agent/supervisor"
	"github.com/sodinq/territory/internal/version"
)

var ErrTransportNotImplemented = errors.New(
	"agent: the control-plane transport is not implemented in this milestone; " +
		"see docs/explanation/roadmap.md (T10)")

const (
	DefaultControlPlanePort  = "9443"
	DefaultDataDir           = "/var/lib/territory"
	DefaultHeartbeatInterval = 10 * time.Second
	DefaultLeaseDuration     = 40 * time.Second
	DefaultStatusInterval    = 5 * time.Second
)

type Config struct {
	NodeName          string
	ControlPlane      string
	DataDir           string
	Labels            map[string]string
	Region            string
	Zone              string
	Capacity          v1.NodeCapacity
	HeartbeatInterval time.Duration
	LeaseDuration     time.Duration
	StatusInterval    time.Duration
	Insecure          bool
	CACertFile        string
	CertFile          string
	KeyFile           string
	// ExtensionsDir holds installed runtime extension packages as
	// <dir>/<id>/<version>/. Defaults to <data-dir>/extensions.
	ExtensionsDir string
	// APIServer is the control plane's HTTP API, used to list Extension
	// objects and download their packages. Empty disables distribution: the
	// node runs only packages placed under ExtensionsDir.
	APIServer string
	// ExtensionSyncInterval is how often the node re-checks the control
	// plane for extensions; DefaultExtensionSyncInterval when zero.
	ExtensionSyncInterval time.Duration
	// ExtensionRunAs names an unprivileged user for runtime extension
	// processes (Linux/Unix only); empty keeps the current user.
	ExtensionRunAs string
}

type Options struct {
	Runtimes   *runtime.Registry
	Supervisor *supervisor.Supervisor
	Logger     *zap.Logger
	Now        func() time.Time
}

type Agent struct {
	instanceID string
	cfg        Config
	// endpointIndex cycles the control-plane gRPC endpoints on each attempt;
	// activeEndpoint is the one the current session is on.
	endpointIndex  int
	activeEndpoint string
	runtimes       *runtime.Registry
	super          *supervisor.Supervisor
	log            *zap.Logger
	now            func() time.Time
	logs           chan logChunk
	started        time.Time

	extensionReports chan extensionReport
	extensionMu      sync.Mutex
	extensionState   map[string]extensionReport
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
	if cfg.StatusInterval == 0 {
		cfg.StatusInterval = DefaultStatusInterval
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
	logs := make(chan logChunk, 256)
	sup := opts.Supervisor
	if sup == nil {
		built, err := supervisor.New(supervisor.Options{
			Runtimes:  runtimes,
			DataDir:   cfg.DataDir,
			Logger:    log,
			LogWriter: func(allocationName string) io.Writer { return logSink{chunks: logs, allocation: allocationName} },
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
		instanceID:       newInstanceID(),
		cfg:              cfg,
		runtimes:         runtimes,
		super:            sup,
		log:              log,
		now:              now,
		logs:             logs,
		started:          now(),
		extensionReports: make(chan extensionReport, 128),
		extensionState:   map[string]extensionReport{},
	}, nil
}

// logChunk is one piece of an allocation's output on its way to the control
// plane.
type logChunk struct {
	allocation string
	data       []byte
}

// logSink turns process output into logChunks. It never blocks the server
// process: when the session cannot keep up, chunks are dropped rather than
// stalling the game server.
type logSink struct {
	chunks     chan logChunk
	allocation string
}

func (s logSink) Write(p []byte) (int, error) {
	select {
	case s.chunks <- logChunk{allocation: s.allocation, data: append([]byte(nil), p...)}:
	default:
	}
	return len(p), nil
}

// newInstanceID identifies this agent process, so a restart is not mistaken
// for a second node.
func newInstanceID() string {
	buf := make([]byte, 8)
	if _, err := rand.Read(buf); err != nil {
		return fmt.Sprintf("%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(buf)
}

func (a *Agent) Info() v1.AgentInfo {
	info := v1.AgentInfo{
		Version:  version.Version,
		OS:       goruntime.GOOS,
		Arch:     goruntime.GOARCH,
		Runtimes: a.runtimes.Names(),
	}
	info.StartedAt = v1.NewTimestamp(a.started)
	if major := detectJavaMajor(); major != "" {
		info.JavaVersions = []string{major}
	}
	return info
}

func (a *Agent) Node() *v1.Node {
	node := &v1.Node{
		TypeMeta: v1.TypeMeta{
			APIVersion: v1.GroupVersion,
			Kind:       v1.KindNode,
		},
	}
	node.ObjectMeta.Name = a.cfg.NodeName
	node.ObjectMeta.Labels = a.cfg.Labels
	node.Spec = v1.NodeSpec{
		Region:               a.cfg.Region,
		Zone:                 a.cfg.Zone,
		Capacity:             a.Capacity(),
		Address:              a.controlPlaneAddress(),
		LeaseDurationSeconds: int32(a.cfg.LeaseDuration.Seconds()),
	}
	node.Status = v1.NodeStatus{
		Phase: v1.NodePhaseReady,
		Agent: a.Info(),
	}
	return node
}

// controlPlaneEndpoints splits the configured addresses; several replicas are
// given as a comma-separated list and tried in turn, so an agent survives one
// replica going away.
func controlPlaneEndpoints(raw string) []string {
	var endpoints []string
	for part := range strings.SplitSeq(raw, ",") {
		if part = strings.TrimSpace(part); part != "" {
			endpoints = append(endpoints, part)
		}
	}
	if len(endpoints) == 0 {
		return []string{raw}
	}
	return endpoints
}

func (a *Agent) controlPlaneAddress() string {
	if a.activeEndpoint != "" {
		return a.activeEndpoint
	}
	return controlPlaneEndpoints(a.cfg.ControlPlane)[0]
}

func (a *Agent) Capacity() v1.NodeCapacity {
	capacity := a.cfg.Capacity
	if capacity.CPUMillicores == 0 {
		capacity.CPUMillicores = int64(goruntime.NumCPU()) * 1000
	}
	return capacity
}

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
	stopExtensions, err := a.StartExtensions(ctx)
	if err != nil {
		return err
	}
	defer stopExtensions()
	return a.run(ctx)
}

// TODO(T11): support multiple installed JDKs and report the full list.
func detectJavaMajor() string {
	return ""
}
