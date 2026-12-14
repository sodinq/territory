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

// ErrNotImplemented is returned by a runtime capability that a milestone has
// not built yet. The agent reports it as the allocation's failure reason
// instead of crashing.
var ErrNotImplemented = errors.New("runtime: not implemented")

type PrepareRequest struct {
	// Allocation is the spec being started. Runtimes must treat it as
	// read-only.
	Allocation  *v1alpha1.Allocation
	WorkDir     string
	ArtifactDir string
	RuntimeDir  string
	NodeLabels  map[string]string
}

type LaunchSpec struct {
	// Command is the argv to execute. Command[0] must be an absolute path
	// or a name resolvable through Env's PATH.
	Command []string
	Dir     string
	// Env is the complete environment; it replaces the agent's
	// environment rather than extending it, so a runtime cannot leak agent
	// credentials into a game server.
	Env          []string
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

// Runtime is the agent-side extension contract.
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

func (r *Registry) Get(name string) (Runtime, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	rt, ok := r.runtimes[name]
	if !ok {
		return nil, fmt.Errorf("runtime: %q is not available on this node", name)
	}
	return rt, nil
}

// Names lists the registered runtime IDs in stable order. The agent reports
// this list to the control plane on registration, and the scheduler uses it
// to place workloads only on nodes that can run them.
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
