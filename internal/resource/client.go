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
	"slices"
	"sync"
	"time"

	"github.com/sodinq/territory/api/v1alpha1"
	"github.com/sodinq/territory/internal/storage"
)

// Well-known finalizers, so that controllers agree on the strings they
// exchange through metadata.finalizers.
const (
	FinalizerWorkloadOrphans = "territory.io/workload-orphans"
	FinalizerNodeDrain       = "territory.io/node-drain"
)

// ErrInvalid wraps every validation failure so that callers (the API
// server, the CLI) can tell a bad object from a storage or network fault.
var ErrInvalid = errors.New("resource: invalid object")

func invalid(err error) error {
	return fmt.Errorf("%w: %w", ErrInvalid, err)
}

// Validatable is implemented by kinds that validate their own invariants.
type Validatable interface {
	Validate() error
}

// Snapshot is a resource as read from storage, with both revisions so that
// a caller can write spec and status independently.
type Snapshot struct {
	Object v1alpha1.Object
	// Revision is the object document's etcd mod revision. It is what
	// Update asserts and what the API server reports as
	// metadata.resourceVersion.
	Revision int64
	// StatusRevision is the status document's mod revision, 0 when no
	// status has been written yet. UpdateStatus asserts it.
	StatusRevision int64
}

func (s *Snapshot) Meta() *v1alpha1.ObjectMeta { return s.Object.GetObjectMeta() }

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
	Prev     v1alpha1.Object
	Section  storage.Section
}

type ListOptions struct {
	LabelSelector *v1alpha1.LabelSelector
}

type WatchOptions struct {
	// Section selects the document to watch: SectionObject for spec
	// changes, SectionStatus for status changes. Defaults to
	// SectionObject.
	Section storage.Section
	// AfterRevision starts the watch after that revision, so that a
	// restarted watcher does not miss events. 0 means "from now".
	AfterRevision int64
}

type Client struct {
	store  storage.Store
	now    func() time.Time
	newUID func() string
}

func NewClient(store storage.Store) *Client {
	return &Client{store: store, now: time.Now, newUID: generateUID}
}

// WithClock overrides the clock, for tests.
func (c *Client) WithClock(now func() time.Time) *Client {
	clone := *c
	clone.now = now
	return &clone
}

func (c *Client) Store() storage.Store { return c.store }

func (c *Client) Get(ctx context.Context, kind, name string) (*Snapshot, error) {
	info, err := v1alpha1.LookupKind(kind)
	if err != nil {
		return nil, err
	}
	if err := v1alpha1.ValidateName(name); err != nil {
		return nil, err
	}
	return c.read(ctx, info, name)
}

func (c *Client) List(ctx context.Context, kind string, opts ListOptions) ([]*Snapshot, error) {
	info, err := v1alpha1.LookupKind(kind)
	if err != nil {
		return nil, err
	}
	records, err := c.store.List(ctx, storage.ListRef{Kind: info.Kind, Section: storage.SectionObject})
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

// Create writes a new resource, assigning UID, creation timestamp and
// generation. It fails with storage.ErrAlreadyExists when the name is taken.
func (c *Client) Create(ctx context.Context, obj v1alpha1.Object) (*Snapshot, error) {
	info, err := v1alpha1.LookupKind(obj.GetTypeMeta().Kind)
	if err != nil {
		return nil, err
	}
	if err := validate(obj); err != nil {
		return nil, err
	}
	meta := obj.GetObjectMeta()
	if err := v1alpha1.ValidateObjectMeta(meta); err != nil {
		return nil, invalid(err)
	}
	meta.UID = c.newUID()
	meta.CreationTimestamp = v1alpha1.NewTimestamp(c.now())
	meta.DeletionTimestamp = nil
	meta.Generation = 1
	obj.GetTypeMeta().APIVersion = v1alpha1.GroupVersion
	obj.GetTypeMeta().Kind = info.Kind

	// A new object starts with an empty status: status is only ever
	// written through UpdateStatus.
	if carrier, ok := v1alpha1.AsStatusCarrier(obj); ok {
		if err := carrier.SetStatusJSON(nil); err != nil {
			return nil, err
		}
	}
	data, err := json.Marshal(obj)
	if err != nil {
		return nil, fmt.Errorf("resource: marshal %s/%s: %w", info.Kind, meta.Name, err)
	}
	rec, err := c.store.Put(ctx, storage.Ref{Kind: info.Kind, Name: meta.Name, Section: storage.SectionObject}, data, storage.PutOptions{CreateOnly: true})
	if err != nil {
		return nil, err
	}
	meta.ResourceVersion = rec.Revision
	return &Snapshot{Object: obj, Revision: rec.Revision}, nil
}

// Update writes the spec + metadata half of an existing resource.
//
// It preserves UID and creation timestamp, bumps metadata.generation when
// the spec actually changed, and asserts expectRevision (0 means "do not
// assert", which only bootstrapping code should use).
func (c *Client) Update(ctx context.Context, obj v1alpha1.Object, expectRevision int64) (*Snapshot, error) {
	info, err := v1alpha1.LookupKind(obj.GetTypeMeta().Kind)
	if err != nil {
		return nil, err
	}
	if err := validate(obj); err != nil {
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
	if carrier, ok := v1alpha1.AsStatusCarrier(obj); ok {
		if err := carrier.SetStatusJSON(nil); err != nil {
			return nil, err
		}
	}
	data, err := json.Marshal(obj)
	if err != nil {
		return nil, fmt.Errorf("resource: marshal %s/%s: %w", info.Kind, meta.Name, err)
	}
	rec, err := c.store.Put(ctx, storage.Ref{Kind: info.Kind, Name: meta.Name, Section: storage.SectionObject}, data, storage.PutOptions{ExpectRevision: expectRevision})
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
	return snap, nil
}

// UpdateStatus writes only the status half of an existing resource,
// asserting expectStatusRevision (0 means "first status write").
func (c *Client) UpdateStatus(ctx context.Context, obj v1alpha1.Object, expectStatusRevision int64) (*Snapshot, error) {
	info, err := v1alpha1.LookupKind(obj.GetTypeMeta().Kind)
	if err != nil {
		return nil, err
	}
	carrier, ok := v1alpha1.AsStatusCarrier(obj)
	if !ok {
		return nil, fmt.Errorf("resource: kind %s has no status sub-document", info.Kind)
	}
	current, err := c.read(ctx, info, obj.GetObjectMeta().Name)
	if err != nil {
		return nil, err
	}
	// Status documents carry the metadata of the moment they were
	// written, so that a status reader can report generation and name
	// without reading the object document.
	copyStatus(obj, current.Object)
	statusData, err := carrier.StatusJSON()
	if err != nil {
		return nil, fmt.Errorf("resource: marshal status %s/%s: %w", info.Kind, obj.GetObjectMeta().Name, err)
	}
	doc := statusDocument{
		APIVersion: v1alpha1.GroupVersion,
		Kind:       info.Kind,
		Metadata:   obj.GetObjectMeta(),
		Status:     statusData,
	}
	data, err := json.Marshal(doc)
	if err != nil {
		return nil, fmt.Errorf("resource: marshal status document %s/%s: %w", info.Kind, obj.GetObjectMeta().Name, err)
	}
	rec, err := c.store.Put(ctx, storage.Ref{Kind: info.Kind, Name: obj.GetObjectMeta().Name, Section: storage.SectionStatus}, data, storage.PutOptions{ExpectRevision: expectStatusRevision})
	if err != nil {
		return nil, err
	}
	return &Snapshot{Object: obj, Revision: current.Revision, StatusRevision: rec.Revision}, nil
}

func (c *Client) Delete(ctx context.Context, kind, name string, expectRevision int64) error {
	info, err := v1alpha1.LookupKind(kind)
	if err != nil {
		return err
	}
	if err := c.store.Delete(ctx, storage.Ref{Kind: info.Kind, Name: name, Section: storage.SectionObject}, storage.DeleteOptions{ExpectRevision: expectRevision}); err != nil {
		return err
	}
	err = c.store.Delete(ctx, storage.Ref{Kind: info.Kind, Name: name, Section: storage.SectionStatus}, storage.DeleteOptions{})
	if err != nil && !errors.Is(err, storage.ErrNotFound) {
		return err
	}
	return nil
}

// The returned channel closes when the watch ends: callers must re-list and
// watch again from the last seen revision.
func (c *Client) Watch(ctx context.Context, kind string, opts WatchOptions) (<-chan Event, func(), error) {
	info, err := v1alpha1.LookupKind(kind)
	if err != nil {
		return nil, nil, err
	}
	section := opts.Section
	watcher, err := c.store.Watch(ctx, storage.ListRef{Kind: info.Kind, Section: section}, opts.AfterRevision)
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

func (c *Client) decodeEvent(ctx context.Context, info v1alpha1.KindInfo, section storage.Section, ev storage.Event) (Event, error) {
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

func (c *Client) read(ctx context.Context, info v1alpha1.KindInfo, name string) (*Snapshot, error) {
	rec, err := c.store.Get(ctx, storage.Ref{Kind: info.Kind, Name: name, Section: storage.SectionObject})
	if err != nil {
		return nil, err
	}
	return c.readWithObjectRecord(ctx, info, rec)
}

func (c *Client) readWithObjectRecord(ctx context.Context, info v1alpha1.KindInfo, rec *storage.Record) (*Snapshot, error) {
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

func (c *Client) readStatus(ctx context.Context, info v1alpha1.KindInfo, name string) (v1alpha1.Object, int64, error) {
	rec, err := c.store.Get(ctx, storage.Ref{Kind: info.Kind, Name: name, Section: storage.SectionStatus})
	if err != nil {
		return nil, 0, err
	}
	doc, err := decodeStatusDocument(info, rec.Data)
	if err != nil {
		return nil, 0, err
	}
	return doc, rec.Revision, nil
}

func nameFromKey(info v1alpha1.KindInfo, key string) (string, bool) {
	name, _, ok := storage.ParseKey(mustPrefix(info), key)
	return name, ok
}

type statusDocument struct {
	APIVersion string               `json:"apiVersion,omitempty"`
	Kind       string               `json:"kind,omitempty"`
	Metadata   *v1alpha1.ObjectMeta `json:"metadata"`
	Status     json.RawMessage      `json:"status,omitempty"`
}

func decodeObject(info v1alpha1.KindInfo, data []byte) (v1alpha1.Object, error) {
	obj := info.NewObject()
	if err := json.Unmarshal(data, obj); err != nil {
		return nil, fmt.Errorf("resource: decode %s: %w", info.Kind, err)
	}
	obj.GetTypeMeta().APIVersion = v1alpha1.GroupVersion
	obj.GetTypeMeta().Kind = info.Kind
	return obj, nil
}

// decodeStatusDocument decodes a status document into a fresh object of the
// kind, so that callers can copy the status half out of it.
func decodeStatusDocument(info v1alpha1.KindInfo, data []byte) (v1alpha1.Object, error) {
	var doc statusDocument
	if err := json.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("resource: decode status document of %s: %w", info.Kind, err)
	}
	obj := info.NewObject()
	if doc.Metadata != nil {
		*obj.GetObjectMeta() = *doc.Metadata
	}
	if carrier, ok := v1alpha1.AsStatusCarrier(obj); ok {
		if err := carrier.SetStatusJSON(doc.Status); err != nil {
			return nil, fmt.Errorf("resource: decode status of %s: %w", info.Kind, err)
		}
	}
	return obj, nil
}

func copyStatus(to, from v1alpha1.Object) {
	src, ok := v1alpha1.AsStatusCarrier(from)
	if !ok {
		return
	}
	data, err := src.StatusJSON()
	if err != nil {
		return
	}
	if dst, ok := v1alpha1.AsStatusCarrier(to); ok {
		_ = dst.SetStatusJSON(data)
	}
}

func specChanged(before, after v1alpha1.Object) bool {
	beforeJSON := specJSON(before)
	afterJSON := specJSON(after)
	return !bytes.Equal(beforeJSON, afterJSON)
}

// specJSON returns the object's JSON with status blanked, which is what
// "the spec" means for generation bookkeeping.
func specJSON(obj v1alpha1.Object) []byte {
	clone := obj.DeepCopyObject()
	if carrier, ok := v1alpha1.AsStatusCarrier(clone); ok {
		_ = carrier.SetStatusJSON(nil)
	}
	if meta := clone.GetObjectMeta(); meta != nil {
		meta.ResourceVersion = 0
		meta.Generation = 0
	}
	data, err := json.Marshal(clone)
	if err != nil {
		return nil
	}
	return data
}

func validate(obj v1alpha1.Object) error {
	if validatable, ok := obj.(Validatable); ok {
		if err := validatable.Validate(); err != nil {
			return invalid(err)
		}
	}
	if workload, ok := obj.(*v1alpha1.Workload); ok {
		if err := validateWorkloadQuantities(workload); err != nil {
			return invalid(err)
		}
	}
	return nil
}

// mustPrefix returns the etcd prefix of a kind, panicking on an unknown
// kind. Callers have already resolved the kind through the registry.
func mustPrefix(info v1alpha1.KindInfo) string {
	prefix, err := storage.PrefixFor(info.Kind, storage.SectionObject)
	if err != nil {
		panic(err)
	}
	return prefix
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
