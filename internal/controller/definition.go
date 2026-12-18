package controller

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"time"

	"github.com/sodinq/territory/api/v1alpha1"
	"github.com/sodinq/territory/internal/registry"
	"github.com/sodinq/territory/internal/resource"
	"github.com/sodinq/territory/internal/storage"
)

// FinalizerDefinitionProtect keeps a ResourceDefinition alive until its
// instances are gone, so a delete that races an instance create cannot leave
// objects behind that nothing serves or validates any more.
const FinalizerDefinitionProtect = "io.github.sodinq.territory/resourcedefinition-protect"

// DefinitionReconciler owns the parts of a ResourceDefinition's lifecycle that
// are not an API write: adding the protection finalizer, finishing deletions
// once no instances remain, and re-counting instances on each resync so a
// missed recount is repaired.
type DefinitionReconciler struct {
	Resources *resource.Client
	// Resync is the periodic pass; DefaultDefinitionResync when zero.
	Resync time.Duration
}

// DefaultDefinitionResync bounds how long an instanceCount can lag behind
// without an instance write to trigger a recount.
const DefaultDefinitionResync = 30 * time.Second

func NewDefinitionReconciler(client *resource.Client) *DefinitionReconciler {
	return &DefinitionReconciler{Resources: client}
}

func (d *DefinitionReconciler) Name() string { return "resourcedefinition" }

func (d *DefinitionReconciler) Watches() []Watch {
	return []Watch{{Kind: v1alpha1.KindResourceDefinition, Section: storage.SectionObject}}
}

func (d *DefinitionReconciler) resyncInterval() time.Duration {
	if d.Resync > 0 {
		return d.Resync
	}
	return DefaultDefinitionResync
}

func (d *DefinitionReconciler) Reconcile(ctx context.Context, req Request) (Result, error) {
	snapshot, err := d.Resources.Get(ctx, v1alpha1.KindResourceDefinition, req.Name)
	if errors.Is(err, storage.ErrNotFound) {
		// The object is gone: make sure the shared registry no longer serves
		// its kind (covers a crash between the storage delete and this pass).
		d.Resources.Registry().RemoveDefinition(req.Name)
		return Result{}, nil
	}
	if err != nil {
		return Result{}, err
	}
	definition, ok := snapshot.Object.(*v1alpha1.ResourceDefinition)
	if !ok {
		return Result{}, nil
	}
	instances, err := d.countInstances(ctx, definition)
	if err != nil {
		return Result{}, err
	}
	interval := d.resyncInterval()

	if definition.ObjectMeta.DeletionTimestamp != nil {
		return d.finalizeDeletion(ctx, definition, snapshot.Revision, instances, interval)
	}

	// Every definition carries the finalizer, so a delete after this point
	// always goes through finalizeDeletion.
	if !definition.ObjectMeta.HasFinalizer(FinalizerDefinitionProtect) {
		definition.ObjectMeta.AddFinalizer(FinalizerDefinitionProtect)
		updated, err := d.Resources.Update(ctx, definition, snapshot.Revision)
		if err != nil {
			return Result{}, err
		}
		definition = updated.Object.(*v1alpha1.ResourceDefinition)
	}

	if definition.Status.Phase == v1alpha1.DefinitionPhaseTerminating {
		return Result{RequeueAfter: interval}, nil
	}
	if definition.Status.InstanceCount == int32(instances) {
		return Result{RequeueAfter: interval}, nil
	}
	definition.Status.InstanceCount = int32(instances)
	definition.Status.ObservedGeneration = definition.ObjectMeta.Generation
	if _, err := d.Resources.UpdateStatus(ctx, definition, resource.AnyStatusRevision); err != nil && !errors.Is(err, storage.ErrNotFound) {
		return Result{}, err
	}
	return Result{RequeueAfter: interval}, nil
}

func (d *DefinitionReconciler) finalizeDeletion(ctx context.Context, definition *v1alpha1.ResourceDefinition, revision int64, instances int, interval time.Duration) (Result, error) {
	if !definition.ObjectMeta.HasFinalizer(FinalizerDefinitionProtect) {
		// Nothing to release; storage finishes the delete on its own.
		return Result{}, nil
	}
	generation := definition.ObjectMeta.Generation
	if instances > 0 {
		noun := "instances"
		if instances == 1 {
			noun = "instance"
		}
		message := fmt.Sprintf("%d %s %s still exist; delete them before the definition can be removed", instances, definition.Spec.Kind, noun)
		if instances == 1 {
			message = fmt.Sprintf("1 %s instance still exists; delete it before the definition can be removed", definition.Spec.Kind)
		}
		updated := definition.Status
		updated.Phase = v1alpha1.DefinitionPhaseTerminating
		updated.ObservedGeneration = generation
		updated.InstanceCount = int32(instances)
		updated.Conditions = v1alpha1.SetCondition(updated.Conditions, v1alpha1.Condition{
			Type:               "Established",
			Status:             v1alpha1.ConditionFalse,
			Reason:             "Terminating",
			Message:            message,
			ObservedGeneration: generation,
		})
		if !reflect.DeepEqual(updated, definition.Status) {
			definition.Status = updated
			if _, err := d.Resources.UpdateStatus(ctx, definition, resource.AnyStatusRevision); err != nil && !errors.Is(err, storage.ErrNotFound) {
				return Result{}, err
			}
		}
		return Result{RequeueAfter: interval}, nil
	}
	// No instances left: releasing the finalizer lets storage delete the
	// object (resource.Update deletes a deleting object without finalizers),
	// and the kind stops being served.
	definition.ObjectMeta.RemoveFinalizer(FinalizerDefinitionProtect)
	if _, err := d.Resources.Update(ctx, definition, revision); err != nil && !errors.Is(err, storage.ErrNotFound) {
		return Result{}, err
	}
	d.Resources.Registry().RemoveDefinition(definition.ObjectMeta.Name)
	return Result{}, nil
}

// countInstances counts the kind's records. The shared registry answer is
// used when the kind is served; a definition whose kind is not served any
// more (invalid, or terminating and already unregistered) is counted by its
// own storage prefix so deletion cannot race past live instances.
func (d *DefinitionReconciler) countInstances(ctx context.Context, definition *v1alpha1.ResourceDefinition) (int, error) {
	if kind, err := d.Resources.Registry().ByResource(definition.Spec.Group, definition.Spec.Version, definition.Spec.Plural); err == nil {
		snapshots, err := d.Resources.List(ctx, kind.Plural, resource.ListOptions{})
		if err != nil {
			return 0, err
		}
		return len(snapshots), nil
	}
	prefix := registry.DefinitionPrefix(definition.Spec)
	if prefix == "" {
		return 0, nil
	}
	records, err := d.Resources.Store().List(ctx, storage.ListRef{Kind: definition.Spec.Kind, Section: storage.SectionObject, Prefix: prefix})
	if err != nil {
		return 0, err
	}
	return len(records), nil
}
