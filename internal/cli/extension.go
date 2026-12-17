package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"

	"github.com/spf13/cobra"

	"github.com/sodinq/territory/internal/client"
	"github.com/sodinq/territory/internal/extension"
)

func newExtensionCommand(opts *Options) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "extension",
		Short: "Install, upgrade, list and remove extensions",
	}
	cmd.AddCommand(
		newExtensionPackageCommand(opts, false),
		newExtensionPackageCommand(opts, true),
		newExtensionListCommand(opts),
		newExtensionUninstallCommand(opts),
	)
	return cmd
}

func newExtensionPackageCommand(opts *Options, upgrade bool) *cobra.Command {
	var source string
	use := "install <id>"
	short := "Upload an extension package; a first install creates the Extension object"
	if upgrade {
		use = "upgrade <id>"
		short = "Upload a new version of an installed extension"
	}
	cmd := &cobra.Command{
		Use:   use,
		Short: short,
		Long: `Upload an extension package from a directory holding extension.hcl and the
files it names. Installing a version that is already present is a no-op;
upgrading keeps the previous version's directory on the control plane so the
older version can be installed again to roll back.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			id := args[0]
			if source == "" {
				return usagef("--source is required: the package directory holding extension.hcl")
			}
			manifest, manifestSrc, files, err := readPackage(source, id)
			if err != nil {
				return err
			}
			api, err := clientFor(opts)
			if err != nil {
				return err
			}
			ctx, cancel := requestContext(cmd, opts)
			defer cancel()

			current, err := api.Get(ctx, "extensions", id)
			installed := err == nil
			switch {
			case err == nil:
				if upgrade {
					var existing struct {
						Spec struct {
							Version string `json:"version"`
						} `json:"spec"`
					}
					if json.Unmarshal(current, &existing) == nil && existing.Spec.Version == manifest.Version {
						return usagef("extension %q is already at version %s; change version in extension.hcl to upgrade", id, manifest.Version)
					}
				}
			case client.IsNotFound(err):
				if upgrade {
					return fmt.Errorf("extension %q is not installed; use trctl extension install", id)
				}
			default:
				return err
			}

			_, status, err := api.InstallExtension(ctx, id, manifestSrc, files)
			if err != nil {
				return err
			}
			switch {
			case status == http.StatusCreated:
				fmt.Fprintf(opts.Out, "extension/%s installed (%s)\n", id, manifest.Version)
			case upgrade:
				fmt.Fprintf(opts.Out, "extension/%s upgraded to %s\n", id, manifest.Version)
			case installed:
				fmt.Fprintf(opts.Out, "extension/%s configured (%s)\n", id, manifest.Version)
			default:
				fmt.Fprintf(opts.Out, "extension/%s installed (%s)\n", id, manifest.Version)
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&source, "source", "", "package directory holding extension.hcl and its files")
	return cmd
}

func newExtensionListCommand(opts *Options) *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "List installed extensions",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			api, err := clientFor(opts)
			if err != nil {
				return err
			}
			ctx, cancel := requestContext(cmd, opts)
			defer cancel()
			kind, err := resolveKind(ctx, api, "extensions")
			if err != nil {
				return err
			}
			list, err := api.ListQuery(ctx, kind.Plural, nil)
			if err != nil {
				return err
			}
			return printList(opts.Out, kind, list, opts.Output)
		},
	}
}

func newExtensionUninstallCommand(opts *Options) *cobra.Command {
	return &cobra.Command{
		Use:   "uninstall <id>",
		Short: "Remove an extension and its package files",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			id := args[0]
			api, err := clientFor(opts)
			if err != nil {
				return err
			}
			ctx, cancel := requestContext(cmd, opts)
			defer cancel()
			raw, err := api.Get(ctx, "extensions", id)
			if err != nil {
				if client.IsNotFound(err) {
					return fmt.Errorf("extension %q is not installed", id)
				}
				return err
			}
			meta, err := decodeMeta(raw)
			if err != nil {
				return err
			}
			if err := api.Delete(ctx, "extensions", id, meta.ResourceVersion); err != nil {
				return err
			}
			fmt.Fprintf(opts.Out, "extension %q uninstalled\n", id)
			return nil
		},
	}
}

// readPackage collects a local package directory into the parts an install
// upload carries: the manifest bytes and every other file. It checks what the
// server would refuse anyway, so a typo does not travel.
func readPackage(dir, id string) (*extension.Manifest, []byte, []client.PackageFile, error) {
	manifestSrc, err := os.ReadFile(filepath.Join(dir, extension.ManifestFileName))
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil, nil, fmt.Errorf("%s has no %s; --source must be an extension package directory", dir, extension.ManifestFileName)
		}
		return nil, nil, nil, err
	}
	manifest, err := extension.DecodeString(extension.ManifestFileName, manifestSrc)
	if err != nil {
		return nil, nil, nil, err
	}
	if manifest.ID != id {
		return nil, nil, nil, fmt.Errorf("%s declares extension %q, not %q", extension.ManifestFileName, manifest.ID, id)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, nil, nil, err
	}
	var files []client.PackageFile
	total := int64(len(manifestSrc))
	entrypointFound := false
	for _, entry := range entries {
		name := entry.Name()
		if name == extension.ManifestFileName {
			continue
		}
		if entry.IsDir() {
			return nil, nil, nil, fmt.Errorf("%s: package subdirectories are not supported in 0.2 (%s is a directory)", dir, name)
		}
		if name == manifest.Entrypoint {
			entrypointFound = true
		}
		content, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			return nil, nil, nil, err
		}
		total += int64(len(content))
		if total > extension.MaxPackageBytes {
			return nil, nil, nil, fmt.Errorf("%s: package is larger than %d bytes", dir, extension.MaxPackageBytes)
		}
		files = append(files, client.PackageFile{Name: name, Content: content})
	}
	if !entrypointFound {
		return nil, nil, nil, fmt.Errorf("%s has no entrypoint file %q named by %s", dir, manifest.Entrypoint, extension.ManifestFileName)
	}
	return manifest, manifestSrc, files, nil
}
