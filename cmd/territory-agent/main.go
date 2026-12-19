package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/sodinq/territory/api/v1"
	agentpkg "github.com/sodinq/territory/internal/agent"
	"github.com/sodinq/territory/internal/agent/runtime"
	"github.com/sodinq/territory/internal/agent/runtime/paper"
	"github.com/sodinq/territory/internal/logging"
	"github.com/sodinq/territory/internal/quantity"
	"github.com/sodinq/territory/internal/version"
	"github.com/spf13/cobra"
)

func main() {
	if err := newRootCommand().Execute(); err != nil {
		fmt.Fprintln(os.Stderr, "Error:", err)
		os.Exit(1)
	}
}

type options struct {
	nodeName          string
	controlPlane      string
	apiServer         string
	dataDir           string
	extensionsDir     string
	extensionRunAs    string
	worldsDir         string
	labels            []string
	region            string
	zone              string
	address           string
	cpu               string
	memory            string
	maxWorkloads      int
	heartbeatInterval time.Duration
	leaseDuration     time.Duration
	insecure          bool
	caCert            string
	cert              string
	key               string
	logLevel          string
}

func newRootCommand() *cobra.Command {
	opts := &options{}
	cmd := &cobra.Command{
		Use:   "territory-agent",
		Short: "territory node agent",
		Long: `Run the territory node agent.

The agent dials out to the control plane, registers this machine as a Node,
watches the allocations bound to it and supervises one process per
allocation. It never accepts inbound connections, and it keeps already
running servers alive while the control plane is unreachable.`,
		Version:       version.Version,
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return run(cmd.Context(), opts)
		},
	}
	flags := cmd.Flags()
	flags.StringVar(&opts.nodeName, "node-name", "", "node identity (default: hostname)")
	flags.StringVar(&opts.controlPlane, "control-plane", envOr("TERRITORY_CONTROL_PLANE", ""), "control plane agent gRPC endpoint(s), host:port; comma-separated for failover (env TERRITORY_CONTROL_PLANE)")
	flags.StringVar(&opts.apiServer, "api-server", envOr("TERRITORY_SERVER", ""), "control plane HTTP API endpoint(s) for extension packages, comma-separated for failover (default: derived from --control-plane)")
	flags.StringVar(&opts.dataDir, "data-dir", agentpkg.DefaultDataDir, "data directory for workloads, artifacts and runtimes")
	flags.StringVar(&opts.extensionsDir, "extensions-dir", "", "directory holding installed runtime extension packages (default <data-dir>/extensions)")
	flags.StringVar(&opts.extensionRunAs, "extension-run-as", "", "run runtime extension processes as this unprivileged user (Linux/Unix only; default: current user)")
	flags.StringVar(&opts.worldsDir, "worlds-dir", envOr("TERRITORY_WORLDS_DIR", ""), "shared world store directory for direct snapshot uploads/downloads (env TERRITORY_WORLDS_DIR); empty relays through the control plane")
	flags.StringArrayVar(&opts.labels, "labels", nil, "node labels: key=value,key2=value2")
	flags.StringVar(&opts.region, "region", "", "topology region label")
	flags.StringVar(&opts.zone, "zone", "", "topology zone label")
	flags.StringVar(&opts.address, "address", envOr("TERRITORY_ADDRESS", ""), "advertised node address (IP or host) other nodes reach allocations on; empty detects a non-loopback interface (use 127.0.0.1 only for single-host clusters)")
	flags.StringVar(&opts.cpu, "cpu", "", "advertised CPU capacity, e.g. 8000m or 8 (default: detected cores)")
	flags.StringVar(&opts.memory, "memory", "", "advertised memory capacity, e.g. 16Gi (default: 0 = unknown)")
	flags.IntVar(&opts.maxWorkloads, "max-workloads", 0, "maximum concurrent replicas on this node (0 = unlimited)")
	flags.DurationVar(&opts.heartbeatInterval, "heartbeat-interval", agentpkg.DefaultHeartbeatInterval, "how often to renew the node lease")
	flags.DurationVar(&opts.leaseDuration, "lease-duration", agentpkg.DefaultLeaseDuration, "how long the control plane tolerates silence")
	flags.BoolVar(&opts.insecure, "insecure", false, "connect without TLS (dev mode only)")
	flags.StringVar(&opts.caCert, "ca", envOr("TERRITORY_CA", "/etc/territory/pki/ca.crt"), "CA bundle that signed the control plane certificate")
	flags.StringVar(&opts.cert, "cert", envOr("TERRITORY_CERT", "/etc/territory/pki/agent.crt"), "agent client certificate")
	flags.StringVar(&opts.key, "key", envOr("TERRITORY_KEY", "/etc/territory/pki/agent.key"), "agent private key")
	flags.StringVar(&opts.logLevel, "log-level", "info", "log level: debug, info, warn, error")
	return cmd
}

func run(parent context.Context, opts *options) error {
	logger, err := logging.New(logging.Options{Level: opts.logLevel, Format: "text"})
	if err != nil {
		return err
	}
	defer func() { _ = logger.Sync() }()
	cfg, err := buildConfig(opts)
	if err != nil {
		return err
	}
	runtimes := runtime.NewRegistry()
	paperRuntime := &paper.Runtime{
		Downloader:  paper.NewDownloader(),
		JavaLocator: paper.NewJavaLocator(),
	}
	if err := runtimes.Register(paperRuntime); err != nil {
		return err
	}
	node, err := agentpkg.New(cfg, agentpkg.Options{Runtimes: runtimes, Logger: logger})
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(parent, os.Interrupt, syscall.SIGTERM)
	defer stop()
	err = node.Run(ctx)
	if errors.Is(err, agentpkg.ErrTransportNotImplemented) {
		return fmt.Errorf("%w\n\nThe agent can already describe itself:\n%s", err, describe(node))
	}
	return err
}

func buildConfig(opts *options) (agentpkg.Config, error) {
	if opts.controlPlane == "" {
		return agentpkg.Config{}, errors.New("--control-plane is required (or set TERRITORY_CONTROL_PLANE)")
	}
	labels, err := parseLabels(opts.labels)
	if err != nil {
		return agentpkg.Config{}, err
	}
	capacity := v1.NodeCapacity{MaxWorkloads: int32(opts.maxWorkloads)}
	if opts.cpu != "" {
		millicores, err := quantity.ParseMilliCPU(opts.cpu)
		if err != nil {
			return agentpkg.Config{}, fmt.Errorf("--cpu: %w", err)
		}
		capacity.CPUMillicores = millicores
	}
	if opts.memory != "" {
		bytes, err := quantity.ParseBytes(opts.memory)
		if err != nil {
			return agentpkg.Config{}, fmt.Errorf("--memory: %w", err)
		}
		capacity.MemoryBytes = bytes
	}
	return agentpkg.Config{
		NodeName:          opts.nodeName,
		ControlPlane:      opts.controlPlane,
		DataDir:           opts.dataDir,
		Labels:            labels,
		Region:            opts.region,
		Zone:              opts.zone,
		Address:           opts.address,
		Capacity:          capacity,
		HeartbeatInterval: opts.heartbeatInterval,
		LeaseDuration:     opts.leaseDuration,
		Insecure:          opts.insecure,
		CACertFile:        opts.caCert,
		CertFile:          opts.cert,
		KeyFile:           opts.key,
		ExtensionsDir:     opts.extensionsDir,
		ExtensionRunAs:    opts.extensionRunAs,
		WorldsDir:         opts.worldsDir,
		APIServer:         apiServerEndpoint(opts.apiServer, opts.controlPlane, opts.insecure),
	}, nil
}

func apiServerEndpoint(explicit, controlPlane string, insecure bool) string {
	if explicit != "" {
		return explicit
	}
	scheme := "https"
	if insecure {
		scheme = "http"
	}
	var derived []string
	for part := range strings.SplitSeq(controlPlane, ",") {
		endpoint := strings.TrimSpace(part)
		if endpoint == "" {
			continue
		}
		host := endpoint
		if splitHost, _, err := net.SplitHostPort(endpoint); err == nil {
			host = splitHost
		}
		derived = append(derived, scheme+"://"+net.JoinHostPort(host, "9443"))
	}
	return strings.Join(derived, ",")
}

func parseLabels(values []string) (map[string]string, error) {
	labels := map[string]string{}
	for _, value := range values {
		for pair := range strings.SplitSeq(value, ",") {
			pair = strings.TrimSpace(pair)
			if pair == "" {
				continue
			}
			key, val, found := strings.Cut(pair, "=")
			if !found || key == "" {
				return nil, fmt.Errorf("invalid label %q: want key=value", pair)
			}
			labels[key] = val
		}
	}
	if len(labels) == 0 {
		return nil, nil
	}
	return labels, nil
}

func describe(a *agentpkg.Agent) string {
	node := a.Node()
	capacity := node.Spec.Capacity
	return fmt.Sprintf("  node:       %s\n  region:     %s/%s\n  capacity:   %s CPU, %s memory, %d max workloads\n  runtimes:   %s\n  labels:     %v",
		node.ObjectMeta.Name,
		orDash(node.Spec.Region), orDash(node.Spec.Zone),
		quantity.FormatMilliCPU(capacity.CPUMillicores),
		formatMemory(capacity.MemoryBytes),
		capacity.MaxWorkloads,
		strings.Join(node.Status.Agent.Runtimes, ", "),
		node.ObjectMeta.Labels,
	)
}

func orDash(value string) string {
	if value == "" {
		return "-"
	}
	return value
}

func formatMemory(bytes int64) string {
	if bytes == 0 {
		return "unknown"
	}
	return quantity.FormatBytes(bytes)
}

func envOr(key, fallback string) string {
	if value, ok := os.LookupEnv(key); ok && value != "" {
		return value
	}
	return fallback
}
