package cli

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/spf13/cobra"

	"github.com/sodinq/territory/internal/backup"
)

func newBackupCommand(opts *Options) *cobra.Command {
	var file string
	cmd := &cobra.Command{
		Use:   "backup",
		Short: "Export every record under /territory to a JSON document",
		Long: `Write a portable backup of the cluster to a file. Extension package
directories live on the control plane's disk and are not included; re-install
extensions after restoring onto a new control plane.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if file == "" {
				return usagef("--file is required: where to write the backup document")
			}
			api, err := clientFor(opts)
			if err != nil {
				return err
			}
			ctx, cancel := requestContext(cmd, opts)
			defer cancel()
			document, err := api.Backup(ctx)
			if err != nil {
				return err
			}
			parsed, err := backup.Parse(document)
			if err != nil {
				return fmt.Errorf("server sent an unreadable backup: %w", err)
			}
			// Write next to the target and rename, so an interrupted backup
			// never leaves a half-written file under the final name.
			temporary := file + ".tmp"
			if err := os.WriteFile(temporary, document, 0o600); err != nil {
				return fmt.Errorf("write backup: %w", err)
			}
			if err := os.Rename(temporary, file); err != nil {
				_ = os.Remove(temporary)
				return fmt.Errorf("write backup %s: %w", filepath.Clean(file), err)
			}
			fmt.Fprintf(opts.Out, "wrote %d records to %s\n", len(parsed.Records), file)
			return nil
		},
	}
	cmd.Flags().StringVarP(&file, "file", "f", "", "backup file to write")
	return cmd
}

func newRestoreCommand(opts *Options) *cobra.Command {
	var (
		file  string
		force bool
	)
	cmd := &cobra.Command{
		Use:   "restore",
		Short: "Replace the cluster's records with a backup document",
		Long: `Restore a backup written by trctl backup. The cluster must be empty
unless --force is given, which deletes existing records first; take a fresh
backup before forcing a restore.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if file == "" {
				return usagef("--file is required: the backup document to restore")
			}
			data, err := os.ReadFile(file)
			if err != nil {
				return fmt.Errorf("read backup: %w", err)
			}
			if _, err := backup.Parse(data); err != nil {
				return err
			}
			api, err := clientFor(opts)
			if err != nil {
				return err
			}
			ctx, cancel := requestContext(cmd, opts)
			defer cancel()
			restored, err := api.Restore(ctx, data, force)
			if err != nil {
				return err
			}
			fmt.Fprintf(opts.Out, "restored %d records from %s\n", restored, file)
			return nil
		},
	}
	cmd.Flags().StringVarP(&file, "file", "f", "", "backup file to restore")
	cmd.Flags().BoolVar(&force, "force", false, "replace the cluster's records even when it is not empty")
	return cmd
}
