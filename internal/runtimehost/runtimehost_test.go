package runtimehost

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	"github.com/sodinq/territory/api/v1alpha1"
	runtimev1 "github.com/sodinq/territory/gen/go/territory/runtime/v1"
	agentruntime "github.com/sodinq/territory/internal/agent/runtime"
	"github.com/sodinq/territory/internal/extension"
)

type stubRuntime struct {
	prepareErr error
	prepared   int
	stopped    int
	cleaned    int
	lastStop   agentruntime.StopRequest
	lastPurge  bool
}

func (*stubRuntime) Name() string    { return "minecraft.stub" }
func (*stubRuntime) Version() string { return "0.9.0" }

func (s *stubRuntime) Prepare(_ context.Context, req agentruntime.PrepareRequest) (*agentruntime.LaunchSpec, error) {
	s.prepared++
	if s.prepareErr != nil {
		return nil, s.prepareErr
	}
	return &agentruntime.LaunchSpec{
		Command:      []string{"/usr/bin/java", "-jar", "server.jar"},
		Dir:          req.WorkDir,
		Env:          []string{"A=B"},
		ReadyAddress: "127.0.0.1:25565",
		ReadyTimeout: 90 * time.Second,
		StopTimeout:  30 * time.Second,
		Artifacts:    []agentruntime.Artifact{{Path: "/cache/x.jar", SHA256: "abc", SizeBytes: 7}},
	}, nil
}

func (s *stubRuntime) Stop(_ context.Context, req agentruntime.StopRequest) error {
	s.stopped++
	s.lastStop = req
	return nil
}

func (s *stubRuntime) Cleanup(_ context.Context, req agentruntime.CleanupRequest) error {
	s.cleaned++
	s.lastPurge = req.PurgeData
	return nil
}

func serveStub(t *testing.T, rt *stubRuntime) (*grpc.ClientConn, *runtimev1.RuntimeServiceClient, context.CancelFunc) {
	t.Helper()
	dir, err := os.MkdirTemp("", "rh")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	socket := filepath.Join(dir, "e.sock")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- Serve(ctx, rt, Options{Socket: socket, Capabilities: []string{"runtime.minecraft.stub"}})
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("Serve returned %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Error("Serve did not stop")
		}
	})
	conn, err := grpc.NewClient("passthrough:///runtimehost-test",
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
			var dialer net.Dialer
			return dialer.DialContext(ctx, "unix", socket)
		}))
	if err != nil {
		t.Fatalf("grpc.NewClient: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	client := runtimev1.NewRuntimeServiceClient(conn)
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := client.Describe(t.Context(), &runtimev1.DescribeRequest{}); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("runtime service never answered")
		}
		time.Sleep(50 * time.Millisecond)
	}
	return conn, &client, cancel
}

func TestServeAnswersTheHostProtocol(t *testing.T) {
	rt := &stubRuntime{}
	_, client, cancel := serveStub(t, rt)
	ctx := t.Context()

	describe, err := (*client).Describe(ctx, &runtimev1.DescribeRequest{})
	if err != nil {
		t.Fatalf("Describe: %v", err)
	}
	if describe.GetName() != "minecraft.stub" || describe.GetVersion() != "0.9.0" || describe.GetHostApiVersion() != extension.HostAPIVersion {
		t.Errorf("Describe = %+v", describe)
	}
	if len(describe.GetCapabilities()) != 1 || describe.GetCapabilities()[0] != "runtime.minecraft.stub" {
		t.Errorf("capabilities = %v", describe.GetCapabilities())
	}

	allocation := &v1alpha1.Allocation{}
	allocation.ObjectMeta.Name = "survival-0"
	allocation.Spec = v1alpha1.AllocationSpec{Runtime: "minecraft.stub", WorkloadName: "survival", NodeName: "node-01"}
	allocationJSON, err := json.Marshal(allocation)
	if err != nil {
		t.Fatalf("marshal allocation: %v", err)
	}
	prepared, err := (*client).Prepare(ctx, &runtimev1.PrepareRequest{
		AllocationJson: allocationJSON,
		WorkDir:        "/work/survival-0",
		ArtifactDir:    "/cache",
		RuntimeDir:     "/runtimes",
		NodeLabels:     map[string]string{"region": "eu"},
	})
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	if strings.Join(prepared.GetCommand(), " ") != "/usr/bin/java -jar server.jar" || prepared.GetDir() != "/work/survival-0" {
		t.Errorf("prepared command/dir = %v / %q", prepared.GetCommand(), prepared.GetDir())
	}
	if prepared.GetReadyAddress() != "127.0.0.1:25565" || prepared.GetReadyTimeoutMillis() != 90_000 || prepared.GetStopTimeoutMillis() != 30_000 {
		t.Errorf("readiness = %q %d %d", prepared.GetReadyAddress(), prepared.GetReadyTimeoutMillis(), prepared.GetStopTimeoutMillis())
	}
	if len(prepared.GetArtifacts()) != 1 || prepared.GetArtifacts()[0].GetSha256() != "abc" || prepared.GetArtifacts()[0].GetSizeBytes() != 7 {
		t.Errorf("artifacts = %+v", prepared.GetArtifacts())
	}
	if rt.prepared != 1 {
		t.Errorf("runtime.Prepare calls = %d, want 1", rt.prepared)
	}

	if _, err := (*client).Stop(ctx, &runtimev1.StopRequest{AllocationJson: allocationJSON, WorkDir: "/work", Pid: 42, Graceful: true}); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if rt.stopped != 1 || rt.lastStop.PID != 42 || !rt.lastStop.Graceful {
		t.Errorf("Stop request = %+v (calls %d)", rt.lastStop, rt.stopped)
	}
	if _, err := (*client).Cleanup(ctx, &runtimev1.CleanupRequest{AllocationJson: allocationJSON, WorkDir: "/work", PurgeData: true}); err != nil {
		t.Fatalf("Cleanup: %v", err)
	}
	if rt.cleaned != 1 || !rt.lastPurge {
		t.Errorf("Cleanup = %d purged=%v", rt.cleaned, rt.lastPurge)
	}

	// Errors cross the wire with their message intact.
	rt.prepareErr = errors.New("boom: no server build")
	if _, err := (*client).Prepare(ctx, &runtimev1.PrepareRequest{AllocationJson: allocationJSON, WorkDir: "/work"}); err == nil || !strings.Contains(err.Error(), "boom: no server build") {
		t.Errorf("Prepare error = %v, want the runtime's message", err)
	}

	// Cancelling the context stops the server and removes the socket.
	cancel()
}

func TestServeNeedsASocketAndRuntime(t *testing.T) {
	if err := Serve(t.Context(), nil, Options{Socket: "/tmp/x"}); err == nil {
		t.Error("Serve accepted a nil runtime")
	}
	if err := Serve(t.Context(), &stubRuntime{}, Options{}); err == nil {
		t.Error("Serve accepted an empty socket")
	}
}
