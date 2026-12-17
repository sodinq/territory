package storage

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/sodinq/territory/internal/election"
)

type MemStore struct {
	mu       sync.RWMutex
	records  map[string]*Record
	watchers map[*memWatcher]struct{}
	// revision is the global monotonic revision counter, mirroring etcd's
	// mod revision so that optimistic concurrency behaves identically.
	revision int64
	closed   bool
}

func NewMemStore() *MemStore {
	return &MemStore{
		records:  make(map[string]*Record),
		watchers: make(map[*memWatcher]struct{}),
	}
}

var _ Store = (*MemStore)(nil)

// NewElector returns the single-replica elector: an in-memory store has no
// peers to elect against, so this instance always leads.
func (s *MemStore) NewElector() (election.Elector, error) {
	return election.Single{}, nil
}

func (s *MemStore) Get(_ context.Context, ref Ref) (*Record, error) {
	key, err := ref.Key()
	if err != nil {
		return nil, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	rec, ok := s.records[key]
	if !ok {
		return nil, ErrNotFound
	}
	return copyRecord(rec), nil
}

func (s *MemStore) List(_ context.Context, list ListRef) ([]*Record, error) {
	prefix, err := list.Path()
	if err != nil {
		return nil, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]*Record, 0, len(s.records))
	for key, rec := range s.records {
		if _, section, ok := ParseKey(prefix, key); !ok || section != list.Section {
			continue
		}
		out = append(out, copyRecord(rec))
	}
	slices.SortFunc(out, func(a, b *Record) int { return cmp.Compare(a.Key, b.Key) })
	return out, nil
}

func (s *MemStore) Put(_ context.Context, ref Ref, data []byte, opts PutOptions) (*Record, error) {
	key, err := ref.Key()
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, fmt.Errorf("storage: store is closed")
	}
	existing, exists := s.records[key]
	if opts.CreateOnly && exists {
		return nil, ErrAlreadyExists
	}
	if opts.ExpectRevision != 0 && (!exists || existing.Revision != opts.ExpectRevision) {
		return nil, ErrConflict
	}
	s.revision++
	createRevision := s.revision
	if exists {
		createRevision = existing.CreateRevision
	}
	rec := &Record{
		Key:            key,
		Data:           append([]byte(nil), data...),
		Revision:       s.revision,
		CreateRevision: createRevision,
	}
	s.records[key] = rec
	eventType := EventModified
	if !exists {
		eventType = EventAdded
	}
	s.publishLocked(key, Event{Type: eventType, Record: copyRecord(rec)})
	return copyRecord(rec), nil
}

func (s *MemStore) Delete(_ context.Context, ref Ref, opts DeleteOptions) error {
	key, err := ref.Key()
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	existing, exists := s.records[key]
	if !exists {
		return ErrNotFound
	}
	if opts.ExpectRevision != 0 && existing.Revision != opts.ExpectRevision {
		return ErrConflict
	}
	delete(s.records, key)
	s.revision++
	s.publishLocked(key, Event{
		Type:     EventDeleted,
		Record:   &Record{Key: key, Revision: s.revision, CreateRevision: existing.CreateRevision},
		PrevData: append([]byte(nil), existing.Data...),
	})
	return nil
}

// CreateAll writes every record or none, and publishes the events only once
// the whole batch is in place so a watcher never sees half a replica set.
func (s *MemStore) CreateAll(_ context.Context, puts []TxnPut) ([]*Record, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, fmt.Errorf("storage: store is closed")
	}
	keys := make([]string, len(puts))
	for i, put := range puts {
		key, err := put.Ref.Key()
		if err != nil {
			return nil, err
		}
		if _, exists := s.records[key]; exists {
			return nil, fmt.Errorf("%w: %s", ErrAlreadyExists, key)
		}
		keys[i] = key
	}
	records := make([]*Record, 0, len(puts))
	for i, put := range puts {
		s.revision++
		record := &Record{
			Key:            keys[i],
			Data:           append([]byte(nil), put.Data...),
			Revision:       s.revision,
			CreateRevision: s.revision,
		}
		s.records[keys[i]] = record
		records = append(records, copyRecord(record))
	}
	for i := range puts {
		s.publishLocked(keys[i], Event{Type: EventAdded, Record: records[i]})
	}
	return records, nil
}

func (s *MemStore) Watch(_ context.Context, list ListRef, afterRevision int64) (Watcher, error) {
	prefix, err := list.Path()
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, fmt.Errorf("storage: store is closed")
	}
	w := &memWatcher{
		prefix:  prefix,
		section: list.Section,
		minRev:  afterRevision,
		events:  make(chan Event, 256),
		store:   s,
	}
	s.watchers[w] = struct{}{}
	if afterRevision > 0 {
		replay := make([]*Record, 0, len(s.records))
		for key, rec := range s.records {
			if _, section, ok := ParseKey(prefix, key); !ok || section != list.Section {
				continue
			}
			if rec.Revision > afterRevision {
				replay = append(replay, copyRecord(rec))
			}
		}
		slices.SortFunc(replay, func(a, b *Record) int { return cmp.Compare(a.Revision, b.Revision) })
		for _, rec := range replay {
			select {
			case w.events <- Event{Type: EventAdded, Record: rec}:
			default:
			}
		}
	}
	return w, nil
}

func (s *MemStore) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil
	}
	s.closed = true
	for w := range s.watchers {
		w.closeEvents()
	}
	s.watchers = make(map[*memWatcher]struct{})
	return nil
}

// The caller must hold the write lock. A watcher that cannot keep up is
// dropped: consumers must treat a closed channel as "re-list from the last
// observed revision".
func (s *MemStore) publishLocked(key string, ev Event) {
	for w := range s.watchers {
		if !w.matches(key) {
			continue
		}
		if !w.send(ev) {
			delete(s.watchers, w)
			w.closeEvents()
		}
	}
}

func (s *MemStore) removeWatcher(w *memWatcher) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.watchers[w]; ok {
		delete(s.watchers, w)
		w.closeEvents()
	}
}

type memWatcher struct {
	store    *MemStore
	prefix   string
	section  Section
	minRev   int64
	events   chan Event
	stopOnce sync.Once
}

var _ Watcher = (*memWatcher)(nil)

func (w *memWatcher) Events() <-chan Event { return w.events }

func (w *memWatcher) Stop() { w.store.removeWatcher(w) }

// Callers must hold the store lock.
func (w *memWatcher) closeEvents() {
	w.stopOnce.Do(func() { close(w.events) })
}

func (w *memWatcher) send(ev Event) bool {
	select {
	case w.events <- ev:
		return true
	default:
		return false
	}
}

func copyRecord(rec *Record) *Record {
	if rec == nil {
		return nil
	}
	out := *rec
	out.Data = append([]byte(nil), rec.Data...)
	return &out
}

// matches asks whether the key belongs to the watcher's collection. It goes
// through ParseKey rather than comparing key prefixes so runtime kinds, whose
// records sit one group and version deeper, are matched too.
func (w *memWatcher) matches(key string) bool {
	_, section, ok := ParseKey(w.prefix, key)
	return ok && section == w.section
}

var _ BackupStore = (*MemStore)(nil)

// Dump returns every record under the territory root, ordered by key.
func (s *MemStore) Dump(_ context.Context) ([]Record, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.closed {
		return nil, fmt.Errorf("storage: store is closed")
	}
	prefix := RootPrefix + "/"
	keys := make([]string, 0, len(s.records))
	for key := range s.records {
		if strings.HasPrefix(key, prefix) {
			keys = append(keys, key)
		}
	}
	slices.Sort(keys)
	out := make([]Record, 0, len(keys))
	for _, key := range keys {
		out = append(out, *copyRecord(s.records[key]))
	}
	return out, nil
}

// PutRaw restores one record at a full key, replacing what is there.
func (s *MemStore) PutRaw(_ context.Context, key string, data []byte) error {
	if err := ValidateRawKey(key); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return fmt.Errorf("storage: store is closed")
	}
	existing, existed := s.records[key]
	createRevision := int64(0)
	if existed {
		createRevision = existing.CreateRevision
	}
	s.revision++
	s.records[key] = &Record{
		Key:            key,
		Data:           append([]byte(nil), data...),
		Revision:       s.revision,
		CreateRevision: createRevision,
	}
	// A restore is a write like any other: watchers see the record appear or
	// change, so controllers pick the restored objects up.
	eventType := EventAdded
	if existed {
		eventType = EventModified
	}
	s.publishLocked(key, Event{Type: eventType, Record: copyRecord(s.records[key])})
	return nil
}

// DeleteAll removes every record under the territory root.
func (s *MemStore) DeleteAll(_ context.Context) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return 0, fmt.Errorf("storage: store is closed")
	}
	prefix := RootPrefix + "/"
	keys := make([]string, 0, len(s.records))
	for key := range s.records {
		if strings.HasPrefix(key, prefix) {
			keys = append(keys, key)
		}
	}
	slices.Sort(keys)
	var count int64
	for _, key := range keys {
		existing := s.records[key]
		delete(s.records, key)
		s.revision++
		s.publishLocked(key, Event{
			Type:     EventDeleted,
			Record:   &Record{Key: key, Revision: s.revision, CreateRevision: existing.CreateRevision},
			PrevData: append([]byte(nil), existing.Data...),
		})
		count++
	}
	return count, nil
}
