package v1

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"
)

const (
	ContentKindPlugin = "plugin"
	ContentKindMod    = "mod"

	ContentResolvedAnnotationPrefix = "io.github.sodinq.territory/content-resolved."
)

var contentIdentifier = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+-]*$`)

type ResolvedContentEntry struct {
	Kind    string `json:"kind"`
	Name    string `json:"name"`
	Version string `json:"version"`
	Path    string `json:"path"`
	URL     string `json:"url"`
	SHA256  string `json:"sha256,omitempty"`
	SHA512  string `json:"sha512,omitempty"`
}

// ContentAnnotationKey is the Workload annotation a content provider writes its resolution into.
func ContentAnnotationKey(provider string) string {
	return ContentResolvedAnnotationPrefix + provider
}

func ValidateContentRequirements(requirements []ContentRequirement) error {
	if len(requirements) > MaxContentEntries {
		return fmt.Errorf("spec.content allows at most %d entries", MaxContentEntries)
	}
	seen := map[string]bool{}
	for i, requirement := range requirements {
		prefix := fmt.Sprintf("spec.content[%d]", i)
		if err := ValidateName(requirement.Provider); err != nil {
			return fmt.Errorf("%s.provider: %w", prefix, err)
		}
		switch requirement.Kind {
		case ContentKindPlugin, ContentKindMod:
		default:
			return fmt.Errorf("%s.kind must be %q or %q, got %q", prefix, ContentKindPlugin, ContentKindMod, requirement.Kind)
		}
		if !contentIdentifier.MatchString(requirement.Name) || len(requirement.Name) > 128 {
			return fmt.Errorf("%s.name %q must be a project name or slug (letters, digits, ., _, +, -)", prefix, requirement.Name)
		}
		if !contentIdentifier.MatchString(requirement.Version) || len(requirement.Version) > 128 {
			return fmt.Errorf("%s.version %q must be an exact locked version (letters, digits, ., _, +, -)", prefix, requirement.Version)
		}
		key := requirement.Provider + "\x00" + requirement.Kind + "\x00" + requirement.Name
		if seen[key] {
			return fmt.Errorf("%s duplicates the lock for %s %q from %q", prefix, requirement.Kind, requirement.Name, requirement.Provider)
		}
		seen[key] = true
	}
	return nil
}

type contentRequirementKey struct {
	provider string
	kind     string
	name     string
	version  string
}

// ResolvedContentFiles returns the provider-resolved files and any requirements still missing a resolution.
func ResolvedContentFiles(workload *Workload) ([]ContentFile, []ContentRequirement, error) {
	if len(workload.Spec.Content) == 0 {
		return nil, nil, nil
	}
	providers := map[string]bool{}
	for _, requirement := range workload.Spec.Content {
		providers[requirement.Provider] = true
	}
	entries := map[contentRequirementKey]ResolvedContentEntry{}
	for key, value := range workload.ObjectMeta.Annotations {
		provider, ok := strings.CutPrefix(key, ContentResolvedAnnotationPrefix)
		if !ok || !providers[provider] || strings.TrimSpace(value) == "" {
			continue
		}
		var list []ResolvedContentEntry
		if err := json.Unmarshal([]byte(value), &list); err != nil {
			return nil, nil, fmt.Errorf("annotation %s: invalid resolved content: %w", key, err)
		}
		for _, entry := range list {
			entries[contentRequirementKey{provider: provider, kind: entry.Kind, name: entry.Name, version: entry.Version}] = entry
		}
	}
	files := make([]ContentFile, 0, len(workload.Spec.Content))
	missing := make([]ContentRequirement, 0)
	for _, requirement := range workload.Spec.Content {
		key := contentRequirementKey{provider: requirement.Provider, kind: requirement.Kind, name: requirement.Name, version: requirement.Version}
		entry, ok := entries[key]
		if !ok {
			missing = append(missing, requirement)
			continue
		}
		files = append(files, ContentFile{Path: entry.Path, URL: entry.URL, SHA256: entry.SHA256, SHA512: entry.SHA512})
	}
	slices.SortFunc(files, func(a, b ContentFile) int { return strings.Compare(a.Path, b.Path) })
	if len(missing) > 0 {
		return files, missing, nil
	}
	all := append(slices.Clone(workload.Spec.Files), files...)
	if err := ValidateContent(all, workload.Spec.Plugins); err != nil {
		return nil, nil, fmt.Errorf("resolved content: %w", err)
	}
	return files, nil, nil
}

// WorkloadFiles combines declarative files and resolved provider content.
func WorkloadFiles(workload *Workload) ([]ContentFile, []ContentRequirement, error) {
	resolved, missing, err := ResolvedContentFiles(workload)
	if err != nil {
		return nil, nil, err
	}
	files := append(slices.Clone(workload.Spec.Files), resolved...)
	sort.SliceStable(files, func(i, j int) bool { return files[i].Path < files[j].Path })
	return files, missing, nil
}
