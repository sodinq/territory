// Package supervisor owns the lifecycle of the Minecraft server processes
// on one node.
//
// The supervisor is the only component that starts and stops processes, and
// it never trusts a single RPC: every desired state is re-derived from the
// allocation it was given, and the process table is reconciled against it.
package supervisor

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"go.uber.org/zap"

	"github.com/sodinq/territory/api/v1alpha1"
	"github.com/sodinq/territory/internal/agent/runtime"
)

type State string

const (
	StatePending   State = "Pending"
	StatePreparing State = "Preparing"
	StateRunning   State = "Running"
	StateStopping  State = "Stopping"
	StateStopped   State = "Stopped"
	StateFailed    State = "Failed"
)

// Defaults for supervisor behaviour.
const (
	// DefaultStopGrace is how long a process may take to exit after a
	// graceful stop request before it is killed.
	DefaultStopGrace = 30 * time.Second
	// DefaultRestartBackoff is the base delay before restarting a crashed
	// process; it doubles on each consecutive failure.
	DefaultRestartBackoff = 5 * time.Second
	// DefaultMaxBackoff caps the exponential backoff.
	DefaultMaxBackoff = 5 * time.Minute
)

type Options struct {
	Runtimes *runtime.Registry
	DataDir  string
	// Logger receives lifecycle events. Defaults to a text logger.
	Logger *zap.Logger
	// StopGrace overrides DefaultStopGrace when non-zero.
	StopGrace time.Duration
	// RestartBackoff overrides DefaultRestartBackoff when non-zero.
	RestartBackoff time.Duration
	// MaxBackoff overrides DefaultMaxBackoff when non-zero.
	MaxBackoff time.Duration
}

type instance struct {
	allocation    *v1alpha1.Allocation
	state         State
	launch        *runtime.LaunchSpec
	pid           int32
	startedAt     time.Time
	exitedAt      time.Time
	exitCode      int32
	restarts      int32
	lastError     string
	nextRestartAt time.Time
}

type Supervisor struct {
	opts      Options
	runtimes  *runtime.Registry
	log       *zap.Logger
	stopGrace time.Duration
	backoff   time.Duration
	maxBacked time.Duration

	mu        sync.Mutex
	instances map[string]*instance
}

func New(opts Options) (*Supervisor, error) {
	if opts.Runtimes == nil {
		return nil, fmt.Errorf("supervisor: Runtimes is required")
	}
	if opts.DataDir == "" {
		return nil, fmt.Errorf("supervisor: DataDir is required")
	}
	log := opts.Logger
	if log == nil {
		log = zap.NewNop()
	}
	stopGrace := opts.StopGrace
	if stopGrace == 0 {
		stopGrace = DefaultStopGrace
	}
	backoff := opts.RestartBackoff
	if backoff == 0 {
		backoff = DefaultRestartBackoff
	}
	maxBackoff := opts.MaxBackoff
	if maxBackoff == 0 {
		maxBackoff = DefaultMaxBackoff
	}
	return &Supervisor{
		opts:      opts,
		runtimes:  opts.Runtimes,
		log:       log,
		stopGrace: stopGrace,
		backoff:   backoff,
		maxBacked: maxBackoff,
		instances: make(map[string]*instance),
	}, nil
}

// Ensure makes the allocation's process match its spec, starting or
// stopping it as needed. It is idempotent and safe to call on every
// allocation event.
//
// TODO(T12): fork/exec the launch command, capture stdout/stderr into
// <workDir>/logs/, reap the child, and drive the restart policy with the
// backoff computed by RestartDelay. Until T12 lands this records the
// instance in StateFailed with an explicit reason, which the agent reports
// upstream, so the control plane shows why nothing is running.
func (s *Supervisor) Ensure(ctx context.Context, allocation *v1alpha1.Allocation) error {
	if allocation == nil {
		return fmt.Errorf("supervisor: ensure: no allocation")
	}
	name := allocation.GetObjectMeta().Name
	rt, err := s.runtimes.Get(allocation.Spec.Runtime)
	if err != nil {
		s.markFailed(allocation, err.Error())
		return err
	}

	s.mu.Lock()
	inst, ok := s.instances[name]
	if !ok {
		inst = &instance{allocation: allocation.DeepCopy(), state: StatePending}
		s.instances[name] = inst
	}
	inst.allocation = allocation.DeepCopy()
	s.mu.Unlock()

	if allocation.Spec.Stop {
		return s.Stop(ctx, allocation)
	}

	workDir := s.WorkDir(name)
	if err := os.MkdirAll(workDir, 0o750); err != nil {
		s.markFailed(allocation, fmt.Sprintf("create work directory: %v", err))
		return fmt.Errorf("supervisor: ensure %s: %w", name, err)
	}
	if err := os.MkdirAll(filepath.Join(s.opts.DataDir, "artifacts"), 0o750); err != nil {
		s.markFailed(allocation, fmt.Sprintf("create artifact cache: %v", err))
		return fmt.Errorf("supervisor: ensure %s: %w", name, err)
	}

	s.setState(inst, StatePreparing)
	launch, err := rt.Prepare(ctx, runtime.PrepareRequest{
		Allocation:  allocation,
		WorkDir:     workDir,
		ArtifactDir: filepath.Join(s.opts.DataDir, "artifacts"),
		RuntimeDir:  filepath.Join(s.opts.DataDir, "runtimes"),
	})
	if err != nil {
		s.markFailed(allocation, err.Error())
		return fmt.Errorf("supervisor: prepare %s: %w", name, err)
	}
	s.mu.Lock()
	inst.launch = launch
	s.mu.Unlock()

	// TODO(T12): execute launch.Command in launch.Dir with launch.Env.
	reason := "process execution is not implemented in this milestone (T12)"
	s.markFailed(allocation, reason)
	return fmt.Errorf("supervisor: start %s: %s", name, reason)
}

// Stop asks the allocation's runtime to shut the process down and waits for
// the grace period before killing it.
//
// TODO(T12): signal the running process, wait, then kill. Stopping an
// instance that never started is a no-op.
func (s *Supervisor) Stop(ctx context.Context, allocation *v1alpha1.Allocation) error {
	if allocation == nil {
		return nil
	}
	name := allocation.GetObjectMeta().Name
	s.mu.Lock()
	inst, ok := s.instances[name]
	if !ok {
		s.mu.Unlock()
		return nil
	}
	inst.state = StateStopping
	s.mu.Unlock()

	rt, err := s.runtimes.Get(allocation.Spec.Runtime)
	if err != nil {
		return err
	}
	if err := rt.Stop(ctx, runtime.StopRequest{
		Allocation: allocation,
		WorkDir:    s.WorkDir(name),
		PID:        inst.pid,
		Graceful:   true,
	}); err != nil {
		return fmt.Errorf("supervisor: stop %s: %w", name, err)
	}
	s.mu.Lock()
	inst.state = StateStopped
	inst.exitedAt = time.Now()
	s.mu.Unlock()
	return nil
}

func (s *Supervisor) Forget(ctx context.Context, allocationName string, purgeData bool) error {
	s.mu.Lock()
	inst, ok := s.instances[allocationName]
	delete(s.instances, allocationName)
	s.mu.Unlock()
	if !ok {
		return nil
	}
	rt, err := s.runtimes.Get(inst.allocation.Spec.Runtime)
	if err != nil {
		return err
	}
	return rt.Cleanup(ctx, runtime.CleanupRequest{
		Allocation: inst.allocation,
		WorkDir:    s.WorkDir(allocationName),
		PurgeData:  purgeData,
	})
}

func (s *Supervisor) Status(allocationName string) (AllocationStatus, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	inst, ok := s.instances[allocationName]
	if !ok {
		return AllocationStatus{}, false
	}
	return AllocationStatus{
		State:        inst.state,
		PID:          inst.pid,
		RestartCount: inst.restarts,
		StartedAt:    inst.startedAt,
		ExitCode:     inst.exitCode,
		Message:      inst.lastError,
	}, true
}

type AllocationStatus struct {
	State        State
	PID          int32
	RestartCount int32
	StartedAt    time.Time
	ExitCode     int32
	Message      string
}

func (s *Supervisor) WorkDir(allocationName string) string {
	return filepath.Join(s.opts.DataDir, "workloads", allocationName)
}

func (s *Supervisor) markFailed(allocation *v1alpha1.Allocation, reason string) {
	name := allocation.GetObjectMeta().Name
	s.mu.Lock()
	defer s.mu.Unlock()
	inst, ok := s.instances[name]
	if !ok {
		inst = &instance{allocation: allocation.DeepCopy()}
		s.instances[name] = inst
	}
	inst.state = StateFailed
	inst.lastError = reason
	inst.exitedAt = time.Now()
	s.log.Warn("allocation failed", zap.String("allocation", name), zap.String("reason", reason))
}

func (s *Supervisor) setState(inst *instance, state State) {
	s.mu.Lock()
	defer s.mu.Unlock()
	inst.state = state
}

// RestartDelay computes the delay before the next restart attempt after the
// given number of consecutive failures.
//
// The policy comes from the workload: base delay doubles per attempt and is
// capped at MaxBackoffSeconds (or the supervisor default). maxAttempts > 0
// means "give up after that many attempts" and is reported as
// allowed=false so the caller can mark the allocation Failed.
func RestartDelay(policy v1alpha1.RestartPolicy, attempts int32, defaults BackoffDefaults) (delay time.Duration, allowed bool) {
	if policy.Policy == v1alpha1.RestartNever {
		return 0, false
	}
	if policy.MaxAttempts > 0 && attempts >= policy.MaxAttempts {
		return 0, false
	}
	base := defaults.Base
	if policy.BackoffSeconds > 0 {
		base = time.Duration(policy.BackoffSeconds) * time.Second
	}
	limit := defaults.Max
	if policy.MaxBackoffSeconds > 0 {
		limit = time.Duration(policy.MaxBackoffSeconds) * time.Second
	}
	if base <= 0 {
		base = DefaultRestartBackoff
	}
	limit = max(limit, base)
	delay = base
	for range attempts {
		delay *= 2
		if delay >= limit {
			return limit, true
		}
	}
	return delay, true
}

// BackoffDefaults are the supervisor-wide fallbacks for RestartDelay.
type BackoffDefaults struct {
	Base time.Duration
	Max  time.Duration
}

// ShouldRestart reports whether an exit code triggers a restart under a
// policy: Always restarts on any exit, OnFailure only on non-zero codes.
func ShouldRestart(policy v1alpha1.RestartPolicyType, exitCode int32) bool {
	switch policy {
	case v1alpha1.RestartAlways, "":
		return true
	case v1alpha1.RestartOnFailure:
		return exitCode != 0
	case v1alpha1.RestartNever:
		return false
	default:
		return false
	}
}
