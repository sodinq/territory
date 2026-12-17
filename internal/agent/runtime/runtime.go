// Package runtime is the agent-side contract for Minecraft runtimes: prepare a
// replica's directory and return the command to run.
//
// 0.1 runs these in-process; 0.2 moves the same interface behind gRPC
// (proto/territory/runtime/v1), so implementations must not share state with
// the agent.
package runtime

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/sodinq/territory/api/v1alpha1"
)

var ErrNotImplemented = errors.New("runtime: not implemented")

type PrepareRequest struct {
	Allocation  *v1alpha1.Allocation
	WorkDir     string
	ArtifactDir string
	RuntimeDir  string
	NodeLabels  map[string]string
}

type LaunchSpec struct {
	Command []string
	Dir     string
	// Env is the complete environment; it replaces the agent's
	// environment rather than extending it, so a runtime cannot leak agent
	// credentials into a game server.
	Env []string
	// ReadyAddress, when set (host:port), is dialled until it accepts: the
	// process counts as serving once the port is open, not once it forked.
	ReadyAddress string
	ReadyTimeout time.Duration
	StopTimeout  time.Duration
	Artifacts    []Artifact
}

type Artifact struct {
	Path      string
	SHA256    string
	SizeBytes int64
}

type StopRequest struct {
	Allocation *v1alpha1.Allocation
	WorkDir    string
	PID        int32
	Graceful   bool
}

type CleanupRequest struct {
	Allocation *v1alpha1.Allocation
	WorkDir    string
	PurgeData  bool
}

type Runtime interface {
	Name() string
	Version() string
	// Prepare materialises the replica and returns how to launch it. It
	// must be idempotent: a retry after a partial failure may not corrupt
	// an existing world.
	Prepare(ctx context.Context, req PrepareRequest) (*LaunchSpec, error)
	Stop(ctx context.Context, req StopRequest) error
	Cleanup(ctx context.Context, req CleanupRequest) error
}

type Registry struct {
	mu       sync.RWMutex
	runtimes map[string]Runtime
}

func NewRegistry() *Registry {
	return &Registry{runtimes: make(map[string]Runtime)}
}

func (r *Registry) Register(rt Runtime) error {
	if rt == nil {
		return errors.New("runtime: cannot register a nil runtime")
	}
	name := rt.Name()
	if name == "" {
		return errors.New("runtime: cannot register a runtime with an empty name")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, exists := r.runtimes[name]; exists {
		return fmt.Errorf("runtime: %q is already registered", name)
	}
	r.runtimes[name] = rt
	return nil
}

// RegisterOrReplace is Register for runtimes that may supersede an existing
// one: a runtime extension installed on the node takes over its runtime ID
// from the built-in implementation.
func (r *Registry) RegisterOrReplace(rt Runtime) error {
	if rt == nil {
		return errors.New("runtime: cannot register a nil runtime")
	}
	name := rt.Name()
	if name == "" {
		return errors.New("runtime: cannot register a runtime with an empty name")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.runtimes[name] = rt
	return nil
}

func (r *Registry) Get(name string) (Runtime, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	rt, ok := r.runtimes[name]
	if !ok {
		return nil, fmt.Errorf("runtime: %q is not available on this node", name)
	}
	return rt, nil
}

// Remove unregisters a runtime; an unknown name is a no-op.
func (r *Registry) Remove(name string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.runtimes, name)
}

func (r *Registry) Names() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	names := make([]string, 0, len(r.runtimes))
	for name := range r.runtimes {
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}
