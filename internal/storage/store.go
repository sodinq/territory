package storage

import (
	"context"
	"errors"
	"time"
)

var (
	// ErrNotFound means the addressed record does not exist.
	ErrNotFound = errors.New("storage: record not found")
	// ErrAlreadyExists means a create-only write hit an existing record.
	ErrAlreadyExists = errors.New("storage: record already exists")
	// ErrConflict means a revision assertion failed: someone else wrote
	// the record since the caller read it.
	ErrConflict = errors.New("storage: revision conflict")
)

type Record struct {
	Key  string
	Data []byte
	// Revision is the etcd mod revision of this document. It is what
	// callers echo back in PutOptions / DeleteOptions to assert that
	// nobody wrote in between, and what the API server reports as
	// metadata.resourceVersion.
	Revision int64
	// CreateRevision is the etcd create revision, stable for the life of
	// the key. It is 0 for records that never existed (delete events).
	CreateRevision int64
}

type PutOptions struct {
	ExpectRevision int64
	CreateOnly     bool
	TTL            time.Duration
}

type DeleteOptions struct {
	// ExpectRevision, when non-zero, asserts the stored revision.
	ExpectRevision int64
}

type EventType string

const (
	EventAdded    EventType = "ADDED"
	EventModified EventType = "MODIFIED"
	EventDeleted  EventType = "DELETED"
)

type Event struct {
	Type     EventType
	Record   *Record
	PrevData []byte
}

type Watcher interface {
	Events() <-chan Event
	Stop()
}

// Store is the persistence interface for every territory resource.
//
// Implementations must be safe for concurrent use. The interface is small
// on purpose: it is the test seam that lets controllers, the scheduler and
// the agent transport be tested without etcd (see memstore.go).
type Store interface {
	Get(ctx context.Context, ref Ref) (*Record, error)
	List(ctx context.Context, list ListRef) ([]*Record, error)
	Put(ctx context.Context, ref Ref, data []byte, opts PutOptions) (*Record, error)
	Delete(ctx context.Context, ref Ref, opts DeleteOptions) error
	Watch(ctx context.Context, list ListRef, afterRevision int64) (Watcher, error)
	Close() error
}
