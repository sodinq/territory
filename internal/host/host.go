// Package host supervises one extension process: it launches the entrypoint
// from an installed package directory, hands it a Unix socket through the
// environment, checks that the process is the extension its manifest declares
// before trusting it, and restarts it with backoff when it exits.
//
// The socket is the only channel between host and extension. The extension
// never sees the control plane or etcd, and its environment is built from
// scratch rather than inherited from the host.
package host

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"go.uber.org/zap"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	"github.com/sodinq/territory/api/v1alpha1"
	runtimev1 "github.com/sodinq/territory/gen/go/territory/runtime/v1"
	agentruntime "github.com/sodinq/territory/internal/agent/runtime"
	"github.com/sodinq/territory/internal/extension"
)

// The extension's whole environment. Nothing from the host's environment is
// inherited: a runtime cannot leak agent credentials into a game server.
const (
	EnvID           = "TERRITORY_EXTENSION_ID"
	EnvVersion      = "TERRITORY_EXTENSION_VERSION"
	EnvDir          = "TERRITORY_EXTENSION_DIR"
	EnvSocket       = "TERRITORY_EXTENSION_SOCKET"
	EnvCapabilities = "TERRITORY_EXTENSION_CAPABILITIES"
)

// Status is one transition of the supervised process, handed to OnStatus.
type Status struct {
	Phase        v1alpha1.ExtensionPhase
	Reason       string
	Message      string
	RestartCount int32
	PID          int
	Version      string
	Capabilities []string
}

type Options struct {
	// PackageDir is the installed version directory: it holds extension.hcl
	// and the entrypoint file.
	PackageDir string
	Manifest   *extension.Manifest
	// SocketDir is where the extension's Unix socket is placed. Defaults to
	// <system temp>/territory-extensions.
	SocketDir string
	Logger    *zap.Logger
	OnStatus  func(Status)
	// Command overrides how the entrypoint is executed; tests use it to run
	// the test binary as a fake extension instead of shipping one. Empty means
	// the package entrypoint file.
	Command []string
	// Env appends variables to the extension environment; tests use it. A
	// real extension gets only the TERRITORY_EXTENSION_* contract.
	Env []string

	HandshakeTimeout time.Duration
	StopTimeout      time.Duration
	RestartBaseDelay time.Duration
	RestartMaxDelay  time.Duration
}

type Host struct {
	opts   Options
	log    *zap.Logger
	socket string

	mu      sync.Mutex
	runtime *Runtime
	attempt int32
}

// New validates the package and prepares a host. It does not start anything.
func New(opts Options) (*Host, error) {
	if opts.Manifest == nil {
		return nil, errors.New("host: Manifest is required")
	}
	if strings.TrimSpace(opts.PackageDir) == "" {
		return nil, fmt.Errorf("host: extension %s: PackageDir is required", opts.Manifest.ID)
	}
	if info, err := os.Stat(opts.PackageDir); err != nil || !info.IsDir() {
		if err == nil {
			err = errors.New("not a directory")
		}
		return nil, fmt.Errorf("host: extension %s: package directory %s: %w", opts.Manifest.ID, opts.PackageDir, err)
	}
	if len(opts.Command) == 0 {
		entrypoint := filepath.Join(opts.PackageDir, opts.Manifest.Entrypoint)
		info, err := os.Stat(entrypoint)
		if err != nil {
			return nil, fmt.Errorf("host: extension %s: entrypoint %s: %w", opts.Manifest.ID, opts.Manifest.Entrypoint, err)
		}
		if !info.Mode().IsRegular() {
			return nil, fmt.Errorf("host: extension %s: entrypoint %s is not a regular file", opts.Manifest.ID, opts.Manifest.Entrypoint)
		}
	}
	if opts.SocketDir == "" {
		opts.SocketDir = filepath.Join(os.TempDir(), "territory-extensions")
	}
	if err := os.MkdirAll(opts.SocketDir, 0o700); err != nil {
		return nil, fmt.Errorf("host: create socket directory %s: %w", opts.SocketDir, err)
	}
	if opts.Logger == nil {
		opts.Logger = zap.NewNop()
	}
	if opts.HandshakeTimeout <= 0 {
		opts.HandshakeTimeout = 10 * time.Second
	}
	if opts.StopTimeout <= 0 {
		opts.StopTimeout = 5 * time.Second
	}
	if opts.RestartBaseDelay <= 0 {
		opts.RestartBaseDelay = 500 * time.Millisecond
	}
	if opts.RestartMaxDelay <= 0 {
		opts.RestartMaxDelay = 15 * time.Second
	}
	// The socket name is derived from the extension id and kept short: a
	// Unix socket path is limited to about a hundred bytes on most systems.
	sum := sha256.Sum256([]byte(opts.Manifest.ID))
	socket := filepath.Join(opts.SocketDir, "e-"+hex.EncodeToString(sum[:4])+".sock")
	return &Host{opts: opts, log: opts.Logger, socket: socket}, nil
}

// SocketPath is the Unix socket the extension is told to listen on.
func (h *Host) SocketPath() string { return h.socket }

// ManifestID is the extension's manifest id.
func (h *Host) ManifestID() string { return h.opts.Manifest.ID }

// Runtime returns the runtime client of the current process, once it has
// passed its handshake.
func (h *Host) Runtime() (agentruntime.Runtime, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.runtime == nil {
		return nil, false
	}
	return h.runtime, true
}

// Run supervises the extension until ctx is cancelled: it starts the process,
// completes the handshake, reports Running, and restarts the process with
// backoff whenever it exits or fails to become ready. A clean stop returns
// nil.
func (h *Host) Run(ctx context.Context) error {
	for {
		if ctx.Err() != nil {
			h.emit(Status{Phase: v1alpha1.ExtensionPhaseInstalled, Reason: "Stopped", Message: "extension not running"})
			return nil
		}
		started := time.Now()
		err := h.runOnce(ctx)
		if ctx.Err() != nil {
			h.emit(Status{Phase: v1alpha1.ExtensionPhaseInstalled, Reason: "Stopped", Message: "extension not running"})
			return nil
		}
		if time.Since(started) > 60*time.Second {
			h.attempt = 0
		}
		delay := h.backoff(h.attempt)
		h.attempt++
		reason := "Exited"
		if errors.Is(err, errHandshake) {
			reason = "HandshakeFailed"
		} else if errors.Is(err, errStart) {
			reason = "StartFailed"
		}
		message := fmt.Sprintf("%s; restarting in %s", err, delay)
		h.log.Warn("extension process down", zap.String("extension", h.opts.Manifest.ID), zap.String("reason", reason), zap.Error(err), zap.Duration("retryIn", delay))
		h.emit(Status{Phase: v1alpha1.ExtensionPhaseDegraded, Reason: reason, Message: message, RestartCount: h.attempt})
		select {
		case <-ctx.Done():
			h.emit(Status{Phase: v1alpha1.ExtensionPhaseInstalled, Reason: "Stopped", Message: "extension not running"})
			return nil
		case <-time.After(delay):
		}
	}
}

var (
	errStart     = errors.New("extension did not start")
	errHandshake = errors.New("extension handshake failed")
)

func (h *Host) backoff(attempt int32) time.Duration {
	delay := h.opts.RestartBaseDelay
	for i := int32(0); i < attempt && delay < h.opts.RestartMaxDelay; i++ {
		delay *= 2
	}
	return min(delay, h.opts.RestartMaxDelay)
}

// runOnce runs one process from start to exit and returns why it stopped.
func (h *Host) runOnce(ctx context.Context) error {
	_ = os.Remove(h.socket)
	command := h.opts.Command
	if len(command) == 0 {
		command = []string{filepath.Join(h.opts.PackageDir, h.opts.Manifest.Entrypoint)}
	}
	cmd := exec.Command(command[0], command[1:]...)
	cmd.Dir = h.opts.PackageDir
	cmd.Env = append(h.environment(), h.opts.Env...)
	cmd.SysProcAttr = processGroupAttr()
	cmd.Stdout = logWriter{logger: h.log, extension: h.opts.Manifest.ID, stream: "stdout"}
	cmd.Stderr = logWriter{logger: h.log, extension: h.opts.Manifest.ID, stream: "stderr"}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("%w: %v", errStart, err)
	}
	waiter := &processWait{done: make(chan struct{})}
	go func() {
		waiter.err = cmd.Wait()
		close(waiter.done)
	}()

	conn, runtime, err := h.handshake(ctx, waiter)
	if err != nil {
		terminateProcess(cmd)
		select {
		case <-waiter.done:
		case <-time.After(h.opts.StopTimeout):
			killProcess(cmd)
			<-waiter.done
		}
		return err
	}
	h.mu.Lock()
	h.runtime = runtime
	h.mu.Unlock()
	describe := runtime.describe
	h.emit(Status{
		Phase:        v1alpha1.ExtensionPhaseRunning,
		Reason:       "Running",
		Message:      fmt.Sprintf("pid %d", cmd.Process.Pid),
		RestartCount: h.attempt,
		PID:          cmd.Process.Pid,
		Version:      describe.GetVersion(),
		Capabilities: slices.Clone(describe.GetCapabilities()),
	})

	select {
	case <-ctx.Done():
		terminateProcess(cmd)
		select {
		case <-waiter.done:
		case <-time.After(h.opts.StopTimeout):
			killProcess(cmd)
			<-waiter.done
		}
		_ = conn.Close()
		h.clearRuntime()
		_ = os.Remove(h.socket)
		return nil
	case <-waiter.done:
		_ = conn.Close()
		h.clearRuntime()
		_ = os.Remove(h.socket)
		if waiter.err != nil {
			return fmt.Errorf("process exited: %v", waiter.err)
		}
		return errors.New("process exited")
	}
}

// processWait signalises the process exit without consuming it, so the
// handshake, the running loop and the error path can all observe it.
type processWait struct {
	done chan struct{}
	err  error
}

func (h *Host) clearRuntime() {
	h.mu.Lock()
	h.runtime = nil
	h.mu.Unlock()
}

func (h *Host) environment() []string {
	manifest := h.opts.Manifest
	return []string{
		"PATH=" + os.Getenv("PATH"),
		EnvID + "=" + manifest.ID,
		EnvVersion + "=" + manifest.Version,
		EnvDir + "=" + h.opts.PackageDir,
		EnvSocket + "=" + h.socket,
		EnvCapabilities + "=" + strings.Join(manifest.Requires, ","),
	}
}

// handshake waits for the extension to serve its socket and calls Describe,
// refusing a process that is not the extension the manifest declares.
func (h *Host) handshake(ctx context.Context, waiter *processWait) (*grpc.ClientConn, *Runtime, error) {
	deadline := time.Now().Add(h.opts.HandshakeTimeout)
	conn, err := grpc.NewClient("passthrough:///territory-extension",
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
			var dialer net.Dialer
			return dialer.DialContext(ctx, "unix", h.socket)
		}),
	)
	if err != nil {
		return nil, nil, fmt.Errorf("%w: %v", errHandshake, err)
	}
	client := runtimev1.NewRuntimeServiceClient(conn)
	var lastErr error
	for {
		attemptCtx, cancel := context.WithTimeout(ctx, time.Second)
		describe, err := client.Describe(attemptCtx, &runtimev1.DescribeRequest{})
		cancel()
		if err == nil {
			if err := h.verify(describe); err != nil {
				_ = conn.Close()
				return nil, nil, err
			}
			return conn, &Runtime{manifest: h.opts.Manifest, describe: describe, client: client}, nil
		}
		lastErr = err
		select {
		case <-waiter.done:
			_ = conn.Close()
			if waiter.err != nil {
				return nil, nil, fmt.Errorf("%w: process exited before serving: %v", errHandshake, waiter.err)
			}
			return nil, nil, fmt.Errorf("%w: process exited before serving", errHandshake)
		case <-ctx.Done():
			_ = conn.Close()
			return nil, nil, ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
		if time.Now().After(deadline) {
			_ = conn.Close()
			return nil, nil, fmt.Errorf("%w: no Describe answer within %s: %v", errHandshake, h.opts.HandshakeTimeout, lastErr)
		}
	}
}

// verify compares what the process says it is with what the manifest says it
// must be. A capability the binary reports but the manifest does not declare
// would be a grant the operator never reviewed, so it is refused.
func (h *Host) verify(describe *runtimev1.DescribeResponse) error {
	manifest := h.opts.Manifest
	if describe.GetName() != manifest.ID {
		return fmt.Errorf("%w: process reports runtime %q, manifest declares %q", errHandshake, describe.GetName(), manifest.ID)
	}
	if hostAPI := describe.GetHostApiVersion(); hostAPI != "" && hostAPI != extension.HostAPIVersion {
		return fmt.Errorf("%w: process speaks host API %q, this host speaks %q", errHandshake, hostAPI, extension.HostAPIVersion)
	}
	declared := slices.Clone(manifest.Capabilities)
	slices.Sort(declared)
	reported := slices.Clone(describe.GetCapabilities())
	slices.Sort(reported)
	for _, capability := range reported {
		if !slices.Contains(declared, capability) {
			return fmt.Errorf("%w: process provides capability %q that manifest %q does not declare", errHandshake, capability, manifest.ID)
		}
	}
	for _, capability := range declared {
		if !slices.Contains(reported, capability) {
			return fmt.Errorf("%w: manifest declares capability %q that the process does not provide", errHandshake, capability)
		}
	}
	return nil
}

func (h *Host) emit(status Status) {
	if h.opts.OnStatus == nil {
		return
	}
	h.opts.OnStatus(status)
}

type logWriter struct {
	logger    *zap.Logger
	extension string
	stream    string
}

func (w logWriter) Write(p []byte) (int, error) {
	text := strings.TrimRight(string(p), "\r\n")
	if text != "" {
		w.logger.Debug("extension output",
			zap.String("extension", w.extension),
			zap.String("stream", w.stream),
			zap.String("line", text))
	}
	return len(p), nil
}
