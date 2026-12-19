package session

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"net"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"

	"github.com/sodinq/territory/api/v1"
	agentv1 "github.com/sodinq/territory/gen/go/territory/agent/v1"
	"github.com/sodinq/territory/internal/pki"
	"github.com/sodinq/territory/internal/resource"
	"github.com/sodinq/territory/internal/storage"
)

type sessionFixture struct {
	ca      *pki.CA
	client  *resource.Client
	server  *grpc.Server
	service *Service
	dial    func(t *testing.T, nodeName string) agentv1.AgentServiceClient
}

// newSessionFixture wires the real service over an in-memory connection with
// real certificates, so the identity check is exercised rather than mocked.
func newSessionFixture(t *testing.T) *sessionFixture {
	t.Helper()
	return newSessionFixtureForVersion(t, "")
}

func newSessionFixtureForVersion(t *testing.T, controlPlaneVersion string) *sessionFixture {
	t.Helper()
	store := storage.NewMemStore()
	t.Cleanup(func() { _ = store.Close() })
	client := resource.NewClient(store)

	ca, err := pki.NewCA("territory-test")
	if err != nil {
		t.Fatalf("NewCA: %v", err)
	}
	serverCert, err := ca.Issue(pki.IssueOptions{
		CommonName:  "cp1",
		Usage:       x509.ExtKeyUsageServerAuth,
		DNSNames:    []string{"cp1"},
		IPAddresses: []net.IP{net.ParseIP("127.0.0.1")},
	})
	if err != nil {
		t.Fatalf("Issue server: %v", err)
	}
	service, err := New(Options{
		Resources:           client,
		HeartbeatInterval:   time.Second,
		LeaseDuration:       5 * time.Second,
		ControlPlaneVersion: controlPlaneVersion,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	serverTLS := &tls.Config{
		Certificates: []tls.Certificate{mustKeyPair(t, serverCert)},
		ClientCAs:    ca.Pool(),
		ClientAuth:   tls.RequireAndVerifyClientCert,
		MinVersion:   tls.VersionTLS13,
	}
	server := grpc.NewServer(grpc.Creds(credentials.NewTLS(serverTLS)))
	agentv1.RegisterAgentServiceServer(server, service)

	listener := bufconn.Listen(1 << 20)
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(server.Stop)

	f := &sessionFixture{ca: ca, client: client, server: server, service: service}
	f.dial = func(t *testing.T, nodeName string) agentv1.AgentServiceClient {
		t.Helper()
		nodeCert, err := ca.Issue(pki.IssueOptions{
			CommonName:    "system:node:" + nodeName,
			Organizations: []string{"system:nodes"},
			Usage:         x509.ExtKeyUsageClientAuth,
		})
		if err != nil {
			t.Fatalf("Issue node: %v", err)
		}
		connection, err := grpc.NewClient("passthrough:///bufconn",
			grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
				return listener.DialContext(ctx)
			}),
			grpc.WithTransportCredentials(credentials.NewTLS(&tls.Config{
				Certificates: []tls.Certificate{mustKeyPair(t, nodeCert)},
				RootCAs:      ca.Pool(),
				ServerName:   "cp1",
				MinVersion:   tls.VersionTLS13,
			})),
		)
		if err != nil {
			t.Fatalf("NewClient: %v", err)
		}
		t.Cleanup(func() { _ = connection.Close() })
		return agentv1.NewAgentServiceClient(connection)
	}
	return f
}

func mustKeyPair(t *testing.T, certificate *pki.Certificate) tls.Certificate {
	t.Helper()
	pair, err := tls.X509KeyPair(certificate.CertPEM, certificate.KeyPEM)
	if err != nil {
		t.Fatalf("X509KeyPair: %v", err)
	}
	return pair
}

func registerRequest(nodeName string) *agentv1.RegisterRequest {
	return &agentv1.RegisterRequest{
		NodeName:     nodeName,
		AgentVersion: "v1.0.0",
		Os:           "linux",
		Arch:         "amd64",
		Region:       "cn",
		Capacity:     &agentv1.Capacity{CpuMillicores: 8000, MemoryBytes: 16 << 30},
		Runtimes:     []string{"minecraft.paper"},
	}
}

func TestRegisterStoresWhatTheAgentReports(t *testing.T) {
	f := newSessionFixture(t)
	client := f.dial(t, "node-01")

	response, err := client.Register(t.Context(), registerRequest("node-01"))
	if err != nil {
		t.Fatalf("Register: %v", err)
	}
	if response.GetLeaseDurationSeconds() != 5 || response.GetHeartbeatIntervalMillis() != 1000 {
		t.Errorf("intervals = %ds/%dms", response.GetLeaseDurationSeconds(), response.GetHeartbeatIntervalMillis())
	}

	snapshot, err := f.client.Get(t.Context(), v1.KindNode, "node-01")
	if err != nil {
		t.Fatalf("node not registered: %v", err)
	}
	node := snapshot.Object.(*v1.Node)
	if node.Spec.Capacity.CPUMillicores != 8000 {
		t.Errorf("capacity = %+v", node.Spec.Capacity)
	}
	if len(node.Status.Agent.Runtimes) != 1 || node.Status.Agent.Runtimes[0] != "minecraft.paper" {
		t.Errorf("runtimes = %v, want minecraft.paper", node.Status.Agent.Runtimes)
	}
	// Liveness is the lease, not status: the session writes one document and
	// the node controller turns it into a phase.
	lease, _, err := f.client.GetLease(t.Context(), "node-01")
	if err != nil {
		t.Fatalf("no lease written on register: %v", err)
	}
	if lease.RenewTime == nil || lease.HolderIdentity == "" {
		t.Errorf("lease = %+v, want a holder and a renewal time", lease)
	}
	if node.Status.LastHeartbeatTime != nil || node.Status.Phase != "" {
		t.Errorf("register wrote status fields it does not own: phase=%q heartbeat=%v", node.Status.Phase, node.Status.LastHeartbeatTime)
	}
}

func TestRegisterRefusesAnotherNode(t *testing.T) {
	f := newSessionFixture(t)
	client := f.dial(t, "node-01")
	if _, err := client.Register(t.Context(), registerRequest("node-02")); err == nil {
		t.Fatal("a node-01 certificate registered node-02")
	}
}

func TestConnectPushesBoundAllocations(t *testing.T) {
	f := newSessionFixture(t)
	if _, err := f.dial(t, "node-01").Register(t.Context(), registerRequest("node-01")); err != nil {
		t.Fatalf("Register: %v", err)
	}
	allocation := testAllocation(t, "survival-0", "node-01")
	if _, err := f.client.Create(t.Context(), allocation); err != nil {
		t.Fatalf("create allocation: %v", err)
	}

	stream, err := f.dial(t, "node-01").Connect(t.Context())
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	update, err := stream.Recv()
	if err != nil {
		t.Fatalf("Recv: %v", err)
	}
	payload := update.GetAllocationUpdate()
	if payload == nil {
		t.Fatalf("first message = %T, want an allocation update", update.Message)
	}
	if payload.GetAllocationJson() == nil {
		t.Fatal("allocation update is empty")
	}
}

func TestStatusReportWritesStatusAndIgnoresForeignAllocations(t *testing.T) {
	f := newSessionFixture(t)
	if _, err := f.dial(t, "node-01").Register(t.Context(), registerRequest("node-01")); err != nil {
		t.Fatalf("Register: %v", err)
	}
	own := testAllocation(t, "survival-0", "node-01")
	foreign := testAllocation(t, "survival-1", "node-02")
	for _, allocation := range []*v1.Allocation{own, foreign} {
		if _, err := f.client.Create(t.Context(), allocation); err != nil {
			t.Fatalf("create allocation: %v", err)
		}
	}

	stream, err := f.dial(t, "node-01").Connect(t.Context())
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	if _, err := stream.Recv(); err != nil {
		t.Fatalf("initial sync: %v", err)
	}
	err = stream.Send(&agentv1.AgentMessage{Message: &agentv1.AgentMessage_Status{Status: &agentv1.StatusReport{
		Allocations: []*agentv1.AllocationStatus{
			{AllocationName: "survival-0", Phase: "Running", Pid: 42},
			{AllocationName: "survival-1", Phase: "Failed", Message: "should be refused"},
		},
	}}})
	if err != nil {
		t.Fatalf("Send: %v", err)
	}

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		snapshot, err := f.client.Get(t.Context(), v1.KindAllocation, "survival-0")
		if err == nil && snapshot.Object.(*v1.Allocation).Status.PID == 42 {
			foreignSnapshot, err := f.client.Get(t.Context(), v1.KindAllocation, "survival-1")
			if err != nil {
				t.Fatalf("get foreign allocation: %v", err)
			}
			if phase := foreignSnapshot.Object.(*v1.Allocation).Status.Phase; phase != "" {
				t.Errorf("foreign allocation was written by this agent: phase %q", phase)
			}
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("allocation status was never written")
}

func TestExtensionStatusWriteback(t *testing.T) {
	store := storage.NewMemStore()
	t.Cleanup(func() { _ = store.Close() })
	resources := resource.NewClient(store)
	service, err := New(Options{Resources: resources})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx := t.Context()
	extension := &v1.Extension{TypeMeta: v1.TypeMeta{APIVersion: v1.GroupVersion, Kind: v1.KindExtension}}
	extension.ObjectMeta.Name = "minecraft.test"
	extension.Spec = v1.ExtensionSpec{Version: "0.1.0", Platform: v1.PlatformAgent}
	if _, err := resources.Create(ctx, extension); err != nil {
		t.Fatalf("create extension: %v", err)
	}
	getExtension := func() *v1.Extension {
		t.Helper()
		snapshot, err := resources.Get(ctx, v1.KindExtension, "minecraft.test")
		if err != nil {
			t.Fatalf("get extension: %v", err)
		}
		return snapshot.Object.(*v1.Extension)
	}
	report := func(node, phase, reason, message string) {
		service.applyExtensionStatus(ctx, node, &agentv1.ExtensionStatus{
			ExtensionId: "minecraft.test", Version: "0.1.0", Phase: phase, Reason: reason, Message: message,
		})
	}

	report("node-01", string(v1.ExtensionPhaseRunning), "Running", "pid 42")
	object := getExtension()
	if object.Status.Phase != v1.ExtensionPhaseRunning || object.Status.Message != "node-01: pid 42" {
		t.Errorf("after node-01 Running: status = %+v", object.Status)
	}
	if len(object.Status.InstalledNodes) != 1 || object.Status.InstalledNodes[0] != "node-01" {
		t.Errorf("installed nodes = %v", object.Status.InstalledNodes)
	}
	if len(object.Status.Conditions) != 1 || object.Status.Conditions[0].Status != v1.ConditionTrue || object.Status.Conditions[0].Reason != "Running" {
		t.Errorf("conditions = %+v", object.Status.Conditions)
	}

	report("node-02", string(v1.ExtensionPhaseRunning), "Running", "pid 7")
	object = getExtension()
	if len(object.Status.InstalledNodes) != 2 || object.Status.InstalledNodes[1] != "node-02" {
		t.Errorf("installed nodes after node-02 = %v", object.Status.InstalledNodes)
	}

	// One node failing leaves the other node running.
	report("node-01", string(v1.ExtensionPhaseDegraded), "Exited", "process exited: exit status 7")
	object = getExtension()
	if object.Status.Phase != v1.ExtensionPhaseRunning {
		t.Errorf("phase with node-02 still running = %q", object.Status.Phase)
	}
	if len(object.Status.InstalledNodes) != 1 || object.Status.InstalledNodes[0] != "node-02" {
		t.Errorf("installed nodes after node-01 failure = %v", object.Status.InstalledNodes)
	}

	// The last node failing degrades the extension.
	report("node-02", string(v1.ExtensionPhaseDegraded), "Exited", "process exited: exit status 7")
	object = getExtension()
	if object.Status.Phase != v1.ExtensionPhaseDegraded {
		t.Errorf("phase with no nodes running = %q", object.Status.Phase)
	}
	if len(object.Status.InstalledNodes) != 0 || object.Status.Conditions[0].Status != v1.ConditionFalse || object.Status.Conditions[0].Reason != "Exited" {
		t.Errorf("degraded status = %+v", object.Status)
	}
	if !strings.Contains(object.Status.Message, "node-02: process exited") {
		t.Errorf("degraded message = %q", object.Status.Message)
	}

	// A report about a version the control plane has moved past is ignored.
	service.applyExtensionStatus(ctx, "node-01", &agentv1.ExtensionStatus{
		ExtensionId: "minecraft.test", Version: "0.0.9", Phase: string(v1.ExtensionPhaseRunning), Reason: "Running",
	})
	if object = getExtension(); object.Status.Phase != v1.ExtensionPhaseDegraded {
		t.Errorf("stale version report changed phase to %q", object.Status.Phase)
	}

	// A control-plane extension is not the agent's to report.
	controlPlane := &v1.Extension{TypeMeta: v1.TypeMeta{APIVersion: v1.GroupVersion, Kind: v1.KindExtension}}
	controlPlane.ObjectMeta.Name = "networking.proxy"
	controlPlane.Spec = v1.ExtensionSpec{Version: "0.1.0", Platform: v1.PlatformControlPlane}
	if _, err := resources.Create(ctx, controlPlane); err != nil {
		t.Fatalf("create control-plane extension: %v", err)
	}
	service.applyExtensionStatus(ctx, "node-01", &agentv1.ExtensionStatus{ExtensionId: "networking.proxy", Version: "0.1.0", Phase: "Running", Reason: "Running"})
	snapshot, err := resources.Get(ctx, v1.KindExtension, "networking.proxy")
	if err != nil {
		t.Fatalf("get control-plane extension: %v", err)
	}
	if snapshot.Object.(*v1.Extension).Status.Phase != "" {
		t.Errorf("agent report changed a control-plane extension: %+v", snapshot.Object.(*v1.Extension).Status)
	}
}

func testAllocation(t *testing.T, name, nodeName string) *v1.Allocation {
	t.Helper()
	allocation := &v1.Allocation{}
	allocation.ObjectMeta.Name = name
	allocation.ObjectMeta.Labels = map[string]string{
		"io.github.sodinq.territory/node":     nodeName,
		"io.github.sodinq.territory/workload": "survival",
	}
	allocation.Spec.WorkloadName = "survival"
	allocation.Spec.NodeName = nodeName
	allocation.Spec.Runtime = "minecraft.paper"
	return allocation
}

func TestWriteAgentStatusMergesUnderRace(t *testing.T) {
	store := storage.NewMemStore()
	t.Cleanup(func() { _ = store.Close() })
	resources := resource.NewClient(store)
	service, err := New(Options{Resources: resources})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx := t.Context()

	// The agent's register flow holds a fresh node whose status revision is 0.
	node := &v1.Node{}
	node.ObjectMeta.Name = "node-01"
	if _, err := resources.Create(ctx, node); err != nil {
		t.Fatalf("create node: %v", err)
	}

	// Before the agent's status write lands, the node controller writes its
	// half (phase and conditions) from a reconcile of the same fresh node.
	controllerView := *node
	controllerView.Status.Phase = v1.NodePhaseReady
	controllerView.Status.Conditions = v1.SetCondition(nil, v1.Condition{
		Type: v1.ConditionReady, Status: v1.ConditionTrue, Reason: "HeartbeatFresh",
	})
	if _, err := resources.UpdateStatus(ctx, &controllerView, 0); err != nil {
		t.Fatalf("controller status write: %v", err)
	}

	// The agent's write, still expecting revision 0, must merge instead of
	// clobbering the phase or failing registration.
	request := &agentv1.RegisterRequest{
		NodeName:     "node-01",
		AgentVersion: "v1.0.0",
		Os:           "linux",
		Arch:         "amd64",
		Runtimes:     []string{"minecraft.paper"},
		Capacity:     &agentv1.Capacity{CpuMillicores: 4000},
	}
	if _, err := service.writeAgentStatus(ctx, node, request, 0); err != nil {
		t.Fatalf("writeAgentStatus: %v", err)
	}
	snapshot, err := resources.Get(ctx, v1.KindNode, "node-01")
	if err != nil {
		t.Fatalf("get node: %v", err)
	}
	current := snapshot.Object.(*v1.Node)
	if current.Status.Agent.Version != "v1.0.0" || len(current.Status.Agent.Runtimes) != 1 {
		t.Errorf("agent status lost: %+v", current.Status.Agent)
	}
	if current.Status.Phase != v1.NodePhaseReady {
		t.Errorf("controller status lost: phase = %q", current.Status.Phase)
	}
	if len(current.Status.Conditions) != 1 || current.Status.Conditions[0].Reason != "HeartbeatFresh" {
		t.Errorf("conditions lost: %+v", current.Status.Conditions)
	}
}

func TestRegisterCompatibilityWindow(t *testing.T) {
	// 1.0 control plane accepts a 0.3 agent and refuses 0.2 naming both.
	f := newSessionFixtureForVersion(t, "v1.0.0")
	older := registerRequest("node-01")
	older.AgentVersion = "v0.3.2"
	if _, err := f.dial(t, "node-01").Register(t.Context(), older); err != nil {
		t.Fatalf("0.3 agent against 1.0 control plane refused: %v", err)
	}
	node, err := f.client.Get(t.Context(), v1.KindNode, "node-01")
	if err != nil {
		t.Fatalf("get node: %v", err)
	}
	if got := node.Object.(*v1.Node).Status.Agent.Version; got != "v0.3.2" {
		t.Errorf("recorded agent version = %q, want v0.3.2", got)
	}
	tooOld := registerRequest("node-02")
	tooOld.AgentVersion = "v0.2.0"
	_, err = f.dial(t, "node-02").Register(t.Context(), tooOld)
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("0.2 agent code = %v, want FailedPrecondition (%v)", status.Code(err), err)
	}
	for _, want := range []string{"v0.2.0", "v1.0.0", "v0.3.x and v1.0.x"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("refusal %q lacks %q", err, want)
		}
	}
	if _, err := f.client.Get(t.Context(), v1.KindNode, "node-02"); err == nil {
		t.Error("a refused agent still registered its node")
	}

	// A 1.0 agent against a 0.3 control plane is refused and told the window.
	old := newSessionFixtureForVersion(t, "v0.3.0")
	newer := registerRequest("node-01")
	newer.AgentVersion = "v1.0.0"
	_, err = old.dial(t, "node-01").Register(t.Context(), newer)
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("1.0 agent against 0.3 control plane code = %v, want FailedPrecondition (%v)", status.Code(err), err)
	}
	for _, want := range []string{"v1.0.0", "v0.3.0", "v0.2.x and v0.3.x", "upgrade the control plane"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("refusal %q lacks %q", err, want)
		}
	}
}
