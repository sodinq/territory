package cli

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/sodinq/territory/api/v1alpha1"
	"github.com/sodinq/territory/internal/client"
)

func newResetCommand(opts *Options) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "reset",
		Short: "Reset cluster state that a machine can rebuild",
	}
	cmd.AddCommand(newResetNodeCommand(opts))
	return cmd
}

func newResetNodeCommand(opts *Options) *cobra.Command {
	var force bool
	cmd := &cobra.Command{
		Use:   "node <name>",
		Short: "Remove one node, its lease and its allocations",
		Long: `Remove one Node object, its lease and the allocations bound to it.

Refused while active allocations exist (any phase other than Succeeded or
Failed) unless --force is given; --force deletes those allocations first,
which tells the agent to stop their processes. Other nodes and their
allocations are untouched.

The machine keeps its certificates: stop the agent, delete its data directory
or run trctl join again, then start the agent to re-join.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			name := args[0]
			api, err := clientFor(opts)
			if err != nil {
				return err
			}
			ctx, cancel := requestContext(cmd, opts)
			defer cancel()

			nodeRaw, err := api.Get(ctx, "nodes", name)
			if err != nil {
				if client.IsNotFound(err) {
					return fmt.Errorf("node %q not found", name)
				}
				return err
			}
			nodeMeta, err := decodeMeta(nodeRaw)
			if err != nil {
				return err
			}

			list, err := api.ListQuery(ctx, "allocations", nil)
			if err != nil {
				return err
			}
			type boundAllocation struct {
				name     string
				revision int64
				active   bool
			}
			var bound []boundAllocation
			for _, raw := range list.Items {
				var allocation v1alpha1.Allocation
				if err := json.Unmarshal(raw, &allocation); err != nil {
					return fmt.Errorf("decode allocation: %w", err)
				}
				if allocation.Spec.NodeName != name {
					continue
				}
				bound = append(bound, boundAllocation{
					name:     allocation.ObjectMeta.Name,
					revision: allocation.ObjectMeta.ResourceVersion,
					active:   !allocation.Status.Phase.Terminal(),
				})
			}
			slices.SortFunc(bound, func(a, b boundAllocation) int { return strings.Compare(a.name, b.name) })

			var active []string
			for _, allocation := range bound {
				if allocation.active {
					active = append(active, allocation.name)
				}
			}
			if len(active) > 0 && !force {
				return fmt.Errorf("node %q still has %d active allocation(s): %s; delete them first or pass --force",
					name, len(active), strings.Join(active, ", "))
			}

			for _, allocation := range bound {
				if err := api.Delete(ctx, "allocations", allocation.name, allocation.revision); err != nil {
					return fmt.Errorf("delete allocation %q: %w", allocation.name, err)
				}
			}
			if err := api.Delete(ctx, "nodes", name, nodeMeta.ResourceVersion); err != nil {
				return fmt.Errorf("delete node %q: %w", name, err)
			}
			fmt.Fprintf(opts.Out, "reset node %q: deleted %d allocation(s), removed the node and its lease\n", name, len(bound))
			return nil
		},
	}
	cmd.Flags().BoolVar(&force, "force", false, "delete active allocations instead of refusing")
	return cmd
}
