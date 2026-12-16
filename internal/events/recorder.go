// Package events records lifecycle events for objects. It is best-effort
// history, never state: a failed event write is logged and forgotten, because
// nothing reconciles from events.
package events

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"go.uber.org/zap"

	"github.com/sodinq/territory/api/v1alpha1"
	"github.com/sodinq/territory/internal/resource"
	"github.com/sodinq/territory/internal/storage"
)

// Recorder writes events, coalescing repeats of the same cause on the same
// object into one event with a count.
type Recorder struct {
	resources *resource.Client
	log       *zap.Logger
	now       func() time.Time
}

// NewRecorder returns a recorder over a resource client.
func NewRecorder(resources *resource.Client, log *zap.Logger) *Recorder {
	if log == nil {
		log = zap.NewNop()
	}
	return &Recorder{resources: resources, log: log, now: time.Now}
}

// Normal records a routine lifecycle step.
func (r *Recorder) Normal(ctx context.Context, source string, object v1alpha1.Object, reason, message string) {
	r.record(ctx, source, v1alpha1.EventNormal, object, reason, message)
}

// Warning records something that needs attention.
func (r *Recorder) Warning(ctx context.Context, source string, object v1alpha1.Object, reason, message string) {
	r.record(ctx, source, v1alpha1.EventWarning, object, reason, message)
}

// record upserts the event for (object, reason).
func (r *Recorder) record(ctx context.Context, source string, eventType v1alpha1.EventType, object v1alpha1.Object, reason, message string) {
	if r == nil || r.resources == nil || object == nil {
		return
	}
	involved := v1alpha1.ObjectReference{Kind: object.GetTypeMeta().Kind, Name: object.GetObjectMeta().Name}
	if involved.Name == "" {
		return
	}
	if involved.Kind == "" {
		// Objects built in memory carry no TypeMeta; the registry can still
		// name them from the concrete type.
		involved.Kind = kindName(object)
	}
	name := EventName(involved.Name, reason)
	now := v1alpha1.NewTimestamp(r.now())

	snapshot, err := r.resources.Get(ctx, v1alpha1.KindEvent, name)
	if errors.Is(err, storage.ErrNotFound) {
		event := &v1alpha1.Event{}
		event.ObjectMeta.Name = name
		event.InvolvedObject = involved
		event.Type = eventType
		event.Reason = reason
		event.Message = message
		event.Source = source
		event.Count = 1
		event.FirstTimestamp = now
		event.LastTimestamp = now
		if _, err := r.resources.Create(ctx, event); err != nil && !errors.Is(err, storage.ErrAlreadyExists) {
			r.log.Warn("record event", zap.String("event", name), zap.Error(err))
		}
		return
	}
	if err != nil {
		r.log.Warn("read event", zap.String("event", name), zap.Error(err))
		return
	}

	event := snapshot.Object.(*v1alpha1.Event)
	event.Count++
	event.Type = eventType
	event.Message = message
	event.Source = source
	event.LastTimestamp = now
	if _, err := r.resources.Update(ctx, event, snapshot.Revision); err != nil && !errors.Is(err, storage.ErrNotFound) {
		r.log.Warn("update event", zap.String("event", name), zap.Error(err))
	}
}

// EventName is the coalescing key: one event per (object, reason). It must be
// a valid resource name, so the reason is lowercased and sanitised.
func EventName(objectName, reason string) string {
	suffix := sanitize(reason)
	name := objectName + "." + suffix
	if len(name) > 253 {
		name = name[:253]
	}
	return strings.Trim(name, ".-")
}

// sanitize reduces a reason to lowercase alphanumerics and dots.
func sanitize(value string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(value) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
	}
	return strings.Trim(b.String(), "-")
}

// kindName recovers a kind from the concrete type for objects that were
// constructed without TypeMeta.
func kindName(object v1alpha1.Object) string {
	switch object.(type) {
	case *v1alpha1.Node:
		return v1alpha1.KindNode
	case *v1alpha1.Workload:
		return v1alpha1.KindWorkload
	case *v1alpha1.Allocation:
		return v1alpha1.KindAllocation
	case *v1alpha1.Extension:
		return v1alpha1.KindExtension
	case *v1alpha1.BootstrapToken:
		return v1alpha1.KindBootstrapToken
	case *v1alpha1.ResourceDefinition:
		return v1alpha1.KindResourceDefinition
	case *v1alpha1.Event:
		return v1alpha1.KindEvent
	default:
		return fmt.Sprintf("%T", object)
	}
}
