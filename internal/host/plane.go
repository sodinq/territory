package host

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"sync"
	"time"

	"go.uber.org/zap"

	"github.com/sodinq/territory/api/v1"
	"github.com/sodinq/territory/internal/extension"
	"github.com/sodinq/territory/internal/resource"
	"github.com/sodinq/territory/internal/storage"
)

// ControlPlane supervises the extensions that run beside the control plane:
// every Extension with platform ControlPlane gets a host started from its
// installed package directory, and the process state is written back to the
// Extension's status as it comes and goes.
type ControlPlane struct {
	Resources *resource.Client
	Store     *extension.Store
	// RunAs names an unprivileged user for control-plane extension processes;
	// empty keeps the current user.
	RunAs string
	// SocketDir defaults to <store dir>/.run, a hidden directory the package
	// scanner ignores.
	SocketDir string
	Logger    *zap.Logger

	HandshakeTimeout time.Duration
	StopTimeout      time.Duration
	RestartBaseDelay time.Duration
	RestartMaxDelay  time.Duration

	mu      sync.Mutex
	running map[string]*planeExtension
}

type planeExtension struct {
	name              string
	version           string
	generation        int64
	manifest          *extension.Manifest
	runCtx            context.Context
	controllerStarted bool
	host              *Host
	cancel            context.CancelFunc
	done              chan struct{}
	stopOnce          sync.Once
}

func (p *planeExtension) stop() {
	p.stopOnce.Do(func() {
		p.cancel()
		<-p.done
	})
}

// Run reconciles ControlPlane extensions until ctx is cancelled: list, watch,
// and restart the loop when the watch closes so a missed event is picked up
// by the next list. Every process is stopped before Run returns.
func (c *ControlPlane) Run(ctx context.Context) error {
	if c.Resources == nil || c.Store == nil {
		return errors.New("host: ControlPlane needs Resources and Store")
	}
	if c.Logger == nil {
		c.Logger = zap.NewNop()
	}
	if c.SocketDir == "" {
		c.SocketDir = filepath.Join(c.Store.Dir(), ".run")
	}
	c.mu.Lock()
	if c.running == nil {
		c.running = map[string]*planeExtension{}
	}
	c.mu.Unlock()
	defer c.stopAll()

	var after int64
	for {
		if ctx.Err() != nil {
			return nil
		}
		snapshots, err := c.Resources.List(ctx, v1.KindExtension, resource.ListOptions{})
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			c.Logger.Warn("list extensions", zap.Error(err))
			if !sleepCtx(ctx, time.Second) {
				return nil
			}
			continue
		}
		present := make(map[string]bool, len(snapshots))
		for _, snap := range snapshots {
			present[snap.Name()] = true
			if snap.Revision > after {
				after = snap.Revision
			}
		}
		c.stopGone(present)
		for name := range present {
			c.reconcile(ctx, name)
		}

		events, stop, err := c.Resources.Watch(ctx, v1.KindExtension, resource.WatchOptions{AfterRevision: after})
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			c.Logger.Warn("watch extensions", zap.Error(err))
			if !sleepCtx(ctx, time.Second) {
				return nil
			}
			continue
		}
	watchLoop:
		for {
			select {
			case <-ctx.Done():
				stop()
				return nil
			case event, ok := <-events:
				if !ok {
					stop()
					break watchLoop
				}
				if event.Snapshot != nil && event.Snapshot.Revision > after {
					after = event.Snapshot.Revision
				}
				if name := extensionEventName(event); name != "" {
					c.reconcile(ctx, name)
				}
			}
		}
		if !sleepCtx(ctx, 100*time.Millisecond) {
			return nil
		}
	}
}

func extensionEventName(event resource.Event) string {
	if event.Snapshot != nil && event.Snapshot.Object != nil {
		return event.Snapshot.Name()
	}
	if event.Prev != nil {
		return event.Prev.GetObjectMeta().GetName()
	}
	return ""
}

func (c *ControlPlane) reconcile(ctx context.Context, name string) {
	snapshot, err := c.Resources.Get(ctx, v1.KindExtension, name)
	if err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			c.stopOne(name)
			return
		}
		c.Logger.Warn("get extension", zap.String("extension", name), zap.Error(err))
		return
	}
	object, ok := snapshot.Object.(*v1.Extension)
	if !ok {
		return
	}
	if object.DeletionTimestamp != nil || object.Spec.Platform != v1.PlatformControlPlane {
		c.stopOne(name)
		return
	}
	generation := object.Generation
	manifest := extension.FromAPI(object.Spec.Manifest)
	if manifest == nil {
		c.stopOne(name)
		c.degrade(ctx, name, generation, "Invalid", errors.New("spec.manifest is missing"))
		return
	}
	if err := manifest.Validate(); err != nil {
		c.stopOne(name)
		c.degrade(ctx, name, generation, "Invalid", err)
		return
	}
	if manifest.ID != name {
		c.stopOne(name)
		c.degrade(ctx, name, generation, "Invalid", fmt.Errorf("manifest id %q does not match the extension name", manifest.ID))
		return
	}
	version := object.Spec.Version

	c.mu.Lock()
	current := c.running[name]
	c.mu.Unlock()
	if current != nil && current.version == version && current.generation == generation {
		return
	}
	c.stopOne(name)

	runCtx, cancel := context.WithCancel(ctx)
	entry := &planeExtension{name: name, version: version, generation: generation, manifest: manifest, runCtx: runCtx}
	extensionHost, err := New(Options{
		PackageDir:       c.Store.VersionDir(name, version),
		Manifest:         manifest,
		SocketDir:        c.SocketDir,
		Logger:           c.Logger,
		Controller:       len(manifest.Resources) > 0,
		Resources:        c.Resources,
		RunAs:            c.RunAs,
		HandshakeTimeout: c.HandshakeTimeout,
		StopTimeout:      c.StopTimeout,
		RestartBaseDelay: c.RestartBaseDelay,
		RestartMaxDelay:  c.RestartMaxDelay,
		OnStatus: func(status Status) {
			c.recordStatus(ctx, entry, status)
			if status.Phase == v1.ExtensionPhaseRunning {
				c.startController(entry)
			}
		},
	})
	if err != nil {
		cancel()
		c.degrade(ctx, name, generation, "StartFailed", err)
		return
	}
	entry.host = extensionHost
	entry.cancel = cancel
	entry.done = make(chan struct{})
	c.mu.Lock()
	c.running[name] = entry
	c.mu.Unlock()
	c.Logger.Info("starting control-plane extension",
		zap.String("extension", name), zap.String("version", version))
	go func() {
		defer close(entry.done)
		if err := extensionHost.Run(runCtx); err != nil {
			c.Logger.Warn("control-plane extension host ended", zap.String("extension", name), zap.Error(err))
		}
	}()
}

// startController begins the reconcile loop for a controller extension once
// its process has passed the handshake: it watches the kinds the manifest
// declares and applies the writes the extension answers, within the kinds
// and the resources.write grant the manifest carries.
func (c *ControlPlane) startController(entry *planeExtension) {
	if len(entry.manifest.Resources) == 0 {
		return
	}
	c.mu.Lock()
	if entry.controllerStarted || c.running[entry.name] != entry {
		c.mu.Unlock()
		return
	}
	entry.controllerStarted = true
	c.mu.Unlock()
	client, ok := entry.host.Controller()
	if !ok {
		return
	}
	allowed := map[string]bool{}
	for _, block := range entry.manifest.Resources {
		if kind, err := c.Resources.Registry().ByResource(block.Group, block.Version, block.Plural); err == nil {
			allowed[kind.Kind] = true
		}
	}
	for _, write := range entry.manifest.Writes {
		allowed[write] = true
	}
	loop := &controllerLoop{
		resources:    c.Resources,
		manifest:     entry.manifest,
		client:       client,
		allowedKinds: allowed,
		logger:       c.Logger,
	}
	go loop.run(entry.runCtx)
}

// recordStatus writes a host transition back to the Extension object, unless
// the process that reported it has since been replaced.
func (c *ControlPlane) recordStatus(ctx context.Context, entry *planeExtension, status Status) {
	c.mu.Lock()
	current := c.running[entry.name]
	c.mu.Unlock()
	if current != entry {
		return
	}
	ready := v1.Condition{
		Type:               v1.ConditionReady,
		Status:             v1.ConditionTrue,
		Reason:             status.Reason,
		Message:            status.Message,
		ObservedGeneration: entry.generation,
	}
	if status.Phase == v1.ExtensionPhaseDegraded || status.Phase == v1.ExtensionPhaseFailed {
		ready.Status = v1.ConditionFalse
	}
	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	c.writeStatus(writeCtx, entry.name, v1.ExtensionStatus{
		Phase:              status.Phase,
		ObservedGeneration: entry.generation,
		Message:            status.Message,
		Conditions:         []v1.Condition{ready},
	})
}

func (c *ControlPlane) degrade(ctx context.Context, name string, generation int64, reason string, cause error) {
	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	c.writeStatus(writeCtx, name, v1.ExtensionStatus{
		Phase:              v1.ExtensionPhaseDegraded,
		ObservedGeneration: generation,
		Message:            cause.Error(),
		Conditions: []v1.Condition{{
			Type:               v1.ConditionReady,
			Status:             v1.ConditionFalse,
			Reason:             reason,
			Message:            cause.Error(),
			ObservedGeneration: generation,
		}},
	})
}

func (c *ControlPlane) writeStatus(ctx context.Context, name string, want v1.ExtensionStatus) {
	snapshot, err := c.Resources.Get(ctx, v1.KindExtension, name)
	if err != nil {
		return
	}
	object, ok := snapshot.Object.(*v1.Extension)
	if !ok || object.Spec.Platform != v1.PlatformControlPlane || object.DeletionTimestamp != nil {
		return
	}
	// The spec moved on while the status was on its way: the newer reconcile
	// owns the object's status now.
	if want.ObservedGeneration != 0 && object.Generation != want.ObservedGeneration {
		return
	}
	if reflect.DeepEqual(object.Status, want) {
		return
	}
	object.Status = want
	if _, err := c.Resources.UpdateStatus(ctx, object, resource.AnyStatusRevision); err != nil {
		c.Logger.Warn("record extension status", zap.String("extension", name), zap.Error(err))
	}
}

func (c *ControlPlane) stopGone(present map[string]bool) {
	c.mu.Lock()
	var gone []string
	for name := range c.running {
		if !present[name] {
			gone = append(gone, name)
		}
	}
	c.mu.Unlock()
	for _, name := range gone {
		c.stopOne(name)
	}
}

func (c *ControlPlane) stopOne(name string) {
	c.mu.Lock()
	entry := c.running[name]
	delete(c.running, name)
	c.mu.Unlock()
	if entry != nil {
		entry.stop()
	}
}

func (c *ControlPlane) stopAll() {
	c.mu.Lock()
	running := make([]*planeExtension, 0, len(c.running))
	for name, entry := range c.running {
		running = append(running, entry)
		delete(c.running, name)
	}
	c.mu.Unlock()
	for _, entry := range running {
		entry.stop()
	}
}

func sleepCtx(ctx context.Context, delay time.Duration) bool {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}
