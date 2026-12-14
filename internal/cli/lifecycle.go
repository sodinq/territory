package cli

import (
	"errors"
	"fmt"

	"github.com/spf13/cobra"

	"github.com/sodinq/territory/internal/version"
)

func newLifecycleCommand(opts *Options) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "init",
		Short: "Initialise a control plane on this machine",
		Long: `Initialise this machine as the first control plane node.

Planned behaviour (T05/T13):

  1. preflight: check ports, clock, cgroups and that no cluster already runs;
  2. generate the cluster CA and the API server's certificate under
     /etc/territory/pki;
  3. start an embedded single-node etcd under /var/lib/territory/etcd
     (unless storage.etcd_endpoints points at an external cluster);
  4. write the server and agent config files;
  5. create the built-in ResourceDefinitions and the cluster version object;
  6. print a join token and the exact command an agent should run.`,
		Args: cobra.NoArgs,
		RunE: func(*cobra.Command, []string) error {
			return errors.New("init: not implemented yet (T05/T13); see docs/explanation/roadmap.md")
		},
	}
	cmd.Flags().String("config", "", "cluster.hcl to use instead of defaults")
	cmd.Flags().Bool("dev", false, "initialise a single-machine dev cluster with plaintext HTTP on loopback")
	cmd.Flags().String("cluster-name", "territory", "name of the cluster")

	upgrade := &cobra.Command{
		Use:   "upgrade",
		Short: "Upgrade the control plane or an agent (v0.3)",
		Args:  cobra.NoArgs,
		RunE: func(*cobra.Command, []string) error {
			return errors.New("upgrade: planned for v0.3; see docs/explanation/roadmap.md")
		},
	}

	reset := &cobra.Command{
		Use:   "reset",
		Short: "Remove territory components from this machine (v0.3)",
		Args:  cobra.NoArgs,
		RunE: func(*cobra.Command, []string) error {
			return errors.New("reset: planned for v0.3; see docs/explanation/roadmap.md")
		},
	}

	cmd.AddCommand(upgrade, reset)
	return cmd
}

func versionLine() string {
	info := version.Get()
	return fmt.Sprintf("%s (commit %s, built %s, %s, %s)", info.Version, info.GitCommit, info.BuildDate, info.GoVersion, info.Platform)
}
