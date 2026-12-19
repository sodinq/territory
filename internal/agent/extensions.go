package agent

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"go.uber.org/zap"

	"github.com/sodinq/territory/api/v1"
	"github.com/sodinq/territory/internal/agent/runtime"
	"github.com/sodinq/territory/internal/client"
	"github.com/sodinq/territory/internal/extension"
	"github.com/sodinq/territory/internal/host"
)

// DefaultExtensionSyncInterval is how often the agent re-checks the control
// plane for Extension objects once it is running.
const DefaultExtensionSyncInterval = 15 * time.Second

// extensionManager owns every runtime extension process on the node. Two
// sources feed it: packages placed under the extensions directory by hand
// (local) and, when an API endpoint is configured, the Extension objects the
// control plane serves (managed). A control-plane entry takes an id over from
// a local package, and an uninstalled entry stops its process and removes the
// package directory; locally installed ids the control plane does not list are
// left alone.
// extensionReport is one extension host transition as sent to the control
// plane over the agent session.
type extensionReport struct {
	extensionID  string
	version      string
	phase        string
	reason       string
	message      string
	restartCount int32
	pid          int32
}

type extensionManager struct {
	dir       string
	socketDir string
	runAs     string
	store     *extension.Store
	// apis are the control-plane HTTP endpoints, tried in turn until one
	// answers; active is the last one that did.
	apis     []*client.Client
	apiIndex int
	active   *client.Client
	log      *zap.Logger
	runtimes *runtime.Registry
	report   func(extensionReport)

	mu      sync.Mutex
	local   map[string]*runningExtension
	managed map[string]*runningExtension
	closed  bool
}

type runningExtension struct {
	id      string
	version string
	host    *host.Host
	cancel  context.CancelFunc
	done    chan struct{}
}

func (r *runningExtension) stop() {
	r.cancel()
	<-r.done
}

// StartExtensions loads local packages and, when the API server is configured,
// starts syncing control-plane extensions. The returned function stops every
// process and waits for them to exit.
func (a *Agent) StartExtensions(ctx context.Context) (func(), error) {
	dir := a.cfg.ExtensionsDir
	if dir == "" {
		dir = filepath.Join(a.cfg.DataDir, "extensions")
	}
	store, err := extension.NewStore(dir)
	if err != nil {
		return nil, fmt.Errorf("agent: extensions directory %s: %w", dir, err)
	}
	manager := &extensionManager{
		dir:       dir,
		socketDir: filepath.Join(a.cfg.DataDir, "run", "extensions"),
		runAs:     a.cfg.ExtensionRunAs,
		store:     store,
		log:       a.log,
		runtimes:  a.runtimes,
		report:    a.recordExtensionReport,
		local:     map[string]*runningExtension{},
		managed:   map[string]*runningExtension{},
	}
	installed, err := host.Discover(dir)
	if err != nil {
		return nil, fmt.Errorf("agent: extensions in %s: %w", dir, err)
	}
	if err := manager.loadLocal(installed); err != nil {
		return nil, err
	}
	apiEndpoints := splitAPIEndpoints(a.cfg.APIServer)
	if len(apiEndpoints) == 0 {
		return func() { manager.close() }, nil
	}
	for _, endpoint := range apiEndpoints {
		apiClient, err := client.New(client.Config{
			Endpoint:   endpoint,
			CACertFile: a.cfg.CACertFile,
			CertFile:   a.cfg.CertFile,
			KeyFile:    a.cfg.KeyFile,
			Insecure:   a.cfg.Insecure,
			Timeout:    30 * time.Second,
		})
		if err != nil {
			manager.close()
			return nil, fmt.Errorf("agent: extension API client for %s: %w", endpoint, err)
		}
		manager.apis = append(manager.apis, apiClient)
	}

	interval := a.cfg.ExtensionSyncInterval
	if interval <= 0 {
		interval = DefaultExtensionSyncInterval
	}
	syncCtx, cancel := context.WithCancel(ctx)
	var wait sync.WaitGroup
	wait.Go(func() {
		timer := time.NewTimer(0)
		defer timer.Stop()
		for {
			select {
			case <-syncCtx.Done():
				return
			case <-timer.C:
			}
			if err := manager.Sync(syncCtx); err != nil && syncCtx.Err() == nil {
				a.log.Warn("extension sync failed", zap.Error(err))
			}
			timer.Reset(interval)
		}
	})
	return func() {
		cancel()
		wait.Wait()
		manager.close()
	}, nil
}

func (m *extensionManager) loadLocal(installed []host.Installed) error {
	for _, pkg := range host.Latest(installed) {
		if pkg.Manifest.Platform != "" && pkg.Manifest.Platform != "agent" {
			continue
		}
		running, err := m.start(pkg)
		if err != nil {
			return err
		}
		m.local[pkg.Manifest.ID] = running
		m.log.Info("starting runtime extension",
			zap.String("extension", pkg.Manifest.ID),
			zap.String("version", pkg.Manifest.Version),
			zap.String("dir", pkg.Dir))
	}
	return nil
}

func (m *extensionManager) start(pkg host.Installed) (*runningExtension, error) {
	extensionHost, err := host.New(host.Options{
		PackageDir: pkg.Dir,
		Manifest:   pkg.Manifest,
		SocketDir:  m.socketDir,
		RunAs:      m.runAs,
		Logger:     m.log,
		OnStatus:   m.statusLogger(pkg.Manifest.ID, pkg.Manifest.Version),
	})
	if err != nil {
		return nil, err
	}
	if err := m.runtimes.RegisterOrReplace(extensionHost.Proxy()); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	running := &runningExtension{
		id:      pkg.Manifest.ID,
		version: pkg.Manifest.Version,
		host:    extensionHost,
		cancel:  cancel,
		done:    make(chan struct{}),
	}
	go func() {
		defer close(running.done)
		if err := extensionHost.Run(ctx); err != nil {
			m.log.Warn("runtime extension host ended", zap.String("extension", running.id), zap.Error(err))
		}
	}()
	return running, nil
}

type desiredExtension struct {
	id      string
	version string
}

// Sync makes the node's managed extensions match the Extension objects on the
// control plane. It runs in the single sync goroutine; close waits for that
// goroutine before stopping anything, so the two never overlap.
func (m *extensionManager) Sync(ctx context.Context) error {
	if len(m.apis) == 0 {
		return nil
	}
	var list *client.List
	var lastErr error
	for offset := range m.apis {
		index := (m.apiIndex + offset) % len(m.apis)
		candidate := m.apis[index]
		result, err := candidate.ListQuery(ctx, "extensions", nil)
		if err == nil {
			list = result
			m.apiIndex = index
			m.active = candidate
			break
		}
		lastErr = err
	}
	if list == nil {
		return fmt.Errorf("list extensions: %w", lastErr)
	}
	desired := map[string]desiredExtension{}
	for _, raw := range list.Items {
		var object struct {
			Metadata struct {
				Name string `json:"name"`
			} `json:"metadata"`
			Spec struct {
				Version  string               `json:"version"`
				Platform v1.ExtensionPlatform `json:"platform"`
			} `json:"spec"`
		}
		if err := json.Unmarshal(raw, &object); err != nil {
			continue
		}
		if object.Spec.Platform != v1.PlatformAgent || object.Metadata.Name == "" || object.Spec.Version == "" {
			continue
		}
		desired[object.Metadata.Name] = desiredExtension{id: object.Metadata.Name, version: object.Spec.Version}
	}

	for id, running := range m.managed {
		if _, still := desired[id]; still {
			continue
		}
		running.stop()
		delete(m.managed, id)
		m.runtimes.Remove(id)
		if err := m.store.Remove(id); err != nil {
			m.log.Warn("could not remove extension package", zap.String("extension", id), zap.Error(err))
		}
		m.log.Info("runtime extension removed", zap.String("extension", id))
	}

	for _, want := range desired {
		if running, ok := m.managed[want.id]; ok && running.version == want.version {
			continue
		}
		installed, err := m.install(ctx, want.id, want.version)
		if err != nil {
			m.log.Warn("could not install extension",
				zap.String("extension", want.id), zap.String("version", want.version), zap.Error(err))
			continue
		}
		// The control plane owns this id now; a hand-placed copy steps aside.
		if running, ok := m.local[want.id]; ok {
			running.stop()
			delete(m.local, want.id)
		}
		if running, ok := m.managed[want.id]; ok {
			running.stop()
			delete(m.managed, want.id)
		}
		running, err := m.start(installed)
		if err != nil {
			m.log.Warn("could not start extension", zap.String("extension", want.id), zap.Error(err))
			continue
		}
		m.managed[want.id] = running
		m.log.Info("runtime extension updated",
			zap.String("extension", want.id), zap.String("version", want.version))
	}
	return nil
}

// install downloads one package version and writes it to the extensions
// directory. An identical version already on disk is reused.
func (m *extensionManager) install(ctx context.Context, id, version string) (host.Installed, error) {
	if m.active == nil {
		return host.Installed{}, fmt.Errorf("no control-plane API endpoint is reachable")
	}
	pkg, err := m.active.DownloadExtension(ctx, id, version)
	if err != nil {
		return host.Installed{}, err
	}
	manifest, err := extension.DecodeString(extension.ManifestFileName, pkg.Manifest)
	if err != nil {
		return host.Installed{}, err
	}
	if manifest.ID != id || manifest.Version != version {
		return host.Installed{}, fmt.Errorf("downloaded manifest is %s %s, want %s %s", manifest.ID, manifest.Version, id, version)
	}
	staging, err := m.store.Begin(id, version)
	if err != nil {
		return host.Installed{}, err
	}
	defer staging.Abort()
	for _, file := range pkg.Files {
		if err := staging.WriteFile(file.Name, bytes.NewReader(file.Content), 0o644); err != nil {
			return host.Installed{}, err
		}
	}
	committed, err := staging.Commit(pkg.Manifest, manifest.Entrypoint)
	if err != nil {
		return host.Installed{}, err
	}
	return host.Installed{Dir: committed.Dir, Manifest: manifest}, nil
}

// splitAPIEndpoints parses --api-server: one URL, or several separated by
// commas for failover.
func splitAPIEndpoints(raw string) []string {
	var endpoints []string
	for part := range strings.SplitSeq(raw, ",") {
		if part = strings.TrimSpace(part); part != "" {
			endpoints = append(endpoints, part)
		}
	}
	return endpoints
}

// close stops every extension process and waits for them to exit.
func (m *extensionManager) close() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return
	}
	m.closed = true
	for id, running := range m.local {
		running.stop()
		delete(m.local, id)
	}
	for id, running := range m.managed {
		running.stop()
		delete(m.managed, id)
	}
}

// recordExtensionReport keeps the latest report per extension and queues it
// for the session forwarder. The map is re-sent on every session so a
// reconnect restores the control plane's view.
func (a *Agent) recordExtensionReport(report extensionReport) {
	a.extensionMu.Lock()
	a.extensionState[report.extensionID] = report
	a.extensionMu.Unlock()
	select {
	case a.extensionReports <- report:
	default:
		a.log.Warn("dropping extension status report", zap.String("extension", report.extensionID))
	}
}

func (a *Agent) extensionReportSnapshot() []extensionReport {
	a.extensionMu.Lock()
	defer a.extensionMu.Unlock()
	out := make([]extensionReport, 0, len(a.extensionState))
	for _, report := range a.extensionState {
		out = append(out, report)
	}
	slices.SortFunc(out, func(x, y extensionReport) int { return cmp.Compare(x.extensionID, y.extensionID) })
	return out
}

func (m *extensionManager) statusLogger(id, version string) func(host.Status) {
	return func(status host.Status) {
		if m.report != nil {
			m.report(extensionReport{
				extensionID:  id,
				version:      version,
				phase:        string(status.Phase),
				reason:       status.Reason,
				message:      status.Message,
				restartCount: status.RestartCount,
				pid:          int32(status.PID),
			})
		}
		fields := []zap.Field{
			zap.String("extension", id),
			zap.String("phase", string(status.Phase)),
			zap.String("reason", status.Reason),
		}
		if status.Message != "" {
			fields = append(fields, zap.String("message", status.Message))
		}
		if status.Version != "" {
			fields = append(fields, zap.String("version", status.Version))
		}
		if status.Phase == v1.ExtensionPhaseDegraded || status.Phase == v1.ExtensionPhaseFailed {
			m.log.Warn("extension status", fields...)
			return
		}
		m.log.Info("extension status", fields...)
	}
}
