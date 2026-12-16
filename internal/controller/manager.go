// Package controller reconciles observed state towards desired state.
//
// Reconcilers are level-triggered: read current state, compute the difference,
// write only that. That is what lets any component restart at any moment.
package controller

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"go.uber.org/zap"

	"github.com/sodinq/territory/internal/metrics"
	"github.com/sodinq/territory/internal/resource"
	"github.com/sodinq/territory/internal/storage"
)

const (
	DefaultWorkers    = 2
	DefaultResync     = 5 * time.Minute
	DefaultRetryDelay = time.Second
	MaxRetryDelay     = 5 * time.Minute
)

type Request struct {
	Kind string
	Name string
}

func (r Request) String() string { return r.Kind + "/" + r.Name }

type Result struct {
	Requeue      bool
	RequeueAfter time.Duration
}

type Watch struct {
	Kind      string
	Section   storage.Section
	MapEvents func(ctx context.Context, ev resource.Event) []Request
}

type Reconciler interface {
	Name() string
	Watches() []Watch
	Reconcile(ctx context.Context, req Request) (Result, error)
}

type Manager struct {
	client      *resource.Client
	log         *zap.Logger
	workers     int
	resync      time.Duration
	retryDelay  time.Duration
	metrics     *metrics.Set
	reconcilers []Reconciler

	mu      sync.Mutex
	queues  map[string]chan reconcileItem
	retries map[string]*backoffState
}

type reconcileItem struct {
	request  Request
	attempts int32
}

type backoffState struct {
	delay time.Duration
	next  time.Time
}

type Options struct {
	Resources *resource.Client
	Logger    *zap.Logger
	Workers   int
	Resync    time.Duration
	Metrics   *metrics.Set
}

func NewManager(opts Options) (*Manager, error) {
	if opts.Resources == nil {
		return nil, errors.New("controller: Resources is required")
	}
	log := opts.Logger
	if log == nil {
		log = zap.NewNop()
	}
	workers := opts.Workers
	if workers <= 0 {
		workers = DefaultWorkers
	}
	resync := opts.Resync
	if resync == 0 {
		resync = DefaultResync
	}
	return &Manager{
		client:     opts.Resources,
		log:        log,
		workers:    workers,
		resync:     resync,
		retryDelay: DefaultRetryDelay,
		metrics:    opts.Metrics,
		queues:     make(map[string]chan reconcileItem),
		retries:    make(map[string]*backoffState),
	}, nil
}

func (m *Manager) Register(reconcilers ...Reconciler) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, reconciler := range reconcilers {
		if reconciler == nil {
			return errors.New("controller: cannot register a nil reconciler")
		}
		name := reconciler.Name()
		if _, exists := m.queues[name]; exists {
			return fmt.Errorf("controller: reconciler %q is already registered", name)
		}
		m.queues[name] = make(chan reconcileItem, 256)
		m.reconcilers = append(m.reconcilers, reconciler)
	}
	return nil
}

func (m *Manager) Run(ctx context.Context) error {
	m.mu.Lock()
	reconcilers := append([]Reconciler(nil), m.reconcilers...)
	m.mu.Unlock()
	if len(reconcilers) == 0 {
		return errors.New("controller: no reconcilers registered")
	}

	var wg sync.WaitGroup
	for _, reconciler := range reconcilers {
		wg.Go(func() {
			m.runReconciler(ctx, reconciler)
		})
	}
	m.log.Info("controllers running", zap.Int("count", len(reconcilers)))

	<-ctx.Done()
	wg.Wait()
	return nil
}

func (m *Manager) runReconciler(ctx context.Context, reconciler Reconciler) error {
	name := reconciler.Name()
	queue := m.queues[name]

	var wg sync.WaitGroup
	for _, watch := range reconciler.Watches() {
		events, stop, err := m.client.Watch(ctx, watch.Kind, resource.WatchOptions{Section: watch.Section})
		if err != nil {
			return fmt.Errorf("controller %s: watch %s: %w", name, watch.Kind, err)
		}
		wg.Go(func() {
			defer stop()
			m.pump(ctx, queue, watch, events)
		})
	}

	for _, watch := range reconciler.Watches() {
		wg.Go(func() {
			m.resyncLoop(ctx, queue, watch)
		})
	}

	for range m.workers {
		wg.Go(func() {
			m.worker(ctx, reconciler, queue)
		})
	}

	<-ctx.Done()
	wg.Wait()
	return nil
}

func (m *Manager) resyncLoop(ctx context.Context, queue chan<- reconcileItem, watch Watch) {
	ticker := time.NewTicker(m.resync)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			snapshots, err := m.client.List(ctx, watch.Kind, resource.ListOptions{})
			if err != nil {
				m.log.Warn("resync list failed", zap.String("kind", watch.Kind), zap.Error(err))
				continue
			}
			for _, snapshot := range snapshots {
				m.enqueue(ctx, queue, reconcileItem{request: Request{Kind: watch.Kind, Name: snapshot.Name()}})
			}
		}
	}
}

func (m *Manager) pump(ctx context.Context, queue chan<- reconcileItem, watch Watch, events <-chan resource.Event) {
	for {
		select {
		case <-ctx.Done():
			return
		case ev, ok := <-events:
			if !ok {
				return
			}
			requests := mapEvent(watch, ctx, ev)
			for _, request := range requests {
				m.enqueue(ctx, queue, reconcileItem{request: request})
			}
		}
	}
}

func mapEvent(watch Watch, ctx context.Context, ev resource.Event) []Request {
	if watch.MapEvents != nil {
		return watch.MapEvents(ctx, ev)
	}
	if ev.Snapshot == nil {
		return nil
	}
	return []Request{{Kind: watch.Kind, Name: ev.Snapshot.Name()}}
}

func (m *Manager) worker(ctx context.Context, reconciler Reconciler, queue chan reconcileItem) {
	for {
		select {
		case <-ctx.Done():
			return
		case item := <-queue:
			started := time.Now()
			result, err := reconciler.Reconcile(ctx, item.request)
			m.observeReconcile(reconciler.Name(), time.Since(started), err)
			if err != nil {
				m.scheduleRetry(ctx, queue, item, err, reconciler.Name())
				continue
			}
			m.clearRetry(item.request)
			if result.Requeue {
				m.enqueue(ctx, queue, reconcileItem{request: item.request})
			} else if result.RequeueAfter > 0 {
				m.enqueueAfter(ctx, queue, item.request, result.RequeueAfter)
			}
		}
	}
}

// observeReconcile records one reconcile run.
func (m *Manager) observeReconcile(name string, duration time.Duration, err error) {
	if m.metrics == nil {
		return
	}
	outcome := "ok"
	if err != nil {
		outcome = "error"
	}
	m.metrics.ReconcileTotal.WithLabelValues(name, outcome).Inc()
	m.metrics.ReconcileDurationSeconds.WithLabelValues(name).Observe(duration.Seconds())
}
func (m *Manager) enqueue(ctx context.Context, queue chan<- reconcileItem, item reconcileItem) {
	select {
	case queue <- item:
	case <-ctx.Done():
	}
}

func (m *Manager) enqueueAfter(ctx context.Context, queue chan<- reconcileItem, request Request, delay time.Duration) {
	go func() {
		timer := time.NewTimer(delay)
		defer timer.Stop()
		select {
		case <-ctx.Done():
		case <-timer.C:
			m.enqueue(ctx, queue, reconcileItem{request: request})
		}
	}()
}

func (m *Manager) scheduleRetry(ctx context.Context, queue chan<- reconcileItem, item reconcileItem, cause error, reconciler string) {
	m.mu.Lock()
	state, ok := m.retries[item.request.String()]
	if !ok {
		state = &backoffState{delay: m.retryDelay}
		m.retries[item.request.String()] = state
	} else {
		state.delay *= 2
		if state.delay > MaxRetryDelay {
			state.delay = MaxRetryDelay
		}
	}
	delay := state.delay
	item.attempts++
	m.mu.Unlock()

	m.log.Warn("reconcile failed",
		zap.String("reconciler", reconciler),
		zap.String("request", item.request.String()),
		zap.Int32("attempt", item.attempts),
		zap.Duration("retryIn", delay),
		zap.Error(cause),
	)
	m.enqueueAfter(ctx, queue, item.request, delay)
}

func (m *Manager) clearRetry(request Request) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.retries, request.String())
}
