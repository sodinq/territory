package host

import (
	"cmp"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/sodinq/territory/internal/extension"
)

// Installed is one extension package found on disk.
type Installed struct {
	Dir      string
	Manifest *extension.Manifest
}

// Discover finds installed packages under dir, laid out as
// <dir>/<id>/<version>/extension.hcl. A missing directory yields no packages.
// A package whose manifest does not parse or whose name/version does not match
// its directory is an error: a node that silently skips a broken extension is
// worse than one that says so.
func Discover(dir string) ([]Installed, error) {
	ids, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	var found []Installed
	for _, idEntry := range ids {
		if !idEntry.IsDir() || strings.HasPrefix(idEntry.Name(), ".") {
			continue
		}
		versions, err := os.ReadDir(filepath.Join(dir, idEntry.Name()))
		if err != nil {
			return nil, err
		}
		for _, versionEntry := range versions {
			if !versionEntry.IsDir() || strings.HasPrefix(versionEntry.Name(), ".") {
				continue
			}
			packageDir := filepath.Join(dir, idEntry.Name(), versionEntry.Name())
			manifestPath := filepath.Join(packageDir, extension.ManifestFileName)
			if _, err := os.Stat(manifestPath); err != nil {
				if errors.Is(err, fs.ErrNotExist) {
					continue
				}
				return nil, err
			}
			manifest, err := extension.Load(manifestPath)
			if err != nil {
				return nil, fmt.Errorf("extension package %s: %w", packageDir, err)
			}
			if manifest.ID != idEntry.Name() {
				return nil, fmt.Errorf("extension package %s: manifest.id %q does not match directory %q", packageDir, manifest.ID, idEntry.Name())
			}
			if manifest.Version != versionEntry.Name() {
				return nil, fmt.Errorf("extension package %s: manifest.version %q does not match directory %q", packageDir, manifest.Version, versionEntry.Name())
			}
			found = append(found, Installed{Dir: packageDir, Manifest: manifest})
		}
	}
	return found, nil
}

// Latest keeps the highest version of each extension id. Versions compare
// numerically on dot-separated parts, so 0.10.0 beats 0.9.0.
func Latest(installed []Installed) []Installed {
	best := make(map[string]Installed, len(installed))
	for _, pkg := range installed {
		current, ok := best[pkg.Manifest.ID]
		if !ok || compareVersions(pkg.Manifest.Version, current.Manifest.Version) > 0 {
			best[pkg.Manifest.ID] = pkg
		}
	}
	out := make([]Installed, 0, len(best))
	for _, pkg := range best {
		out = append(out, pkg)
	}
	slices.SortFunc(out, func(a, b Installed) int { return cmp.Compare(a.Manifest.ID, b.Manifest.ID) })
	return out
}

func compareVersions(a, b string) int {
	split := func(version string) []string {
		return strings.FieldsFunc(version, func(r rune) bool { return r == '.' || r == '-' || r == '+' })
	}
	ap, bp := split(a), split(b)
	for i := range max(len(ap), len(bp)) {
		left, right := "0", "0"
		if i < len(ap) {
			left = ap[i]
		}
		if i < len(bp) {
			right = bp[i]
		}
		if li, err := strconv.Atoi(left); err == nil {
			if ri, err := strconv.Atoi(right); err == nil {
				if c := cmp.Compare(li, ri); c != 0 {
					return c
				}
				continue
			}
		}
		if c := cmp.Compare(left, right); c != 0 {
			return c
		}
	}
	return 0
}
