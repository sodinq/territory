// Package cli implements trctl. Every command is an API call: the CLI never
// touches etcd or a cluster's files, which is what makes it safe to run from a
// workstation.
package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/sodinq/territory/internal/client"
	"github.com/sodinq/territory/internal/version"
)

type Options struct {
	Server   string
	CACert   string
	Cert     string
	Key      string
	Insecure bool
	Timeout  time.Duration
	Output   string
	Out      io.Writer
	ErrOut   io.Writer
}

func init() {
	// On Windows cobra's pre-run hook walks the process table to detect a
	// double-click before every command, which costs a few hundred
	// milliseconds per invocation and prints a splash screen nobody asked
	// for. trctl is a command-line tool.
	cobra.MousetrapHelpText = ""
}

func New(opts Options) *cobra.Command {
	if opts.Out == nil {
		opts.Out = os.Stdout
	}
	if opts.ErrOut == nil {
		opts.ErrOut = os.Stderr
	}
	if opts.Server == "" {
		opts.Server = os.Getenv("TERRITORY_SERVER")
	}
	if opts.Server == "" {
		opts.Server = client.DefaultEndpoint
	}
	if opts.Timeout == 0 {
		opts.Timeout = client.DefaultTimeout
	}
	if opts.Output == "" {
		opts.Output = "table"
	}

	root := &cobra.Command{
		Use:   "trctl",
		Short: "Manage a territory Minecraft cluster",
		Long: `trctl is the command-line client of a territory cluster.

It talks to the control plane's API server over HTTPS with mTLS, the same
way every other API client does. Configuration comes from flags or the
environment:

  TERRITORY_SERVER   API server endpoint (default ` + client.DefaultEndpoint + `)
  TERRITORY_CA       CA bundle used to verify the API server
  TERRITORY_CERT     client certificate
  TERRITORY_KEY      client private key
`,
		SilenceUsage:  true,
		SilenceErrors: true,
		Version:       version.Version,
	}
	root.SetVersionTemplate("{{.Version}}\n")

	flags := root.PersistentFlags()
	flags.StringVar(&opts.Server, "server", opts.Server, "API server endpoint (env TERRITORY_SERVER)")
	flags.StringVar(&opts.CACert, "ca", envOr("TERRITORY_CA", opts.CACert), "CA bundle used to verify the API server (env TERRITORY_CA)")
	flags.StringVar(&opts.Cert, "cert", envOr("TERRITORY_CERT", opts.Cert), "client certificate (env TERRITORY_CERT)")
	flags.StringVar(&opts.Key, "key", envOr("TERRITORY_KEY", opts.Key), "client private key (env TERRITORY_KEY)")
	flags.BoolVar(&opts.Insecure, "insecure", opts.Insecure, "skip TLS verification (dev mode only)")
	flags.DurationVar(&opts.Timeout, "timeout", opts.Timeout, "per-request timeout")
	flags.StringVarP(&opts.Output, "output", "o", opts.Output, "output format: table, wide, json or name")

	root.AddCommand(
		newGetCommand(&opts),
		newDescribeCommand(&opts),
		newApplyCommand(&opts),
		newDeleteCommand(&opts),
		newLogsCommand(&opts),
		newVersionCommand(&opts),
		newInitCommand(&opts),
		newJoinCommand(&opts),
		newTokenCommand(&opts),
		newExtensionCommand(&opts),
		newBackupCommand(&opts),
		newRestoreCommand(&opts),
		newResetCommand(&opts),
		newUpgradeCommand(&opts),
		newLifecycleCommand(&opts),
	)
	return root
}

func Execute() int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	root := New(Options{})
	if err := root.ExecuteContext(ctx); err != nil {
		fmt.Fprintln(os.Stderr, "Error:", err)
		if _, ok := errors.AsType[*usageError](err); ok {
			return 2
		}
		return 1
	}
	return 0
}

type usageError struct {
	err error
}

func (e *usageError) Error() string { return e.err.Error() }

func (e *usageError) Unwrap() error { return e.err }

func usagef(format string, args ...any) error {
	return &usageError{err: fmt.Errorf(format, args...)}
}

func envOr(key, fallback string) string {
	if value, ok := os.LookupEnv(key); ok && value != "" {
		return value
	}
	return fallback
}

func clientFor(opts *Options) (*client.Client, error) {
	cfg := client.Config{
		Endpoint:   opts.Server,
		CACertFile: opts.CACert,
		CertFile:   opts.Cert,
		KeyFile:    opts.Key,
		Insecure:   opts.Insecure,
		Timeout:    opts.Timeout,
	}
	api, err := client.New(cfg)
	if err != nil {
		return nil, err
	}
	return api, nil
}

func requestContext(cmd *cobra.Command, opts *Options) (context.Context, context.CancelFunc) {
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = client.DefaultTimeout
	}
	ctx := cmd.Context()
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithTimeout(ctx, timeout)
}
