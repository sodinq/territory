// Package e2e drives the whole control loop: API server, controllers,
// scheduler, agent session over mTLS and a supervised child process.
package e2e

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"go.uber.org/zap"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"

	"github.com/sodinq/territory/api/v1alpha1"
	agentv1 "github.com/sodinq/territory/gen/go/territory/agent/v1"
	"github.com/sodinq/territory/internal/agent"
	"github.com/sodinq/territory/internal/agent/runtime"
	"github.com/sodinq/territory/internal/agentsession"
	"github.com/sodinq/territory/internal/controller"
	"github.com/sodinq/territory/internal/pki"
	"github.com/sodinq/territory/internal/resource"
	"github.com/sodinq/territory/internal/scheduler"
	"github.com/sodinq/territory/internal/storage"
)

// helperModeEnv tells the test binary to act as a Minecraft server.
const helperModeEnv = "TERRITORY_E2E_HELPER"

// TestHelperServer is the child process: it prints one line, then lingers
// until it is stopped.
func TestHelperServer(t *testing.T) {
	if os.Getenv(helperModeEnv) == "" {
		return
	}
	fmt.Println("helper server started")
	for {
		time.Sleep(time.Second)
	}
}

// fakeRuntime launches the test binary as the server process.
type fakeRuntime struct{}

func (fakeRuntime) Name() string    { return "test.runtime" }
func (fakeRuntime) Version() string { return "e2e" }
func (fakeRuntime) Prepare(context.Context, runtime.PrepareRequest) (*runtime.LaunchSpec, error) {
	self, err := os.Executable()
	if err != nil {
		return nil, err
	}
	return &runtime.LaunchSpec{
		Command: []string{self, "-test.run=TestHelperServer"},
		Env:     []string{helperModeEnv + "=1", "PATH=/usr/local/bin:/usr/bin:/bin"},
	}, nil
}
func (fakeRuntime) Stop(context.Context, runtime.StopRequest) error       { return nil }
func (fakeRuntime) Cleanup(context.Context, runtime.CleanupRequest) error { return nil }

type cluster struct {
	resources *resource.Client
	logs      *agentsession.LogStore
}

// startCluster brings up the control plane in-process: controllers, scheduler
// and the agent gRPC service over TLS.
func startCluster(t *testing.T) *cluster {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)

	store := storage.NewMemStore()
	t.Cleanup(func() { _ = store.Close() })
	resources := resource.NewClient(store)

	ca, err := pki.NewCA("e2e")
	if err != nil {
		t.Fatalf("NewCA: %v", err)
	}
	pkiDir := t.TempDir()
	if err := ca.SaveFiles(pkiDir); err != nil {
		t.Fatalf("SaveFiles: %v", err)
	}

	placement := scheduler.New(scheduler.Options{Resources: resources})
	manager, err := controller.NewManager(controller.Options{Resources: resources, Logger: zap.NewNop()})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	if err := manager.Register(
		controller.NewNodeReconciler(resources),
		controller.NewWorkloadReconciler(resources, placement),
		controller.NewAllocationReconciler(resources),
	); err != nil {
		t.Fatalf("Register: %v", err)
	}
	go func() { _ = manager.Run(ctx) }()

	service, err := agentsession.New(agentsession.Options{
		Resources:         resources,
		Logger:            zap.NewNop(),
		HeartbeatInterval: 500 * time.Millisecond,
		LeaseDuration:     2 * time.Second,
	})
	if err != nil {
		t.Fatalf("agentsession.New: %v", err)
	}
	serverCert, err := ca.Issue(pki.IssueOptions{
		CommonName:  "cp1",
		Usage:       x509.ExtKeyUsageServerAuth,
		IPAddresses: []net.IP{net.ParseIP("127.0.0.1")},
	})
	if err != nil {
		t.Fatalf("Issue server: %v", err)
	}
	pair, err := tls.X509KeyPair(serverCert.CertPEM, serverCert.KeyPEM)
	if err != nil {
		t.Fatalf("X509KeyPair: %v", err)
	}
	grpcServer := grpc.NewServer(grpc.Creds(credentials.NewTLS(&tls.Config{
		Certificates: []tls.Certificate{pair},
		ClientCAs:    ca.Pool(),
		ClientAuth:   tls.RequireAndVerifyClientCert,
		MinVersion:   tls.VersionTLS13,
	})))
	agentv1.RegisterAgentServiceServer(grpcServer, service)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	go func() { _ = grpcServer.Serve(listener) }()
	t.Cleanup(grpcServer.Stop)

	// The node identity is what `trctl join` would issue.
	nodeCert, err := ca.Issue(pki.IssueOptions{
		CommonName:    "system:node:node-01",
		Organizations: []string{"system:nodes"},
		Usage:         x509.ExtKeyUsageClientAuth,
	})
	if err != nil {
		t.Fatalf("Issue node: %v", err)
	}
	if err := os.WriteFile(filepath.Join(pkiDir, "agent.crt"), nodeCert.CertPEM, 0o644); err != nil {
		t.Fatalf("write agent cert: %v", err)
	}
	if err := os.WriteFile(filepath.Join(pkiDir, "agent.key"), nodeCert.KeyPEM, 0o600); err != nil {
		t.Fatalf("write agent key: %v", err)
	}

	registry := runtime.NewRegistry()
	if err := registry.Register(fakeRuntime{}); err != nil {
		t.Fatalf("Register runtime: %v", err)
	}
	nodeAgent, err := agent.New(agent.Config{
		NodeName:          "node-01",
		ControlPlane:      listener.Addr().String(),
		DataDir:           t.TempDir(),
		CACertFile:        filepath.Join(pkiDir, "ca.crt"),
		CertFile:          filepath.Join(pkiDir, "agent.crt"),
		KeyFile:           filepath.Join(pkiDir, "agent.key"),
		Labels:            map[string]string{"region": "test"},
		HeartbeatInterval: 500 * time.Millisecond,
		LeaseDuration:     2 * time.Second,
		StatusInterval:    200 * time.Millisecond,
		Capacity:          v1alpha1.NodeCapacity{CPUMillicores: 8000, MemoryBytes: 8 << 30},
	}, agent.Options{Runtimes: registry, Logger: zap.NewNop()})
	if err != nil {
		t.Fatalf("agent.New: %v", err)
	}
	go func() { _ = nodeAgent.Run(ctx) }()

	return &cluster{resources: resources, logs: service.Logs()}
}

// workload builds a one-replica workload on the fake runtime.
func (c *cluster) workload(t *testing.T) *v1alpha1.Workload {
	t.Helper()
	workload := &v1alpha1.Workload{}
	workload.ObjectMeta.Name = "survival"
	workload.Spec.Runtime = "test.runtime"
	workload.Spec.Replicas = 1
	workload.Spec.Server = v1alpha1.ServerSpec{Version: "1.21.11", EULA: true}
	workload.Spec.Resources = v1alpha1.ResourceRequirements{CPU: "1", Memory: "1Gi"}
	workload.Spec.Restart = v1alpha1.RestartPolicy{Policy: v1alpha1.RestartAlways, BackoffSeconds: 1}
	if _, err := c.resources.Create(t.Context(), workload); err != nil {
		t.Fatalf("create workload: %v", err)
	}
	return workload
}

// waitFor polls until condition holds or the test times out.
func waitFor(t *testing.T, what string, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		if condition() {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func (c *cluster) allocation(t *testing.T, name string) *v1alpha1.Allocation {
	t.Helper()
	snapshot, err := c.resources.Get(t.Context(), v1alpha1.KindAllocation, name)
	if err != nil {
		return nil
	}
	return snapshot.Object.(*v1alpha1.Allocation)
}

func (c *cluster) workloadStatus(t *testing.T) v1alpha1.WorkloadStatus {
	t.Helper()
	snapshot, err := c.resources.Get(t.Context(), v1alpha1.KindWorkload, "survival")
	if err != nil {
		t.Fatalf("get workload: %v", err)
	}
	return snapshot.Object.(*v1alpha1.Workload).Status
}

func TestApplyRunRestartDelete(t *testing.T) {
	c := startCluster(t)
	c.workload(t)

	waitFor(t, "the node to register", func() bool {
		snapshot, err := c.resources.Get(t.Context(), v1alpha1.KindNode, "node-01")
		return err == nil && snapshot.Object.(*v1alpha1.Node).Status.Phase == v1alpha1.NodePhaseReady
	})
	waitFor(t, "the allocation to run", func() bool {
		allocation := c.allocation(t, "survival-0")
		return allocation != nil && allocation.Status.Phase == v1alpha1.AllocationPhaseRunning && allocation.Status.PID != 0
	})
	waitFor(t, "the workload to report Running 1/1", func() bool {
		status := c.workloadStatus(t)
		return status.Phase == v1alpha1.WorkloadPhaseRunning && status.ReadyReplicas == 1
	})

	first := c.allocation(t, "survival-0")
	if first.Status.RestartCount != 0 {
		t.Fatalf("restart count before any crash = %d", first.Status.RestartCount)
	}
	t.Logf("server running: pid=%d workDir=%s", first.Status.PID, first.Status.WorkDir)
	waitFor(t, "the server output to reach the control plane", func() bool {
		return strings.Contains(string(c.logs.Tail("survival-0", 50)), "helper server started")
	})

	// Kill the server the way a crash would; the supervisor must bring it back.
	process, err := os.FindProcess(int(first.Status.PID))
	if err != nil {
		t.Fatalf("find process: %v", err)
	}
	if err := process.Kill(); err != nil {
		t.Fatalf("kill server: %v", err)
	}
	waitFor(t, "the supervisor to restart the process", func() bool {
		allocation := c.allocation(t, "survival-0")
		return allocation != nil && allocation.Status.RestartCount >= 1 &&
			allocation.Status.Phase == v1alpha1.AllocationPhaseRunning &&
			allocation.Status.PID != 0 && allocation.Status.PID != first.Status.PID
	})
	t.Logf("restarted: restartCount=%d pid=%d", c.allocation(t, "survival-0").Status.RestartCount, c.allocation(t, "survival-0").Status.PID)
	restarted := c.allocation(t, "survival-0").Status.PID

	// Delete the workload: the finalizer removes the allocation and stops the process.
	if err := c.resources.Delete(t.Context(), v1alpha1.KindWorkload, "survival", 0); err != nil {
		t.Fatalf("delete workload: %v", err)
	}
	waitFor(t, "the workload to be removed", func() bool {
		_, err := c.resources.Get(t.Context(), v1alpha1.KindWorkload, "survival")
		return err != nil
	})
	waitFor(t, "the allocation to be removed", func() bool { return c.allocation(t, "survival-0") == nil })
	waitFor(t, "the server process to stop", func() bool { return processGone(int(restarted)) })
}

func TestAgentReachesOnlyItsOwnNode(t *testing.T) {
	c := startCluster(t)
	// A second node that this cluster never had an agent for.
	other := &v1alpha1.Node{}
	other.ObjectMeta.Name = "node-99"
	if _, err := c.resources.Create(t.Context(), other); err != nil {
		t.Fatalf("create other node: %v", err)
	}
	waitFor(t, "the agent node to be ready", func() bool {
		snapshot, err := c.resources.Get(t.Context(), v1alpha1.KindNode, "node-01")
		return err == nil && snapshot.Object.(*v1alpha1.Node).Status.Phase == v1alpha1.NodePhaseReady
	})
	snapshot, err := c.resources.Get(t.Context(), v1alpha1.KindNode, "node-99")
	if err != nil {
		t.Fatalf("get other node: %v", err)
	}
	phase := snapshot.Object.(*v1alpha1.Node).Status.Phase
	if phase == v1alpha1.NodePhaseReady {
		t.Errorf("node-99 is Ready without an agent: %s", phase)
	}
}
