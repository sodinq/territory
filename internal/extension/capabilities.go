package extension

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// The capability IDs the host can grant. A manifest's `requires` must be
// drawn from this list: an operator can only grant what the host implements,
// and an extension asking for anything else is refused before it runs.
const (
	CapWorkloadDirs   = "filesystem.workload-dirs"
	CapArtifactCache  = "filesystem.artifact-cache"
	CapResourcesRead  = "resources.read"
	CapResourcesWrite = "resources.write"
	CapResourcesWatch = "resources.watch"
)

// GrantCatalogue is every capability a manifest may require.
var GrantCatalogue = []string{
	CapWorkloadDirs,
	CapArtifactCache,
	CapResourcesRead,
	CapResourcesWrite,
	CapResourcesWatch,
}

var providedPattern = regexp.MustCompile(`^(runtime|controller)\.[a-z0-9][a-z0-9.-]*$`)

// Grants reports whether the manifest's requires list includes capability.
func Grants(requires []string, capability string) bool {
	return slices.Contains(requires, capability)
}

func validateCapabilities(manifest *Manifest) error {
	for _, capability := range manifest.Capabilities {
		if strings.TrimSpace(capability) == "" {
			return fmt.Errorf("capabilities must not contain empty entries")
		}
		if !providedPattern.MatchString(capability) {
			return fmt.Errorf("capabilities entry %q must look like runtime.<name> or controller.<name>", capability)
		}
	}
	for _, required := range manifest.Requires {
		if !slices.Contains(GrantCatalogue, required) {
			return fmt.Errorf("requires %q is not a capability this host grants; grants: %s", required, strings.Join(GrantCatalogue, ", "))
		}
	}
	return nil
}
