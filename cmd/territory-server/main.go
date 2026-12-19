// Command territory-server is the territory control plane: API server,
// scheduler and controllers in one process (0.1) or as separate roles
// selected by flags.
package main

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/spf13/cobra"
	"go.uber.org/zap"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"

	agentv1 "github.com/sodinq/territory/gen/go/territory/agent/v1"
	"github.com/sodinq/territory/internal/session"

	"github.com/sodinq/territory/internal/api"
	"github.com/sodinq/territory/internal/audit"
	"github.com/sodinq/territory/internal/config"
	"github.com/sodinq/territory/internal/controller"
	"github.com/sodinq/territory/internal/election"
	"github.com/sodinq/territory/internal/events"
	"github.com/sodinq/territory/internal/extension"
	"github.com/sodinq/territory/internal/host"
	"github.com/sodinq/territory/internal/logging"
	"github.com/sodinq/territory/internal/metrics"
	"github.com/sodinq/territory/internal/pki"
	"github.com/sodinq/territory/internal/registry"
	"github.com/sodinq/territory/internal/resource"
	"github.com/sodinq/territory/internal/scheduler"
	"github.com/sodinq/territory/internal/storage"
	"github.com/sodinq/territory/internal/storage/etcd"
	"github.com/sodinq/territory/internal/version"
)

func main() {
	if err := newRootCommand().Execute(); err != nil {
		fmt.Fprintln(os.Stderr, "Error:", err)
		os.Exit(1)
	}
}

type options struct {
	configFile    string
	listen        string
	etcdAddrs     []string
	extensionsDir string
	dev           bool
	insecure      bool
	tlsCert       string
	tlsKey        string
	clientCA      string
	pkiDir        string
	agentListen   string
	logLevel      string
	logFormat     string
	noAPI         bool
}

func newRootCommand() *cobra.Command {
	opts := &options{}
	cmd := &cobra.Command{
		Use:   "territory-server",
		Short: "territory control plane",
		Long: `Run the territory control plane.

It serves the API (JSON over HTTPS), schedules workloads onto nodes and runs
the controllers that converge cluster state. --dev starts a self-contained
single-machine cluster: an in-memory store and plaintext HTTP on loopback,
which is the fastest way to try territory and requires no etcd.`,
		Version:       version.Version,
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return run(cmd.Context(), opts)
		},
	}
	flags := cmd.Flags()
	flags.StringVar(&opts.configFile, "config", "", "cluster.hcl configuration file")
	flags.StringVar(&opts.listen, "listen", "", "API server listen address (default :9443)")
	flags.StringSliceVar(&opts.etcdAddrs, "etcd-endpoints", nil, "etcd endpoints (default 127.0.0.1:2379)")
	flags.StringVar(&opts.extensionsDir, "extensions-dir", "", "directory where extension packages are installed (default "+extension.DefaultDir+")")
	flags.BoolVar(&opts.dev, "dev", false, "run a single-machine dev cluster: in-memory store, plaintext HTTP on loopback")
	flags.BoolVar(&opts.insecure, "insecure", false, "serve plaintext HTTP (requires a loopback listen address)")
	flags.StringVar(&opts.tlsCert, "tls-cert", "", "API server certificate")
	flags.StringVar(&opts.tlsKey, "tls-key", "", "API server private key")
	flags.StringVar(&opts.clientCA, "client-ca", "", "CA that must have signed client certificates")
	flags.StringVar(&opts.pkiDir, "pki-dir", "/etc/territory/pki", "cluster CA directory (enables join and RBAC)")
	flags.StringVar(&opts.agentListen, "agent-listen", ":9444", "gRPC listen address for node agents (empty disables the agent service)")
	flags.StringVar(&opts.logLevel, "log-level", "info", "log level: debug, info, warn, error")
	flags.StringVar(&opts.logFormat, "log-format", "text", "log format: text or json")
	flags.BoolVar(&opts.noAPI, "no-api", false, "run controllers only (no API server)")
	return cmd
}

func run(parent context.Context, opts *options) error {
	logger, err := logging.New(logging.Options{
		Level:  opts.logLevel,
		Format: opts.logFormat,
	})
	if err != nil {
		return err
	}
	defer func() { _ = logger.Sync() }()

	cfg := config.Default()
	if opts.configFile != "" {
		loaded, err := config.Load(opts.configFile)
		if err != nil {
			return err
		}
		cfg = loaded
	}
	applyFlagOverrides(cfg, opts)

	ctx, stop := signal.NotifyContext(parent, os.Interrupt, syscall.SIGTERM)
	defer stop()

	store, closeStore, err := openStore(ctx, cfg, opts, logger)
	if err != nil {
		return err
	}
	defer closeStore()

	kinds := registry.New()
	if !cfg.Cluster.ControlPlane.LegacyV1alpha1Enabled() {
		kinds = registry.NewWithoutLegacy()
	}
	resources := resource.NewClient(store).WithRegistry(kinds)
	auditRecorder := audit.NewRecorder(resources, audit.Options{Logger: logger})
	defer auditRecorder.Close()
	extensionStore, err := openExtensionStore(cfg, opts, logger)
	if err != nil {
		return err
	}

	instruments := metrics.New()
	go monitorStorage(ctx, store, instruments)
	placement := scheduler.New(scheduler.Options{
		Resources: resources,
		OnPlan:    func(d time.Duration) { instruments.PlanDurationSeconds.Observe(d.Seconds()) },
	})
	recorder := events.NewRecorder(resources, logger)
	workloadReconciler := controller.NewWorkloadReconciler(resources, placement)
	workloadReconciler.Events = recorder
	allocationReconciler := controller.NewAllocationReconciler(resources)
	allocationReconciler.Events = recorder
	nodeReconciler := controller.NewNodeReconciler(resources)
	nodeReconciler.Metrics = instruments
	retention, err := cfg.Cluster.AuditRetention()
	if err != nil {
		return err
	}
	reconcilerList := []controller.Reconciler{
		nodeReconciler,
		workloadReconciler,
		allocationReconciler,
		controller.NewDefinitionReconciler(resources),
	}
	if retention > 0 {
		reconcilerList = append(reconcilerList, controller.NewAuditPruner(resources, retention, logger))
	}
	manager, err := controller.NewManager(controller.Options{Resources: resources, Logger: logger, Metrics: instruments})
	if err != nil {
		return err
	}
	if err := manager.Register(reconcilerList...); err != nil {
		return err
	}
	errCh := make(chan error, 5)

	// Controllers and the control-plane extension supervisor are leader-only:
	// with several control planes in front of one etcd, exactly one runs them.
	runLeader := func(termCtx context.Context) {
		instruments.Leader.Set(1)
		defer instruments.Leader.Set(0)
		leaderErrs := make(chan error, 2)
		go func() {
			if err := manager.Run(termCtx); err != nil {
				leaderErrs <- fmt.Errorf("controllers: %w", err)
			}
		}()
		if extensionStore != nil {
			plane := &host.ControlPlane{Resources: resources, Store: extensionStore, RunAs: extensionRunAs(cfg), Logger: logger}
			go func() {
				if err := plane.Run(termCtx); err != nil {
					leaderErrs <- fmt.Errorf("control-plane extensions: %w", err)
				}
			}()
		}
		select {
		case <-termCtx.Done():
		case err := <-leaderErrs:
			errCh <- err
		}
	}

	leaderDone := make(chan struct{})
	if !leaderElectionEnabled(cfg) {
		logger.Info("leader election disabled; controllers run on this replica unconditionally")
		go func() {
			defer close(leaderDone)
			runLeader(ctx)
		}()
	} else {
		var elector election.Elector
		if provider, ok := store.(election.Provider); ok {
			elector, err = provider.NewElector()
			if err != nil {
				return fmt.Errorf("leader election: %w", err)
			}
		} else {
			elector = election.Single{}
		}
		go func() {
			defer close(leaderDone)
			if err := election.Drive(ctx, elector, election.Options{Logger: logger}, runLeader); err != nil {
				errCh <- fmt.Errorf("leader election: %w", err)
			}
		}()
	}

	grpcServer, agentListener, agentLogs, err := startAgentService(cfg, opts, resources, auditRecorder, logger)
	if err != nil {
		return err
	}
	if agentListener != nil {
		defer grpcServer.Stop()
	}

	if opts.noAPI {
		// No API server here to run the watcher; keep this replica's registry
		// (used by the controllers it leads) in step with the definitions.
		go func() {
			if err := api.WatchDefinitions(ctx, resources, logger); err != nil && ctx.Err() == nil {
				logger.Warn("resource definition watcher stopped", zap.Error(err))
			}
		}()
	}

	if !opts.noAPI {
		ca, err := loadCA(opts, logger)
		if err != nil {
			return err
		}
		server, err := api.New(api.Options{
			Addr:       listenAddr(cfg, opts),
			Resources:  resources,
			Logger:     logger,
			Audit:      auditRecorder,
			RateLimit:  apiRateLimit(cfg),
			Insecure:   isPlaintext(cfg, opts),
			TLS:        tlsOptions(cfg, opts),
			PKI:        ca,
			Logs:       agentLogs,
			Registry:   instruments.Registry,
			Extensions: extensionStore,
		})
		if err != nil {
			return err
		}
		go func() {
			if err := server.Run(ctx); err != nil {
				errCh <- fmt.Errorf("api server: %w", err)
			}
		}()
	}

	if agentListener != nil {
		go func() {
			logger.Info("agent service listening", zap.String("addr", agentListener.Addr().String()))
			if err := grpcServer.Serve(agentListener); err != nil && !errors.Is(err, grpc.ErrServerStopped) {
				errCh <- fmt.Errorf("agent service: %w", err)
			}
		}()
	}

	select {
	case err := <-errCh:
		return err
	case <-ctx.Done():
		logger.Info("shutting down")
		// Let leader-only work stop its controllers and extension processes
		// before the process exits.
		select {
		case <-leaderDone:
		case <-time.After(15 * time.Second):
		}
		return nil
	}
}

// leaderElectionEnabled defaults to true: with several control planes in
// front of one etcd the single-writer components must not run twice.
// cluster.hcl can set leader_election = false for a deliberately unprotected
// single control plane.
func leaderElectionEnabled(cfg *config.Cluster) bool {
	if cfg.Cluster.ControlPlane == nil || cfg.Cluster.ControlPlane.LeaderElection == nil {
		return true
	}
	return *cfg.Cluster.ControlPlane.LeaderElection
}

func openStore(ctx context.Context, cfg *config.Cluster, opts *options, logger *zap.Logger) (storage.Store, func(), error) {
	if opts.dev {
		logger.Warn("using an in-memory store: cluster state is lost on restart", zap.String("reason", "--dev"))
		store := storage.NewMemStore()
		return store, func() { _ = store.Close() }, nil
	}

	endpoints := cfg.Cluster.EtcdEndpoints()
	if len(endpoints) == 0 {
		endpoints = []string{"127.0.0.1:2379"}
	}
	storeCfg := etcd.Config{
		Endpoints:      endpoints,
		DialTimeout:    5 * time.Second,
		RequestTimeout: 10 * time.Second,
	}
	if storageCfg := cfg.Cluster.Storage; storageCfg != nil {
		storeCfg.TLS = &etcd.TLSConfig{
			CAFile:   storageCfg.CACert,
			CertFile: storageCfg.Cert,
			KeyFile:  storageCfg.Key,
		}
		if storageCfg.CACert == "" && storageCfg.Cert == "" && storageCfg.Key == "" {
			storeCfg.TLS = nil
		}
	}
	store, err := etcd.New(storeCfg)
	if err != nil {
		return nil, nil, err
	}
	probeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if _, err := store.KeyCount(probeCtx); err != nil {
		_ = store.Close()
		return nil, nil, fmt.Errorf("connect to etcd at %v: %w", endpoints, err)
	}
	logger.Info("connected to etcd", zap.Strings("endpoints", endpoints))
	return store, func() { _ = store.Close() }, nil
}

func applyFlagOverrides(cfg *config.Cluster, opts *options) {
	if opts.listen != "" {
		if cfg.Cluster.Server == nil {
			cfg.Cluster.Server = &config.ServerBlock{}
		}
		cfg.Cluster.Server.Listen = opts.listen
	}
	if len(opts.etcdAddrs) > 0 {
		if cfg.Cluster.Storage == nil {
			cfg.Cluster.Storage = &config.StorageBlock{}
		}
		cfg.Cluster.Storage.EtcdEndpoints = opts.etcdAddrs
	}
	if opts.tlsCert != "" || opts.tlsKey != "" || opts.clientCA != "" {
		if cfg.Cluster.Server == nil {
			cfg.Cluster.Server = &config.ServerBlock{}
		}
		if opts.tlsCert != "" {
			cfg.Cluster.Server.TLSCert = opts.tlsCert
		}
		if opts.tlsKey != "" {
			cfg.Cluster.Server.TLSKey = opts.tlsKey
		}
		if opts.clientCA != "" {
			cfg.Cluster.Server.ClientCA = opts.clientCA
		}
	}
}

func listenAddr(cfg *config.Cluster, opts *options) string {
	if opts.dev {
		if opts.listen == "" {
			return "127.0.0.1:9443"
		}
		return opts.listen
	}
	if cfg.Cluster.Server != nil && cfg.Cluster.Server.Listen != "" {
		return cfg.Cluster.Server.Listen
	}
	return api.DefaultAddr
}

// isPlaintext decides the transport: explicit --insecure, or --dev without any
// certificate configured. --dev alone still selects an in-memory store, so a
// TLS dev cluster (needed to exercise join and RBAC) is one flag away.
func isPlaintext(cfg *config.Cluster, opts *options) bool {
	if opts.insecure {
		return true
	}
	if !opts.dev {
		return false
	}
	hasCerts := opts.tlsCert != "" && opts.tlsKey != ""
	if server := cfg.Cluster.Server; server != nil && server.TLSCert != "" && server.TLSKey != "" {
		hasCerts = true
	}
	return !hasCerts
}

// startAgentService serves the gRPC session node agents connect to. It needs
// the cluster CA: an agent authenticates with the certificate `trctl join`
// issued, so there is nothing to verify without one.
// startAgentService builds the gRPC service node agents connect to. The
// returned LogSource backs the HTTP logs endpoint, so both read one buffer.
func startAgentService(cfg *config.Cluster, opts *options, resources *resource.Client, auditRecorder *audit.Recorder, logger *zap.Logger) (*grpc.Server, net.Listener, api.LogSource, error) {
	if opts.agentListen == "" {
		return nil, nil, nil, nil
	}
	ca, err := pki.LoadCAFromDir(opts.pkiDir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			logger.Info("no cluster CA; agent service disabled", zap.String("pkiDir", opts.pkiDir))
			return nil, nil, nil, nil
		}
		return nil, nil, nil, err
	}
	serverCert, serverKey := tlsFiles(cfg, opts)
	if serverCert == "" || serverKey == "" {
		logger.Info("no serving certificate; agent service disabled")
		return nil, nil, nil, nil
	}
	certificate, err := tls.LoadX509KeyPair(serverCert, serverKey)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("agent service: load serving certificate: %w", err)
	}
	service, err := session.New(session.Options{Resources: resources, Logger: logger, Events: events.NewRecorder(resources, logger), Audit: auditRecorder})
	if err != nil {
		return nil, nil, nil, err
	}
	grpcServer := grpc.NewServer(grpc.Creds(credentials.NewTLS(&tls.Config{
		Certificates: []tls.Certificate{certificate},
		ClientCAs:    ca.Pool(),
		ClientAuth:   tls.RequireAndVerifyClientCert,
		MinVersion:   tls.VersionTLS13,
	})))
	agentv1.RegisterAgentServiceServer(grpcServer, service)
	listener, err := net.Listen("tcp", opts.agentListen)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("agent service: listen %s: %w", opts.agentListen, err)
	}
	return grpcServer, listener, service.Logs(), nil
}

// extensionRunAs returns cluster.hcl's extensions.run_as, or "" for the
// current user.
func extensionRunAs(cfg *config.Cluster) string {
	if cfg == nil || cfg.Cluster.Extensions == nil {
		return ""
	}
	return cfg.Cluster.Extensions.RunAs
}

// apiRateLimit maps the cluster.hcl server.rate_limit block onto the API
// server's limiter options; a nil block disables limiting.
func apiRateLimit(cfg *config.Cluster) *api.RateLimit {
	if cfg == nil || cfg.Cluster.Server == nil || cfg.Cluster.Server.RateLimit == nil {
		return nil
	}
	rl := cfg.Cluster.Server.RateLimit
	return &api.RateLimit{
		RequestsPerSecond:     rl.RequestsPerSecond,
		Burst:                 rl.Burst,
		JoinRequestsPerSecond: rl.JoinRequestsPerSecond,
		JoinBurst:             rl.JoinBurst,
	}
}

// monitorStorage keeps territory_storage_up in step with etcd so a scrape
// can alert on storage loss without calling /readyz.
func monitorStorage(ctx context.Context, store storage.Store, instruments *metrics.Set) {
	prober, ok := store.(interface {
		KeyCount(ctx context.Context) (int64, error)
	})
	probe := func() {
		if !ok {
			instruments.StorageUp.Set(1)
			return
		}
		probeCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		if _, err := prober.KeyCount(probeCtx); err != nil {
			instruments.StorageUp.Set(0)
			return
		}
		instruments.StorageUp.Set(1)
	}
	probe()
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			probe()
		}
	}
}

// openExtensionStore resolves where extension packages live: --extensions-dir,
// then cluster.hcl's extensions.dir, then a dev-friendly default. A default
// that cannot be created only disables package uploads; an explicit directory
// that cannot be created is a startup error.
func openExtensionStore(cfg *config.Cluster, opts *options, logger *zap.Logger) (*extension.Store, error) {
	dir, explicit := "", true
	switch {
	case opts.extensionsDir != "":
		dir = opts.extensionsDir
	case cfg.Cluster.Extensions != nil && cfg.Cluster.Extensions.Dir != "":
		dir = cfg.Cluster.Extensions.Dir
	case opts.dev:
		dir, explicit = filepath.Join(os.TempDir(), "territory-extensions"), false
	default:
		dir, explicit = extension.DefaultDir, false
	}
	store, err := extension.NewStore(dir)
	if err != nil {
		if explicit {
			return nil, err
		}
		logger.Warn("extension directory is not usable; package installs are disabled", zap.String("dir", dir), zap.Error(err))
		return nil, nil
	}
	return store, nil
}

// loadCA reads the cluster CA when one has been initialised. A missing CA is
// not an error: a dev cluster has no identities and runs without join or RBAC.
func loadCA(opts *options, logger *zap.Logger) (*pki.CA, error) {
	ca, err := pki.LoadCAFromDir(opts.pkiDir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			logger.Info("no cluster CA; join and RBAC are disabled", zap.String("pkiDir", opts.pkiDir))
			return nil, nil
		}
		return nil, err
	}
	return ca, nil
}

// tlsFiles resolves the serving certificate from flags, then config.
func tlsFiles(cfg *config.Cluster, opts *options) (cert, key string) {
	if opts.tlsCert != "" && opts.tlsKey != "" {
		return opts.tlsCert, opts.tlsKey
	}
	if server := cfg.Cluster.Server; server != nil {
		return server.TLSCert, server.TLSKey
	}
	return "", ""
}

func tlsOptions(cfg *config.Cluster, opts *options) *api.TLSConfig {
	if isPlaintext(cfg, opts) {
		return nil
	}
	server := cfg.Cluster.Server
	if server == nil {
		return nil
	}
	return &api.TLSConfig{
		CertFile:     server.TLSCert,
		KeyFile:      server.TLSKey,
		ClientCAFile: server.ClientCA,
	}
}
