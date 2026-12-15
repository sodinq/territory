// Package paper implements the minecraft.paper runtime.
package paper

import (
	"context"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"go.uber.org/zap"

	"github.com/sodinq/territory/api/v1alpha1"
	"github.com/sodinq/territory/internal/agent/runtime"
	"github.com/sodinq/territory/internal/quantity"
)

const (
	Name                 = "minecraft.paper"
	Version              = "0.1.0-dev"
	DefaultMinecraftPort = 25565
)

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
	if spec.Runtime != Name {
		return nil, fmt.Errorf("paper: prepare: allocation asks for runtime %q", spec.Runtime)
	}
	if err := validate(spec); err != nil {
		return nil, err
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

	if err := os.MkdirAll(filepath.Join(workDir, LogsDir), 0o750); err != nil {
		return nil, fmt.Errorf("paper: prepare: create log directory: %w", err)
	}
	if err := writeEULA(workDir); err != nil {
		return nil, err
	}
	port := effectivePort(spec)
	if err := writeProperties(workDir, spec, port); err != nil {
		return nil, err
	}

	return &runtime.LaunchSpec{
		Command:      command(javaPath, jarPath, spec),
		Dir:          workDir,
		Env:          env(spec, req.Allocation.GetObjectMeta().Name),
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

// heapBytes parses spec.java.memory, returning 0 when it is unset.
func heapBytes(spec v1alpha1.AllocationSpec) int64 {
	if spec.Java.Memory == "" {
		return 0
	}
	bytes, err := quantity.ParseBytes(string(spec.Java.Memory))
	if err != nil {
		return 0
	}
	return bytes
}

func validate(spec v1alpha1.AllocationSpec) error {
	if spec.Java.Memory != "" {
		if _, err := quantity.ParseBytes(string(spec.Java.Memory)); err != nil {
			return fmt.Errorf("paper: spec.java.memory: %w", err)
		}
	}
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

// writeEULA records EULA acceptance; the runtime refuses to start otherwise.
func writeEULA(workDir string) error {
	path := filepath.Join(workDir, EULAText)
	if _, err := os.Stat(path); err == nil {
		return nil
	}
	if err := os.WriteFile(path, []byte("# Accepted by territory (spec.server.eula=true)\neula=true\n"), 0o644); err != nil {
		return fmt.Errorf("paper: prepare: write %s: %w", EULAText, err)
	}
	return nil
}

// writeProperties merges the generated keys with the user's, user values
// winning, and leaves an existing file alone if nothing changed.
func writeProperties(workDir string, spec v1alpha1.AllocationSpec, port int32) error {
	path := filepath.Join(workDir, PropertiesFile)
	existing, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("paper: prepare: read %s: %w", PropertiesFile, err)
	}

	generated := map[string]string{
		"server-port": strconv.Itoa(int(port)),
		"level-name":  worldName(spec),
	}
	if spec.Server.MOTD != "" {
		generated["motd"] = spec.Server.MOTD
	}
	merged := parseProperties(string(existing))
	maps.Copy(merged, spec.Server.Properties)
	// Generated keys fill gaps; explicit properties above already won.
	for key, value := range generated {
		if _, set := merged[key]; !set {
			merged[key] = value
		}
	}
	rendered := renderProperties(merged)
	if rendered == string(existing) {
		return nil
	}
	if err := os.WriteFile(path, []byte(rendered), 0o644); err != nil {
		return fmt.Errorf("paper: prepare: write %s: %w", PropertiesFile, err)
	}
	return nil
}

func worldName(spec v1alpha1.AllocationSpec) string {
	if spec.Server.WorldName != "" {
		return spec.Server.WorldName
	}
	return "world"
}

func effectivePort(spec v1alpha1.AllocationSpec) int32 {
	if spec.Server.Port != 0 {
		return spec.Server.Port
	}
	if spec.Network.Port != 0 {
		return spec.Network.Port
	}
	return DefaultMinecraftPort
}

// parseProperties reads the key=value lines Minecraft writes, ignoring
// comments and blank lines.
func parseProperties(content string) map[string]string {
	out := map[string]string{}
	for line := range strings.SplitSeq(content, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if key, value, found := strings.Cut(line, "="); found {
			out[strings.TrimSpace(key)] = strings.TrimSpace(value)
		}
	}
	return out
}

func renderProperties(properties map[string]string) string {
	keys := make([]string, 0, len(properties))
	for key := range properties {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	var builder strings.Builder
	builder.WriteString("# Written by territory; edit the workload, not this file.\n")
	for _, key := range keys {
		builder.WriteString(key)
		builder.WriteString("=")
		builder.WriteString(properties[key])
		builder.WriteString("\n")
	}
	return builder.String()
}

// command assembles the JVM argv for a replica. The heap is passed in bytes:
// the JVM accepts -Xmx2G but not the manifest's -Xmx2Gi.
func command(javaPath, jarPath string, spec v1alpha1.AllocationSpec) []string {
	args := []string{javaPath}
	if heap := heapBytes(spec); heap > 0 {
		size := strconv.FormatInt(heap, 10)
		args = append(args, "-Xms"+size, "-Xmx"+size)
	}
	args = append(args, spec.Java.Flags...)
	args = append(args, "-jar", jarPath, "nogui")
	return args
}

// env is the complete child environment; the agent's own credentials are never
// inherited.
func env(spec v1alpha1.AllocationSpec, allocationName string) []string {
	port := effectivePort(spec)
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
