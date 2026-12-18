// Package resource is typed access to storage. Reads merge a resource's spec
// and status documents; writes target one document and assert its revision, so
// callers never handle etcd keys, sections or revisions themselves.
package resource

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"sync"
	"time"

	"github.com/sodinq/territory/api/v1"
	"github.com/sodinq/territory/internal/registry"
	"github.com/sodinq/territory/internal/storage"
)

// Well-known finalizers, so that controllers agree on the strings they
// exchange through metadata.finalizers.
const (
	FinalizerWorkloadOrphans = "io.github.sodinq.territory/workload-orphans"
	FinalizerNodeDrain       = "io.github.sodinq.territory/node-drain"
)

var ErrInvalid = errors.New("resource: invalid object")

func invalid(err error) error {
	return fmt.Errorf("%w: %w", ErrInvalid, err)
}

type Validatable interface {
	Validate() error
}

// kindOf resolves an object's kind from its TypeMeta, falling back to the
// concrete type so callers can pass plain structs.
func (c *Client) kindOf(obj v1.Object) (registry.Kind, error) {
	if name := obj.GetTypeMeta().Kind; name != "" {
		return c.kinds.Resolve(name)
	}
	objectType := reflect.TypeOf(obj)
	for _, kind := range c.kinds.Kinds() {
		if reflect.TypeOf(kind.NewObject()) == objectType {
			return kind, nil
		}
	}
	return registry.Kind{}, fmt.Errorf("resource: %T is not a registered kind", obj)
}

type Snapshot struct {
	Object         v1.Object
	Revision       int64
	StatusRevision int64
}

func (s *Snapshot) Meta() *v1.ObjectMeta { return s.Object.GetObjectMeta() }

func (s *Snapshot) Name() string { return s.Object.GetObjectMeta().GetName() }

type EventType = storage.EventType

const (
	EventAdded    = storage.EventAdded
	EventModified = storage.EventModified
	EventDeleted  = storage.EventDeleted
)

type Event struct {
	Type     EventType
	Snapshot *Snapshot
	Prev     v1.Object
	Section  storage.Section
}

type ListOptions struct {
	LabelSelector *v1.LabelSelector
}

type WatchOptions struct {
	Section       storage.Section
	AfterRevision int64
}

type Client struct {
	store  storage.Store
	kinds  *registry.Registry
	now    func() time.Time
	newUID func() string
}

func NewClient(store storage.Store) *Client {
	return &Client{store: store, kinds: registry.New(), now: time.Now, newUID: generateUID}
}

func (c *Client) WithClock(now func() time.Time) *Client {
	clone := *c
	clone.now = now
	return &clone
}

// WithRegistry makes the client serve the kinds in kinds, including those
// defined at runtime by ResourceDefinitions.
func (c *Client) WithRegistry(kinds *registry.Registry) *Client {
	clone := *c
	clone.kinds = kinds
	return &clone
}

func (c *Client) Registry() *registry.Registry { return c.kinds }

// ref and listRef carry the kind's prefix explicitly so storage serves
// runtime kinds next to built-ins without knowing any kind names.
func (c *Client) ref(kind registry.Kind, name string, section storage.Section) storage.Ref {
	return storage.Ref{Kind: kind.Kind, Name: name, Section: section, Prefix: kind.Prefix()}
}

func (c *Client) listRef(kind registry.Kind, section storage.Section) storage.ListRef {
	return storage.ListRef{Kind: kind.Kind, Section: section, Prefix: kind.Prefix()}
}

func (c *Client) nodeKind() (registry.Kind, error) {
	return c.kinds.Resolve(v1.KindNode)
}

func (c *Client) Store() storage.Store { return c.store }

func (c *Client) Get(ctx context.Context, kind, name string) (*Snapshot, error) {
	info, err := c.kinds.Resolve(kind)
	if err != nil {
		return nil, err
	}
	if err := v1.ValidateName(name); err != nil {
		return nil, err
	}
	return c.read(ctx, info, name)
}

func (c *Client) List(ctx context.Context, kind string, opts ListOptions) ([]*Snapshot, error) {
	info, err := c.kinds.Resolve(kind)
	if err != nil {
		return nil, err
	}
	records, err := c.store.List(ctx, c.listRef(info, storage.SectionObject))
	if err != nil {
		return nil, err
	}
	out := make([]*Snapshot, 0, len(records))
	for _, rec := range records {
		snap, err := c.readWithObjectRecord(ctx, info, rec)
		if err != nil {
			return nil, err
		}
		if !opts.LabelSelector.Matches(snap.Object.GetObjectMeta().GetLabels()) {
			continue
		}
		out = append(out, snap)
	}
	slices.SortFunc(out, func(a, b *Snapshot) int { return cmp.Compare(a.Name(), b.Name()) })
	return out, nil
}

func (c *Client) Create(ctx context.Context, obj v1.Object) (*Snapshot, error) {
	info, data, err := c.prepareNew(obj)
	if err != nil {
		return nil, err
	}
	meta := obj.GetObjectMeta()
	rec, err := c.store.Put(ctx, c.ref(info, meta.Name, storage.SectionObject), data, storage.PutOptions{CreateOnly: true})
	if err != nil {
		return nil, err
	}
	meta.ResourceVersion = rec.Revision
	return &Snapshot{Object: obj, Revision: rec.Revision}, nil
}

func (c *Client) Update(ctx context.Context, obj v1.Object, expectRevision int64) (*Snapshot, error) {
	info, err := c.kindOf(obj)
	if err != nil {
		return nil, err
	}
	// A legacy v1alpha1 request decodes with the alpha apiVersion; records
	// are always stored in the canonical version.
	obj.GetTypeMeta().APIVersion = info.GroupVersion()
	obj.GetTypeMeta().Kind = info.Kind
	if err := c.validate(info, obj); err != nil {
		return nil, err
	}
	current, err := c.read(ctx, info, obj.GetObjectMeta().Name)
	if err != nil {
		return nil, err
	}
	existing := current.Object.GetObjectMeta()
	meta := obj.GetObjectMeta()
	meta.UID = existing.UID
	meta.CreationTimestamp = existing.CreationTimestamp
	meta.DeletionTimestamp = existing.DeletionTimestamp
	meta.ResourceVersion = current.Revision
	meta.Generation = existing.Generation
	if specChanged(current.Object, obj) {
		meta.Generation++
	}

	// The object document never carries status: status is only written
	// through UpdateStatus.
	if carrier, ok := v1.AsStatusCarrier(obj); ok {
		if err := carrier.SetStatusJSON(nil); err != nil {
			return nil, err
		}
	}
	data, err := json.Marshal(obj)
	if err != nil {
		return nil, fmt.Errorf("resource: marshal %s/%s: %w", info.Kind, meta.Name, err)
	}
	rec, err := c.store.Put(ctx, c.ref(info, meta.Name, storage.SectionObject), data, storage.PutOptions{ExpectRevision: expectRevision})
	if err != nil {
		return nil, err
	}
	snap := &Snapshot{Object: obj, Revision: rec.Revision, StatusRevision: current.StatusRevision}
	if status, statusRev, err := c.readStatus(ctx, info, meta.Name); err == nil {
		copyStatus(obj, status)
		snap.StatusRevision = statusRev
	} else if !errors.Is(err, storage.ErrNotFound) {
		return nil, err
	}
	meta.ResourceVersion = rec.Revision
	if meta.DeletionTimestamp != nil && len(meta.Finalizers) == 0 {
		if err := c.store.Delete(ctx, c.ref(info, meta.Name, storage.SectionObject), storage.DeleteOptions{}); err != nil && !errors.Is(err, storage.ErrNotFound) {
			return nil, err
		}
		_ = c.store.Delete(ctx, c.ref(info, meta.Name, storage.SectionStatus), storage.DeleteOptions{})
		return nil, storage.ErrNotFound
	}
	return snap, nil
}

// AnyStatusRevision asks UpdateStatus to write without a status precondition.
// Passing 0 — the StatusRevision of a fresh object — instead means "only if no
// status has been written yet", so a writer working from a stale snapshot
// cannot overwrite another writer's status.
const AnyStatusRevision int64 = -1

func (c *Client) UpdateStatus(ctx context.Context, obj v1.Object, expectStatusRevision int64) (*Snapshot, error) {
	info, err := c.kindOf(obj)
	if err != nil {
		return nil, err
	}
	carrier, ok := v1.AsStatusCarrier(obj)
	if !ok {
		return nil, fmt.Errorf("resource: kind %s has no status sub-document", info.Kind)
	}
	current, err := c.read(ctx, info, obj.GetObjectMeta().Name)
	if err != nil {
		return nil, err
	}
	// Status documents carry the metadata of the moment they were
	// written, so that a status reader can report generation and name
	// without reading the object document. Only metadata: the caller's
	// status is what is being written.
	if meta := current.Meta(); meta != nil {
		*obj.GetObjectMeta() = *meta.DeepCopy()
	}
	statusData, err := carrier.StatusJSON()
	if err != nil {
		return nil, fmt.Errorf("resource: marshal status %s/%s: %w", info.Kind, obj.GetObjectMeta().Name, err)
	}
	doc := statusDocument{
		APIVersion: info.GroupVersion(),
		Kind:       info.Kind,
		Metadata:   obj.GetObjectMeta(),
		Status:     statusData,
	}
	data, err := json.Marshal(doc)
	if err != nil {
		return nil, fmt.Errorf("resource: marshal status document %s/%s: %w", info.Kind, obj.GetObjectMeta().Name, err)
	}
	putOptions := storage.PutOptions{ExpectRevision: expectStatusRevision}
	switch expectStatusRevision {
	case 0:
		putOptions = storage.PutOptions{CreateOnly: true}
	case AnyStatusRevision:
		putOptions = storage.PutOptions{}
	}
	rec, err := c.store.Put(ctx, c.ref(info, obj.GetObjectMeta().Name, storage.SectionStatus), data, putOptions)
	if err != nil {
		return nil, err
	}
	return &Snapshot{Object: obj, Revision: current.Revision, StatusRevision: rec.Revision}, nil
}

func (c *Client) Delete(ctx context.Context, kind, name string, expectRevision int64) error {
	info, err := c.kinds.Resolve(kind)
	if err != nil {
		return err
	}
	snapshot, err := c.read(ctx, info, name)
	if errors.Is(err, storage.ErrNotFound) {
		return storage.ErrNotFound
	}
	if err != nil {
		return err
	}

	// Finalizers get a chance to run: mark the object for deletion and let its
	// controllers remove it once they are done.
	if len(snapshot.Meta().Finalizers) > 0 {
		if snapshot.Meta().DeletionTimestamp != nil {
			return nil
		}
		snapshot.Meta().DeletionTimestamp = v1.Now()
		data, err := json.Marshal(snapshot.Object)
		if err != nil {
			return err
		}
		_, err = c.store.Put(ctx, c.ref(info, name, storage.SectionObject), data, storage.PutOptions{ExpectRevision: expectRevision})
		return err
	}

	if err := c.store.Delete(ctx, c.ref(info, name, storage.SectionObject), storage.DeleteOptions{ExpectRevision: expectRevision}); err != nil {
		return err
	}
	if info.Builtin && info.Kind == v1.KindNode {
		if err := c.deleteLease(ctx, name); err != nil {
			return err
		}
	}
	err = c.store.Delete(ctx, c.ref(info, name, storage.SectionStatus), storage.DeleteOptions{})
	if err != nil && !errors.Is(err, storage.ErrNotFound) {
		return err
	}
	return nil
}

// The returned channel closes when the watch ends: callers must re-list and
// watch again from the last seen revision.
func (c *Client) Watch(ctx context.Context, kind string, opts WatchOptions) (<-chan Event, func(), error) {
	info, err := c.kinds.Resolve(kind)
	if err != nil {
		return nil, nil, err
	}
	section := opts.Section
	watcher, err := c.store.Watch(ctx, c.listRef(info, section), opts.AfterRevision)
	if err != nil {
		return nil, nil, err
	}
	out := make(chan Event, 64)
	stop := sync.OnceFunc(func() {
		watcher.Stop()
	})
	go func() {
		defer close(out)
		for ev := range watcher.Events() {
			decoded, err := c.decodeEvent(ctx, info, section, ev)
			if err != nil {
				// A decode failure means a corrupt or inconsistent
				// document. Drop the event and keep the stream alive:
				// the periodic resync will surface the problem.
				continue
			}
			select {
			case out <- decoded:
			case <-ctx.Done():
				return
			}
		}
	}()
	return out, stop, nil
}

func (c *Client) decodeEvent(ctx context.Context, info registry.Kind, section storage.Section, ev storage.Event) (Event, error) {
	out := Event{Type: ev.Type, Section: section}
	if ev.Type == storage.EventDeleted {
		if len(ev.PrevData) > 0 {
			prev, err := decodeObject(info, ev.PrevData)
			if err != nil {
				return Event{}, err
			}
			out.Prev = prev
			out.Snapshot = &Snapshot{Object: prev, Revision: ev.Record.Revision}
		}
		return out, nil
	}
	if section == storage.SectionObject {
		snap, err := c.readWithObjectRecord(ctx, info, ev.Record)
		if err != nil {
			return Event{}, err
		}
		out.Snapshot = snap
		return out, nil
	}
	// Status events carry only the status half; merge the spec back in so
	// that every Event exposes a complete object.
	name, ok := nameFromKey(info, ev.Record.Key)
	if !ok {
		return Event{}, fmt.Errorf("resource: %q is not a %s record", ev.Record.Key, info.Kind)
	}
	snap, err := c.read(ctx, info, name)
	if err != nil {
		return Event{}, err
	}
	out.Snapshot = snap
	return out, nil
}

func (c *Client) read(ctx context.Context, info registry.Kind, name string) (*Snapshot, error) {
	rec, err := c.store.Get(ctx, c.ref(info, name, storage.SectionObject))
	if err != nil {
		return nil, err
	}
	return c.readWithObjectRecord(ctx, info, rec)
}

func (c *Client) readWithObjectRecord(ctx context.Context, info registry.Kind, rec *storage.Record) (*Snapshot, error) {
	obj, err := decodeObject(info, rec.Data)
	if err != nil {
		return nil, err
	}
	name, ok := nameFromKey(info, rec.Key)
	if !ok {
		return nil, fmt.Errorf("resource: %q is not a %s record", rec.Key, info.Kind)
	}
	snap := &Snapshot{Object: obj, Revision: rec.Revision}
	if info.StatusSubresource {
		status, statusRev, err := c.readStatus(ctx, info, name)
		if err != nil && !errors.Is(err, storage.ErrNotFound) {
			return nil, err
		}
		if err == nil {
			copyStatus(obj, status)
			snap.StatusRevision = statusRev
		}
	}
	obj.GetObjectMeta().ResourceVersion = rec.Revision
	return snap, nil
}

func (c *Client) readStatus(ctx context.Context, info registry.Kind, name string) (v1.Object, int64, error) {
	rec, err := c.store.Get(ctx, c.ref(info, name, storage.SectionStatus))
	if err != nil {
		return nil, 0, err
	}
	doc, err := decodeStatusDocument(info, rec.Data)
	if err != nil {
		return nil, 0, err
	}
	return doc, rec.Revision, nil
}

func nameFromKey(info registry.Kind, key string) (string, bool) {
	name, _, ok := storage.ParseKey(info.Prefix(), key)
	return name, ok
}

type statusDocument struct {
	APIVersion string          `json:"apiVersion,omitempty"`
	Kind       string          `json:"kind,omitempty"`
	Metadata   *v1.ObjectMeta  `json:"metadata"`
	Status     json.RawMessage `json:"status,omitempty"`
}

func decodeObject(info registry.Kind, data []byte) (v1.Object, error) {
	obj := info.NewObject()
	if err := json.Unmarshal(data, obj); err != nil {
		return nil, fmt.Errorf("resource: decode %s: %w", info.Kind, err)
	}
	obj.GetTypeMeta().APIVersion = info.GroupVersion()
	obj.GetTypeMeta().Kind = info.Kind
	return obj, nil
}

func decodeStatusDocument(info registry.Kind, data []byte) (v1.Object, error) {
	var doc statusDocument
	if err := json.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("resource: decode status document of %s: %w", info.Kind, err)
	}
	obj := info.NewObject()
	if doc.Metadata != nil {
		*obj.GetObjectMeta() = *doc.Metadata
	}
	obj.GetTypeMeta().APIVersion = info.GroupVersion()
	obj.GetTypeMeta().Kind = info.Kind
	if carrier, ok := v1.AsStatusCarrier(obj); ok {
		if err := carrier.SetStatusJSON(doc.Status); err != nil {
			return nil, fmt.Errorf("resource: decode status of %s: %w", info.Kind, err)
		}
	}
	return obj, nil
}

func copyStatus(to, from v1.Object) {
	src, ok := v1.AsStatusCarrier(from)
	if !ok {
		return
	}
	data, err := src.StatusJSON()
	if err != nil {
		return
	}
	if dst, ok := v1.AsStatusCarrier(to); ok {
		_ = dst.SetStatusJSON(data)
	}
}

func specChanged(before, after v1.Object) bool {
	beforeJSON := specJSON(before)
	afterJSON := specJSON(after)
	return !bytes.Equal(beforeJSON, afterJSON)
}

func specJSON(obj v1.Object) []byte {
	data, err := json.Marshal(obj)
	if err != nil {
		return nil
	}
	var document map[string]json.RawMessage
	if err := json.Unmarshal(data, &document); err != nil {
		return nil
	}
	return document["spec"]
}

func (c *Client) validate(info registry.Kind, obj v1.Object) error {
	if validatable, ok := obj.(Validatable); ok {
		if err := validatable.Validate(); err != nil {
			return invalid(err)
		}
	}
	if workload, ok := obj.(*v1.Workload); ok {
		if err := validateWorkloadQuantities(workload); err != nil {
			return invalid(err)
		}
	}
	if err := c.kinds.Validate(info, obj); err != nil {
		return invalid(err)
	}
	return nil
}

func generateUID() string {
	var buf [16]byte
	if _, err := rand.Read(buf[:]); err != nil {
		// crypto/rand failing is unrecoverable for identity generation;
		// fall back to a time-based value rather than failing creation.
		return fmt.Sprintf("t-%d", time.Now().UnixNano())
	}
	buf[6] = (buf[6] & 0x0f) | 0x40
	buf[8] = (buf[8] & 0x3f) | 0x80
	return hex.EncodeToString(buf[:])
}
