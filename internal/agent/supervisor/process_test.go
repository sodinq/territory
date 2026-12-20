package supervisor

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/sodinq/territory/api/v1"
	"github.com/sodinq/territory/internal/agent/runtime"
	"go.uber.org/zap"
)

const helperModeEnv = "TERRITORY_TEST_HELPER_MODE"

func TestHelperProcess(t *testing.T) {
	mode := os.Getenv(helperModeEnv)
	if mode == "" {
		return
	}
	switch mode {
	case "sleep":
		time.Sleep(30 * time.Second)
	case "exit1":
		os.Exit(1)
	case "exit0":
		os.Exit(0)
	case "print":
		println("hello from the fake server")
		os.Exit(0)
	case "ignore-term":
		for {
			time.Sleep(time.Second)
		}
	case "stdin-stop":
		scanner := bufio.NewScanner(os.Stdin)
		for scanner.Scan() {
			if strings.TrimSpace(scanner.Text()) == "stop" {
				time.Sleep(150 * time.Millisecond)
				os.Exit(0)
			}
		}
		os.Exit(2)
	}
	os.Exit(0)
}

type fakeRuntime struct {
	spec        *runtime.LaunchSpec
	runtimeName string
}

func (f *fakeRuntime) Name() string {
	if f.runtimeName != "" {
		return f.runtimeName
	}
	return "test.runtime"
}
func (f *fakeRuntime) Version() string { return "test" }
func (f *fakeRuntime) Prepare(_ context.Context, _ runtime.PrepareRequest) (*runtime.LaunchSpec, error) {
	if f.spec == nil {
		return nil, errors.New("no launch spec configured")
	}
	clone := *f.spec
	return &clone, nil
}
func (f *fakeRuntime) Stop(context.Context, runtime.StopRequest) error       { return nil }
func (f *fakeRuntime) Cleanup(context.Context, runtime.CleanupRequest) error { return nil }

func helperSpec(mode string) *runtime.LaunchSpec {
	self, err := os.Executable()
	if err != nil {
		panic(err)
	}
	return &runtime.LaunchSpec{
		Command: []string{self, "-test.run=TestHelperProcess", "-test.v"},
		Env:     []string{helperModeEnv + "=" + mode, "PATH=/usr/local/bin:/usr/bin:/bin"},
	}
}

func newSupervisor(t *testing.T, spec *runtime.LaunchSpec) *Supervisor {
	t.Helper()
	return newSupervisorWithRuntime(t, spec, "test.runtime")
}

func newSupervisorWithRuntime(t *testing.T, spec *runtime.LaunchSpec, name string) *Supervisor {
	t.Helper()
	registry := runtime.NewRegistry()
	if err := registry.Register(&fakeRuntime{spec: spec, runtimeName: name}); err != nil {
		t.Fatalf("Register: %v", err)
	}
	supervisor, err := New(Options{
		Runtimes:       registry,
		DataDir:        t.TempDir(),
		Logger:         zap.NewNop(),
		StopGrace:      500 * time.Millisecond,
		RestartBackoff: 20 * time.Millisecond,
		MaxBackoff:     50 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return supervisor
}

func testAllocation(name string, policy v1.RestartPolicyType) *v1.Allocation {
	allocation := &v1.Allocation{}
	allocation.ObjectMeta.Name = name
	allocation.Spec.NodeName = "node-01"
	allocation.Spec.Runtime = "test.runtime"
	allocation.Spec.Restart = v1.RestartPolicy{Policy: policy}
	return allocation
}

func TestEnsureStartsAndStopEndsTheProcess(t *testing.T) {
	supervisor := newSupervisor(t, helperSpec("sleep"))
	allocation := testAllocation("survival-0", v1.RestartAlways)
	if err := supervisor.Ensure(t.Context(), allocation); err != nil {
		t.Fatalf("Ensure: %v", err)
	}
	status, ok := supervisor.Status("survival-0")
	if !ok || status.State != StateRunning || status.PID == 0 {
		t.Fatalf("status = %+v, want Running with a pid", status)
	}
	pid := status.PID
	if err := supervisor.Ensure(t.Context(), allocation); err != nil {
		t.Fatalf("second Ensure: %v", err)
	}
	if again, _ := supervisor.Status("survival-0"); again.PID != pid {
		t.Errorf("second Ensure restarted the process: pid %d -> %d", pid, again.PID)
	}
	if err := supervisor.Stop(t.Context(), allocation); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if after, _ := supervisor.Status("survival-0"); after.State != StateStopped || after.PID != 0 {
		t.Errorf("status after Stop = %+v, want Stopped", after)
	}
}

func TestLogCapture(t *testing.T) {
	supervisor := newSupervisor(t, helperSpec("print"))
	if err := supervisor.Ensure(t.Context(), testAllocation("survival-0", v1.RestartNever)); err != nil {
		t.Fatalf("Ensure: %v", err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if status, _ := supervisor.Status("survival-0"); status.State == StateStopped {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	content, err := os.ReadFile(supervisor.WorkDir("survival-0") + "/logs/latest.log")
	if err != nil {
		t.Fatalf("read log: %v", err)
	}
	if !strings.Contains(string(content), "hello from the fake server") {
		t.Errorf("log has no server output: %q", content)
	}
}

func TestRestartPolicy(t *testing.T) {
	tests := []struct {
		name         string
		policy       v1.RestartPolicy
		mode         string
		wantState    State
		wantRestarts int32
	}{
		{
			name:         "always restarts a crash",
			policy:       v1.RestartPolicy{Policy: v1.RestartAlways, MaxAttempts: 2},
			mode:         "exit1",
			wantState:    StateFailed,
			wantRestarts: 2,
		},
		{
			name:         "never leaves a crash stopped",
			policy:       v1.RestartPolicy{Policy: v1.RestartNever},
			mode:         "exit1",
			wantState:    StateStopped,
			wantRestarts: 0,
		},
		{
			name:         "on failure ignores a clean exit",
			policy:       v1.RestartPolicy{Policy: v1.RestartOnFailure, MaxAttempts: 3},
			mode:         "exit0",
			wantState:    StateStopped,
			wantRestarts: 0,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			supervisor := newSupervisor(t, helperSpec(tc.mode))
			allocation := testAllocation("survival-0", tc.policy.Policy)
			allocation.Spec.Restart = tc.policy
			if err := supervisor.Ensure(t.Context(), allocation); err != nil {
				t.Fatalf("Ensure: %v", err)
			}
			deadline := time.Now().Add(5 * time.Second)
			for time.Now().Before(deadline) {
				status, _ := supervisor.Status("survival-0")
				if status.State == tc.wantState && status.RestartCount == tc.wantRestarts {
					return
				}
				if status.State == StateStopped && tc.wantState != StateStopped {
					break
				}
				time.Sleep(30 * time.Millisecond)
			}
			status, _ := supervisor.Status("survival-0")
			t.Fatalf("status = %+v, want state %s with %d restarts", status, tc.wantState, tc.wantRestarts)
		})
	}
}

func TestLogWriterSeesTheSameOutputAsTheFile(t *testing.T) {
	registry := runtime.NewRegistry()
	if err := registry.Register(&fakeRuntime{spec: helperSpec("print")}); err != nil {
		t.Fatalf("Register: %v", err)
	}
	seen := make(chan string, 4)
	supervisor, err := New(Options{
		Runtimes: registry,
		DataDir:  t.TempDir(),
		Logger:   zap.NewNop(),
		LogWriter: func(string) io.Writer {
			return writerFunc(func(p []byte) (int, error) {
				seen <- string(p)
				return len(p), nil
			})
		},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := supervisor.Ensure(t.Context(), testAllocation("survival-0", v1.RestartNever)); err != nil {
		t.Fatalf("Ensure: %v", err)
	}
	deadline := time.After(3 * time.Second)
	var collected strings.Builder
	for {
		select {
		case output := <-seen:
			collected.WriteString(output)
			if strings.Contains(collected.String(), "hello from the fake server") {
				return
			}
		case <-deadline:
			t.Fatalf("log writer saw %q, want the server's output", collected.String())
		}
	}
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

func TestForgetStopsAndCleansUp(t *testing.T) {
	supervisor := newSupervisor(t, helperSpec("sleep"))
	allocation := testAllocation("survival-0", v1.RestartAlways)
	if err := supervisor.Ensure(t.Context(), allocation); err != nil {
		t.Fatalf("Ensure: %v", err)
	}
	if err := supervisor.Forget(t.Context(), "survival-0", false); err != nil {
		t.Fatalf("Forget: %v", err)
	}
	if _, ok := supervisor.Status("survival-0"); ok {
		t.Error("allocation is still tracked after Forget")
	}
	if names := supervisor.Names(); len(names) != 0 {
		t.Errorf("Names = %v, want empty", names)
	}
}

func TestEnsureFailsWhenRuntimeIsMissing(t *testing.T) {
	supervisor := newSupervisor(t, helperSpec("sleep"))
	allocation := testAllocation("survival-0", v1.RestartAlways)
	allocation.Spec.Runtime = "minecraft.unknown"
	if err := supervisor.Ensure(t.Context(), allocation); err == nil {
		t.Fatal("Ensure accepted an unknown runtime")
	}
	if status, _ := supervisor.Status("survival-0"); status.State != StateFailed {
		t.Errorf("state = %q, want Failed", status.State)
	}
}

var _ = exec.LookPath

func TestStatusReadyFollowsReadyAddressProbe(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	spec := helperSpec("sleep")
	spec.ReadyAddress = listener.Addr().String()
	supervisor := newSupervisor(t, spec)
	allocation := testAllocation("survival-0", v1.RestartAlways)
	if err := supervisor.Ensure(t.Context(), allocation); err != nil {
		t.Fatalf("Ensure: %v", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		status, ok := supervisor.Status("survival-0")
		if !ok {
			t.Fatalf("allocation disappeared")
		}
		if status.State == StateRunning && status.Ready {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("allocation never became Ready: %+v", status)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err := supervisor.Stop(t.Context(), allocation); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if status, ok := supervisor.Status("survival-0"); !ok || status.Ready {
		t.Fatalf("stopped allocation still Ready: %+v", status)
	}
}

func TestBeforePrepareAndAfterStopHooks(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	_ = self
	spec := helperSpec("sleep")
	registry := runtime.NewRegistry()
	if err := registry.Register(&fakeRuntime{spec: spec}); err != nil {
		t.Fatalf("Register: %v", err)
	}
	var before, after int
	var sup *Supervisor
	built, err := New(Options{
		Runtimes:       registry,
		DataDir:        t.TempDir(),
		Logger:         zap.NewNop(),
		StopGrace:      500 * time.Millisecond,
		RestartBackoff: 20 * time.Millisecond,
		MaxBackoff:     50 * time.Millisecond,
		BeforePrepare: func(_ context.Context, allocation *v1.Allocation, workDir string) error {
			before++
			if allocation.ObjectMeta.Name != "survival-0" || workDir == "" {
				t.Errorf("BeforePrepare args = %q %q", allocation.ObjectMeta.Name, workDir)
			}
			return nil
		},
		AfterStop: func(_ context.Context, allocation *v1.Allocation, _ string) error {
			after++
			if status, ok := sup.Status(allocation.ObjectMeta.Name); !ok || status.State != StateStopping {
				t.Errorf("state during AfterStop = %+v (ok=%v), want Stopping", status, ok)
			}
			return nil
		},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	sup = built
	allocation := testAllocation("survival-0", v1.RestartAlways)
	if err := sup.Ensure(t.Context(), allocation); err != nil {
		t.Fatalf("Ensure: %v", err)
	}
	if before != 1 {
		t.Fatalf("BeforePrepare calls = %d, want 1", before)
	}
	if status, ok := sup.Status("survival-0"); !ok || status.State != StateRunning {
		t.Fatalf("status = %+v, want Running", status)
	}
	if err := sup.Stop(t.Context(), allocation); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if after != 1 {
		t.Fatalf("AfterStop calls = %d, want 1", after)
	}
	if status, ok := sup.Status("survival-0"); !ok || status.State != StateStopped {
		t.Fatalf("final status = %+v, want Stopped", status)
	}

	failing, err := New(Options{
		Runtimes:  registry,
		DataDir:   t.TempDir(),
		Logger:    zap.NewNop(),
		StopGrace: 500 * time.Millisecond,
		BeforePrepare: func(context.Context, *v1.Allocation, string) error {
			return errors.New("restore failed")
		},
	})
	if err != nil {
		t.Fatalf("New failing: %v", err)
	}
	if err := failing.Ensure(t.Context(), testAllocation("survival-1", v1.RestartAlways)); err == nil {
		t.Fatal("Ensure succeeded despite BeforePrepare failure")
	}
	if status, ok := failing.Status("survival-1"); !ok || status.State != StateFailed || !strings.Contains(status.Message, "restore failed") {
		t.Fatalf("failed status = %+v (ok=%v)", status, ok)
	}
}

func TestMinecraftRuntimeStopsGracefullyViaStdinOnEveryPlatform(t *testing.T) {
	supervisor := newSupervisorWithRuntime(t, helperSpec("stdin-stop"), "minecraft.test")
	allocation := testAllocation("survival-0", v1.RestartNever)
	allocation.Spec.Runtime = "minecraft.test"
	if err := supervisor.Ensure(t.Context(), allocation); err != nil {
		t.Fatalf("Ensure: %v", err)
	}
	started := time.Now()
	if err := supervisor.Stop(t.Context(), allocation); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	elapsed := time.Since(started)
	if elapsed < 150*time.Millisecond {
		t.Fatalf("Stop returned after %s, did not wait for the JVM to exit", elapsed)
	}
	if elapsed >= 450*time.Millisecond {
		t.Fatalf("Stop took %s, expected graceful stdin shutdown before the kill timeout", elapsed)
	}
	status, ok := supervisor.Status("survival-0")
	if !ok || status.State != StateStopped {
		t.Fatalf("status after stop = %+v, want Stopped", status)
	}
	if status.ExitCode != 0 {
		t.Fatalf("exit code after graceful stop = %d, want 0", status.ExitCode)
	}
}
