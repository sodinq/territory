// Package session serves AgentService: one long-lived stream per node,
// carrying desired allocations down and heartbeats and status up.
package session

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"sort"
	"strings"
	"time"

	"go.uber.org/zap"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"

	"github.com/sodinq/territory/api/v1"
	agentv1 "github.com/sodinq/territory/gen/go/territory/agent/v1"
	"github.com/sodinq/territory/internal/audit"
	"github.com/sodinq/territory/internal/compat"
	"github.com/sodinq/territory/internal/events"
	"github.com/sodinq/territory/internal/resource"
	"github.com/sodinq/territory/internal/storage"
	"github.com/sodinq/territory/internal/version"
)

type Options struct {
	Resources *resource.Client
	Logger    *zap.Logger
	Now       func() time.Time
	// HeartbeatInterval is what the control plane asks the agent to use.
	HeartbeatInterval time.Duration
	// LeaseDuration is what it tolerates before the node is NotReady.
	LeaseDuration time.Duration
	// Events, when set, records registration and allocation phase changes.
	Events *events.Recorder
	// Audit, when set, records agent-driven allocation mutations.
	Audit *audit.Recorder
	// ControlPlaneVersion overrides the version used for the agent
	// compatibility window; defaults to this build's version.
	ControlPlaneVersion string
}

type Service struct {
	agentv1.UnimplementedAgentServiceServer

	opts Options
	log  *zap.Logger
	logs *LogStore
}

func New(opts Options) (*Service, error) {
	if opts.Resources == nil {
		return nil, errors.New("session: Resources is required")
	}
	if opts.HeartbeatInterval <= 0 {
		opts.HeartbeatInterval = 10 * time.Second
	}
	if opts.LeaseDuration <= 0 {
		opts.LeaseDuration = 40 * time.Second
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.ControlPlaneVersion == "" {
		opts.ControlPlaneVersion = version.Version
	}
	log := opts.Logger
	if log == nil {
		log = zap.NewNop()
	}
	return &Service{opts: opts, log: log, logs: newLogStore()}, nil
}

// Register creates or refreshes the Node behind the caller's certificate. The
// certificate is the identity: a request for another node's name is refused
// even though it arrives on a trusted connection.
func (s *Service) Register(ctx context.Context, request *agentv1.RegisterRequest) (*agentv1.RegisterResponse, error) {
	name, err := identityNodeName(ctx)
	if err != nil {
		return nil, err
	}
	if request.NodeName != name {
		return nil, status.Errorf(codes.PermissionDenied, "certificate is for node %q, request is for %q", name, request.NodeName)
	}
	if err := v1.ValidateName(name); err != nil {
		return nil, status.Errorf(codes.InvalidArgument, "node name: %v", err)
	}
	if err := compat.CheckAgent(s.opts.ControlPlaneVersion, request.AgentVersion); err != nil {
		return nil, status.Errorf(codes.FailedPrecondition, "%v", err)
	}

	s.renewLease(ctx, name, sessionHolder(name, request))
	node, err := s.registerNode(ctx, request, name)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "register node: %v", err)
	}
	if s.opts.Events != nil {
		s.opts.Events.Normal(ctx, "agent-session", node, "Registered",
			fmt.Sprintf("agent %s registered with runtimes %s", request.AgentVersion, strings.Join(request.Runtimes, ", ")))
	}
	s.log.Info("node registered",
		zap.String("node", node.Name),
		zap.String("version", request.AgentVersion),
		zap.Strings("runtimes", request.Runtimes),
		zap.Int64("cpuMillicores", request.GetCapacity().GetCpuMillicores()),
	)
	return &agentv1.RegisterResponse{
		NodeUid:                 node.ObjectMeta.UID,
		LeaseDurationSeconds:    int32(s.opts.LeaseDuration.Seconds()),
		HeartbeatIntervalMillis: int32(s.opts.HeartbeatInterval.Milliseconds()),
		AcceptedRuntimes:        request.Runtimes,
	}, nil
}

func (s *Service) registerNode(ctx context.Context, request *agentv1.RegisterRequest, name string) (*v1.Node, error) {
	existing, err := s.opts.Resources.Get(ctx, v1.KindNode, name)
	if err != nil && !errors.Is(err, storage.ErrNotFound) {
		return nil, err
	}
	if errors.Is(err, storage.ErrNotFound) {
		node := &v1.Node{}
		node.ObjectMeta.Name = name
		applyRegistration(node, request)
		created, err := s.opts.Resources.Create(ctx, node)
		if err != nil {
			return nil, err
		}
		return s.writeAgentStatus(ctx, node, request, created.StatusRevision)
	}

	node := existing.Object.(*v1.Node)
	applyRegistration(node, request)
	updated, err := s.opts.Resources.Update(ctx, node, existing.Revision)
	if err != nil && !errors.Is(err, storage.ErrNotFound) {
		return nil, err
	}
	if errors.Is(err, storage.ErrNotFound) {
		// The node was deleted between read and write; recreate it.
		node = &v1.Node{}
		node.ObjectMeta.Name = name
		applyRegistration(node, request)
		created, err := s.opts.Resources.Create(ctx, node)
		if err != nil {
			return nil, err
		}
		return s.writeAgentStatus(ctx, node, request, created.StatusRevision)
	}
	return s.writeAgentStatus(ctx, updated.Object.(*v1.Node), request, updated.StatusRevision)
}

// writeAgentStatus stores what the agent reports about itself. Spec carries the
// operator's intent (labels, cordon); status carries the machine.
func (s *Service) writeAgentStatus(ctx context.Context, node *v1.Node, request *agentv1.RegisterRequest, statusRevision int64) (*v1.Node, error) {
	applyAgentStatus(node, request)
	updated, err := s.opts.Resources.UpdateStatus(ctx, node, statusRevision)
	if errors.Is(err, storage.ErrAlreadyExists) || errors.Is(err, storage.ErrConflict) {
		// The node controller wrote status between our read and write (a fresh
		// node has status revision 0, so the first write was a create). Re-read
		// and merge this agent's half instead of losing either side.
		snapshot, getErr := s.opts.Resources.Get(ctx, v1.KindNode, node.ObjectMeta.Name)
		if getErr != nil {
			return nil, err
		}
		current := snapshot.Object.(*v1.Node)
		applyAgentStatus(current, request)
		updated, err = s.opts.Resources.UpdateStatus(ctx, current, snapshot.StatusRevision)
	}
	if errors.Is(err, storage.ErrNotFound) {
		return node, nil
	}
	if err != nil {
		return nil, err
	}
	return updated.Object.(*v1.Node), nil
}

// applyRegistration merges what an agent reports about its machine. Spec is
// written by the join flow and the operator; the agent fills in what it knows
// about itself.
func applyRegistration(node *v1.Node, request *agentv1.RegisterRequest) {
	// Merge, never replace: the join flow stamped labels the scheduler reads,
	// and the agent only adds to them.
	if len(request.Labels) > 0 {
		labels := node.ObjectMeta.Labels
		if labels == nil {
			labels = map[string]string{}
		}
		maps.Copy(labels, request.Labels)
		node.ObjectMeta.Labels = labels
	}
	node.Spec.Region = request.Region
	node.Spec.Zone = request.Zone
	node.Spec.LeaseDurationSeconds = 40
	node.Spec.Capacity = v1.NodeCapacity{
		CPUMillicores: request.GetCapacity().GetCpuMillicores(),
		MemoryBytes:   request.GetCapacity().GetMemoryBytes(),
		DiskBytes:     request.GetCapacity().GetDiskBytes(),
		MaxWorkloads:  request.GetCapacity().GetMaxWorkloads(),
	}
}

// applyAgentStatus records what the agent reports about its machine. Liveness
// is the lease's job and belongs to the node controller, which is the only
// writer of Node.status; touching it here would race that controller.
func applyAgentStatus(node *v1.Node, request *agentv1.RegisterRequest) {
	node.Status.Agent = v1.AgentInfo{
		Version:      request.AgentVersion,
		OS:           request.Os,
		Arch:         request.Arch,
		JavaVersions: request.JavaVersions,
		Runtimes:     request.Runtimes,
	}
	node.Status.Allocatable = node.Spec.Capacity
	node.Status.ObservedGeneration = node.ObjectMeta.Generation
}

// Connect runs one node's session until the stream ends.
func (s *Service) Connect(stream agentv1.AgentService_ConnectServer) error {
	nodeName, err := identityNodeName(stream.Context())
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(stream.Context())
	defer cancel()
	s.log.Info("agent session open", zap.String("node", nodeName))
	defer s.log.Info("agent session closed", zap.String("node", nodeName))

	// A single writer owns the stream: concurrent Send calls are not allowed.
	out := make(chan *agentv1.ControlPlaneMessage, 64)
	sendErr := make(chan error, 1)
	go func() {
		for message := range out {
			if err := stream.Send(message); err != nil {
				sendErr <- err
				return
			}
		}
		sendErr <- nil
	}()
	enqueue := func(message *agentv1.ControlPlaneMessage) {
		select {
		case out <- message:
		case <-ctx.Done():
		}
	}

	// Subscribe before listing: an allocation created between a list and a
	// later watch would be missed until the next event. Duplicates are fine,
	// because the agent applies desired state idempotently.
	events, stopWatch, err := s.opts.Resources.Watch(ctx, v1.KindAllocation, resource.WatchOptions{Section: storage.SectionObject})
	if err != nil {
		return status.Errorf(codes.Internal, "watch allocations: %v", err)
	}
	defer stopWatch()
	if err := s.syncDesiredState(ctx, nodeName, enqueue); err != nil {
		return status.Errorf(codes.Internal, "initial sync: %v", err)
	}
	go s.pumpDesiredState(ctx, nodeName, events, enqueue)
	s.renewLease(ctx, nodeName, nodeName)

	errCh := make(chan error, 1)
	go func() { errCh <- s.receive(stream, nodeName) }()

	select {
	case err := <-errCh:
		close(out)
		return err
	case err := <-sendErr:
		cancel()
		return err
	case <-ctx.Done():
		close(out)
		return nil
	}
}

// receive handles everything the agent sends.
func (s *Service) receive(stream agentv1.AgentService_ConnectServer, nodeName string) error {
	for {
		message, err := stream.Recv()
		if err != nil {
			return err
		}
		switch payload := message.Message.(type) {
		case *agentv1.AgentMessage_Heartbeat:
			s.renewLease(stream.Context(), nodeName, nodeName)
		case *agentv1.AgentMessage_Status:
			s.applyStatus(stream.Context(), nodeName, payload.Status)
		case *agentv1.AgentMessage_AllocationEvent:
			s.log.Warn("agent refused an allocation",
				zap.String("node", nodeName),
				zap.String("allocation", payload.AllocationEvent.GetAllocationName()),
				zap.String("reason", payload.AllocationEvent.GetReason()),
			)
		case *agentv1.AgentMessage_LogChunk:
			s.logs.Append(payload.LogChunk.GetAllocationName(), payload.LogChunk.GetData())
		case *agentv1.AgentMessage_ExtensionStatus:
			s.applyExtensionStatus(stream.Context(), nodeName, payload.ExtensionStatus)
		}
	}
}

// applyExtensionStatus merges one node's view of a runtime extension into the
// Extension object: the node joins or leaves status.installedNodes, and the
// phase reflects the nodes that report it running. A report about a version
// the control plane has since upgraded past is ignored.
func (s *Service) applyExtensionStatus(ctx context.Context, nodeName string, report *agentv1.ExtensionStatus) {
	if report.GetExtensionId() == "" {
		return
	}
	snapshot, err := s.opts.Resources.Get(ctx, v1.KindExtension, report.GetExtensionId())
	if err != nil {
		return
	}
	object, ok := snapshot.Object.(*v1.Extension)
	if !ok || object.Spec.Platform != v1.PlatformAgent {
		return
	}
	if report.GetVersion() != "" && report.GetVersion() != object.Spec.Version {
		return
	}
	phase := v1.ExtensionPhase(report.GetPhase())
	nodes := slices.Clone(object.Status.InstalledNodes)
	loaded := phase == v1.ExtensionPhaseRunning || phase == v1.ExtensionPhaseInstalled
	if loaded {
		if !slices.Contains(nodes, nodeName) {
			nodes = append(nodes, nodeName)
		}
		slices.Sort(nodes)
	} else {
		nodes = slices.DeleteFunc(nodes, func(name string) bool { return name == nodeName })
	}
	message := nodeName
	if text := report.GetMessage(); text != "" {
		message = nodeName + ": " + text
	}
	generation := object.ObjectMeta.Generation
	current := v1.ExtensionPhaseRunning
	readyStatus := v1.ConditionTrue
	readyReason := report.GetReason()
	switch {
	case len(nodes) > 0:
		current = v1.ExtensionPhaseRunning
	case report.GetReason() == "Stopped":
		current = v1.ExtensionPhaseInstalled
		readyReason = "Stopped"
	case phase == "":
		current = v1.ExtensionPhaseInstalled
	default:
		current = phase
		readyStatus = v1.ConditionFalse
	}
	updated := v1.ExtensionStatus{
		Phase:              current,
		ObservedGeneration: generation,
		InstalledNodes:     nodes,
		Message:            message,
		Conditions: []v1.Condition{{
			Type:               v1.ConditionReady,
			Status:             readyStatus,
			Reason:             readyReason,
			Message:            message,
			ObservedGeneration: generation,
		}},
	}
	if reflect.DeepEqual(updated, object.Status) {
		return
	}
	object.Status = updated
	if _, err := s.opts.Resources.UpdateStatus(ctx, object, resource.AnyStatusRevision); err != nil && !errors.Is(err, storage.ErrNotFound) {
		s.log.Warn("write extension status", zap.String("extension", object.ObjectMeta.Name), zap.Error(err))
	}
}

// applyStatus writes the agent's view of its allocations. Only allocations
// bound to this node are accepted, so a buggy or hostile agent cannot touch
// another node's replicas.
func (s *Service) applyStatus(ctx context.Context, nodeName string, report *agentv1.StatusReport) {
	for _, reported := range report.GetAllocations() {
		snapshot, err := s.opts.Resources.Get(ctx, v1.KindAllocation, reported.GetAllocationName())
		if err != nil {
			continue
		}
		allocation := snapshot.Object.(*v1.Allocation)
		if allocation.Spec.NodeName != nodeName {
			s.log.Warn("agent reported an allocation from another node",
				zap.String("node", nodeName),
				zap.String("allocation", reported.GetAllocationName()),
				zap.String("boundTo", allocation.Spec.NodeName),
			)
			continue
		}
		previous := allocation.Status.Phase
		allocation.Status = allocationStatus(reported)
		if s.opts.Events != nil && allocation.Status.Phase != "" && allocation.Status.Phase != previous {
			if allocation.Status.Phase == v1.AllocationPhaseFailed {
				s.opts.Events.Warning(ctx, "agent-session", allocation, "Failed", allocation.Status.AgentMessage)
			} else {
				s.opts.Events.Normal(ctx, "agent-session", allocation, string(allocation.Status.Phase), allocation.Status.AgentMessage)
			}
		}
		_, err = s.opts.Resources.UpdateStatus(ctx, allocation, snapshot.StatusRevision)
		if err != nil && !errors.Is(err, storage.ErrNotFound) {
			s.log.Warn("write allocation status", zap.String("allocation", allocation.Name), zap.Error(err))
			if s.opts.Audit != nil {
				s.opts.Audit.Record(audit.NewRecord(s.opts.Now(), "system:node:"+nodeName, "update-status", v1.KindAllocation,
					allocation.Name, 500, nodeName, "", "agent status write failed: "+err.Error()))
			}
			continue
		}
		if err == nil && s.opts.Audit != nil {
			s.opts.Audit.Record(audit.NewRecord(s.opts.Now(), "system:node:"+nodeName, "update-status", v1.KindAllocation,
				allocation.Name, 200, nodeName, "", "phase "+string(allocation.Status.Phase)))
		}
	}
}

func allocationStatus(reported *agentv1.AllocationStatus) v1.AllocationStatus {
	out := v1.AllocationStatus{
		Phase:              v1.AllocationPhase(reported.GetPhase()),
		ObservedGeneration: reported.GetObservedGeneration(),
		PID:                reported.GetPid(),
		WorkDir:            reported.GetWorkDir(),
		RestartCount:       reported.GetRestartCount(),
		LastExitCode:       reported.GetLastExitCode(),
		LastExitReason:     reported.GetLastExitReason(),
		AgentMessage:       reported.GetMessage(),
	}
	if reported.GetStartedAtUnixMillis() != 0 {
		out.StartedAt = v1.NewTimestamp(time.UnixMilli(reported.GetStartedAtUnixMillis()))
	}
	if phase := out.Phase; phase != "" && phase != v1.AllocationPhaseRunning {
		out.Conditions = v1.SetCondition(nil, v1.Condition{
			Type:    v1.ConditionReady,
			Status:  v1.ConditionFalse,
			Reason:  string(phase),
			Message: out.AgentMessage,
		})
	}
	return out
}

// syncDesiredState sends every allocation currently bound to the node.
func (s *Service) syncDesiredState(ctx context.Context, nodeName string, enqueue func(*agentv1.ControlPlaneMessage)) error {
	snapshots, err := s.opts.Resources.List(ctx, v1.KindAllocation, resource.ListOptions{})
	if err != nil {
		return err
	}
	sort.Slice(snapshots, func(i, j int) bool { return snapshots[i].Name() < snapshots[j].Name() })
	for _, snapshot := range snapshots {
		allocation := snapshot.Object.(*v1.Allocation)
		if allocation.Spec.NodeName != nodeName {
			continue
		}
		message, err := allocationUpdate(allocation)
		if err != nil {
			return err
		}
		enqueue(message)
	}
	return nil
}

// pumpDesiredState pushes later changes: new allocations, stops, deletions.
func (s *Service) pumpDesiredState(ctx context.Context, nodeName string, events <-chan resource.Event, enqueue func(*agentv1.ControlPlaneMessage)) {
	for {
		select {
		case <-ctx.Done():
			return
		case event, ok := <-events:
			if !ok {
				return
			}
			if event.Type == resource.EventDeleted {
				var deleted *v1.Allocation
				if event.Prev != nil {
					deleted, _ = event.Prev.(*v1.Allocation)
				}
				if deleted == nil && event.Snapshot != nil {
					deleted, _ = event.Snapshot.Object.(*v1.Allocation)
				}
				if deleted == nil || deleted.Spec.NodeName != nodeName {
					continue
				}
				enqueue(&agentv1.ControlPlaneMessage{Message: &agentv1.ControlPlaneMessage_AllocationDelete{
					AllocationDelete: &agentv1.AllocationDelete{AllocationName: deleted.Name},
				}})
				continue
			}
			allocation, isAllocation := event.Snapshot.Object.(*v1.Allocation)
			if !isAllocation || allocation.Spec.NodeName != nodeName {
				continue
			}
			message, err := allocationUpdate(allocation)
			if err != nil {
				continue
			}
			enqueue(message)
		}
	}
}

func allocationUpdate(allocation *v1.Allocation) (*agentv1.ControlPlaneMessage, error) {
	document, err := json.Marshal(allocation)
	if err != nil {
		return nil, err
	}
	return &agentv1.ControlPlaneMessage{Message: &agentv1.ControlPlaneMessage_AllocationUpdate{
		AllocationUpdate: &agentv1.AllocationUpdate{
			AllocationJson: document,
			Generation:     allocation.ObjectMeta.Generation,
		},
	}}, nil
}

// Logs is the recent output of every allocation, for `trctl logs`.
func (s *Service) Logs() *LogStore { return s.logs }

// renewLease writes the node's heartbeat. It touches one small document, so
// a renewal never contends with the controller writing Node.status.
func (s *Service) renewLease(ctx context.Context, nodeName, holder string) {
	lease := &v1.Lease{
		HolderIdentity:  holder,
		RenewTime:       v1.NewTimestamp(s.opts.Now()),
		DurationSeconds: int32(s.opts.LeaseDuration.Seconds()),
	}
	if _, err := s.opts.Resources.PutLease(ctx, nodeName, lease); err != nil {
		s.log.Warn("renew node lease", zap.String("node", nodeName), zap.Error(err))
	}
}

// sessionHolder names the connection that owns a lease, so a stale session
// from a previous connection is recognisable in the lease document.
func sessionHolder(nodeName string, request *agentv1.RegisterRequest) string {
	if id := request.GetInstanceId(); id != "" {
		return nodeName + "/" + id
	}
	return nodeName
}

// identityNodeName is the node this connection is authenticated as.
func identityNodeName(ctx context.Context) (string, error) {
	peerInfo, ok := peer.FromContext(ctx)
	if ok && peerInfo.AuthInfo != nil {
		if tlsInfo, isTLS := peerInfo.AuthInfo.(credentials.TLSInfo); isTLS {
			for _, cert := range tlsInfo.State.PeerCertificates {
				if name, found := strings.CutPrefix(cert.Subject.CommonName, "system:node:"); found {
					return name, nil
				}
			}
		}
	}
	return "", status.Error(codes.Unauthenticated, "agent connections must present a system:node:<name> certificate")
}
