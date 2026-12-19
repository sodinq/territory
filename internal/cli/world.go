package cli

import (
	"github.com/sodinq/territory/api/v1"
	"github.com/spf13/cobra"
)

func newWorldCommand(opts *Options) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "world",
		Short: "Inspect and manage world snapshots",
	}
	cmd.AddCommand(&cobra.Command{
		Use:     "list",
		Aliases: []string{"ls"},
		Short:   "List world snapshots",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			api, err := clientFor(opts)
			if err != nil {
				return err
			}
			ctx, cancel := requestContext(cmd, opts)
			defer cancel()
			info, err := resolveKind(ctx, api, v1.KindWorldSnapshot)
			if err != nil {
				return err
			}
			list, err := api.List(ctx, info.Plural, "")
			if err != nil {
				return err
			}
			return printList(opts.Out, info, list, opts.Output)
		},
	})
	return cmd
}
