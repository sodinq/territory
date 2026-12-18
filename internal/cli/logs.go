package cli

import (
	"encoding/json"
	"fmt"
	"github.com/spf13/cobra"
	"io"
	"slices"

	"github.com/sodinq/territory/api/v1alpha1"
	"github.com/sodinq/territory/internal/client"
)

// newLogsCommand streams a workload's server output. The allocation is
// resolved from the workload name, because that is what an operator knows.
func newLogsCommand(opts *Options) *cobra.Command {
	var (
		follow     bool
		tail       int
		allocation string
	)
	cmd := &cobra.Command{
		Use:   "logs <workload>",
		Short: "Stream a workload's server logs",
		Long: `Prints the recent output of a workload's server and, with -f, keeps
streaming. The history lives in the control plane's log buffer (bounded per
allocation); a replica that has never reported output has nothing to show.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			api, err := clientFor(opts)
			if err != nil {
				return err
			}
			ctx := cmd.Context()
			target, err := resolveAllocation(cmd, api, args[0], allocation)
			if err != nil {
				return err
			}
			body, err := api.Logs(ctx, target, tail, follow)
			if err != nil {
				return err
			}
			defer body.Close()
			_, err = io.Copy(opts.Out, body)
			return err
		},
	}
	cmd.Flags().BoolVarP(&follow, "follow", "f", false, "keep streaming new output")
	cmd.Flags().IntVar(&tail, "tail", 200, "how many lines of history to print first")
	cmd.Flags().StringVar(&allocation, "allocation", "", "read this allocation instead of resolving the workload's first replica")
	return cmd
}

// resolveAllocation finds the allocation to read: an explicit one, or the
// lowest-ordinal allocation of the workload.
func resolveAllocation(cmd *cobra.Command, api *client.Client, workloadName, explicit string) (string, error) {
	if explicit != "" {
		return explicit, nil
	}
	list, err := api.List(cmd.Context(), v1alpha1.KindAllocation, "io.github.sodinq.territory/workload="+workloadName)
	if err != nil {
		return "", err
	}
	if len(list.Items) == 0 {
		return "", fmt.Errorf("workload %q has no allocations yet; apply it and wait for a node to pick it up", workloadName)
	}
	names := make([]string, 0, len(list.Items))
	for _, raw := range list.Items {
		allocation := &v1alpha1.Allocation{}
		if err := json.Unmarshal(raw, allocation); err != nil {
			return "", err
		}
		names = append(names, allocation.ObjectMeta.Name)
	}
	slices.Sort(names)
	return names[0], nil
}
