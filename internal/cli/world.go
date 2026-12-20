package cli

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	"github.com/sodinq/territory/api/v1"
	"github.com/spf13/cobra"
)

func newWorldCommand(opts *Options) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "world",
		Short: "Inspect and manage world snapshots",
	}
	cmd.AddCommand(newWorldExportCommand(opts))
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

func newWorldExportCommand(opts *Options) *cobra.Command {
	var file string
	cmd := &cobra.Command{
		Use:   "export <snapshot> --file <path>",
		Short: "Download a world snapshot archive",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if file == "" {
				return usagef("--file is required: where to write the snapshot archive")
			}
			api, err := clientFor(opts)
			if err != nil {
				return err
			}
			ctx := cmd.Context()
			if ctx == nil {
				ctx = context.Background()
			}
			temporary, err := os.CreateTemp(filepath.Dir(file), ".world-export-*")
			if err != nil {
				return fmt.Errorf("create export file: %w", err)
			}
			tempName := temporary.Name()
			defer func() { _ = os.Remove(tempName) }()
			if err := temporary.Chmod(0o600); err != nil {
				_ = temporary.Close()
				return err
			}
			written, err := api.DownloadWorldSnapshot(ctx, args[0], temporary)
			if err != nil {
				_ = temporary.Close()
				return err
			}
			if err := temporary.Sync(); err != nil {
				_ = temporary.Close()
				return err
			}
			if err := temporary.Close(); err != nil {
				return err
			}
			if err := os.Rename(tempName, file); err != nil {
				return fmt.Errorf("write export %s: %w", file, err)
			}
			fmt.Fprintf(opts.Out, "wrote snapshot %q (%d bytes) to %s\n", args[0], written, file)
			return nil
		},
	}
	cmd.Flags().StringVarP(&file, "file", "f", "", "file to write the snapshot archive to")
	return cmd
}
