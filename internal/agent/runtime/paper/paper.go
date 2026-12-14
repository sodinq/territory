// Package paper implements the minecraft.paper runtime: resolve the server
// artifact, materialise eula.txt / server.properties / world, and return the
// JVM command.
//
// TODO(T11): downloader, Java locator, workdir materialisation.
package paper

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/sodinq/territory/api/v1alpha1"
	"github.com/sodinq/territory/internal/agent/runtime"
)

const Name = "minecraft.paper"

const Version = "0.1.0-dev"

// DefaultMinecraftPort is the port a server uses when none is specified.
const DefaultMinecraftPort = 25565

const (
	ServerJar      = "server.jar"
	EULAText       = "eula.txt"
	PropertiesFile = "server.properties"
	LogsDir        = "logs"
)

type Runtime struct {
	Downloader  Downloader
	JavaLocator JavaLocator
}

var _ runtime.Runtime = (*Runtime)(nil)

type Downloader interface {
	Download(ctx context.Context, minecraftVersion, destDir string) (string, error)
}

type JavaLocator interface {
	Locate(ctx context.Context, major string) (string, error)
}

func (*Runtime) Name() string { return Name }

func (*Runtime) Version() string { return Version }

// Prepare implements runtime.Runtime.
//
// Validate-then-act order matters here: every rejected configuration is
// rejected before a single byte is downloaded, so a bad manifest never
// leaves a half-provisioned world behind.
func (r *Runtime) Prepare(ctx context.Context, req runtime.PrepareRequest) (*runtime.LaunchSpec, error) {
	if req.Allocation == nil {
		return nil, fmt.Errorf("paper: prepare: no allocation")
	}
	spec := req.Allocation.Spec
	if spec.Runtime != Name {
		return nil, fmt.Errorf("paper: prepare: allocation asks for runtime %q", spec.Runtime)
	}
	if err := validate(spec); err != nil {
		return nil, err
	}
	if req.WorkDir == "" {
		return nil, fmt.Errorf("paper: prepare: no working directory")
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
		located, err := r.JavaLocator.Locate(ctx, javaMajor)
		if err != nil {
			return nil, fmt.Errorf("paper: prepare: locate java %s: %w", javaMajor, err)
		}
		javaPath = located
	}

	// TODO(T11): write eula.txt, server.properties (from
	// spec.Server.Properties plus generated keys), and the world name
	// before returning the launch spec.
	jarPath, err := r.Downloader.Download(ctx, spec.Server.Version, req.ArtifactDir)
	if err != nil {
		return nil, fmt.Errorf("paper: prepare: download server %s: %w", spec.Server.Version, err)
	}

	return &runtime.LaunchSpec{
		Command:      r.command(javaPath, jarPath, spec),
		Dir:          req.WorkDir,
		Env:          env(spec, req.Allocation.GetObjectMeta().Name),
		ReadyTimeout: 5 * time.Minute,
		StopTimeout:  30 * time.Second,
		Artifacts:    []runtime.Artifact{{Path: jarPath}},
	}, nil
}

// Paper stops cleanly on SIGTERM when its console is attached; the
// supervisor sends signals, so this only needs to cover runtime-specific
// pre-shutdown work such as flushing plugin data.
func (r *Runtime) Stop(_ context.Context, _ runtime.StopRequest) error {
	// TODO(T11): issue a graceful save/stop on the server console when the
	// supervisor owns stdin, then wait for the process to exit.
	return nil
}

func (r *Runtime) Cleanup(_ context.Context, req runtime.CleanupRequest) error {
	// TODO(T11): remove cached world locks and, when PurgeData is set,
	// delete the working directory. Artifacts are shared and never
	// deleted here.
	_ = req
	return nil
}

func validate(spec v1alpha1.AllocationSpec) error {
	if strings.TrimSpace(spec.Server.Version) == "" {
		return fmt.Errorf("paper: spec.server.version is required")
	}
	if !spec.Server.EULA {
		return fmt.Errorf("paper: spec.server.eula must be true to start a server")
	}
	if port := spec.Server.Port; port < 0 || port > 65535 {
		return fmt.Errorf("paper: spec.server.port %d is out of range", port)
	}
	return nil
}

func (r *Runtime) command(javaPath, jarPath string, spec v1alpha1.AllocationSpec) []string {
	args := []string{javaPath}
	if memory := spec.Java.Memory; memory != "" {
		heap := "-Xms" + string(memory)
		args = append(args, heap, "-Xmx"+string(memory))
	}
	args = append(args, spec.Java.Flags...)
	args = append(args, "-jar", jarPath, "nogui")
	return args
}

// env builds the process environment. The agent's own credentials are never
// inherited.
func env(spec v1alpha1.AllocationSpec, allocationName string) []string {
	port := spec.Server.Port
	if port == 0 {
		port = DefaultMinecraftPort
	}
	return []string{
		"PATH=/usr/local/bin:/usr/bin:/bin",
		"TERRITORY_ALLOCATION=" + allocationName,
		"TERRITORY_MINECRAFT_VERSION=" + spec.Server.Version,
		fmt.Sprintf("TERRITORY_SERVER_PORT=%d", port),
	}
}

func WorkingDir(root, allocationName string) string {
	return filepath.Join(root, "workloads", allocationName)
}
