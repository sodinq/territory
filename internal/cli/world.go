package cli

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/sodinq/territory/api/v1"
	"github.com/spf13/cobra"
)

func newWorldCommand(opts *Options) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "world",
		Short: "Inspect and manage world snapshots",
	}
	cmd.AddCommand(newWorldExportCommand(opts))
	cmd.AddCommand(newWorldImportCommand(opts))
	cmd.AddCommand(newWorldSnapshotCommand(opts))
	cmd.AddCommand(newWorldRestoreCommand(opts))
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

func newWorldImportCommand(opts *Options) *cobra.Command {
	var (
		file     string
		workload string
		ordinal  int32
		format   string
		reason   string
	)
	cmd := &cobra.Command{
		Use:   "import [<workload> <archive>] --file <path> --workload <name> [--ordinal <n>]",
		Short: "Upload a world snapshot archive",
		Args:  cobra.MaximumNArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) == 2 {
				if workload == "" {
					workload = args[0]
				}
				if file == "" {
					file = args[1]
				}
			} else if len(args) != 0 {
				return usagef("world import takes either <workload> <archive> or --workload and --file")
			}
			if file == "" || workload == "" {
				return usagef("--file and --workload are required")
			}
			api, err := clientFor(opts)
			if err != nil {
				return err
			}
			ctx := cmd.Context()
			if ctx == nil {
				ctx = context.Background()
			}
			source, err := os.Open(file)
			if err != nil {
				return fmt.Errorf("open import file: %w", err)
			}
			defer source.Close()
			hasher := sha256.New()
			size, err := io.Copy(hasher, source)
			if err != nil {
				return fmt.Errorf("hash import file: %w", err)
			}
			if _, err := source.Seek(0, io.SeekStart); err != nil {
				return fmt.Errorf("rewind import file: %w", err)
			}
			digest := hex.EncodeToString(hasher.Sum(nil))
			report, err := api.ImportWorldSnapshot(ctx, workload, ordinal, format, reason, digest, size, source)
			if err != nil {
				return err
			}
			fmt.Fprintf(opts.Out, "imported %d bytes as snapshot %q (deduplicated=%v)\n", report.SizeBytes, report.Name, report.Deduplicated)
			return nil
		},
	}
	cmd.Flags().StringVarP(&file, "file", "f", "", "archive file to upload")
	cmd.Flags().StringVar(&workload, "workload", "", "workload name the snapshot belongs to")
	cmd.Flags().Int32Var(&ordinal, "ordinal", 0, "replica ordinal the snapshot belongs to")
	cmd.Flags().StringVar(&format, "format", "tar", "archive format recorded on the snapshot")
	cmd.Flags().StringVar(&reason, "reason", "import", "reason recorded on the snapshot")
	return cmd
}

func worldContext(cmd *cobra.Command, timeout time.Duration) (context.Context, context.CancelFunc) {
	base := cmd.Context()
	if base == nil {
		base = context.Background()
	}
	if timeout <= 0 {
		timeout = 10 * time.Minute
	}
	return context.WithTimeout(base, timeout)
}

func newWorldSnapshotCommand(opts *Options) *cobra.Command {
	var (
		ordinal int32
		timeout time.Duration
	)
	cmd := &cobra.Command{
		Use:   "snapshot <workload> [--ordinal <n>]",
		Short: "Take an on-demand snapshot of a replica (briefly restarts it)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			api, err := clientFor(opts)
			if err != nil {
				return err
			}
			ctx, cancel := worldContext(cmd, timeout)
			defer cancel()
			workload := args[0]
			allocationName := fmt.Sprintf("%s-%d", workload, ordinal)
			before, err := api.List(ctx, "worldsnapshots", "")
			if err != nil {
				return err
			}
			existing := map[string]bool{}
			for _, raw := range before.Items {
				var snapshot v1.WorldSnapshot
				if json.Unmarshal(raw, &snapshot) == nil {
					existing[snapshot.ObjectMeta.Name] = true
				}
			}
			rawAllocation, err := api.Get(ctx, "allocations", allocationName)
			if err != nil {
				return fmt.Errorf("get allocation %s: %w", allocationName, err)
			}
			var allocation v1.Allocation
			if err := json.Unmarshal(rawAllocation, &allocation); err != nil {
				return fmt.Errorf("decode allocation %s: %w", allocationName, err)
			}
			allocation.Spec.Stop = true
			body, err := json.Marshal(&allocation)
			if err != nil {
				return err
			}
			if _, err := api.Update(ctx, "allocations", allocationName, body); err != nil {
				return fmt.Errorf("stop allocation %s for snapshot: %w", allocationName, err)
			}
			ticker := time.NewTicker(time.Second)
			defer ticker.Stop()
			for {
				list, listErr := api.List(ctx, "worldsnapshots", "")
				if listErr == nil {
					for _, raw := range list.Items {
						var snapshot v1.WorldSnapshot
						if json.Unmarshal(raw, &snapshot) != nil || existing[snapshot.ObjectMeta.Name] {
							continue
						}
						if snapshot.Spec.WorkloadName == workload && snapshot.Spec.Ordinal == ordinal {
							fmt.Fprintf(opts.Out, "stored snapshot %q (%d bytes) for %s\n", snapshot.ObjectMeta.Name, snapshot.Spec.SizeBytes, allocationName)
							return nil
						}
					}
				}
				select {
				case <-ctx.Done():
					return fmt.Errorf("timed out waiting for snapshot of %s: check allocation and agent logs", allocationName)
				case <-ticker.C:
				}
			}
		},
	}
	cmd.Flags().Int32Var(&ordinal, "ordinal", 0, "replica ordinal to snapshot")
	cmd.Flags().DurationVar(&timeout, "timeout", 10*time.Minute, "how long to wait for the snapshot")
	return cmd
}

func newWorldRestoreCommand(opts *Options) *cobra.Command {
	var timeout time.Duration
	cmd := &cobra.Command{
		Use:   "restore <snapshot>",
		Short: "Restore a snapshot into its workload replica (restarts it)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			api, err := clientFor(opts)
			if err != nil {
				return err
			}
			ctx, cancel := worldContext(cmd, timeout)
			defer cancel()
			snapshotName := args[0]
			rawSnapshot, err := api.Get(ctx, "worldsnapshots", snapshotName)
			if err != nil {
				return fmt.Errorf("get world snapshot %s: %w", snapshotName, err)
			}
			var snapshot v1.WorldSnapshot
			if err := json.Unmarshal(rawSnapshot, &snapshot); err != nil {
				return fmt.Errorf("decode world snapshot %s: %w", snapshotName, err)
			}
			workloadName := snapshot.Spec.WorkloadName
			rawWorkload, err := api.Get(ctx, "workloads", workloadName)
			if err != nil {
				return fmt.Errorf("get workload %s: %w", workloadName, err)
			}
			var workload v1.Workload
			if err := json.Unmarshal(rawWorkload, &workload); err != nil {
				return fmt.Errorf("decode workload %s: %w", workloadName, err)
			}
			if workload.ObjectMeta.Annotations == nil {
				workload.ObjectMeta.Annotations = map[string]string{}
			}
			workload.ObjectMeta.Annotations[v1.AnnotationRestoreSnapshot] = snapshotName
			workload.ObjectMeta.Annotations[v1.AnnotationRestoreOrdinal] = strconv.Itoa(int(snapshot.Spec.Ordinal))
			body, err := json.Marshal(&workload)
			if err != nil {
				return err
			}
			if _, err := api.Update(ctx, "workloads", workloadName, body); err != nil {
				return fmt.Errorf("request restore of %s on %s: %w", snapshotName, workloadName, err)
			}
			allocationName := fmt.Sprintf("%s-%d", workloadName, snapshot.Spec.Ordinal)
			ticker := time.NewTicker(time.Second)
			defer ticker.Stop()
			var lastErr error
			for {
				raw, getErr := api.Get(ctx, "workloads", workloadName)
				if getErr == nil {
					var current v1.Workload
					if json.Unmarshal(raw, &current) == nil && current.ObjectMeta.Annotations[v1.AnnotationRestoreSnapshot] == "" {
						rawAllocation, allocErr := api.Get(ctx, "allocations", allocationName)
						if allocErr == nil {
							var allocation v1.Allocation
							if json.Unmarshal(rawAllocation, &allocation) == nil {
								if condition, ok := v1.GetCondition(allocation.Status.Conditions, v1.ConditionReady); ok && condition.Status == v1.ConditionTrue {
									fmt.Fprintf(opts.Out, "restored snapshot %q into %s\n", snapshotName, allocationName)
									return nil
								}
							}
						}
						lastErr = allocErr
					}
				} else {
					lastErr = getErr
				}
				select {
				case <-ctx.Done():
					return fmt.Errorf("timed out waiting for restore of %s into %s: %v", snapshotName, allocationName, lastErr)
				case <-ticker.C:
				}
			}
		},
	}
	cmd.Flags().DurationVar(&timeout, "timeout", 10*time.Minute, "how long to wait for the restored replica to become ready")
	return cmd
}
