// Package supervisor owns the lifecycle of the Minecraft server processes on
// one node.
package supervisor

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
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

const (
	DefaultStopGrace      = 30 * time.Second
	DefaultRestartBackoff = 5 * time.Second
	DefaultMaxBackoff     = 5 * time.Minute
)

type Options struct {
	Runtimes       *runtime.Registry
	DataDir        string
	Logger         *zap.Logger
	StopGrace      time.Duration
	RestartBackoff time.Duration
	MaxBackoff     time.Duration
	// Now overrides the clock, for tests.
	Now func() time.Time
	// LogWriter, when set, returns an extra destination for an allocation's
	// output. Returning nil means "file only".
	LogWriter func(allocationName string) io.Writer
}

type instance struct {
	allocation    *v1alpha1.Allocation
	state         State
	launch        *runtime.LaunchSpec
	cmd           *exec.Cmd
	pid           int32
	startedAt     time.Time
	exitedAt      time.Time
	exitCode      int32
	restarts      int32
	lastError     string
	nextRestartAt time.Time
	stopRequested bool
	logFile       *os.File
	// done closes when the current process has been reaped.
	done chan struct{}
	// stopSignalled records that a graceful stop is in flight.
	stopSignalled bool
}

type Supervisor struct {
	opts      Options
	runtimes  *runtime.Registry
	log       *zap.Logger
	stopGrace time.Duration
	backoff   time.Duration
	maxBacked time.Duration
	now       func() time.Time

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
	now := opts.Now
	if now == nil {
		now = time.Now
	}
	if absolute, err := filepath.Abs(opts.DataDir); err == nil {
		opts.DataDir = absolute
	}
	return &Supervisor{
		opts:      opts,
		runtimes:  opts.Runtimes,
		log:       log,
		stopGrace: stopGrace,
		backoff:   backoff,
		maxBacked: maxBackoff,
		now:       now,
		instances: make(map[string]*instance),
	}, nil
}

// Ensure makes the allocation's process match its spec. It is idempotent: a
// running replica is left alone, a stopped one is started, a requested stop is
// honoured.
func (s *Supervisor) Ensure(ctx context.Context, allocation *v1alpha1.Allocation) error {
	if allocation == nil {
		return fmt.Errorf("supervisor: ensure: no allocation")
	}
	name := allocation.GetObjectMeta().Name
	if allocation.Spec.Stop {
		return s.Stop(ctx, allocation)
	}
	if _, err := s.runtimes.Get(allocation.Spec.Runtime); err != nil {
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
	state := inst.state
	s.mu.Unlock()

	switch state {
	case StateRunning, StatePreparing, StateStopping:
		return nil
	case StateFailed:
		if delay := s.retryDelay(inst); delay > 0 {
			return nil
		}
	}
	return s.start(ctx, inst)
}

// start prepares the working directory and launches the process.
func (s *Supervisor) start(ctx context.Context, inst *instance) error {
	name := inst.allocation.GetObjectMeta().Name
	s.setState(inst, StatePreparing)

	rt, err := s.runtimes.Get(inst.allocation.Spec.Runtime)
	if err != nil {
		s.markFailed(inst.allocation, err.Error())
		return err
	}
	if err := os.MkdirAll(s.WorkDir(name), 0o750); err != nil {
		s.markFailed(inst.allocation, fmt.Sprintf("create work directory: %v", err))
		return fmt.Errorf("supervisor: start %s: %w", name, err)
	}
	if launch := inst.launch; launch == nil {
		prepared, err := rt.Prepare(ctx, runtime.PrepareRequest{
			Allocation:  inst.allocation,
			WorkDir:     s.WorkDir(name),
			ArtifactDir: filepath.Join(s.opts.DataDir, "artifacts"),
			RuntimeDir:  filepath.Join(s.opts.DataDir, "runtimes"),
		})
		if err != nil {
			s.markFailed(inst.allocation, err.Error())
			return fmt.Errorf("supervisor: prepare %s: %w", name, err)
		}
		inst.launch = prepared
	}

	logFile, err := s.openLog(name)
	if err != nil {
		s.markFailed(inst.allocation, fmt.Sprintf("open log: %v", err))
		return fmt.Errorf("supervisor: start %s: %w", name, err)
	}

	cmd := exec.Command(inst.launch.Command[0], inst.launch.Command[1:]...) //nolint:gosec // the command comes from the runtime, not from user input
	cmd.Dir = inst.launch.Dir
	cmd.Env = inst.launch.Env
	writers := []io.Writer{logFile}
	if s.opts.LogWriter != nil {
		if extra := s.opts.LogWriter(name); extra != nil {
			writers = append(writers, extra)
		}
	}
	output := io.MultiWriter(writers...)
	cmd.Stdout = output
	cmd.Stderr = output
	cmd.SysProcAttr = processGroupAttr()
	cmd.WaitDelay = s.stopGrace
	if err := cmd.Start(); err != nil {
		_ = logFile.Close()
		s.markFailed(inst.allocation, fmt.Sprintf("start process: %v", err))
		return fmt.Errorf("supervisor: start %s: %w", name, err)
	}

	done := make(chan struct{})
	s.mu.Lock()
	inst.cmd = cmd
	inst.pid = int32(cmd.Process.Pid)
	inst.startedAt = s.now()
	inst.state = StateRunning
	inst.done = done
	inst.stopRequested = false
	inst.stopSignalled = false
	inst.logFile = logFile
	s.mu.Unlock()

	go s.wait(inst, cmd, done)
	if ready := inst.launch.ReadyAddress; ready != "" {
		go s.waitReady(inst, cmd, ready, inst.launch.ReadyTimeout)
	}
	return nil
}

// waitReady dials the server's port until it accepts or the timeout expires.
func (s *Supervisor) waitReady(inst *instance, cmd *exec.Cmd, address string, timeout time.Duration) {
	if timeout <= 0 {
		timeout = 2 * time.Minute
	}
	deadline := time.Now().Add(timeout)
	name := inst.allocation.GetObjectMeta().Name
	for time.Now().Before(deadline) {
		if connection, err := net.DialTimeout("tcp", address, time.Second); err == nil {
			_ = connection.Close()
			s.log.Info("server is accepting connections", zap.String("allocation", name), zap.String("address", address))
			return
		}
		select {
		case <-inst.done:
			return
		case <-time.After(200 * time.Millisecond):
		}
	}
	s.log.Warn("server did not accept connections in time",
		zap.String("allocation", name),
		zap.String("address", address),
		zap.Duration("timeout", timeout),
	)
	// Killing the process lets the restart policy decide: a world still
	// generating may simply need the next attempt.
	s.mu.Lock()
	inst.lastError = fmt.Sprintf("not accepting connections on %s after %s", address, timeout)
	s.mu.Unlock()
	killProcess(cmd)
}

// wait reaps one process and decides whether to restart it.
func (s *Supervisor) wait(inst *instance, cmd *exec.Cmd, done chan struct{}) {
	err := cmd.Wait()
	s.mu.Lock()
	inst.cmd = nil
	inst.pid = 0
	s.mu.Unlock()
	close(done)

	name := inst.allocation.GetObjectMeta().Name
	exitCode := int32(0)
	if err != nil {
		if exitErr, matched := errors.AsType[*exec.ExitError](err); matched {
			exitCode = int32(exitErr.ExitCode())
		} else {
			exitCode = -1
		}
	}

	s.mu.Lock()
	if inst.logFile != nil {
		_ = inst.logFile.Close()
		inst.logFile = nil
	}
	inst.pid = 0
	inst.exitCode = exitCode
	inst.exitedAt = s.now()
	stopping := inst.stopRequested || inst.state == StateStopping
	inst.stopRequested = false
	policy := inst.allocation.Spec.Restart
	s.mu.Unlock()

	if stopping {
		s.setState(inst, StateStopped)
		return
	}

	if !ShouldRestart(policy.Policy, exitCode) {
		s.setState(inst, StateStopped)
		return
	}
	delay, allowed := RestartDelay(policy, inst.restarts, BackoffDefaults{Base: s.backoff, Max: s.maxBacked})
	if !allowed {
		s.markFailed(inst.allocation, fmt.Sprintf("process exited with code %d and the restart policy is exhausted", exitCode))
		return
	}
	s.mu.Lock()
	inst.restarts++
	inst.state = StateFailed
	inst.lastError = fmt.Sprintf("process exited with code %d; restarting in %s", exitCode, delay)
	inst.nextRestartAt = s.now().Add(delay)
	// Drop the prepared launch so the next start re-reads the working
	// directory: a world that changed on disk must be picked up.
	inst.launch = nil
	s.mu.Unlock()
	s.log.Warn("restarting allocation",
		zap.String("allocation", name),
		zap.Int32("exitCode", exitCode),
		zap.Duration("delay", delay),
		zap.Int32("restarts", inst.restarts),
	)

	go func() {
		timer := time.NewTimer(delay)
		defer timer.Stop()
		<-timer.C
		s.mu.Lock()
		current := s.instances[name]
		s.mu.Unlock()
		if current != inst || inst.stopRequested {
			return
		}
		if err := s.start(context.Background(), inst); err != nil {
			s.log.Warn("restart failed", zap.String("allocation", name), zap.Error(err))
		}
	}()
}

// retryDelay is how long is left before a failed instance may be started again.
func (s *Supervisor) retryDelay(inst *instance) time.Duration {
	s.mu.Lock()
	defer s.mu.Unlock()
	if inst.nextRestartAt.IsZero() {
		return 0
	}
	return inst.nextRestartAt.Sub(s.now())
}

// Stop asks the runtime to shut the process down, signals the group, waits for
// the grace period, then kills it.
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
	if inst.state == StateStopped {
		s.mu.Unlock()
		return nil
	}
	inst.stopRequested = true
	inst.state = StateStopping
	cmd := inst.cmd
	done := inst.done
	signalled := inst.stopSignalled
	inst.stopSignalled = true
	s.mu.Unlock()

	if cmd == nil || cmd.Process == nil {
		s.setState(inst, StateStopped)
		return nil
	}
	if !signalled {
		if rt, err := s.runtimes.Get(inst.allocation.Spec.Runtime); err == nil {
			_ = rt.Stop(ctx, runtime.StopRequest{
				Allocation: inst.allocation,
				WorkDir:    s.WorkDir(name),
				PID:        inst.pid,
				Graceful:   true,
			})
		}
		terminateProcess(cmd)
	}

	select {
	case <-done:
		// wait() records the exit; wait for it to finish rather than
		// reporting a state that still carries the dead pid.
	case <-time.After(s.stopGrace):
		killProcess(cmd)
		<-done
		s.log.Warn("process had to be killed", zap.String("allocation", name))
	case <-ctx.Done():
		killProcess(cmd)
		return ctx.Err()
	}
	s.mu.Lock()
	stopped := inst.state == StateStopped
	s.mu.Unlock()
	if !stopped {
		s.setState(inst, StateStopped)
	}
	return nil
}

// Forget drops an allocation from the process table, stopping it first.
func (s *Supervisor) Forget(ctx context.Context, allocationName string, purgeData bool) error {
	s.mu.Lock()
	inst, ok := s.instances[allocationName]
	s.mu.Unlock()
	if !ok {
		return nil
	}
	if inst.allocation != nil {
		_ = s.Stop(ctx, inst.allocation)
	}
	s.mu.Lock()
	delete(s.instances, allocationName)
	s.mu.Unlock()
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

type AllocationStatus struct {
	State        State
	PID          int32
	RestartCount int32
	StartedAt    time.Time
	ExitCode     int32
	Message      string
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

// Names lists the allocations the supervisor is tracking.
func (s *Supervisor) Names() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	names := make([]string, 0, len(s.instances))
	for name := range s.instances {
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}

func (s *Supervisor) WorkDir(allocationName string) string {
	return filepath.Join(s.opts.DataDir, "workloads", allocationName)
}

// openLog appends server output to the allocation's log directory.
func (s *Supervisor) openLog(allocationName string) (*os.File, error) {
	dir := filepath.Join(s.WorkDir(allocationName), "logs")
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return nil, err
	}
	return os.OpenFile(filepath.Join(dir, "latest.log"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
}

func (s *Supervisor) markFailed(allocation *v1alpha1.Allocation, reason string) {
	name := allocation.GetObjectMeta().Name
	s.mu.Lock()
	inst, ok := s.instances[name]
	if !ok {
		inst = &instance{allocation: allocation.DeepCopy()}
		s.instances[name] = inst
	}
	inst.state = StateFailed
	inst.lastError = reason
	inst.exitedAt = s.now()
	s.mu.Unlock()
	s.log.Warn("allocation failed", zap.String("allocation", name), zap.String("reason", reason))
}

func (s *Supervisor) setState(inst *instance, state State) {
	s.mu.Lock()
	defer s.mu.Unlock()
	inst.state = state
}

// RestartDelay is the delay before the next restart attempt after the given
// number of consecutive failures.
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

type BackoffDefaults struct {
	Base time.Duration
	Max  time.Duration
}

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

// drainWriter keeps os/exec from failing on a closed log file.
var _ io.Writer = (*os.File)(nil)
