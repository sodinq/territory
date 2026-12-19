// Package audit writes AuditRecord objects asynchronously so a mutation never
// waits for its trail. The queue is bounded; a full queue drops the record,
// logs an actionable warning and calls registered drop hooks (the API server
// increments a Prometheus counter there), so a burst can lose records but the
// loss is visible.
package audit

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"go.uber.org/zap"

	"github.com/sodinq/territory/api/v1"
	"github.com/sodinq/territory/internal/resource"
)

const (
	DefaultQueueSize = 1024
	writeTimeout     = 5 * time.Second
)

type Options struct {
	QueueSize int
	Logger    *zap.Logger
}

type Recorder struct {
	resources *resource.Client
	log       *zap.Logger
	queue     chan *v1.AuditRecord
	dropped   atomic.Int64

	hooksMu sync.Mutex
	hooks   []func()

	once sync.Once
	done chan struct{}
}

func NewRecorder(resources *resource.Client, opts Options) *Recorder {
	size := opts.QueueSize
	if size <= 0 {
		size = DefaultQueueSize
	}
	log := opts.Logger
	if log == nil {
		log = zap.NewNop()
	}
	r := &Recorder{
		resources: resources,
		log:       log,
		queue:     make(chan *v1.AuditRecord, size),
		done:      make(chan struct{}),
	}
	go r.run()
	return r
}

// AddDropHook registers a function called after any record is dropped.
func (r *Recorder) AddDropHook(hook func()) {
	if hook == nil {
		return
	}
	r.hooksMu.Lock()
	r.hooks = append(r.hooks, hook)
	r.hooksMu.Unlock()
}

// Record queues one record, returning false when the queue is full. A false
// return means the record was dropped and already counted and logged.
func (r *Recorder) Record(record *v1.AuditRecord) bool {
	if record == nil {
		return false
	}
	select {
	case r.queue <- record:
		return true
	default:
		r.drop(record, "audit queue is full")
		return false
	}
}

func (r *Recorder) Dropped() int64 { return r.dropped.Load() }

// Close stops accepting new records, drains what is queued and waits for the
// writer to finish. It is safe to call more than once.
func (r *Recorder) Close() {
	r.once.Do(func() {
		close(r.queue)
		<-r.done
	})
}

func (r *Recorder) run() {
	defer close(r.done)
	for record := range r.queue {
		ctx, cancel := context.WithTimeout(context.Background(), writeTimeout)
		if _, err := r.resources.Create(ctx, record); err != nil {
			cancel()
			r.drop(record, "audit record write failed: "+err.Error())
			continue
		}
		cancel()
	}
}

func (r *Recorder) drop(record *v1.AuditRecord, reason string) {
	r.dropped.Add(1)
	r.log.Warn("audit record dropped",
		zap.String("reason", reason),
		zap.String("user", record.Spec.User),
		zap.String("verb", record.Spec.Verb),
		zap.String("kind", record.Spec.Kind),
		zap.String("name", record.Spec.Name),
	)
	r.hooksMu.Lock()
	hooks := append([]func(){}, r.hooks...)
	r.hooksMu.Unlock()
	for _, hook := range hooks {
		hook()
	}
}

// NewRecord builds a record named by a sortable UnixNano timestamp plus a
// random suffix, so storage order is chronological. Outcome is derived from
// the HTTP status code.
func NewRecord(now time.Time, user, verb, kind, name string, code int, source, requestID, detail string) *v1.AuditRecord {
	outcome := v1.AuditOutcomeSuccess
	if code >= 400 {
		outcome = v1.AuditOutcomeFailure
	}
	record := &v1.AuditRecord{
		TypeMeta: v1.TypeMeta{APIVersion: v1.GroupVersion, Kind: v1.KindAuditRecord},
		Spec: v1.AuditRecordSpec{
			Time:      *v1.NewTimestamp(now),
			User:      user,
			Verb:      verb,
			Kind:      kind,
			Name:      name,
			Outcome:   outcome,
			Code:      code,
			Source:    source,
			RequestID: requestID,
			Detail:    detail,
		},
	}
	record.ObjectMeta.Name = RecordName(now)
	return record
}

// RecordName returns a DNS-1123 name that sorts by time.
func RecordName(now time.Time) string {
	var buf [4]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return fmt.Sprintf("%019d-00000000", now.UnixNano())
	}
	return fmt.Sprintf("%019d-%s", now.UnixNano(), hex.EncodeToString(buf[:]))
}
