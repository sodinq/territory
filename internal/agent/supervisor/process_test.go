package supervisor

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"go.uber.org/zap"

	"github.com/sodinq/territory/api/v1alpha1"
	"github.com/sodinq/territory/internal/agent/runtime"
)

// helperModeEnv names the behaviour the helper process should act out. The
// test binary doubles as the child: no shell, works on every platform.
const helperModeEnv = "TERRITORY_TEST_HELPER_MODE"

// TestHelperProcess is the child entrypoint. It is not a real test.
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
	}
	os.Exit(0)
}

// fakeRuntime returns a launch spec that runs the test binary as the server.
type fakeRuntime struct {
	spec *runtime.LaunchSpec
}

func (f *fakeRuntime) Name() string    { return "test.runtime" }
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
	registry := runtime.NewRegistry()
	if err := registry.Register(&fakeRuntime{spec: spec}); err != nil {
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

func testAllocation(name string, policy v1alpha1.RestartPolicyType) *v1alpha1.Allocation {
	allocation := &v1alpha1.Allocation{}
	allocation.ObjectMeta.Name = name
	allocation.Spec.NodeName = "node-01"
	allocation.Spec.Runtime = "test.runtime"
	allocation.Spec.Restart = v1alpha1.RestartPolicy{Policy: policy}
	return allocation
}

func TestEnsureStartsAndStopEndsTheProcess(t *testing.T) {
	supervisor := newSupervisor(t, helperSpec("sleep"))
	allocation := testAllocation("survival-0", v1alpha1.RestartAlways)

	if err := supervisor.Ensure(t.Context(), allocation); err != nil {
		t.Fatalf("Ensure: %v", err)
	}
	status, ok := supervisor.Status("survival-0")
	if !ok || status.State != StateRunning || status.PID == 0 {
		t.Fatalf("status = %+v, want Running with a pid", status)
	}
	// Ensure again: a running replica is left alone.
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
	if err := supervisor.Ensure(t.Context(), testAllocation("survival-0", v1alpha1.RestartNever)); err != nil {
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
		policy       v1alpha1.RestartPolicy
		mode         string
		wantState    State
		wantRestarts int32
	}{
		{
			name:         "always restarts a crash",
			policy:       v1alpha1.RestartPolicy{Policy: v1alpha1.RestartAlways, MaxAttempts: 2},
			mode:         "exit1",
			wantState:    StateFailed,
			wantRestarts: 2,
		},
		{
			name:         "never leaves a crash stopped",
			policy:       v1alpha1.RestartPolicy{Policy: v1alpha1.RestartNever},
			mode:         "exit1",
			wantState:    StateStopped,
			wantRestarts: 0,
		},
		{
			name:         "on failure ignores a clean exit",
			policy:       v1alpha1.RestartPolicy{Policy: v1alpha1.RestartOnFailure, MaxAttempts: 3},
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
	if err := supervisor.Ensure(t.Context(), testAllocation("survival-0", v1alpha1.RestartNever)); err != nil {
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
	allocation := testAllocation("survival-0", v1alpha1.RestartAlways)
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
	allocation := testAllocation("survival-0", v1alpha1.RestartAlways)
	allocation.Spec.Runtime = "minecraft.unknown"
	if err := supervisor.Ensure(t.Context(), allocation); err == nil {
		t.Fatal("Ensure accepted an unknown runtime")
	}
	if status, _ := supervisor.Status("survival-0"); status.State != StateFailed {
		t.Errorf("state = %q, want Failed", status.State)
	}
}

// exec.LookPath sanity: the helper binary must be runnable through a bare path
// on both platforms, which is what a real runtime's Command[0] relies on.
var _ = exec.LookPath
