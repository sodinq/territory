package e2e

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/sodinq/territory/api/v1"
	agentv1 "github.com/sodinq/territory/gen/go/territory/agent/v1"
	"github.com/sodinq/territory/internal/agent"
	"github.com/sodinq/territory/internal/agent/runtime"
	"github.com/sodinq/territory/internal/agent/worldfiles"
	"github.com/sodinq/territory/internal/controller"
	"github.com/sodinq/territory/internal/pki"
	"github.com/sodinq/territory/internal/resource"
	"github.com/sodinq/territory/internal/scheduler"
	"github.com/sodinq/territory/internal/session"
	"github.com/sodinq/territory/internal/storage"
	"github.com/sodinq/territory/internal/worlds"
	"go.uber.org/zap"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
)

type recoveryPrepare struct {
	workDir string
	marker  string
}

type recoveryRuntime struct {
	mu       sync.Mutex
	prepares []recoveryPrepare
}

func (r *recoveryRuntime) Name() string    { return "test.recovery" }
func (r *recoveryRuntime) Version() string { return "e2e" }

func (r *recoveryRuntime) Prepare(_ context.Context, req runtime.PrepareRequest) (*runtime.LaunchSpec, error) {
	marker, err := os.ReadFile(filepath.Join(req.WorkDir, "world", "marker.txt"))
	if err != nil {
		return nil, fmt.Errorf("restored world marker missing in %s: %w", req.WorkDir, err)
	}
	r.mu.Lock()
	r.prepares = append(r.prepares, recoveryPrepare{workDir: req.WorkDir, marker: string(marker)})
	r.mu.Unlock()
	self, err := os.Executable()
	if err != nil {
		return nil, err
	}
	return &runtime.LaunchSpec{
		Command: []string{self, "-test.run=TestHelperServer"},
		Env:     []string{helperModeEnv + "=1", "PATH=/usr/local/bin:/usr/bin:/bin"},
	}, nil
}

func (r *recoveryRuntime) Stop(context.Context, runtime.StopRequest) error       { return nil }
func (r *recoveryRuntime) Cleanup(context.Context, runtime.CleanupRequest) error { return nil }

func (r *recoveryRuntime) latest() (recoveryPrepare, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.prepares) == 0 {
		return recoveryPrepare{}, false
	}
	return r.prepares[len(r.prepares)-1], true
}

func startRecoveryAgent(t *testing.T, ctx context.Context, controlAddress, nodeName, dataDir, certDir string, runtimes *runtime.Registry) {
	t.Helper()
	cfg := agent.Config{
		NodeName:          nodeName,
		ControlPlane:      controlAddress,
		DataDir:           dataDir,
		CACertFile:        filepath.Join(certDir, "ca.crt"),
		CertFile:          filepath.Join(certDir, "agent.crt"),
		KeyFile:           filepath.Join(certDir, "agent.key"),
		Labels:            map[string]string{"node": nodeName},
		HeartbeatInterval: 500 * time.Millisecond,
		LeaseDuration:     2 * time.Second,
		StatusInterval:    200 * time.Millisecond,
		Capacity:          v1.NodeCapacity{CPUMillicores: 8000, MemoryBytes: 8 << 30},
	}
	nodeAgent, err := agent.New(cfg, agent.Options{Runtimes: runtimes, Logger: zap.NewNop()})
	if err != nil {
		t.Fatalf("agent.New %s: %v", nodeName, err)
	}
	go func() { _ = nodeAgent.Run(ctx) }()
}

func issueNodeFiles(t *testing.T, ca *pki.CA, certDir, nodeName string) {
	t.Helper()
	if err := os.MkdirAll(certDir, 0o755); err != nil {
		t.Fatalf("mkdir cert dir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(certDir, "ca.crt"), ca.CertPEM(), 0o644); err != nil {
		t.Fatalf("write ca.crt: %v", err)
	}
	cert, err := ca.Issue(pki.IssueOptions{
		CommonName:    "system:node:" + nodeName,
		Organizations: []string{"system:nodes"},
		Usage:         x509.ExtKeyUsageClientAuth,
	})
	if err != nil {
		t.Fatalf("issue %s cert: %v", nodeName, err)
	}
	if err := os.WriteFile(filepath.Join(certDir, "agent.crt"), cert.CertPEM, 0o644); err != nil {
		t.Fatalf("write agent.crt: %v", err)
	}
	if err := os.WriteFile(filepath.Join(certDir, "agent.key"), cert.KeyPEM, 0o600); err != nil {
		t.Fatalf("write agent.key: %v", err)
	}
}

func TestNodeLossRestoresWorldSnapshotOnAnotherNode(t *testing.T) {
	ctx := t.Context()
	store := storage.NewMemStore()
	t.Cleanup(func() { _ = store.Close() })
	resources := resource.NewClient(store)
	worldStore, err := worlds.New(t.TempDir())
	if err != nil {
		t.Fatalf("worlds.New: %v", err)
	}
	spec := v1.AllocationSpec{WorkloadName: "survival", Ordinal: 0, Server: v1.ServerSpec{WorldName: "world"}}
	source := t.TempDir()
	if err := os.MkdirAll(filepath.Join(source, "world"), 0o755); err != nil {
		t.Fatalf("mkdir source: %v", err)
	}
	if err := os.WriteFile(filepath.Join(source, "world", "marker.txt"), []byte("node-01-state"), 0o600); err != nil {
		t.Fatalf("write marker: %v", err)
	}
	archivePath := filepath.Join(t.TempDir(), "world.tar")
	archive, err := os.Create(archivePath)
	if err != nil {
		t.Fatalf("create archive: %v", err)
	}
	size, digest, err := worldfiles.Archive(ctx, source, spec, archive)
	_ = archive.Close()
	if err != nil {
		t.Fatalf("archive: %v", err)
	}
	blob, err := os.Open(archivePath)
	if err != nil {
		t.Fatalf("open archive: %v", err)
	}
	if _, err := worldStore.Put(ctx, digest, size, blob); err != nil {
		t.Fatalf("store blob: %v", err)
	}
	_ = blob.Close()
	snapshot := &v1.WorldSnapshot{TypeMeta: v1.TypeMeta{APIVersion: v1.GroupVersion, Kind: v1.KindWorldSnapshot}}
	snapshot.ObjectMeta.Name = "survival-0-snap"
	snapshot.Spec = v1.WorldSnapshotSpec{
		WorkloadName: "survival", Ordinal: 0, SHA256: digest, SizeBytes: size, Format: "tar", SourceNode: "node-01", Reason: "stop",
	}
	if _, err := resources.Create(ctx, snapshot); err != nil {
		t.Fatalf("create snapshot: %v", err)
	}
	ca, err := pki.NewCA("recovery-e2e")
	if err != nil {
		t.Fatalf("NewCA: %v", err)
	}
	manager, err := controller.NewManager(controller.Options{Resources: resources, Logger: zap.NewNop()})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	if err := manager.Register(
		controller.NewNodeReconciler(resources),
		controller.NewWorkloadReconciler(resources, scheduler.New(scheduler.Options{Resources: resources})),
		controller.NewAllocationReconciler(resources),
	); err != nil {
		t.Fatalf("Register: %v", err)
	}
	go func() { _ = manager.Run(ctx) }()
	service, err := session.New(session.Options{
		Resources: resources, Worlds: worldStore, Logger: zap.NewNop(),
		HeartbeatInterval: 500 * time.Millisecond, LeaseDuration: 2 * time.Second,
	})
	if err != nil {
		t.Fatalf("session.New: %v", err)
	}
	serverCert, err := ca.Issue(pki.IssueOptions{
		CommonName: "cp-recovery", Usage: x509.ExtKeyUsageServerAuth,
		IPAddresses: []net.IP{net.ParseIP("127.0.0.1")},
	})
	if err != nil {
		t.Fatalf("issue server cert: %v", err)
	}
	pair, err := tls.X509KeyPair(serverCert.CertPEM, serverCert.KeyPEM)
	if err != nil {
		t.Fatalf("X509KeyPair: %v", err)
	}
	grpcServer := grpc.NewServer(grpc.Creds(credentials.NewTLS(&tls.Config{
		Certificates: []tls.Certificate{pair}, ClientCAs: ca.Pool(),
		ClientAuth: tls.RequireAndVerifyClientCert, MinVersion: tls.VersionTLS13,
	})))
	agentv1.RegisterAgentServiceServer(grpcServer, service)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	go func() { _ = grpcServer.Serve(listener) }()
	t.Cleanup(grpcServer.Stop)

	cert1 := filepath.Join(t.TempDir(), "node-01")
	issueNodeFiles(t, ca, cert1, "node-01")
	runtimes := runtime.NewRegistry()
	recovery := &recoveryRuntime{}
	if err := runtimes.Register(recovery); err != nil {
		t.Fatalf("Register runtime: %v", err)
	}
	ctx1, cancel1 := context.WithCancel(ctx)
	ctx2, cancel2 := context.WithCancel(ctx)
	var firstPID, replacementPID int32
	t.Cleanup(func() {
		cancel1()
		cancel2()
		for _, pid := range []int32{firstPID, replacementPID} {
			if pid == 0 {
				continue
			}
			if process, err := os.FindProcess(int(pid)); err == nil {
				_ = process.Kill()
			}
		}
		_ = resources.Delete(context.Background(), v1.KindAllocation, "survival-0", 0)
		_ = resources.Delete(context.Background(), v1.KindWorkload, "survival", 0)
		time.Sleep(300 * time.Millisecond)
	})
	data1 := t.TempDir()
	startRecoveryAgent(t, ctx1, listener.Addr().String(), "node-01", data1, cert1, runtimes)
	waitFor(t, "node-01 Ready", func() bool {
		s, err := resources.Get(ctx, v1.KindNode, "node-01")
		return err == nil && s.Object.(*v1.Node).Status.Phase == v1.NodePhaseReady
	})
	workload := &v1.Workload{TypeMeta: v1.TypeMeta{APIVersion: v1.GroupVersion, Kind: v1.KindWorkload}}
	workload.ObjectMeta.Name = "survival"
	workload.Spec.Runtime = "test.recovery"
	workload.Spec.Replicas = 1
	workload.Spec.Server = v1.ServerSpec{Version: "1.21.11", EULA: true}
	workload.Spec.Resources = v1.ResourceRequirements{CPU: "1", Memory: "1Gi"}
	if _, err := resources.Create(ctx, workload); err != nil {
		t.Fatalf("create workload: %v", err)
	}
	waitFor(t, "survival-0 running on node-01", func() bool {
		s, err := resources.Get(ctx, v1.KindAllocation, "survival-0")
		return err == nil && s.Object.(*v1.Allocation).Spec.NodeName == "node-01" && s.Object.(*v1.Allocation).Status.Phase == v1.AllocationPhaseRunning
	})
	firstSnapshot, err := resources.Get(ctx, v1.KindAllocation, "survival-0")
	if err != nil {
		t.Fatalf("get first allocation: %v", err)
	}
	firstStatus := firstSnapshot.Object.(*v1.Allocation).Status
	if firstStatus.RestoredSnapshot != "survival-0-snap" || firstStatus.RestoredSnapshotSource != "node-01" {
		t.Fatalf("first allocation status = %+v, want restored snapshot source", firstStatus)
	}
	firstPID = firstStatus.PID

	cert2 := filepath.Join(t.TempDir(), "node-02")
	issueNodeFiles(t, ca, cert2, "node-02")
	data2 := t.TempDir()
	startRecoveryAgent(t, ctx2, listener.Addr().String(), "node-02", data2, cert2, runtimes)
	waitFor(t, "node-02 Ready", func() bool {
		s, err := resources.Get(ctx, v1.KindNode, "node-02")
		return err == nil && s.Object.(*v1.Node).Status.Phase == v1.NodePhaseReady
	})
	// node-01 dies: its session/lease stops and its server process is gone.
	cancel1()
	if process, err := os.FindProcess(int(firstPID)); err == nil {
		_ = process.Kill()
	}
	deadline := time.Now().Add(20 * time.Second)
	for {
		s, err := resources.Get(ctx, v1.KindAllocation, "survival-0")
		if err == nil {
			allocation := s.Object.(*v1.Allocation)
			if allocation.Spec.NodeName == "node-02" && allocation.Status.Phase == v1.AllocationPhaseRunning &&
				allocation.Status.RestoredSnapshot == "survival-0-snap" && allocation.Status.RestoredSnapshotSource == "node-01" {
				break
			}
		}
		if time.Now().After(deadline) {
			for _, nodeName := range []string{"node-01", "node-02"} {
				n, getErr := resources.Get(ctx, v1.KindNode, nodeName)
				if getErr == nil {
					node := n.Object.(*v1.Node)
					t.Logf("node %s: phase=%s lease=%d conditions=%+v", nodeName, node.Status.Phase, node.Spec.LeaseDurationSeconds, node.Status.Conditions)
				} else {
					t.Logf("node %s: %v", nodeName, getErr)
				}
			}
			if err == nil {
				t.Logf("allocation: %+v", *s.Object.(*v1.Allocation))
			} else {
				t.Logf("allocation get: %v", err)
			}
			t.Fatalf("replacement on node-02 did not restore snapshot")
		}
		time.Sleep(100 * time.Millisecond)
	}
	replacementSnapshot, err := resources.Get(ctx, v1.KindAllocation, "survival-0")
	if err != nil {
		t.Fatalf("get replacement allocation: %v", err)
	}
	replacementStatus := replacementSnapshot.Object.(*v1.Allocation).Status
	replacementPID = replacementStatus.PID
	latest, ok := recovery.latest()
	if !ok || latest.marker != "node-01-state" || latest.workDir != filepath.Join(data2, "workloads", "survival-0") {
		t.Fatalf("replacement prepare = %+v (ok=%v; data2=%s), want restored marker on node-02 workdir", latest, ok, data2)
	}
	if replacementStatus.FreshWorld {
		t.Fatalf("restored replacement marked FreshWorld: %+v", replacementStatus)
	}
	// Stop the replacement helper process and agents.
	cancel2()
	if process, err := os.FindProcess(int(replacementStatus.PID)); err == nil {
		_ = process.Kill()
	}
	_ = resources.Delete(ctx, v1.KindAllocation, "survival-0", 0)
	_ = resources.Delete(ctx, v1.KindWorkload, "survival", 0)
}
