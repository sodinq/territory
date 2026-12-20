package session

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/sodinq/territory/api/v1"
	agentv1 "github.com/sodinq/territory/gen/go/territory/agent/v1"
	"github.com/sodinq/territory/internal/audit"
	"github.com/sodinq/territory/internal/compat"
	"github.com/sodinq/territory/internal/events"
	"github.com/sodinq/territory/internal/resource"
	"github.com/sodinq/territory/internal/storage"
	"github.com/sodinq/territory/internal/version"
	"github.com/sodinq/territory/internal/worlds"
	"go.uber.org/zap"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"
)

type Options struct {
	Resources         *resource.Client
	Logger            *zap.Logger
	Now               func() time.Time
	HeartbeatInterval time.Duration
	// LeaseDuration is what it tolerates before the node is NotReady.
	LeaseDuration time.Duration
	Events        *events.Recorder
	Audit         *audit.Recorder
	// ControlPlaneVersion overrides the version used for the agent compatibility window; defaults to this build's version.
	ControlPlaneVersion string
	Worlds              *worlds.Store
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
	if address := request.GetAddress(); address != "" {
		if err := v1.ValidateHostAddress(address); err != nil {
			return nil, status.Errorf(codes.InvalidArgument, "address: %v", err)
		}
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
		applyRegistration(node, request, int32(s.opts.LeaseDuration.Seconds()))
		created, err := s.opts.Resources.Create(ctx, node)
		if err != nil {
			return nil, err
		}
		return s.writeAgentStatus(ctx, node, request, created.StatusRevision)
	}
	node := existing.Object.(*v1.Node)
	applyRegistration(node, request, int32(s.opts.LeaseDuration.Seconds()))
	updated, err := s.opts.Resources.Update(ctx, node, existing.Revision)
	if err != nil && !errors.Is(err, storage.ErrNotFound) {
		return nil, err
	}
	if errors.Is(err, storage.ErrNotFound) {
		node = &v1.Node{}
		node.ObjectMeta.Name = name
		applyRegistration(node, request, int32(s.opts.LeaseDuration.Seconds()))
		created, err := s.opts.Resources.Create(ctx, node)
		if err != nil {
			return nil, err
		}
		return s.writeAgentStatus(ctx, node, request, created.StatusRevision)
	}
	return s.writeAgentStatus(ctx, updated.Object.(*v1.Node), request, updated.StatusRevision)
}

func (s *Service) writeAgentStatus(ctx context.Context, node *v1.Node, request *agentv1.RegisterRequest, statusRevision int64) (*v1.Node, error) {
	applyAgentStatus(node, request)
	updated, err := s.opts.Resources.UpdateStatus(ctx, node, statusRevision)
	if errors.Is(err, storage.ErrAlreadyExists) || errors.Is(err, storage.ErrConflict) {
		// Re-read and merge this agent's half instead of losing either side.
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

func applyRegistration(node *v1.Node, request *agentv1.RegisterRequest, leaseSeconds ...int32) {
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
	if request.GetAddress() != "" {
		node.Spec.Address = request.GetAddress()
	}
	node.Spec.LeaseDurationSeconds = 40
	if len(leaseSeconds) > 0 && leaseSeconds[0] > 0 {
		node.Spec.LeaseDurationSeconds = leaseSeconds[0]
	}
	node.Spec.Capacity = v1.NodeCapacity{
		CPUMillicores: request.GetCapacity().GetCpuMillicores(),
		MemoryBytes:   request.GetCapacity().GetMemoryBytes(),
		DiskBytes:     request.GetCapacity().GetDiskBytes(),
		MaxWorkloads:  request.GetCapacity().GetMaxWorkloads(),
	}
}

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
	// Duplicates are fine, because the agent applies desired state idempotently.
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

func (s *Service) applyStatus(ctx context.Context, nodeName string, report *agentv1.StatusReport) {
	nodeAddress := ""
	if nodeSnapshot, err := s.opts.Resources.Get(ctx, v1.KindNode, nodeName); err == nil {
		if node, ok := nodeSnapshot.Object.(*v1.Node); ok {
			nodeAddress = node.Spec.Address
		}
	}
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
		previousRestored := allocation.Status.RestoredSnapshot
		allocation.Status = allocationStatus(reported)
		if nodeAddress != "" {
			allocation.Status.Endpoint = net.JoinHostPort(nodeAddress, strconv.Itoa(int(allocation.Spec.EffectivePort())))
		}
		if s.opts.Events != nil && allocation.Status.Phase != "" && allocation.Status.Phase != previous {
			if allocation.Status.Phase == v1.AllocationPhaseFailed {
				s.opts.Events.Warning(ctx, "agent-session", allocation, "Failed", allocation.Status.AgentMessage)
			} else {
				s.opts.Events.Normal(ctx, "agent-session", allocation, string(allocation.Status.Phase), allocation.Status.AgentMessage)
			}
		}
		if s.opts.Events != nil && allocation.Status.Phase == v1.AllocationPhaseRunning &&
			allocation.Status.RestoredSnapshot != "" && allocation.Status.RestoredSnapshot != previousRestored {
			message := "restored snapshot " + allocation.Status.RestoredSnapshot
			if allocation.Status.RestoredSnapshotSource != "" {
				message += " from node " + allocation.Status.RestoredSnapshotSource
			}
			s.opts.Events.Normal(ctx, "agent-session", allocation, "RestoredSnapshot", message)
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
		Phase:                  v1.AllocationPhase(reported.GetPhase()),
		ObservedGeneration:     reported.GetObservedGeneration(),
		PID:                    reported.GetPid(),
		WorkDir:                reported.GetWorkDir(),
		RestartCount:           reported.GetRestartCount(),
		LastExitCode:           reported.GetLastExitCode(),
		LastExitReason:         reported.GetLastExitReason(),
		AgentMessage:           reported.GetMessage(),
		RestoredSnapshot:       reported.GetRestoredSnapshot(),
		RestoredSnapshotSource: reported.GetRestoredSnapshotSource(),
		FreshWorld:             reported.GetFreshWorld(),
	}
	if reported.GetStartedAtUnixMillis() != 0 {
		out.StartedAt = v1.NewTimestamp(time.UnixMilli(reported.GetStartedAtUnixMillis()))
	}
	ready := out.Phase == v1.AllocationPhaseRunning
	if reported.Ready != nil {
		ready = reported.GetReady() && out.Phase == v1.AllocationPhaseRunning
	}
	condition := v1.Condition{
		Type:    v1.ConditionReady,
		Status:  v1.ConditionFalse,
		Reason:  string(out.Phase),
		Message: out.AgentMessage,
	}
	if out.Phase == v1.AllocationPhaseRunning {
		if ready {
			condition.Status = v1.ConditionTrue
			condition.Reason = "Ready"
		} else {
			condition.Reason = "NotReady"
			if condition.Message == "" {
				condition.Message = "waiting for the server to accept connections"
			}
		}
	}
	out.Conditions = v1.SetCondition(nil, condition)
	return out
}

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

func (s *Service) Logs() *LogStore { return s.logs }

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

func sessionHolder(nodeName string, request *agentv1.RegisterRequest) string {
	if id := request.GetInstanceId(); id != "" {
		return nodeName + "/" + id
	}
	return nodeName
}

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
