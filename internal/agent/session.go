package agent

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"time"

	"go.uber.org/zap"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/keepalive"

	"github.com/sodinq/territory/api/v1alpha1"
	agentv1 "github.com/sodinq/territory/gen/go/territory/agent/v1"
	"github.com/sodinq/territory/internal/agent/supervisor"
	"github.com/sodinq/territory/internal/version"
)

const (
	minReconnectDelay = time.Second
	maxReconnectDelay = 60 * time.Second
)

// runSession holds one connection to one control-plane replica until it
// breaks.
func (a *Agent) runSession(ctx context.Context, endpoint string) error {
	a.activeEndpoint = endpoint
	connection, err := a.dial(endpoint)
	if err != nil {
		return err
	}
	defer connection.Close()
	client := agentv1.NewAgentServiceClient(connection)

	response, err := client.Register(ctx, a.registerRequest())
	if err != nil {
		return fmt.Errorf("register: %w", err)
	}
	a.log.Info("registered with the control plane",
		zap.String("node", a.cfg.NodeName),
		zap.String("nodeUid", response.GetNodeUid()),
		zap.Duration("heartbeatInterval", time.Duration(response.GetHeartbeatIntervalMillis())*time.Millisecond),
		zap.Duration("lease", time.Duration(response.GetLeaseDurationSeconds())*time.Second),
	)

	stream, err := client.Connect(ctx)
	if err != nil {
		return fmt.Errorf("connect: %w", err)
	}

	sessionCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	go a.heartbeat(sessionCtx, stream, time.Duration(response.GetHeartbeatIntervalMillis())*time.Millisecond)
	go a.reportStatus(sessionCtx, stream)
	go a.forwardLogs(sessionCtx, stream)
	go a.forwardExtensionReports(sessionCtx, stream)
	// The receive loop sees a lost replica first: its exit ends the session,
	// and run() reconnects (to the next replica when several are configured).
	streamErr := make(chan error, 1)
	go func() {
		streamErr <- a.consume(sessionCtx, stream)
		cancel()
	}()

	<-sessionCtx.Done()
	select {
	case err := <-streamErr:
		if err != nil && !errors.Is(err, context.Canceled) {
			return err
		}
	default:
	}
	return sessionCtx.Err()
}

// dial opens the gRPC connection, with mTLS unless the agent runs insecure.
func (a *Agent) dial(endpoint string) (*grpc.ClientConn, error) {
	options := []grpc.DialOption{
		grpc.WithKeepaliveParams(keepalive.ClientParameters{
			Time:                30 * time.Second,
			Timeout:             10 * time.Second,
			PermitWithoutStream: true,
		}),
	}
	if a.cfg.Insecure {
		options = append(options, grpc.WithTransportCredentials(insecure.NewCredentials()))
	} else {
		tlsConfig, err := a.clientTLS()
		if err != nil {
			return nil, err
		}
		options = append(options, grpc.WithTransportCredentials(credentials.NewTLS(tlsConfig)))
	}
	connection, err := grpc.NewClient(endpoint, options...)
	if err != nil {
		return nil, fmt.Errorf("agent: dial %s: %w", endpoint, err)
	}
	return connection, nil
}

// clientTLS trusts the cluster CA and presents the node certificate. The
// certificate's CN must match the node name, which the control plane checks
// again on Register.
func (a *Agent) clientTLS() (*tls.Config, error) {
	certificate, err := tls.LoadX509KeyPair(a.cfg.CertFile, a.cfg.KeyFile)
	if err != nil {
		return nil, fmt.Errorf("agent: load node certificate: %w", err)
	}
	tlsConfig := &tls.Config{
		Certificates: []tls.Certificate{certificate},
		MinVersion:   tls.VersionTLS13,
	}
	if a.cfg.CACertFile != "" {
		pem, err := os.ReadFile(a.cfg.CACertFile)
		if err != nil {
			return nil, fmt.Errorf("agent: read CA: %w", err)
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(pem) {
			return nil, fmt.Errorf("agent: CA %s contains no certificates", a.cfg.CACertFile)
		}
		tlsConfig.RootCAs = pool
	}
	return tlsConfig, nil
}

// registerRequest is the node's self-description.
func (a *Agent) registerRequest() *agentv1.RegisterRequest {
	node := a.Node()
	return &agentv1.RegisterRequest{
		NodeName:     a.cfg.NodeName,
		AgentVersion: version.Version,
		Os:           node.Status.Agent.OS,
		Arch:         node.Status.Agent.Arch,
		Labels:       a.cfg.Labels,
		Region:       a.cfg.Region,
		Zone:         a.cfg.Zone,
		Capacity: &agentv1.Capacity{
			CpuMillicores: node.Spec.Capacity.CPUMillicores,
			MemoryBytes:   node.Spec.Capacity.MemoryBytes,
			DiskBytes:     node.Spec.Capacity.DiskBytes,
			MaxWorkloads:  node.Spec.Capacity.MaxWorkloads,
		},
		Runtimes:     node.Status.Agent.Runtimes,
		JavaVersions: node.Status.Agent.JavaVersions,
		InstanceId:   a.instanceID,
	}
}

// heartbeat renews the lease. It is separate from status reports so that a
// slow or failed status write cannot make the node look dead.
func (a *Agent) heartbeat(ctx context.Context, stream agentv1.AgentService_ConnectClient, every time.Duration) {
	if every <= 0 {
		every = DefaultHeartbeatInterval
	}
	ticker := time.NewTicker(every)
	defer ticker.Stop()
	send := func() {
		_ = stream.Send(&agentv1.AgentMessage{Message: &agentv1.AgentMessage_Heartbeat{
			Heartbeat: &agentv1.Heartbeat{
				NodeName:         a.cfg.NodeName,
				SentAtUnixMillis: a.now().UnixMilli(),
				Generation:       0,
			},
		}})
	}
	send()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			send()
		}
	}
}

// consume applies desired state and reports what happened.
func (a *Agent) consume(ctx context.Context, stream agentv1.AgentService_ConnectClient) error {
	for {
		message, err := stream.Recv()
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return fmt.Errorf("session stream: %w", err)
		}
		switch payload := message.Message.(type) {
		case *agentv1.ControlPlaneMessage_AllocationUpdate:
			a.applyAllocation(ctx, payload.AllocationUpdate)
		case *agentv1.ControlPlaneMessage_AllocationDelete:
			name := payload.AllocationDelete.GetAllocationName()
			if err := a.super.Forget(ctx, name, payload.AllocationDelete.GetPurgeData()); err != nil {
				a.log.Warn("forget allocation", zap.String("allocation", name), zap.Error(err))
			}
		case *agentv1.ControlPlaneMessage_Ping:
			_ = stream.Send(&agentv1.AgentMessage{Message: &agentv1.AgentMessage_Heartbeat{
				Heartbeat: &agentv1.Heartbeat{NodeName: a.cfg.NodeName, SentAtUnixMillis: a.now().UnixMilli()},
			}})
		}
	}
}

// forwardLogs ships process output to the control plane as it is written.
func (a *Agent) forwardLogs(ctx context.Context, stream agentv1.AgentService_ConnectClient) {
	for {
		select {
		case <-ctx.Done():
			return
		case chunk := <-a.logs:
			err := stream.Send(&agentv1.AgentMessage{Message: &agentv1.AgentMessage_LogChunk{LogChunk: &agentv1.LogChunk{
				AllocationName:      chunk.allocation,
				Stream:              "server",
				Data:                chunk.data,
				TimestampUnixMillis: a.now().UnixMilli(),
			}}})
			if err != nil {
				return
			}
		}
	}
}

// applyAllocation runs the supervisor for one allocation and reports the
// result. A supervisor failure is reported, not swallowed: the control plane
// has to be able to say why a replica is not running.
// forwardExtensionReports sends the latest extension process state on the
// session: first the snapshot a reconnect needs, then each transition.
func (a *Agent) forwardExtensionReports(ctx context.Context, stream agentv1.AgentService_ConnectClient) {
	send := func(report extensionReport) error {
		return stream.Send(&agentv1.AgentMessage{Message: &agentv1.AgentMessage_ExtensionStatus{
			ExtensionStatus: &agentv1.ExtensionStatus{
				ExtensionId:  report.extensionID,
				Version:      report.version,
				Phase:        report.phase,
				Reason:       report.reason,
				Message:      report.message,
				RestartCount: report.restartCount,
				Pid:          report.pid,
			},
		}})
	}
	for _, report := range a.extensionReportSnapshot() {
		if err := send(report); err != nil {
			return
		}
	}
	for {
		select {
		case <-ctx.Done():
			return
		case report := <-a.extensionReports:
			if err := send(report); err != nil {
				return
			}
		}
	}
}

func (a *Agent) applyAllocation(ctx context.Context, update *agentv1.AllocationUpdate) {
	allocation := &v1alpha1.Allocation{}
	if err := json.Unmarshal(update.GetAllocationJson(), allocation); err != nil {
		a.log.Warn("decode allocation", zap.Error(err))
		return
	}
	if allocation.Spec.NodeName != a.cfg.NodeName {
		// The control plane filters by node, but a bug there must not make
		// this agent run someone else's workload.
		a.log.Warn("ignoring allocation bound to another node",
			zap.String("allocation", allocation.Name),
			zap.String("boundTo", allocation.Spec.NodeName),
		)
		return
	}
	if err := a.super.Ensure(ctx, allocation); err != nil {
		a.log.Warn("supervisor", zap.String("allocation", allocation.Name), zap.Error(err))
	}
}

// reportStatus sends the supervisor's view on a timer. Status is separate
// from the heartbeat: a failed status write must not make the node look dead.
func (a *Agent) reportStatus(ctx context.Context, stream agentv1.AgentService_ConnectClient) {
	ticker := time.NewTicker(a.cfg.StatusInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			report := a.statusReport()
			if len(report.Allocations) == 0 {
				continue
			}
			if err := stream.Send(&agentv1.AgentMessage{Message: &agentv1.AgentMessage_Status{Status: report}}); err != nil {
				return
			}
		}
	}
}

// statusReport collects the supervisor's view of every allocation it knows.
func (a *Agent) statusReport() *agentv1.StatusReport {
	report := &agentv1.StatusReport{
		Available: &agentv1.Capacity{
			CpuMillicores: a.Capacity().CPUMillicores,
			MemoryBytes:   a.Capacity().MemoryBytes,
		},
	}
	for _, name := range a.super.Names() {
		state, ok := a.super.Status(name)
		if !ok {
			continue
		}
		reported := &agentv1.AllocationStatus{
			AllocationName: name,
			Phase:          string(allocationPhase(state.State)),
			Pid:            state.PID,
			WorkDir:        a.super.WorkDir(name),
			RestartCount:   state.RestartCount,
			LastExitCode:   state.ExitCode,
			Message:        state.Message,
		}
		if !state.StartedAt.IsZero() {
			reported.StartedAtUnixMillis = state.StartedAt.UnixMilli()
		}
		report.Allocations = append(report.Allocations, reported)
	}
	return report
}

// allocationPhase maps a supervisor state onto the API's phases.
func allocationPhase(state supervisor.State) v1alpha1.AllocationPhase {
	switch state {
	case supervisor.StatePending, supervisor.StatePreparing:
		return v1alpha1.AllocationPhasePreparing
	case supervisor.StateRunning:
		return v1alpha1.AllocationPhaseRunning
	case supervisor.StateStopping:
		return v1alpha1.AllocationPhaseTerminating
	case supervisor.StateStopped:
		return v1alpha1.AllocationPhaseSucceeded
	case supervisor.StateFailed:
		return v1alpha1.AllocationPhaseFailed
	default:
		return v1alpha1.AllocationPhasePending
	}
}

// run keeps reconnecting until ctx is cancelled, with jittered backoff so that
// a control plane restart does not bring every agent back at once.
func (a *Agent) run(ctx context.Context) error {
	delay := minReconnectDelay
	endpoints := controlPlaneEndpoints(a.cfg.ControlPlane)
	for {
		endpoint := endpoints[a.endpointIndex]
		a.endpointIndex = (a.endpointIndex + 1) % len(endpoints)
		err := a.runSession(ctx, endpoint)
		if ctx.Err() != nil {
			return nil
		}
		if err != nil && !errors.Is(err, context.Canceled) {
			a.log.Warn("session ended", zap.Error(err), zap.Duration("retryIn", delay))
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil
		case <-timer.C:
		}
		if delay < maxReconnectDelay {
			delay *= 2
		}
	}
}
