// Package paper implements the minecraft.paper runtime.
package paper

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"go.uber.org/zap"

	"github.com/sodinq/territory/internal/agent/runtime"
	"github.com/sodinq/territory/internal/agent/runtime/minecraft"
)

const (
	Name                 = "minecraft.paper"
	Version              = "0.1.0-dev"
	DefaultMinecraftPort = minecraft.DefaultPort
)

// The file names Paper shares with every Minecraft server; kept here so the
// package's tests and the runtime read them from one place.
const (
	ServerJar      = minecraft.ServerJar
	EULAText       = minecraft.EULAText
	PropertiesFile = minecraft.PropertiesFile
	LogsDir        = minecraft.LogsDir
)

type Runtime struct {
	Downloader  Downloader
	JavaLocator JavaLocator
}

var _ runtime.Runtime = (*Runtime)(nil)

type Downloader interface {
	Fetch(ctx context.Context, minecraftVersion, destDir string) (path, sha256 string, err error)
}

type JavaLocator interface {
	Locate(ctx context.Context, major string) (path string, found bool, err error)
}

func (*Runtime) Name() string    { return Name }
func (*Runtime) Version() string { return Version }

// Prepare validates the whole spec before touching the disk, then materialises
// eula.txt, server.properties, logs/ and the world, and returns the command.
// Existing world data is never overwritten.
func (r *Runtime) Prepare(ctx context.Context, req runtime.PrepareRequest) (*runtime.LaunchSpec, error) {
	if req.Allocation == nil {
		return nil, fmt.Errorf("paper: prepare: no allocation")
	}
	spec := req.Allocation.Spec
	if err := minecraft.ValidateSpec(spec, Name); err != nil {
		return nil, fmt.Errorf("paper: prepare: %w", err)
	}
	if req.WorkDir == "" {
		return nil, fmt.Errorf("paper: prepare: no working directory")
	}
	workDir, artifactDir := req.WorkDir, req.ArtifactDir
	if absolute, err := filepath.Abs(workDir); err == nil {
		workDir = absolute
	}
	if absolute, err := filepath.Abs(artifactDir); err == nil {
		artifactDir = absolute
	}
	if r.Downloader == nil {
		return nil, fmt.Errorf("paper: prepare: no artifact downloader configured: %w", runtime.ErrNotImplemented)
	}

	javaMajor := spec.Java.Version
	if javaMajor == "" {
		javaMajor = "21"
	}
	javaPath := "java"
	if r.JavaLocator != nil {
		located, found, err := r.JavaLocator.Locate(ctx, javaMajor)
		if err != nil {
			return nil, fmt.Errorf("paper: prepare: locate java %s: %w", javaMajor, err)
		}
		if found {
			javaPath = located
		}
	}

	jarPath, checksum, err := r.Downloader.Fetch(ctx, spec.Server.Version, artifactDir)
	if err != nil {
		return nil, fmt.Errorf("paper: prepare: download server %s: %w", spec.Server.Version, err)
	}

	port := minecraft.EffectivePort(spec)
	if err := minecraft.Materialise(workDir, spec, port); err != nil {
		return nil, fmt.Errorf("paper: prepare: %w", err)
	}

	return &runtime.LaunchSpec{
		Command:      minecraft.Command(javaPath, jarPath, spec),
		Dir:          workDir,
		Env:          minecraft.Env(spec, req.Allocation.GetObjectMeta().Name),
		ReadyAddress: fmt.Sprintf("127.0.0.1:%d", port),
		ReadyTimeout: 5 * time.Minute,
		StopTimeout:  30 * time.Second,
		Artifacts:    []runtime.Artifact{{Path: jarPath, SHA256: checksum}},
	}, nil
}

// Stop leaves signalling to the supervisor; Paper exits cleanly on SIGTERM.
func (r *Runtime) Stop(_ context.Context, _ runtime.StopRequest) error { return nil }

// Cleanup removes the replica's resources. The artifact cache is shared and
// never deleted here.
func (r *Runtime) Cleanup(_ context.Context, req runtime.CleanupRequest) error {
	if !req.PurgeData || req.WorkDir == "" {
		return nil
	}
	if err := os.RemoveAll(req.WorkDir); err != nil {
		return fmt.Errorf("paper: cleanup: remove %s: %w", req.WorkDir, err)
	}
	zap.NewNop().Debug("purged allocation directory", zap.String("workDir", req.WorkDir))
	return nil
}

// WorkingDir is where a replica's files live under the agent's data root.
func WorkingDir(root, allocationName string) string {
	return filepath.Join(root, "workloads", allocationName)
}
