package host

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"go.uber.org/zap"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/sodinq/territory/api/v1"
	controllerv1 "github.com/sodinq/territory/gen/go/territory/controller/v1"
	"github.com/sodinq/territory/internal/extension"
	"github.com/sodinq/territory/internal/registry"
	"github.com/sodinq/territory/internal/resource"
	"github.com/sodinq/territory/internal/storage"
)

// hostReadService serves ControllerHostService: controller extensions read,
// list and watch objects inside the kinds their manifest declares, gated by
// resources.read / resources.watch.
type hostReadService struct {
	controllerv1.UnimplementedControllerHostServiceServer
	resources    *resource.Client
	manifest     *extension.Manifest
	logger       *zap.Logger
	allowedKinds map[string]bool
}

func newHostReadService(resources *resource.Client, manifest *extension.Manifest, logger *zap.Logger) *hostReadService {
	if logger == nil {
		logger = zap.NewNop()
	}
	allowed := map[string]bool{}
	for _, block := range manifest.Resources {
		if kind, err := resolveResourceBlock(resources.Registry(), block); err == nil {
			allowed[kind.Kind] = true
		}
	}
	for _, write := range manifest.Writes {
		allowed[write] = true
	}
	return &hostReadService{
		resources:    resources,
		manifest:     manifest,
		logger:       logger,
		allowedKinds: allowed,
	}
}

// resolveResourceBlock is shared by the read service and the reconcile loop
// so both resolve a manifest's resource blocks identically.
func resolveResourceBlock(reg *registry.Registry, block extension.ResourceBlock) (registry.Kind, error) {
	kind, err := reg.ByResource(block.Group, block.Version, block.Plural)
	if err == nil {
		return kind, nil
	}
	if block.Group == "" {
		return reg.Resolve(block.Kind)
	}
	return registry.Kind{}, err
}

func (s *hostReadService) authorize(capability, kindName string) (registry.Kind, error) {
	if !extension.Grants(s.manifest.Requires, capability) {
		s.logger.Warn("controller read refused: missing grant",
			zap.String("extension", s.manifest.ID),
			zap.String("capability", capability),
			zap.String("kind", kindName),
		)
		return registry.Kind{}, status.Errorf(codes.PermissionDenied,
			"extension %q does not hold capability %q; add it to requires in extension.hcl", s.manifest.ID, capability)
	}
	if strings.TrimSpace(kindName) == "" {
		return registry.Kind{}, status.Error(codes.InvalidArgument, "kind is required")
	}
	kind, err := s.resources.Registry().Resolve(kindName)
	if err != nil {
		return registry.Kind{}, status.Errorf(codes.InvalidArgument, "unknown kind %q", kindName)
	}
	if !s.allowedKinds[kind.Kind] {
		s.logger.Warn("controller read refused: undeclared kind",
			zap.String("extension", s.manifest.ID),
			zap.String("kind", kind.Kind),
		)
		return registry.Kind{}, status.Errorf(codes.PermissionDenied,
			"kind %s is not declared by the extension's manifest", kind.Kind)
	}
	return kind, nil
}

func (s *hostReadService) Read(ctx context.Context, request *controllerv1.ReadRequest) (*controllerv1.ReadResponse, error) {
	kind, err := s.authorize(extension.CapResourcesRead, request.GetKind())
	if err != nil {
		return nil, err
	}
	if err := v1.ValidateName(request.GetName()); err != nil {
		return nil, status.Errorf(codes.InvalidArgument, "name: %v", err)
	}
	snapshot, err := s.resources.Get(ctx, kind.Plural, request.GetName())
	if errors.Is(err, storage.ErrNotFound) {
		return nil, status.Errorf(codes.NotFound, "%s %q not found", kind.Kind, request.GetName())
	}
	if err != nil {
		return nil, status.Errorf(codes.Internal, "read %s %q: %v", kind.Kind, request.GetName(), err)
	}
	encoded, err := json.Marshal(snapshot.Object)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "encode %s %q: %v", kind.Kind, request.GetName(), err)
	}
	return &controllerv1.ReadResponse{ObjectJson: encoded, Revision: snapshot.Revision}, nil
}

func (s *hostReadService) List(ctx context.Context, request *controllerv1.ListRequest) (*controllerv1.ListResponse, error) {
	kind, err := s.authorize(extension.CapResourcesRead, request.GetKind())
	if err != nil {
		return nil, err
	}
	selector, err := parseHostLabelSelector(request.GetLabelSelector())
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	snapshots, err := s.resources.List(ctx, kind.Plural, resource.ListOptions{LabelSelector: selector})
	if err != nil {
		return nil, status.Errorf(codes.Internal, "list %s: %v", kind.Kind, err)
	}
	response := &controllerv1.ListResponse{ObjectsJson: make([][]byte, 0, len(snapshots))}
	for _, snapshot := range snapshots {
		encoded, err := json.Marshal(snapshot.Object)
		if err != nil {
			return nil, status.Errorf(codes.Internal, "encode %s: %v", kind.Kind, err)
		}
		response.ObjectsJson = append(response.ObjectsJson, encoded)
	}
	return response, nil
}

func (s *hostReadService) Watch(request *controllerv1.WatchRequest, stream controllerv1.ControllerHostService_WatchServer) error {
	ctx := stream.Context()
	kind, err := s.authorize(extension.CapResourcesWatch, request.GetKind())
	if err != nil {
		return err
	}
	selector, err := parseHostLabelSelector(request.GetLabelSelector())
	if err != nil {
		return status.Error(codes.InvalidArgument, err.Error())
	}
	if request.GetAfterRevision() < 0 {
		return status.Error(codes.InvalidArgument, "after_revision must be non-negative")
	}
	events, stop, err := s.resources.Watch(ctx, kind.Plural, resource.WatchOptions{AfterRevision: request.GetAfterRevision()})
	if err != nil {
		return status.Errorf(codes.Internal, "watch %s: %v", kind.Kind, err)
	}
	defer stop()
	for {
		select {
		case <-ctx.Done():
			return status.FromContextError(ctx.Err()).Err()
		case event, ok := <-events:
			if !ok {
				return nil
			}
			if event.Snapshot == nil || event.Snapshot.Object == nil {
				continue
			}
			if !selector.Matches(event.Snapshot.Object.GetObjectMeta().GetLabels()) {
				continue
			}
			encoded, err := json.Marshal(event.Snapshot.Object)
			if err != nil {
				return status.Errorf(codes.Internal, "encode %s: %v", kind.Kind, err)
			}
			if err := stream.Send(&controllerv1.WatchEvent{
				Type:       string(event.Type),
				ObjectJson: encoded,
				Revision:   event.Snapshot.Revision,
			}); err != nil {
				return err
			}
		}
	}
}

func parseHostLabelSelector(raw string) (*v1.LabelSelector, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, nil
	}
	selector := &v1.LabelSelector{MatchLabels: map[string]string{}}
	for pair := range strings.SplitSeq(trimmed, ",") {
		pair = strings.TrimSpace(pair)
		if pair == "" {
			continue
		}
		key, value, found := strings.Cut(pair, "=")
		if !found || strings.TrimSpace(key) == "" {
			return nil, fmt.Errorf("label selector %q: want key=value pairs separated by commas", raw)
		}
		selector.MatchLabels[strings.TrimSpace(key)] = strings.TrimSpace(value)
	}
	return selector, nil
}
