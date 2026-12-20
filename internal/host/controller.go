package host

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/sodinq/territory/api/v1"
	controllerv1 "github.com/sodinq/territory/gen/go/territory/controller/v1"
	"github.com/sodinq/territory/internal/extension"
	"github.com/sodinq/territory/internal/registry"
	"github.com/sodinq/territory/internal/resource"
	"github.com/sodinq/territory/internal/storage"
	"go.uber.org/zap"
)

type controllerLoop struct {
	resources    *resource.Client
	manifest     *extension.Manifest
	client       controllerv1.ControllerServiceClient
	allowedKinds map[string]bool
	logger       *zap.Logger
}

type reconcileRequest struct {
	kind  string
	event resource.Event
}

func (l *controllerLoop) run(ctx context.Context) {
	requests := make(chan reconcileRequest, 128)
	var watchers sync.WaitGroup
	started := 0
	for _, block := range l.manifest.Resources {
		kind, err := l.resolveBlock(block)
		if err != nil {
			l.logger.Warn("controller watches unknown kind",
				zap.String("extension", l.manifest.ID),
				zap.String("kind", block.Kind), zap.Error(err))
			continue
		}
		started++
		watchers.Go(func() { l.watch(ctx, kind, requests) })
		if kind.StatusSubresource {
			watchers.Go(func() { l.watchStatus(ctx, kind, requests) })
		}
	}
	if started == 0 {
		return
	}
	defer watchers.Wait()
	for {
		select {
		case <-ctx.Done():
			return
		case request := <-requests:
			if l.reconcile(ctx, request) {
				time.AfterFunc(time.Second, func() {
					select {
					case requests <- request:
					case <-ctx.Done():
					}
				})
			}
		}
	}
}

func (l *controllerLoop) resolveBlock(block extension.ResourceBlock) (registry.Kind, error) {
	kind, err := l.resources.Registry().ByResource(block.Group, block.Version, block.Plural)
	if err == nil {
		return kind, nil
	}
	if block.Group == "" {
		return l.resources.Registry().Resolve(block.Kind)
	}
	return registry.Kind{}, err
}

func (l *controllerLoop) watch(ctx context.Context, kind registry.Kind, out chan<- reconcileRequest) {
	l.watchSection(ctx, kind, storage.SectionObject, true, out)
}

func (l *controllerLoop) watchStatus(ctx context.Context, kind registry.Kind, out chan<- reconcileRequest) {
	l.watchSection(ctx, kind, storage.SectionStatus, false, out)
}

func (l *controllerLoop) watchSection(ctx context.Context, kind registry.Kind, section storage.Section, listFirst bool, out chan<- reconcileRequest) {
	var after int64
	for {
		if ctx.Err() != nil {
			return
		}
		if listFirst {
			snapshots, err := l.resources.List(ctx, kind.Plural, resource.ListOptions{})
			if err != nil {
				if ctx.Err() != nil {
					return
				}
				l.logger.Warn("controller list failed", zap.String("extension", l.manifest.ID), zap.String("kind", kind.Kind), zap.Error(err))
				if !sleepCtx(ctx, time.Second) {
					return
				}
				continue
			}
			for _, snapshot := range snapshots {
				if snapshot.Revision > after {
					after = snapshot.Revision
				}
				if snapshot.StatusRevision > after {
					after = snapshot.StatusRevision
				}
				select {
				case out <- reconcileRequest{kind: kind.Kind, event: resource.Event{Type: resource.EventModified, Snapshot: snapshot}}:
				case <-ctx.Done():
					return
				}
			}
		}
		events, stop, err := l.resources.Watch(ctx, kind.Plural, resource.WatchOptions{Section: section, AfterRevision: after})
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			l.logger.Warn("controller watch failed", zap.String("extension", l.manifest.ID), zap.String("kind", kind.Kind), zap.String("section", string(section)), zap.Error(err))
			if !sleepCtx(ctx, time.Second) {
				return
			}
			continue
		}
	watchLoop:
		for {
			select {
			case <-ctx.Done():
				stop()
				return
			case event, ok := <-events:
				if !ok {
					stop()
					break watchLoop
				}
				if event.Snapshot != nil {
					if event.Snapshot.Revision > after {
						after = event.Snapshot.Revision
					}
					if event.Snapshot.StatusRevision > after {
						after = event.Snapshot.StatusRevision
					}
				}
				select {
				case out <- reconcileRequest{kind: kind.Kind, event: event}:
				case <-ctx.Done():
					stop()
					return
				}
			}
		}
		if !sleepCtx(ctx, 100*time.Millisecond) {
			return
		}
	}
}

func (l *controllerLoop) reconcile(ctx context.Context, request reconcileRequest) bool {
	object := eventObject(request.event)
	if object == nil {
		return false
	}
	kind := object.GetTypeMeta().Kind
	if kind == "" {
		kind = request.kind
	}
	meta := object.GetObjectMeta()
	message := &controllerv1.ReconcileRequest{
		Kind:       kind,
		Name:       meta.GetName(),
		Generation: meta.Generation,
		Deleted:    request.event.Type == resource.EventDeleted,
	}
	encoded, err := json.Marshal(object)
	if err != nil {
		l.logger.Warn("encode object for reconcile", zap.String("extension", l.manifest.ID), zap.Error(err))
		return false
	}
	message.ObjectJson = encoded
	callCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	response, err := l.client.Reconcile(callCtx, message)
	cancel()
	if err != nil {
		if ctx.Err() == nil {
			l.logger.Warn("controller reconcile failed",
				zap.String("extension", l.manifest.ID),
				zap.String("kind", kind), zap.String("name", meta.GetName()), zap.Error(err))
		}
		return false
	}
	if response.GetMessage() != "" {
		l.logger.Info("controller reconcile note",
			zap.String("extension", l.manifest.ID),
			zap.String("kind", kind), zap.String("name", meta.GetName()),
			zap.String("message", response.GetMessage()))
	}
	for _, write := range response.GetWrites() {
		if err := l.apply(ctx, write); err != nil {
			l.logger.Warn("controller write refused or failed",
				zap.String("extension", l.manifest.ID),
				zap.String("kind", kind), zap.String("name", meta.GetName()), zap.Error(err))
			break
		}
	}
	return response.GetRequeue()
}

func mergeMetadataMap(target, patch map[string]string) {
	for key, value := range patch {
		if value == "" {
			delete(target, key)
			continue
		}
		target[key] = value
	}
}

func eventObject(event resource.Event) v1.Object {
	if event.Snapshot != nil && event.Snapshot.Object != nil {
		return event.Snapshot.Object
	}
	return event.Prev
}

func (l *controllerLoop) apply(ctx context.Context, write *controllerv1.ResourceWrite) error {
	if !extension.Grants(l.manifest.Requires, extension.CapResourcesWrite) {
		return fmt.Errorf("manifest %q does not grant %q", l.manifest.ID, extension.CapResourcesWrite)
	}
	envelope := struct {
		Kind     string `json:"kind"`
		Metadata struct {
			Name string `json:"name"`
		} `json:"metadata"`
	}{}
	if err := json.Unmarshal(write.GetObjectJson(), &envelope); err != nil {
		return fmt.Errorf("decode write: %w", err)
	}
	if envelope.Kind == "" || envelope.Metadata.Name == "" {
		return errors.New("write needs kind and metadata.name")
	}
	kind, err := l.resources.Registry().Resolve(envelope.Kind)
	if err != nil {
		return fmt.Errorf("unknown kind %q", envelope.Kind)
	}
	if !l.allowedKinds[kind.Kind] {
		return fmt.Errorf("kind %s is not declared by the extension's manifest", kind.Kind)
	}
	switch write.GetOperation() {
	case controllerv1.ResourceWrite_OPERATION_APPLY:
		object := kind.NewObject()
		if err := json.Unmarshal(write.GetObjectJson(), object); err != nil {
			return fmt.Errorf("decode %s: %w", kind.Kind, err)
		}
		object.GetTypeMeta().APIVersion = kind.GroupVersion()
		object.GetTypeMeta().Kind = kind.Kind
		object.GetObjectMeta().Name = envelope.Metadata.Name
		snapshot, err := l.resources.Get(ctx, kind.Plural, envelope.Metadata.Name)
		if errors.Is(err, storage.ErrNotFound) {
			if _, createErr := l.resources.Create(ctx, object); createErr == nil {
				return nil
			} else if !errors.Is(createErr, storage.ErrAlreadyExists) {
				return createErr
			}
			snapshot, err = l.resources.Get(ctx, kind.Plural, envelope.Metadata.Name)
		}
		if err != nil {
			return err
		}
		object.GetObjectMeta().ResourceVersion = snapshot.Revision
		object.GetObjectMeta().UID = snapshot.Meta().UID
		_, err = l.resources.Update(ctx, object, snapshot.Revision)
		return err
	case controllerv1.ResourceWrite_OPERATION_UPDATE_STATUS:
		written := kind.NewObject()
		if err := json.Unmarshal(write.GetObjectJson(), written); err != nil {
			return fmt.Errorf("decode %s: %w", kind.Kind, err)
		}
		snapshot, err := l.resources.Get(ctx, kind.Plural, envelope.Metadata.Name)
		if err != nil {
			return err
		}
		source, ok := v1.AsStatusCarrier(written)
		if !ok {
			return fmt.Errorf("kind %s has no status subresource", kind.Kind)
		}
		statusData, err := source.StatusJSON()
		if err != nil {
			return err
		}
		target, ok := v1.AsStatusCarrier(snapshot.Object)
		if !ok {
			return fmt.Errorf("kind %s has no status subresource", kind.Kind)
		}
		if err := target.SetStatusJSON(statusData); err != nil {
			return err
		}
		_, err = l.resources.UpdateStatus(ctx, snapshot.Object, resource.AnyStatusRevision)
		return err
	case controllerv1.ResourceWrite_OPERATION_PATCH_METADATA:
		patch := kind.NewObject()
		if err := json.Unmarshal(write.GetObjectJson(), patch); err != nil {
			return fmt.Errorf("decode %s metadata patch: %w", kind.Kind, err)
		}
		snapshot, err := l.resources.Get(ctx, kind.Plural, envelope.Metadata.Name)
		if err != nil {
			return err
		}
		target := snapshot.Object.GetObjectMeta()
		source := patch.GetObjectMeta()
		if len(source.Annotations) > 0 {
			if target.Annotations == nil {
				target.Annotations = map[string]string{}
			}
			mergeMetadataMap(target.Annotations, source.Annotations)
		}
		if len(source.Labels) > 0 {
			if target.Labels == nil {
				target.Labels = map[string]string{}
			}
			mergeMetadataMap(target.Labels, source.Labels)
		}
		_, err = l.resources.Update(ctx, snapshot.Object, snapshot.Revision)
		return err
	case controllerv1.ResourceWrite_OPERATION_DELETE:
		return l.resources.Delete(ctx, kind.Plural, envelope.Metadata.Name, 0)
	default:
		return fmt.Errorf("unknown write operation %v", write.GetOperation())
	}
}
