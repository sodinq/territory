package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"reflect"

	"github.com/sodinq/territory/api/v1alpha1"
	"github.com/sodinq/territory/internal/registry"
	"github.com/sodinq/territory/internal/resource"
	"github.com/sodinq/territory/internal/storage"
)

// syncDefinitions makes the served kinds and the definition statuses match
// the ResourceDefinition objects in storage. It runs at startup and after
// every write to a definition: 0.2 runs one control plane, so a write is the
// only way the set can change.
func (s *Server) syncDefinitions(ctx context.Context) error {
	kinds := s.opts.Resources.Registry()
	definitions, err := s.opts.Resources.List(ctx, v1alpha1.KindResourceDefinition, resource.ListOptions{})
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
		status := s.establishDefinition(ctx, definition)
		if reflect.DeepEqual(status, definition.Status) {
			continue
		}
		definition.Status = status
		if _, err := s.opts.Resources.UpdateStatus(ctx, definition, 0); err != nil {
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

func (s *Server) establishDefinition(ctx context.Context, definition *v1alpha1.ResourceDefinition) v1alpha1.ResourceDefinitionStatus {
	status := v1alpha1.ResourceDefinitionStatus{
		ObservedGeneration: definition.Generation,
	}
	condition := v1alpha1.Condition{Type: "Established", ObservedGeneration: definition.Generation}
	if err := s.opts.Resources.Registry().AddDefinition(definition); err != nil {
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
	instances, err := s.opts.Resources.List(ctx, definition.Spec.Plural, resource.ListOptions{})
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
func (s *Server) refreshDefinitionsFor(ctx context.Context, kind registry.Kind) error {
	if kind.Builtin {
		return nil
	}
	definitions, err := s.opts.Resources.List(ctx, v1alpha1.KindResourceDefinition, resource.ListOptions{})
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
		status := s.establishDefinition(ctx, definition)
		if reflect.DeepEqual(status, definition.Status) {
			continue
		}
		definition.Status = status
		if _, err := s.opts.Resources.UpdateStatus(ctx, definition, 0); err != nil {
			return fmt.Errorf("resourcedefinition %q: record status: %w", definition.Name, err)
		}
	}
	return nil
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
