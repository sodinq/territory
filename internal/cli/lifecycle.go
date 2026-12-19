package cli

import (
	"errors"
	"fmt"

	"github.com/sodinq/territory/internal/version"
	"github.com/spf13/cobra"
)

func newLifecycleCommand(opts *Options) *cobra.Command {
	cmd := &cobra.Command{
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
	cmd.AddCommand(reset)
	return cmd
}

func versionLine() string {
	info := version.Get()
	return fmt.Sprintf("%s (commit %s, built %s, %s, %s)", info.Version, info.GitCommit, info.BuildDate, info.GoVersion, info.Platform)
}
