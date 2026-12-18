// Package velocity implements the minecraft.velocity proxy runtime: Velocity
// from PaperMC's Fill API, configured with the backend servers a ProxyGroup
// puts in the allocation's extension config.
package velocity

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sodinq/territory/api/v1alpha1"
	"github.com/sodinq/territory/internal/agent/runtime"
	"github.com/sodinq/territory/internal/agent/runtime/minecraft"
	"github.com/sodinq/territory/internal/agent/runtime/papermc"
	"github.com/sodinq/territory/internal/quantity"
)

const (
	Name    = "minecraft.velocity"
	Version = "0.1.0"
	// DefaultAPI is PaperMC's Fill v3 endpoint; Velocity is published there
	// like Paper.
	DefaultAPI = papermc.DefaultAPI
	// ConfigFile is written into the proxy's working directory.
	ConfigFile = "velocity.toml"
)

type Runtime struct {
	Downloader  Downloader
	JavaLocator JavaLocator
}

var _ runtime.Runtime = (*Runtime)(nil)

type Downloader interface {
	Fetch(ctx context.Context, velocityVersion, destDir string) (path, sha256 string, err error)
}

type JavaLocator interface {
	Locate(ctx context.Context, major string) (path string, found bool, err error)
}

func (*Runtime) Name() string    { return Name }
func (*Runtime) Version() string { return Version }

// NewDownloader returns the Fill downloader for the velocity project.
func NewDownloader() Downloader { return NewDownloaderFor(DefaultAPI) }

// NewDownloaderFor is NewDownloader against another Fill endpoint (tests).
func NewDownloaderFor(apiURL string) Downloader {
	return &papermc.Downloader{APIURL: apiURL, Project: "velocity"}
}

type proxyConfig struct {
	Backends map[string]string `json:"backends"`
	Try      []string          `json:"try"`
}

// Prepare materialises the proxy: Velocity jar from the cache or Fill, and a
// velocity.toml whose bind address, MOTD and backend list come from the
// allocation and its minecraft.velocity extension config.
func (r *Runtime) Prepare(ctx context.Context, req runtime.PrepareRequest) (*runtime.LaunchSpec, error) {
	if req.Allocation == nil {
		return nil, fmt.Errorf("velocity: prepare: no allocation")
	}
	spec := req.Allocation.Spec
	if spec.Runtime != Name {
		return nil, fmt.Errorf("velocity: prepare: allocation asks for runtime %q", spec.Runtime)
	}
	if err := validate(spec); err != nil {
		return nil, fmt.Errorf("velocity: prepare: %w", err)
	}
	proxy, err := proxyConfigFrom(spec)
	if err != nil {
		return nil, fmt.Errorf("velocity: prepare: %w", err)
	}
	if req.WorkDir == "" {
		return nil, fmt.Errorf("velocity: prepare: no working directory")
	}
	workDir, artifactDir := req.WorkDir, req.ArtifactDir
	if absolute, err := filepath.Abs(workDir); err == nil {
		workDir = absolute
	}
	if absolute, err := filepath.Abs(artifactDir); err == nil {
		artifactDir = absolute
	}
	if r.Downloader == nil {
		return nil, fmt.Errorf("velocity: prepare: no artifact downloader configured: %w", runtime.ErrNotImplemented)
	}

	javaMajor := spec.Java.Version
	if javaMajor == "" {
		javaMajor = "21"
	}
	javaPath := "java"
	if r.JavaLocator != nil {
		located, found, err := r.JavaLocator.Locate(ctx, javaMajor)
		if err != nil {
			return nil, fmt.Errorf("velocity: prepare: locate java %s: %w", javaMajor, err)
		}
		if found {
			javaPath = located
		}
	}

	jarPath, checksum, err := r.Downloader.Fetch(ctx, spec.Server.Version, artifactDir)
	if err != nil {
		return nil, fmt.Errorf("velocity: prepare: download velocity %s: %w", spec.Server.Version, err)
	}

	port := minecraft.EffectivePort(spec)
	if err := writeConfig(workDir, spec, proxy, port); err != nil {
		return nil, fmt.Errorf("velocity: prepare: %w", err)
	}

	args := []string{javaPath}
	if heap := minecraft.HeapBytes(spec); heap > 0 {
		size := strconv.FormatInt(heap, 10)
		args = append(args, "-Xms"+size, "-Xmx"+size)
	}
	args = append(args, spec.Java.Flags...)
	args = append(args, "-jar", jarPath)
	return &runtime.LaunchSpec{
		Command:      args,
		Dir:          workDir,
		Env:          minecraft.Env(spec, req.Allocation.GetObjectMeta().Name),
		ReadyAddress: fmt.Sprintf("127.0.0.1:%d", port),
		ReadyTimeout: 5 * time.Minute,
		StopTimeout:  30 * time.Second,
		Artifacts:    []runtime.Artifact{{Path: jarPath, SHA256: checksum}},
	}, nil
}

// Stop leaves signalling to the supervisor; Velocity exits on SIGTERM.
func (r *Runtime) Stop(context.Context, runtime.StopRequest) error { return nil }

// Cleanup removes the proxy's working directory when asked; the shared jar
// cache is never deleted here.
func (r *Runtime) Cleanup(_ context.Context, req runtime.CleanupRequest) error {
	if !req.PurgeData || req.WorkDir == "" {
		return nil
	}
	if err := os.RemoveAll(req.WorkDir); err != nil {
		return fmt.Errorf("velocity: cleanup: remove %s: %w", req.WorkDir, err)
	}
	return nil
}

func validate(spec v1alpha1.AllocationSpec) error {
	if spec.Java.Memory != "" {
		if _, err := quantity.ParseBytes(string(spec.Java.Memory)); err != nil {
			return fmt.Errorf("spec.java.memory: %w", err)
		}
	}
	if strings.TrimSpace(spec.Server.Version) == "" {
		return fmt.Errorf("spec.server.version is required (the Velocity version, e.g. 4.4.1)")
	}
	if port := spec.Server.Port; port < 0 || port > 65535 {
		return fmt.Errorf("spec.server.port %d is out of range", port)
	}
	return nil
}

// proxyConfigFrom reads the backends and try order from the allocation's
// minecraft.velocity extension config; the ProxyGroup controller writes them
// there.
func proxyConfigFrom(spec v1alpha1.AllocationSpec) (proxyConfig, error) {
	requirement, ok := spec.Extensions[Name]
	if !ok || len(requirement.Config) == 0 {
		return proxyConfig{}, fmt.Errorf("spec.extensions[%q].config is required (backends, optional try)", Name)
	}
	raw, err := json.Marshal(requirement.Config)
	if err != nil {
		return proxyConfig{}, fmt.Errorf("encode extension config: %w", err)
	}
	var config proxyConfig
	if err := json.Unmarshal(raw, &config); err != nil {
		return proxyConfig{}, fmt.Errorf("decode extension config: %w", err)
	}
	if len(config.Backends) == 0 {
		return proxyConfig{}, fmt.Errorf("spec.extensions[%q].config.backends needs at least one server", Name)
	}
	for name, address := range config.Backends {
		if strings.TrimSpace(name) == "" || strings.TrimSpace(address) == "" {
			return proxyConfig{}, fmt.Errorf("spec.extensions[%q].config.backends entries need a name and an address", Name)
		}
	}
	if len(config.Try) == 0 {
		config.Try = make([]string, 0, len(config.Backends))
		for name := range config.Backends {
			config.Try = append(config.Try, name)
		}
		slices.Sort(config.Try)
	}
	for _, name := range config.Try {
		if _, known := config.Backends[name]; !known {
			return proxyConfig{}, fmt.Errorf("spec.extensions[%q].config.try lists %q, which is not in backends", Name, name)
		}
	}
	return config, nil
}

// writeConfig writes velocity.toml: the bind address and MOTD from the
// allocation, the servers and try order from the ProxyGroup.
func writeConfig(workDir string, spec v1alpha1.AllocationSpec, config proxyConfig, port int32) error {
	if err := os.MkdirAll(filepath.Join(workDir, minecraft.LogsDir), 0o750); err != nil {
		return fmt.Errorf("create log directory: %w", err)
	}
	var builder strings.Builder
	builder.WriteString("# Written by territory; edit the workload or ProxyGroup, not this file.\n")
	fmt.Fprintf(&builder, "bind = %q\n", fmt.Sprintf("0.0.0.0:%d", port))
	if spec.Server.MOTD != "" {
		fmt.Fprintf(&builder, "motd = %q\n", spec.Server.MOTD)
	}
	builder.WriteString("show-max-players = 500\n\n[servers]\n")
	names := make([]string, 0, len(config.Backends))
	for name := range config.Backends {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		fmt.Fprintf(&builder, "%q = %q\n", name, config.Backends[name])
	}
	builder.WriteString("\ntry = [")
	for i, name := range config.Try {
		if i > 0 {
			builder.WriteString(", ")
		}
		fmt.Fprintf(&builder, "%q", name)
	}
	builder.WriteString("]\n")
	path := filepath.Join(workDir, ConfigFile)
	if err := os.WriteFile(path, []byte(builder.String()), 0o644); err != nil {
		return fmt.Errorf("write %s: %w", ConfigFile, err)
	}
	return nil
}
