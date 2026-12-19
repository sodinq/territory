package controller

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"time"

	"github.com/sodinq/territory/api/v1"
	"github.com/sodinq/territory/internal/registry"
	"github.com/sodinq/territory/internal/resource"
	"github.com/sodinq/territory/internal/storage"
)

const FinalizerDefinitionProtect = "io.github.sodinq.territory/resourcedefinition-protect"

type DefinitionReconciler struct {
	Resources *resource.Client
	Resync    time.Duration
}

const DefaultDefinitionResync = 30 * time.Second

func NewDefinitionReconciler(client *resource.Client) *DefinitionReconciler {
	return &DefinitionReconciler{Resources: client}
}

func (d *DefinitionReconciler) Name() string { return "resourcedefinition" }

func (d *DefinitionReconciler) Watches() []Watch {
	return []Watch{{Kind: v1.KindResourceDefinition, Section: storage.SectionObject}}
}

func (d *DefinitionReconciler) resyncInterval() time.Duration {
	if d.Resync > 0 {
		return d.Resync
	}
	return DefaultDefinitionResync
}

func (d *DefinitionReconciler) Reconcile(ctx context.Context, req Request) (Result, error) {
	snapshot, err := d.Resources.Get(ctx, v1.KindResourceDefinition, req.Name)
	if errors.Is(err, storage.ErrNotFound) {
		d.Resources.Registry().RemoveDefinition(req.Name)
		return Result{}, nil
	}
	if err != nil {
		return Result{}, err
	}
	definition, ok := snapshot.Object.(*v1.ResourceDefinition)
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
	// Every definition carries the finalizer, so a delete after this point always goes through finalizeDeletion.
	if !definition.ObjectMeta.HasFinalizer(FinalizerDefinitionProtect) {
		definition.ObjectMeta.AddFinalizer(FinalizerDefinitionProtect)
		updated, err := d.Resources.Update(ctx, definition, snapshot.Revision)
		if err != nil {
			return Result{}, err
		}
		definition = updated.Object.(*v1.ResourceDefinition)
	}
	if definition.Status.Phase == v1.DefinitionPhaseTerminating {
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

func (d *DefinitionReconciler) finalizeDeletion(ctx context.Context, definition *v1.ResourceDefinition, revision int64, instances int, interval time.Duration) (Result, error) {
	if !definition.ObjectMeta.HasFinalizer(FinalizerDefinitionProtect) {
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
		updated.Phase = v1.DefinitionPhaseTerminating
		updated.ObservedGeneration = generation
		updated.InstanceCount = int32(instances)
		updated.Conditions = v1.SetCondition(updated.Conditions, v1.Condition{
			Type:               "Established",
			Status:             v1.ConditionFalse,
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
	definition.ObjectMeta.RemoveFinalizer(FinalizerDefinitionProtect)
	if _, err := d.Resources.Update(ctx, definition, revision); err != nil && !errors.Is(err, storage.ErrNotFound) {
		return Result{}, err
	}
	d.Resources.Registry().RemoveDefinition(definition.ObjectMeta.Name)
	return Result{}, nil
}

func (d *DefinitionReconciler) countInstances(ctx context.Context, definition *v1.ResourceDefinition) (int, error) {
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
