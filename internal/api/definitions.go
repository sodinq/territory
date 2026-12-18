package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"time"

	"go.uber.org/zap"

	"github.com/sodinq/territory/api/v1alpha1"
	"github.com/sodinq/territory/internal/registry"
	"github.com/sodinq/territory/internal/resource"
	"github.com/sodinq/territory/internal/storage"
)

// WatchDefinitions keeps the shared registry in step with ResourceDefinition
// objects for as long as ctx lives. Every control plane runs it: a definition
// written through one replica must be served by all of them. It lists, syncs,
// then follows the watch and re-lists whenever the watch closes.
func WatchDefinitions(ctx context.Context, resources *resource.Client, logger *zap.Logger) error {
	if resources == nil {
		return errors.New("api: WatchDefinitions needs a resource client")
	}
	if logger == nil {
		logger = zap.NewNop()
	}
	var after int64
	for {
		if ctx.Err() != nil {
			return nil
		}
		snapshots, err := resources.List(ctx, v1alpha1.KindResourceDefinition, resource.ListOptions{})
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			logger.Warn("list resource definitions", zap.Error(err))
			if !sleepContext(ctx, time.Second) {
				return nil
			}
			continue
		}
		for _, snapshot := range snapshots {
			if snapshot.Revision > after {
				after = snapshot.Revision
			}
		}
		if err := syncDefinitions(ctx, resources); err != nil && ctx.Err() == nil {
			logger.Warn("sync resource definitions", zap.Error(err))
		}

		events, stop, err := resources.Watch(ctx, v1alpha1.KindResourceDefinition, resource.WatchOptions{AfterRevision: after})
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			logger.Warn("watch resource definitions", zap.Error(err))
			if !sleepContext(ctx, time.Second) {
				return nil
			}
			continue
		}
	watchLoop:
		for {
			select {
			case <-ctx.Done():
				stop()
				return nil
			case event, ok := <-events:
				if !ok {
					stop()
					break watchLoop
				}
				if event.Snapshot != nil && event.Snapshot.Revision > after {
					after = event.Snapshot.Revision
				}
				if err := syncDefinitions(ctx, resources); err != nil && ctx.Err() == nil {
					logger.Warn("sync resource definitions", zap.Error(err))
				}
			}
		}
		if !sleepContext(ctx, 100*time.Millisecond) {
			return nil
		}
	}
}

func sleepContext(ctx context.Context, delay time.Duration) bool {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

// syncDefinitions makes the served kinds and the definition statuses match
// the ResourceDefinition objects in storage: startup, definition writes and
// the WatchDefinitions loop all come here.
func syncDefinitions(ctx context.Context, resources *resource.Client) error {
	kinds := resources.Registry()
	definitions, err := resources.List(ctx, v1alpha1.KindResourceDefinition, resource.ListOptions{})
	if err != nil {
		return err
	}
	live := map[string]bool{}
	for _, snap := range definitions {
		definition, ok := snap.Object.(*v1alpha1.ResourceDefinition)
		if !ok {
			continue
		}
		live[definition.Name] = true
		if definition.DeletionTimestamp != nil {
			// Still terminating: keep the kind served so its instances stay
			// reachable and can be deleted. The controller owns the
			// Terminating status and releases the kind when the object goes.
			if err := kinds.AddDefinition(definition); err != nil {
				kinds.RemoveDefinition(definition.Name)
			}
			continue
		}
		status := establishDefinition(ctx, resources, definition)
		if reflect.DeepEqual(status, definition.Status) {
			continue
		}
		definition.Status = status
		if _, err := resources.UpdateStatus(ctx, definition, resource.AnyStatusRevision); err != nil {
			return fmt.Errorf("resourcedefinition %q: record status: %w", definition.Name, err)
		}
	}
	for _, name := range kinds.Definitions() {
		if !live[name] {
			kinds.RemoveDefinition(name)
		}
	}
	return nil
}

func establishDefinition(ctx context.Context, resources *resource.Client, definition *v1alpha1.ResourceDefinition) v1alpha1.ResourceDefinitionStatus {
	status := v1alpha1.ResourceDefinitionStatus{
		ObservedGeneration: definition.Generation,
	}
	condition := v1alpha1.Condition{Type: "Established", ObservedGeneration: definition.Generation}
	if err := resources.Registry().AddDefinition(definition); err != nil {
		status.Phase = v1alpha1.DefinitionPhaseInvalid
		condition.Status = v1alpha1.ConditionFalse
		condition.Reason = "Invalid"
		condition.Message = err.Error()
		status.Conditions = []v1alpha1.Condition{condition}
		return status
	}
	status.Phase = v1alpha1.DefinitionPhaseEstablished
	condition.Status = v1alpha1.ConditionTrue
	condition.Reason = "Established"
	status.Conditions = []v1alpha1.Condition{condition}
	instances, err := resources.List(ctx, definition.Spec.Plural, resource.ListOptions{})
	if err != nil {
		condition.Status = v1alpha1.ConditionFalse
		condition.Reason = "CountFailed"
		condition.Message = err.Error()
		status.Conditions = []v1alpha1.Condition{condition}
		return status
	}
	status.InstanceCount = int32(len(instances))
	return status
}

// refreshDefinitionsFor recounts a definition's status after an object of the
// kind it owns changed, so instanceCount is not stale between definition
// writes.
func refreshDefinitionsFor(ctx context.Context, resources *resource.Client, kind registry.Kind) error {
	if kind.Builtin {
		return nil
	}
	definitions, err := resources.List(ctx, v1alpha1.KindResourceDefinition, resource.ListOptions{})
	if err != nil {
		return err
	}
	for _, snap := range definitions {
		definition, ok := snap.Object.(*v1alpha1.ResourceDefinition)
		if !ok || definition.DeletionTimestamp != nil {
			continue
		}
		if definition.Spec.Group+"/"+definition.Spec.Version+"/"+definition.Spec.Plural != kind.Key() {
			continue
		}
		status := establishDefinition(ctx, resources, definition)
		if reflect.DeepEqual(status, definition.Status) {
			continue
		}
		definition.Status = status
		if _, err := resources.UpdateStatus(ctx, definition, resource.AnyStatusRevision); err != nil {
			return fmt.Errorf("resourcedefinition %q: record status: %w", definition.Name, err)
		}
	}
	return nil
}

func (s *Server) syncDefinitions(ctx context.Context) error {
	return syncDefinitions(ctx, s.opts.Resources)
}

func (s *Server) refreshDefinitionsFor(ctx context.Context, kind registry.Kind) error {
	return refreshDefinitionsFor(ctx, s.opts.Resources, kind)
}

// refuseDefinitionDelete keeps a kind alive while its objects are: removing
// the definition first would leave the instances with no schema and no way
// to read them.
func (s *Server) refuseDefinitionDelete(ctx context.Context, name string) error {
	snap, err := s.opts.Resources.Get(ctx, v1alpha1.KindResourceDefinition, name)
	if err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			return nil
		}
		return err
	}
	definition, ok := snap.Object.(*v1alpha1.ResourceDefinition)
	if !ok || definition.DeletionTimestamp != nil {
		return nil
	}
	kind, err := s.opts.Resources.Registry().ByResource(definition.Spec.Group, definition.Spec.Version, definition.Spec.Plural)
	if err != nil {
		return nil
	}
	instances, err := s.opts.Resources.List(ctx, kind.Plural, resource.ListOptions{})
	if err != nil {
		return err
	}
	if len(instances) == 0 {
		return nil
	}
	if len(instances) == 1 {
		return newError(http.StatusConflict, reasonConflict,
			fmt.Sprintf("cannot delete resourcedefinition %q: %s %q still exists; delete it first", name, kind.Kind, instances[0].Name()), nil)
	}
	return newError(http.StatusConflict, reasonConflict,
		fmt.Sprintf("cannot delete resourcedefinition %q: %d %s objects still exist; delete them first", name, len(instances), kind.Kind), nil)
}
