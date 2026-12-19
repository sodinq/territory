// Package host supervises one extension process: it launches the entrypoint
// from an installed package directory, hands it a Unix socket through the
// environment, checks that the process is the extension its manifest declares
// before trusting it, and restarts it with backoff when it exits.
//
// The extension socket is the main channel between host and extension. For
// controller extensions the host also serves ControllerHostService (read,
// list, watch inside the manifest's kinds) on a second socket named by
// TERRITORY_EXTENSION_HOST_SOCKET. The extension never sees the control plane
// or etcd, and its environment is built from scratch rather than inherited.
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

	"github.com/sodinq/territory/api/v1"
	controllerv1 "github.com/sodinq/territory/gen/go/territory/controller/v1"
	runtimev1 "github.com/sodinq/territory/gen/go/territory/runtime/v1"
	agentruntime "github.com/sodinq/territory/internal/agent/runtime"
	"github.com/sodinq/territory/internal/compat"
	"github.com/sodinq/territory/internal/extension"
	"github.com/sodinq/territory/internal/resource"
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
	Phase        v1.ExtensionPhase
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
	// Controller runs the extension as a controller: it serves
	// territory.controller.v1.ControllerService instead of the runtime
	// service, and its handshake is checked the same way.
	Controller bool
	// Resources lets a controller host serve ControllerHostService (read,
	// list, watch) to the extension; nil leaves the host socket absent.
	Resources *resource.Client
	// RunAs names an unprivileged user to run the extension as (Linux/Unix
	// only). Empty keeps the current user. The host creates or resolves the
	// user, gives it the package/socket directories, launches with that
	// credential and restricts sockets to mode 0600.
	RunAs string

	HandshakeTimeout time.Duration
	StopTimeout      time.Duration
	RestartBaseDelay time.Duration
	RestartMaxDelay  time.Duration
}

type Host struct {
	opts       Options
	log        *zap.Logger
	socket     string
	entrypoint string

	mu         sync.Mutex
	runtime    *Runtime
	controller controllerv1.ControllerServiceClient
	hostServer *grpc.Server
	info       describeInfo
	attempt    int32

	hostSocket string
	runAs      *runAsState
}

// describeInfo is the verified identity of the running process, whichever
// service it serves.
type describeInfo struct {
	name         string
	version      string
	hostAPI      string
	capabilities []string
}

// New validates the package and prepares a host. It does not start anything.
func New(opts Options) (*Host, error) {
	if opts.Manifest == nil {
		return nil, errors.New("host: Manifest is required")
	}
	if strings.TrimSpace(opts.PackageDir) == "" {
		return nil, fmt.Errorf("host: extension %s: PackageDir is required", opts.Manifest.ID)
	}
	// Both the executable path and the child's working directory must be
	// absolute: Windows resolves a relative executable against the child's
	// directory, not the host's.
	if absolute, err := filepath.Abs(opts.PackageDir); err == nil {
		opts.PackageDir = absolute
	}
	if info, err := os.Stat(opts.PackageDir); err != nil || !info.IsDir() {
		if err == nil {
			err = errors.New("not a directory")
		}
		return nil, fmt.Errorf("host: extension %s: package directory %s: %w", opts.Manifest.ID, opts.PackageDir, err)
	}
	entrypoint := ""
	if len(opts.Command) == 0 {
		entrypoint = extension.ResolveEntrypoint(opts.PackageDir, opts.Manifest.Entrypoint)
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
	if absolute, err := filepath.Abs(opts.SocketDir); err == nil {
		opts.SocketDir = absolute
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
	short := hex.EncodeToString(sum[:4])
	socket := filepath.Join(opts.SocketDir, "e-"+short+".sock")
	hostSocket := ""
	if opts.Controller && opts.Resources != nil {
		hostSocket = filepath.Join(opts.SocketDir, "h-"+short+".sock")
	}
	h := &Host{opts: opts, log: opts.Logger, socket: socket, hostSocket: hostSocket, entrypoint: entrypoint}
	if opts.RunAs != "" {
		state, err := prepareRunAs(opts.RunAs, []string{opts.PackageDir, opts.SocketDir})
		if err != nil {
			return nil, err
		}
		h.runAs = state
	}
	return h, nil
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

// Controller returns the controller client of the current process, once it has
// passed its handshake.
func (h *Host) Controller() (controllerv1.ControllerServiceClient, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.controller == nil {
		return nil, false
	}
	return h.controller, true
}

// Run supervises the extension until ctx is cancelled: it starts the process,
// completes the handshake, reports Running, and restarts the process with
// backoff whenever it exits or fails to become ready. A clean stop returns
// nil.
func (h *Host) Run(ctx context.Context) error {
	if err := h.startHostServer(); err != nil {
		return err
	}
	defer h.stopHostServer()
	for {
		if ctx.Err() != nil {
			h.emit(Status{Phase: v1.ExtensionPhaseInstalled, Reason: "Stopped", Message: "extension not running"})
			return nil
		}
		started := time.Now()
		err := h.runOnce(ctx)
		if ctx.Err() != nil {
			h.emit(Status{Phase: v1.ExtensionPhaseInstalled, Reason: "Stopped", Message: "extension not running"})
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
		h.emit(Status{Phase: v1.ExtensionPhaseDegraded, Reason: reason, Message: message, RestartCount: h.attempt})
		select {
		case <-ctx.Done():
			h.emit(Status{Phase: v1.ExtensionPhaseInstalled, Reason: "Stopped", Message: "extension not running"})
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
		command = []string{h.entrypoint}
	}
	cmd := exec.Command(command[0], command[1:]...)
	cmd.Dir = h.opts.PackageDir
	cmd.Env = append(h.environment(), h.opts.Env...)
	cmd.SysProcAttr = processGroupAttr(h.runAs)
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

	conn, info, err := h.handshake(ctx, waiter)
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
	if err := secureSocket(h.socket, h.runAs); err != nil {
		terminateProcess(cmd)
		select {
		case <-waiter.done:
		case <-time.After(h.opts.StopTimeout):
			killProcess(cmd)
			<-waiter.done
		}
		_ = conn.Close()
		return err
	}
	h.emit(Status{
		Phase:        v1.ExtensionPhaseRunning,
		Reason:       "Running",
		Message:      fmt.Sprintf("pid %d", cmd.Process.Pid),
		RestartCount: h.attempt,
		PID:          cmd.Process.Pid,
		Version:      info.version,
		Capabilities: slices.Clone(info.capabilities),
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
		h.clearService()
		_ = os.Remove(h.socket)
		return nil
	case <-waiter.done:
		_ = conn.Close()
		h.clearService()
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

func (h *Host) clearService() {
	h.mu.Lock()
	h.runtime = nil
	h.controller = nil
	h.info = describeInfo{}
	h.mu.Unlock()
}

func (h *Host) environment() []string {
	manifest := h.opts.Manifest
	env := []string{
		"PATH=" + os.Getenv("PATH"),
		EnvID + "=" + manifest.ID,
		EnvVersion + "=" + manifest.Version,
		EnvDir + "=" + h.opts.PackageDir,
		EnvSocket + "=" + h.socket,
		EnvCapabilities + "=" + strings.Join(manifest.Requires, ","),
	}
	if h.hostSocket != "" {
		env = append(env, extension.EnvHostSocket+"="+h.hostSocket)
	}
	return env
}

// startHostServer serves ControllerHostService on the host socket when a
// controller host has resources to answer reads from.
func (h *Host) startHostServer() error {
	if h.hostSocket == "" {
		return nil
	}
	_ = os.Remove(h.hostSocket)
	listener, err := net.Listen("unix", h.hostSocket)
	if err != nil {
		return fmt.Errorf("host: extension %s: listen host socket %s: %w", h.opts.Manifest.ID, h.hostSocket, err)
	}
	if err := secureSocket(h.hostSocket, h.runAs); err != nil {
		_ = listener.Close()
		_ = os.Remove(h.hostSocket)
		return fmt.Errorf("host: extension %s: %w", h.opts.Manifest.ID, err)
	}
	server := grpc.NewServer()
	controllerv1.RegisterControllerHostServiceServer(server, newHostReadService(h.opts.Resources, h.opts.Manifest, h.log))
	h.mu.Lock()
	h.hostServer = server
	h.mu.Unlock()
	go func() { _ = server.Serve(listener) }()
	return nil
}

func (h *Host) stopHostServer() {
	h.mu.Lock()
	server := h.hostServer
	h.hostServer = nil
	h.mu.Unlock()
	if server == nil {
		return
	}
	stopped := make(chan struct{})
	go func() {
		server.GracefulStop()
		close(stopped)
	}()
	select {
	case <-stopped:
	case <-time.After(h.opts.StopTimeout):
		server.Stop()
	}
	_ = os.Remove(h.hostSocket)
}

// handshake waits for the extension to serve its socket and calls Describe,
// refusing a process that is not the extension the manifest declares. When
// the Host is in Controller mode the controller service is asked instead of
// the runtime service.
func (h *Host) handshake(ctx context.Context, waiter *processWait) (*grpc.ClientConn, describeInfo, error) {
	deadline := time.Now().Add(h.opts.HandshakeTimeout)
	conn, err := grpc.NewClient("passthrough:///territory-extension",
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
			var dialer net.Dialer
			return dialer.DialContext(ctx, "unix", h.socket)
		}),
	)
	if err != nil {
		return nil, describeInfo{}, fmt.Errorf("%w: %v", errHandshake, err)
	}
	runtimeClient := runtimev1.NewRuntimeServiceClient(conn)
	controllerClient := controllerv1.NewControllerServiceClient(conn)
	var lastErr error
	for {
		attemptCtx, cancel := context.WithTimeout(ctx, time.Second)
		info, err := h.describe(attemptCtx, runtimeClient, controllerClient)
		cancel()
		if err == nil {
			if err := h.verify(info); err != nil {
				_ = conn.Close()
				return nil, describeInfo{}, err
			}
			h.mu.Lock()
			h.info = info
			if h.opts.Controller {
				h.controller = controllerClient
				h.runtime = nil
			} else {
				h.controller = nil
				h.runtime = &Runtime{
					manifest: h.opts.Manifest,
					describe: &runtimev1.DescribeResponse{
						Name:           info.name,
						Version:        info.version,
						Capabilities:   info.capabilities,
						HostApiVersion: info.hostAPI,
					},
					client: runtimeClient,
				}
			}
			h.mu.Unlock()
			return conn, info, nil
		}
		lastErr = err
		select {
		case <-waiter.done:
			_ = conn.Close()
			if waiter.err != nil {
				return nil, describeInfo{}, fmt.Errorf("%w: process exited before serving: %v", errHandshake, waiter.err)
			}
			return nil, describeInfo{}, fmt.Errorf("%w: process exited before serving", errHandshake)
		case <-ctx.Done():
			_ = conn.Close()
			return nil, describeInfo{}, ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
		if time.Now().After(deadline) {
			_ = conn.Close()
			return nil, describeInfo{}, fmt.Errorf("%w: no Describe answer within %s: %v", errHandshake, h.opts.HandshakeTimeout, lastErr)
		}
	}
}

func (h *Host) describe(ctx context.Context, runtimeClient runtimev1.RuntimeServiceClient, controllerClient controllerv1.ControllerServiceClient) (describeInfo, error) {
	if h.opts.Controller {
		describe, err := controllerClient.Describe(ctx, &controllerv1.DescribeRequest{})
		if err != nil {
			return describeInfo{}, err
		}
		return describeInfo{
			name:         describe.GetName(),
			version:      describe.GetVersion(),
			hostAPI:      describe.GetHostApiVersion(),
			capabilities: describe.GetCapabilities(),
		}, nil
	}
	describe, err := runtimeClient.Describe(ctx, &runtimev1.DescribeRequest{})
	if err != nil {
		return describeInfo{}, err
	}
	return describeInfo{
		name:         describe.GetName(),
		version:      describe.GetVersion(),
		hostAPI:      describe.GetHostApiVersion(),
		capabilities: describe.GetCapabilities(),
	}, nil
}

// verify compares what the process says it is with what the manifest says it
// must be. A capability the binary reports but the manifest does not declare
// would be a grant the operator never reviewed, so it is refused.
func (h *Host) verify(describe describeInfo) error {
	manifest := h.opts.Manifest
	if describe.name != manifest.ID {
		return fmt.Errorf("%w: process reports %q, manifest declares %q", errHandshake, describe.name, manifest.ID)
	}
	if err := compat.CheckHostAPI(describe.hostAPI); err != nil {
		return fmt.Errorf("%w: process speaks %s, this host speaks %s: %v", errHandshake, describe.hostAPI, extension.HostAPIVersion, err)
	}
	declared := slices.Clone(manifest.Capabilities)
	slices.Sort(declared)
	reported := slices.Clone(describe.capabilities)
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
