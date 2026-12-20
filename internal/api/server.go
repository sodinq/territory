// Handlers are uniform over the kind registry, so a new kind needs no handler changes.
package api

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/sodinq/territory/internal/audit"
	"github.com/sodinq/territory/internal/extension"
	"github.com/sodinq/territory/internal/pki"
	"github.com/sodinq/territory/internal/resource"
	"github.com/sodinq/territory/internal/version"
	"github.com/sodinq/territory/internal/worlds"
	"go.uber.org/zap"
)

const DefaultAddr = ":9443"

type Options struct {
	Addr                  string
	Resources             *resource.Client
	Authorizer            Authorizer
	Logger                *zap.Logger
	Insecure              bool
	AllowInsecureRemote   bool
	TLS                   *TLSConfig
	Registry              *prometheus.Registry
	Logs                  LogSource
	PKI                   *pki.CA
	Extensions            *extension.Store
	ExtensionVerification *extension.Verification
	Worlds                *worlds.Store
	Audit                 *audit.Recorder
	RateLimit             *RateLimit
	Now                   func() time.Time
	ReadHeaderTimeout     time.Duration
	ShutdownGrace         time.Duration
}

type TLSConfig struct {
	CertFile     string
	KeyFile      string
	ClientCAFile string
	MinVersion   uint16
}

type Server struct {
	opts     Options
	log      *zap.Logger
	authz    Authorizer
	mux      *http.ServeMux
	registry *prometheus.Registry
	metrics  *metrics
	audit    *audit.Recorder
	limiter  *rateLimiter
	started  time.Time
}

func New(opts Options) (*Server, error) {
	if opts.Resources == nil {
		return nil, errors.New("api: Resources is required")
	}
	if opts.Addr == "" {
		opts.Addr = DefaultAddr
	}
	if opts.Insecure && opts.TLS != nil {
		return nil, errors.New("api: Insecure and TLS are mutually exclusive")
	}
	if !opts.Insecure && opts.TLS == nil {
		return nil, errors.New("api: TLS is required unless Insecure is set")
	}
	if opts.Insecure && !opts.AllowInsecureRemote && !isLoopbackAddr(opts.Addr) {
		return nil, fmt.Errorf("api: refusing plaintext HTTP on %q: loopback only, or set AllowInsecureRemote", opts.Addr)
	}
	authz := opts.Authorizer
	if authz == nil {
		// With a CA the cluster has identities, so it also has roles.
		if opts.PKI != nil {
			authz = NewRBACAuthorizerWithResources(opts.Resources)
		} else {
			authz = AllowAll{}
		}
	}
	log := opts.Logger
	if log == nil {
		log = zap.NewNop()
	}
	if opts.ReadHeaderTimeout == 0 {
		opts.ReadHeaderTimeout = 10 * time.Second
	}
	if opts.ShutdownGrace == 0 {
		opts.ShutdownGrace = 15 * time.Second
	}
	registry := opts.Registry
	if registry == nil {
		registry = prometheus.NewRegistry()
	}
	m := newMetrics(registry)
	auditRecorder := opts.Audit
	if auditRecorder == nil {
		auditRecorder = audit.NewRecorder(opts.Resources, audit.Options{Logger: log})
	}
	auditRecorder.AddDropHook(m.auditDropped.Inc)
	limiter := newRateLimiter(opts.RateLimit, opts.Now)
	limiter.onHit = func(endpoint string) { m.rateLimited.WithLabelValues(endpoint).Inc() }
	server := &Server{
		opts:     opts,
		log:      log,
		authz:    authz,
		mux:      http.NewServeMux(),
		registry: registry,
		metrics:  m,
		audit:    auditRecorder,
		limiter:  limiter,
		started:  time.Now(),
	}
	server.routes()
	if err := server.syncDefinitions(context.Background()); err != nil {
		return nil, fmt.Errorf("api: load resource definitions: %w", err)
	}
	return server, nil
}

func (s *Server) Handler() http.Handler {
	return s.metrics.instrument(s.limiter.middleware(s.auditMiddleware(s.mux)))
}

func (s *Server) Audit() *audit.Recorder { return s.audit }

func (s *Server) Registry() *prometheus.Registry { return s.registry }

func (s *Server) Run(ctx context.Context) error {
	watchCtx, stopWatch := context.WithCancel(ctx)
	defer stopWatch()
	go func() {
		if err := WatchDefinitions(watchCtx, s.opts.Resources, s.log); err != nil && watchCtx.Err() == nil {
			s.log.Warn("resource definition watcher stopped", zap.Error(err))
		}
	}()
	handler := s.Handler()
	httpServer := &http.Server{
		Addr:              s.opts.Addr,
		Handler:           handler,
		ReadHeaderTimeout: s.opts.ReadHeaderTimeout,
		BaseContext:       func(net.Listener) context.Context { return ctx },
	}
	listener, err := net.Listen("tcp", s.opts.Addr)
	if err != nil {
		return fmt.Errorf("api: listen %s: %w", s.opts.Addr, err)
	}
	scheme := "https"
	if s.opts.Insecure {
		scheme = "http"
		s.log.Warn("serving plaintext HTTP", zap.String("addr", listener.Addr().String()), zap.String("reason", "insecure mode"))
	} else {
		tlsConfig, err := s.tlsConfig()
		if err != nil {
			_ = listener.Close()
			return err
		}
		listener = tls.NewListener(listener, tlsConfig)
	}
	s.log.Info("api server listening", zap.String("addr", listener.Addr().String()), zap.String("scheme", scheme), zap.String("version", version.Version))
	errCh := make(chan error, 1)
	go func() {
		err := httpServer.Serve(listener)
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
			return
		}
		errCh <- nil
	}()
	select {
	case err := <-errCh:
		return err
	case <-ctx.Done():
	}
	shutdownCtx, cancel := context.WithTimeout(context.Background(), s.opts.ShutdownGrace)
	defer cancel()
	s.log.Info("api server shutting down")
	if err := httpServer.Shutdown(shutdownCtx); err != nil {
		return fmt.Errorf("api: shutdown: %w", err)
	}
	return <-errCh
}

func (s *Server) tlsConfig() (*tls.Config, error) {
	cfg := s.opts.TLS
	cert, err := tls.LoadX509KeyPair(cfg.CertFile, cfg.KeyFile)
	if err != nil {
		return nil, fmt.Errorf("api: load serving certificate: %w", err)
	}
	minVersion := cfg.MinVersion
	if minVersion == 0 {
		minVersion = tls.VersionTLS13
	}
	out := &tls.Config{
		Certificates: []tls.Certificate{cert},
		MinVersion:   minVersion,
	}
	if cfg.ClientCAFile != "" {
		pem, err := os.ReadFile(cfg.ClientCAFile)
		if err != nil {
			return nil, fmt.Errorf("api: read client CA: %w", err)
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(pem) {
			return nil, fmt.Errorf("api: client CA %s contains no certificates", cfg.ClientCAFile)
		}
		out.ClientCAs = pool
		out.ClientAuth = tls.VerifyClientCertIfGiven
	}
	return out, nil
}

func isLoopbackAddr(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	if host == "" {
		return false
	}
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}
