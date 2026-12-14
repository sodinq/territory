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

	join := &cobra.Command{
		Use:   "join <control-plane-endpoint>",
		Short: "Join this machine to a cluster as a worker node",
		Long: `Join this machine to an existing cluster as a node.

Planned behaviour (T05/T13): exchange the token for a client certificate,
write it to /etc/territory/pki, write the agent config, install the agent
service and start it.`,
		Args: cobra.ExactArgs(1),
		RunE: func(*cobra.Command, []string) error {
			return errors.New("join: not implemented yet (T05/T13); see docs/explanation/roadmap.md")
		},
	}
	join.Flags().String("token", "", "bootstrap token issued by `trctl token create`")
	join.Flags().StringArray("labels", nil, "node labels, e.g. --labels region=cn,disk=ssd")
	join.Flags().String("data-dir", "/var/lib/territory", "node data directory")

	token := &cobra.Command{
		Use:   "token <create|list|revoke>",
		Short: "Manage node join tokens",
		Long: `Manage bootstrap tokens.

A token is shown once when created; only its hash is stored as a
BootstrapToken object, so a leaked etcd snapshot does not leak cluster join
credentials.`,
		Args: cobra.MinimumNArgs(1),
		RunE: func(*cobra.Command, []string) error {
			return errors.New("token: not implemented yet (T05); see docs/explanation/roadmap.md")
		},
	}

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

	cmd.AddCommand(join, token, upgrade, reset)
	return cmd
}

func versionLine() string {
	info := version.Get()
	return fmt.Sprintf("%s (commit %s, built %s, %s, %s)", info.Version, info.GitCommit, info.BuildDate, info.GoVersion, info.Platform)
}
