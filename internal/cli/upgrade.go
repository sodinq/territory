package cli

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/spf13/cobra"
)

func newUpgradeCommand(opts *Options) *cobra.Command {
	return &cobra.Command{
		Use:   "upgrade",
		Short: "Check versions before a rolling upgrade",
		Long: `Report the control plane version, whether storage is reachable and the
version of every agent, and warn when they differ.

This command changes nothing. A rolling upgrade is a manual stop-and-restart
with the new binary: upgrade the agents first, then the control-plane replicas
one at a time, taking a trctl backup before starting.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			api, err := clientFor(opts)
			if err != nil {
				return err
			}
			ctx, cancel := requestContext(cmd, opts)
			defer cancel()

			versionRaw, err := api.Version(ctx)
			if err != nil {
				return err
			}
			var server struct {
				GitVersion string `json:"gitVersion"`
			}
			if err := json.Unmarshal(versionRaw, &server); err != nil {
				return fmt.Errorf("decode server version: %w", err)
			}

			storageDetail := "reachable"
			if _, err := api.Ready(ctx); err != nil {
				storageDetail = err.Error()
			}

			list, err := api.ListQuery(ctx, "nodes", nil)
			if err != nil {
				return err
			}
			byVersion := map[string][]string{}
			total := 0
			for _, raw := range list.Items {
				var node struct {
					Metadata struct {
						Name string `json:"name"`
					} `json:"metadata"`
					Status struct {
						Agent struct {
							Version string `json:"version"`
						} `json:"agent"`
					} `json:"status"`
				}
				if err := json.Unmarshal(raw, &node); err != nil {
					return fmt.Errorf("decode node: %w", err)
				}
				total++
				version := node.Status.Agent.Version
				if version == "" {
					version = "unknown"
				}
				byVersion[version] = append(byVersion[version], node.Metadata.Name)
			}

			fmt.Fprintf(opts.Out, "control plane: %s\n", server.GitVersion)
			fmt.Fprintf(opts.Out, "storage:       %s\n", storageDetail)
			fmt.Fprintf(opts.Out, "agents:        %d node(s)\n", total)
			versions := make([]string, 0, len(byVersion))
			for version := range byVersion {
				versions = append(versions, version)
			}
			slices.Sort(versions)
			skewed := false
			for _, version := range versions {
				nodes := byVersion[version]
				slices.Sort(nodes)
				fmt.Fprintf(opts.Out, "  %-12s %s\n", version, strings.Join(nodes, ", "))
				if version != server.GitVersion {
					skewed = true
				}
			}
			switch {
			case total == 0:
				fmt.Fprintln(opts.Out, "\nno agents registered yet")
			case skewed:
				fmt.Fprintln(opts.Out, "\nwarning: versions differ; upgrade the agents first, then the control-plane replicas one at a time")
			default:
				fmt.Fprintln(opts.Out, "\nevery agent matches the control plane version")
			}
			fmt.Fprintln(opts.Out, "no changes made")
			return nil
		},
	}
}
