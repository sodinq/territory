package cli

import (
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/sodinq/territory/internal/client"
	"github.com/sodinq/territory/internal/extension"
	"github.com/spf13/cobra"
)

func newExtensionCommand(opts *Options) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "extension",
		Short: "Install, upgrade, list and remove extensions",
	}
	cmd.AddCommand(
		newExtensionPackageCommand(opts, false),
		newExtensionPackageCommand(opts, true),
		newExtensionSignCommand(opts),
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
			manifest, manifestSrc, files, signature, err := readPackage(source, id)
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
			_, status, err := api.InstallExtensionWithSignature(ctx, id, manifestSrc, files, signature)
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

func newExtensionSignCommand(opts *Options) *cobra.Command {
	var keyPath string
	cmd := &cobra.Command{
		Use:   "sign <dir>",
		Short: "Sign an extension package directory with an ed25519 key",
		Long: `Compute the package digest over extension.hcl and every file in the
directory (excluding extension.sig) and write an ed25519 signature to
extension.sig. --key names a PEM PKCS#8 private key; if the file does not exist
a new key is generated and its public key is printed for extensions.trusted_keys.`,
		Args: cobra.ExactArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			dir := args[0]
			if keyPath == "" {
				return usagef("--key is required: PEM private key for signing (created if missing)")
			}
			manifest, err := extension.Load(filepath.Join(dir, extension.ManifestFileName))
			if err != nil {
				return err
			}
			digest, err := extension.DigestDirectory(dir)
			if err != nil {
				return err
			}
			privateKey, generated, err := loadOrGeneratePrivateKey(keyPath)
			if err != nil {
				return err
			}
			publicKey := privateKey.Public().(ed25519.PublicKey)
			signature := extension.SignPackage(privateKey, digest)
			signaturePath := filepath.Join(dir, extension.SignatureFileName)
			if err := os.WriteFile(signaturePath, []byte(signature+"\n"), 0o644); err != nil {
				return fmt.Errorf("write %s: %w", signaturePath, err)
			}
			if generated {
				fmt.Fprintf(opts.Out, "wrote signing key %s (0600)\n", keyPath)
			}
			fmt.Fprintf(opts.Out, "public key: %s\n", extension.PublicKeySpec(publicKey))
			fmt.Fprintf(opts.Out, "signed %s %s: %s\n", manifest.ID, manifest.Version, signaturePath)
			return nil
		},
	}
	cmd.Flags().StringVar(&keyPath, "key", "", "PEM PKCS#8 ed25519 private key path (created if it does not exist)")
	return cmd
}

func loadOrGeneratePrivateKey(path string) (ed25519.PrivateKey, bool, error) {
	data, err := os.ReadFile(path)
	if err == nil {
		key, err := extension.ParsePrivateKeyPEM(data)
		if err != nil {
			return nil, false, fmt.Errorf("read signing key %s: %w", path, err)
		}
		return key, false, nil
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return nil, false, fmt.Errorf("read signing key %s: %w", path, err)
	}
	privateKey, _, err := extension.GenerateKey()
	if err != nil {
		return nil, false, err
	}
	encoded, err := extension.MarshalPrivateKeyPEM(privateKey)
	if err != nil {
		return nil, false, err
	}
	if err := os.WriteFile(path, encoded, 0o600); err != nil {
		return nil, false, fmt.Errorf("write new signing key %s: %w", path, err)
	}
	return privateKey, true, nil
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

// It checks what the server would refuse anyway, so a typo does not travel.
func readPackage(dir, id string) (*extension.Manifest, []byte, []client.PackageFile, string, error) {
	manifestSrc, err := os.ReadFile(filepath.Join(dir, extension.ManifestFileName))
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil, nil, "", fmt.Errorf("%s has no %s; --source must be an extension package directory", dir, extension.ManifestFileName)
		}
		return nil, nil, nil, "", err
	}
	manifest, err := extension.DecodeString(extension.ManifestFileName, manifestSrc)
	if err != nil {
		return nil, nil, nil, "", err
	}
	if manifest.ID != id {
		return nil, nil, nil, "", fmt.Errorf("%s declares extension %q, not %q", extension.ManifestFileName, manifest.ID, id)
	}
	var files []client.PackageFile
	signature := ""
	total := int64(len(manifestSrc))
	err = filepath.WalkDir(dir, func(current string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(dir, current)
		if err != nil {
			return err
		}
		name := filepath.ToSlash(rel)
		if entry.Type()&fs.ModeSymlink != 0 || !entry.Type().IsRegular() {
			return fmt.Errorf("%s: package entry %q must be a regular file, not a symlink or special file", dir, name)
		}
		if entry.Type().IsRegular() {
			content, err := os.ReadFile(current)
			if err != nil {
				return err
			}
			switch name {
			case extension.ManifestFileName:
				return nil
			case extension.SignatureFileName:
				signature = strings.TrimSpace(string(content))
				return nil
			}
			if err := extension.ValidatePackagePath(name); err != nil {
				return fmt.Errorf("%s: %w", dir, err)
			}
			total += int64(len(content))
			if total > extension.MaxPackageBytes {
				return fmt.Errorf("%s: package is larger than %d bytes", dir, extension.MaxPackageBytes)
			}
			files = append(files, client.PackageFile{Name: name, Content: content})
		}
		return nil
	})
	if err != nil {
		return nil, nil, nil, "", err
	}
	slices.SortFunc(files, func(a, b client.PackageFile) int { return strings.Compare(a.Name, b.Name) })
	entrypoint := extension.ResolveEntrypoint(dir, manifest.Entrypoint)
	info, err := os.Stat(entrypoint)
	if err != nil || !info.Mode().IsRegular() {
		return nil, nil, nil, "", fmt.Errorf("%s has no entrypoint file %q named by %s", dir, manifest.Entrypoint, extension.ManifestFileName)
	}
	return manifest, manifestSrc, files, signature, nil
}
