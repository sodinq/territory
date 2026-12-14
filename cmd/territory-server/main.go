// Command territory-server is the territory control plane: API server,
// scheduler and controllers in one process (0.1) or as separate roles
// selected by flags.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/sodinq/territory/internal/apiserver"
	"github.com/sodinq/territory/internal/config"
	"github.com/sodinq/territory/internal/controller"
	"github.com/sodinq/territory/internal/resource"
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
	configFile string
	listen     string
	etcdAddrs  []string
	dev        bool
	insecure   bool
	tlsCert    string
	tlsKey     string
	clientCA   string
	logLevel   string
	logFormat  string
	noAPI      bool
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
	flags.BoolVar(&opts.dev, "dev", false, "run a single-machine dev cluster: in-memory store, plaintext HTTP on loopback")
	flags.BoolVar(&opts.insecure, "insecure", false, "serve plaintext HTTP (requires a loopback listen address)")
	flags.StringVar(&opts.tlsCert, "tls-cert", "", "API server certificate")
	flags.StringVar(&opts.tlsKey, "tls-key", "", "API server private key")
	flags.StringVar(&opts.clientCA, "client-ca", "", "CA that must have signed client certificates")
	flags.StringVar(&opts.logLevel, "log-level", "info", "log level: debug, info, warn, error")
	flags.StringVar(&opts.logFormat, "log-format", "text", "log format: text or json")
	flags.BoolVar(&opts.noAPI, "no-api", false, "run controllers only (no API server)")
	return cmd
}

func run(parent context.Context, opts *options) error {
	logger, err := newLogger(opts.logLevel, opts.logFormat)
	if err != nil {
		return err
	}
	slog.SetDefault(logger)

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

	resources := resource.NewClient(store)

	reconcilerList := []controller.Reconciler{
		controller.NewNodeReconciler(resources),
	}
	manager, err := controller.NewManager(controller.Options{Resources: resources, Logger: logger})
	if err != nil {
		return err
	}
	if err := manager.Register(reconcilerList...); err != nil {
		return err
	}
	errCh := make(chan error, 2)
	go func() {
		if err := manager.Run(ctx); err != nil {
			errCh <- fmt.Errorf("controllers: %w", err)
		}
	}()

	if !opts.noAPI {
		server, err := apiserver.New(apiserver.Options{
			Addr:      listenAddr(cfg, opts),
			Resources: resources,
			Logger:    logger,
			Insecure:  isPlaintext(cfg, opts),
			TLS:       tlsOptions(cfg, opts),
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

	select {
	case err := <-errCh:
		return err
	case <-ctx.Done():
		logger.Info("shutting down")
		return nil
	}
}

func openStore(ctx context.Context, cfg *config.Cluster, opts *options, logger *slog.Logger) (storage.Store, func(), error) {
	if opts.dev {
		logger.Warn("using an in-memory store: cluster state is lost on restart", "reason", "--dev")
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
	logger.Info("connected to etcd", "endpoints", endpoints)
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
	return apiserver.DefaultAddr
}

func isPlaintext(_ *config.Cluster, opts *options) bool {
	return opts.dev || opts.insecure
}

func tlsOptions(cfg *config.Cluster, opts *options) *apiserver.TLSConfig {
	if isPlaintext(cfg, opts) {
		return nil
	}
	server := cfg.Cluster.Server
	if server == nil {
		return nil
	}
	return &apiserver.TLSConfig{
		CertFile:     server.TLSCert,
		KeyFile:      server.TLSKey,
		ClientCAFile: server.ClientCA,
	}
}

func newLogger(level, format string) (*slog.Logger, error) {
	var parsedLevel slog.Level
	switch level {
	case "debug":
		parsedLevel = slog.LevelDebug
	case "info", "":
		parsedLevel = slog.LevelInfo
	case "warn":
		parsedLevel = slog.LevelWarn
	case "error":
		parsedLevel = slog.LevelError
	default:
		return nil, errors.New("log-level must be debug, info, warn or error")
	}
	handlerOpts := &slog.HandlerOptions{Level: parsedLevel}
	switch format {
	case "text", "":
		return slog.New(slog.NewTextHandler(os.Stderr, handlerOpts)), nil
	case "json":
		return slog.New(slog.NewJSONHandler(os.Stderr, handlerOpts)), nil
	default:
		return nil, errors.New("log-format must be text or json")
	}
}
