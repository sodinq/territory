package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/sodinq/territory/api/v1"
	"github.com/sodinq/territory/internal/client"
	"github.com/spf13/cobra"
)

func newCordonCommand(opts *Options) *cobra.Command {
	return &cobra.Command{
		Use:   "cordon [node] <name>",
		Short: "Mark a node unschedulable",
		Args:  cobra.RangeArgs(1, 2),
		RunE: func(cmd *cobra.Command, args []string) error {
			name, err := nodeNameArg(args, "cordon")
			if err != nil {
				return err
			}
			return setNodeCordoned(cmd, opts, name, true)
		},
	}
}

func newUncordonCommand(opts *Options) *cobra.Command {
	return &cobra.Command{
		Use:   "uncordon [node] <name>",
		Short: "Mark a node schedulable again",
		Args:  cobra.RangeArgs(1, 2),
		RunE: func(cmd *cobra.Command, args []string) error {
			name, err := nodeNameArg(args, "uncordon")
			if err != nil {
				return err
			}
			return setNodeCordoned(cmd, opts, name, false)
		},
	}
}

func newDrainCommand(opts *Options) *cobra.Command {
	var (
		timeout time.Duration
		force   bool
	)
	cmd := &cobra.Command{
		Use:   "drain [node] <name> [--timeout <duration>] [--force]",
		Short: "Cordon a node, evict its allocations and wait for replacements",
		Long: `Cordon a node, delete every Allocation bound to it and wait until each
affected Workload has its replicas running and ready on other nodes.

The node stays cordoned. With --force the allocations are evicted but the
command returns without waiting. On timeout it reports the pending Workloads
and exits non-zero, leaving the node cordoned. Re-running is safe.`,
		Args: cobra.RangeArgs(1, 2),
		RunE: func(cmd *cobra.Command, args []string) error {
			name, err := nodeNameArg(args, "drain")
			if err != nil {
				return err
			}
			if timeout < 0 {
				return usagef("--timeout must not be negative")
			}
			api, err := clientFor(opts)
			if err != nil {
				return err
			}
			ctx := cmd.Context()
			if ctx == nil {
				ctx = context.Background()
			}
			return drainNode(ctx, api, opts, name, timeout, force)
		},
	}
	cmd.Flags().DurationVar(&timeout, "timeout", 2*time.Minute, "how long to wait for replacements")
	cmd.Flags().BoolVar(&force, "force", false, "evict allocations and return without waiting for replacements")
	return cmd
}

func nodeNameArg(args []string, command string) (string, error) {
	if len(args) == 1 {
		if args[0] == "" || args[0] == "node" {
			return "", usagef("usage: trctl %s [node] <name>", command)
		}
		return args[0], nil
	}
	if args[0] != "node" || args[1] == "" {
		return "", usagef("usage: trctl %s [node] <name>", command)
	}
	return args[1], nil
}

func setNodeCordoned(cmd *cobra.Command, opts *Options, name string, cordoned bool) error {
	api, err := clientFor(opts)
	if err != nil {
		return err
	}
	ctx, cancel := requestContext(cmd, opts)
	defer cancel()
	changed, err := updateNodeCordon(ctx, api, name, cordoned)
	if err != nil {
		return err
	}
	state := "cordoned"
	if !cordoned {
		state = "uncordoned"
	}
	if changed {
		fmt.Fprintf(opts.Out, "node %q %s\n", name, state)
	} else {
		fmt.Fprintf(opts.Out, "node %q already %s\n", name, state)
	}
	return nil
}

func updateNodeCordon(ctx context.Context, api *client.Client, name string, cordoned bool) (bool, error) {
	raw, err := api.Get(ctx, v1.KindNode, name)
	if err != nil {
		if client.IsNotFound(err) {
			return false, fmt.Errorf("node %q not found", name)
		}
		return false, err
	}
	var node v1.Node
	if err := json.Unmarshal(raw, &node); err != nil {
		return false, fmt.Errorf("decode node %q: %w", name, err)
	}
	if node.Spec.Unschedulable == cordoned {
		return false, nil
	}
	node.Spec.Unschedulable = cordoned
	payload, err := json.Marshal(&node)
	if err != nil {
		return false, err
	}
	if _, err := api.Update(ctx, v1.KindNode, name, payload); err != nil {
		return false, fmt.Errorf("update node %q: %w", name, err)
	}
	return true, nil
}

func drainNode(ctx context.Context, api *client.Client, opts *Options, nodeName string, timeout time.Duration, force bool) error {
	if _, err := updateNodeCordon(ctx, api, nodeName, true); err != nil {
		return err
	}
	list, err := api.ListQuery(ctx, v1.KindAllocation, nil)
	if err != nil {
		return err
	}
	bound := make([]v1.Allocation, 0)
	for _, raw := range list.Items {
		var allocation v1.Allocation
		if err := json.Unmarshal(raw, &allocation); err != nil {
			return fmt.Errorf("decode allocation: %w", err)
		}
		if allocation.Spec.NodeName == nodeName {
			bound = append(bound, allocation)
		}
	}
	sort.Slice(bound, func(i, j int) bool { return bound[i].ObjectMeta.Name < bound[j].ObjectMeta.Name })
	affected := map[string]bool{}
	for _, allocation := range bound {
		if allocation.Spec.WorkloadName != "" {
			affected[allocation.Spec.WorkloadName] = true
		}
		if err := api.Delete(ctx, v1.KindAllocation, allocation.ObjectMeta.Name, allocation.ObjectMeta.ResourceVersion); err != nil && !client.IsNotFound(err) {
			return fmt.Errorf("evict allocation %q: %w", allocation.ObjectMeta.Name, err)
		}
	}
	if force {
		fmt.Fprintf(opts.Out, "node %q drained (forced): evicted %d allocation(s), node remains cordoned\n", nodeName, len(bound))
		return nil
	}
	if len(bound) == 0 {
		fmt.Fprintf(opts.Out, "node %q drained: no allocations on it, node remains cordoned\n", nodeName)
		return nil
	}
	deadline := time.Now().Add(timeout)
	for {
		pending, remaining, err := drainPending(ctx, api, affected, nodeName)
		if err != nil {
			return err
		}
		if len(pending) == 0 {
			fmt.Fprintf(opts.Out, "node %q drained: evicted %d allocation(s), all replacements ready off-node\n", nodeName, len(bound))
			return nil
		}
		if !time.Now().Before(deadline) {
			names := make([]string, 0, len(pending))
			for workload := range pending {
				names = append(names, workload)
			}
			sort.Strings(names)
			parts := make([]string, 0, len(names))
			for _, workload := range names {
				parts = append(parts, workload+" "+pending[workload])
			}
			return fmt.Errorf("drain node %q: timed out after %s waiting for replacements; node remains cordoned; pending: %s", nodeName, timeout, strings.Join(parts, ", "))
		}
		wait := min(200*time.Millisecond, time.Until(deadline))
		if wait <= 0 || remaining == 0 {
			wait = 10 * time.Millisecond
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(wait):
		}
	}
}

func drainPending(ctx context.Context, api *client.Client, affected map[string]bool, drainedNode string) (map[string]string, int, error) {
	pending := map[string]string{}
	if len(affected) == 0 {
		return pending, 0, nil
	}
	list, err := api.ListQuery(ctx, v1.KindAllocation, nil)
	if err != nil {
		return nil, 0, err
	}
	readyByWorkload := map[string]int{}
	for _, raw := range list.Items {
		var allocation v1.Allocation
		if err := json.Unmarshal(raw, &allocation); err != nil {
			return nil, 0, fmt.Errorf("decode allocation: %w", err)
		}
		if allocation.Spec.NodeName == drainedNode || allocation.Spec.Stop || !allocationRunningReady(&allocation) {
			continue
		}
		if affected[allocation.Spec.WorkloadName] {
			readyByWorkload[allocation.Spec.WorkloadName]++
		}
	}
	remaining := 0
	for workload := range affected {
		raw, err := api.Get(ctx, v1.KindWorkload, workload)
		if err != nil {
			if client.IsNotFound(err) {
				continue
			}
			return nil, 0, err
		}
		var object v1.Workload
		if err := json.Unmarshal(raw, &object); err != nil {
			return nil, 0, fmt.Errorf("decode workload %q: %w", workload, err)
		}
		desired := int(object.Spec.Replicas)
		ready := readyByWorkload[workload]
		if ready < desired {
			pending[workload] = fmt.Sprintf("%d/%d ready off-node", ready, desired)
			remaining += desired - ready
		}
	}
	return pending, remaining, nil
}

func allocationRunningReady(allocation *v1.Allocation) bool {
	if allocation.Status.Phase != v1.AllocationPhaseRunning {
		return false
	}
	if condition, ok := v1.GetCondition(allocation.Status.Conditions, v1.ConditionReady); ok {
		return condition.Status == v1.ConditionTrue
	}
	return true
}
