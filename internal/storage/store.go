package storage

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

var (
	ErrNotFound      = errors.New("storage: record not found")
	ErrAlreadyExists = errors.New("storage: record already exists")
	ErrConflict      = errors.New("storage: revision conflict")
)

type Record struct {
	Key            string
	Data           []byte
	Revision       int64
	CreateRevision int64
}

type PutOptions struct {
	ExpectRevision int64
	CreateOnly     bool
	TTL            time.Duration
}

type DeleteOptions struct {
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

// Implementations must be safe for concurrent use. The interface is small
// on purpose: it is the test seam that lets controllers, the scheduler and
// the agent transport be tested without etcd (see memstore.go).
type Store interface {
	Get(ctx context.Context, ref Ref) (*Record, error)
	List(ctx context.Context, list ListRef) ([]*Record, error)
	Put(ctx context.Context, ref Ref, data []byte, opts PutOptions) (*Record, error)
	Delete(ctx context.Context, ref Ref, opts DeleteOptions) error
	// CreateAll writes every record or none: each must not exist yet. A failing
	// batch returns ErrAlreadyExists and leaves storage untouched.
	CreateAll(ctx context.Context, puts []TxnPut) ([]*Record, error)
	Watch(ctx context.Context, list ListRef, afterRevision int64) (Watcher, error)
	Close() error
}

// TxnPut is one record in an atomic batch create.
type TxnPut struct {
	Ref  Ref
	Data []byte
}

// BackupStore is implemented by stores that can export and restore every
// record under RootPrefix. Backup is not part of Store: callers that need it
// type-assert, and a store without it reports that backup is unsupported.
type BackupStore interface {
	// Dump returns every record under the territory root, ordered by key.
	Dump(ctx context.Context) ([]Record, error)
	// PutRaw writes one record at a full key under the territory root,
	// replacing any existing record there.
	PutRaw(ctx context.Context, key string, data []byte) error
	// DeleteAll removes every record under the territory root and reports
	// how many were removed.
	DeleteAll(ctx context.Context) (int64, error)
}

// ValidateRawKey checks that a backup record key is a territory record key;
// a restore must never write outside the /territory root.
func ValidateRawKey(key string) error {
	prefix := RootPrefix + "/"
	if !strings.HasPrefix(key, prefix) || len(key) <= len(prefix) {
		return fmt.Errorf("storage: key %q is outside %s/", key, RootPrefix)
	}
	return nil
}
