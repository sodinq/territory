package modrinth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strings"

	"github.com/sodinq/territory/api/v1"
	"github.com/sodinq/territory/internal/controllerhost"
)

const (
	Provider     = "content.modrinth"
	DefaultBase  = "https://api.modrinth.com/v2"
	DefaultAgent = "territory-content-modrinth/0.1.0"
)

type Options struct {
	Client    *http.Client
	BaseURL   string
	UserAgent string
}

type versionFile struct {
	Filename string `json:"filename"`
	URL      string `json:"url"`
	Primary  bool   `json:"primary"`
	Hashes   struct {
		SHA1   string `json:"sha1"`
		SHA512 string `json:"sha512"`
	} `json:"hashes"`
}

type projectVersion struct {
	ID            string        `json:"id"`
	VersionNumber string        `json:"version_number"`
	GameVersions  []string      `json:"game_versions"`
	Loaders       []string      `json:"loaders"`
	Files         []versionFile `json:"files"`
}

type workloadSpec struct {
	Runtime string `json:"runtime"`
	Server  struct {
		Version string `json:"version"`
	} `json:"server"`
	Content []v1.ContentRequirement `json:"content"`
}

type workloadObject struct {
	Metadata struct {
		Name        string            `json:"name"`
		Annotations map[string]string `json:"annotations"`
	} `json:"metadata"`
	Spec workloadSpec `json:"spec"`
}

// Reconcile resolves Workload content requirements through Modrinth and patches
// the provider's annotation with the locked artifact locations and checksums.
func Reconcile(ctx context.Context, object controllerhost.Object, opts Options) (controllerhost.Result, error) {
	if object.Kind != v1.KindWorkload || object.Name == "" {
		return controllerhost.Result{}, nil
	}
	if object.Deleted {
		return controllerhost.Result{}, nil
	}
	var workload workloadObject
	if err := json.Unmarshal(object.Raw, &workload); err != nil {
		return controllerhost.Result{}, fmt.Errorf("decode Workload %s: %w", object.Name, err)
	}
	annotationKey := v1.ContentAnnotationKey(Provider)
	existing := workload.Metadata.Annotations[annotationKey]
	requirements := make([]v1.ContentRequirement, 0)
	for _, requirement := range workload.Spec.Content {
		if requirement.Provider == Provider {
			requirements = append(requirements, requirement)
		}
	}
	annotations := map[string]string{}
	if len(requirements) == 0 {
		if existing != "" {
			annotations[annotationKey] = ""
			return metadataPatch(object.Name, annotations), nil
		}
		return controllerhost.Result{}, nil
	}
	entries := make([]v1.ResolvedContentEntry, 0, len(requirements))
	for _, requirement := range requirements {
		entry, retry, err := resolveRequirement(ctx, opts, workload.Spec, requirement)
		if err != nil {
			if retry {
				return controllerhost.Result{Message: err.Error(), Requeue: true}, nil
			}
			return controllerhost.Result{Message: err.Error()}, nil
		}
		entries = append(entries, entry)
	}
	files := make([]v1.ContentFile, 0, len(entries))
	for _, entry := range entries {
		files = append(files, v1.ContentFile{Path: entry.Path, URL: entry.URL, SHA256: entry.SHA256, SHA512: entry.SHA512})
	}
	if err := v1.ValidateContent(files, nil); err != nil {
		return controllerhost.Result{}, fmt.Errorf("resolved content is invalid: %w", err)
	}
	encoded, err := json.Marshal(entries)
	if err != nil {
		return controllerhost.Result{}, fmt.Errorf("encode resolved content: %w", err)
	}
	if string(encoded) == existing {
		return controllerhost.Result{}, nil
	}
	annotations[annotationKey] = string(encoded)
	return metadataPatch(object.Name, annotations), nil
}

func metadataPatch(workloadName string, annotations map[string]string) controllerhost.Result {
	patch := map[string]any{
		"apiVersion": v1.GroupVersion,
		"kind":       v1.KindWorkload,
		"metadata": map[string]any{
			"name":        workloadName,
			"annotations": annotations,
		},
	}
	encoded, err := json.Marshal(patch)
	if err != nil {
		return controllerhost.Result{Message: "encode metadata patch: " + err.Error()}
	}
	return controllerhost.Result{Writes: []controllerhost.Write{{
		Operation: controllerhost.OperationPatchMetadata,
		Object:    encoded,
	}}}
}

func loadersFor(runtime, kind string) ([]string, error) {
	suffix := strings.TrimPrefix(runtime, "minecraft.")
	switch kind {
	case v1.ContentKindPlugin:
		switch suffix {
		case "paper":
			return []string{"paper"}, nil
		case "velocity":
			return []string{"velocity"}, nil
		case "waterfall", "bungeecord":
			return []string{"bungeecord", "waterfall"}, nil
		default:
			return nil, fmt.Errorf("modrinth: plugin content needs a paper, velocity or bungeecord runtime, got %q", runtime)
		}
	case v1.ContentKindMod:
		switch suffix {
		case "fabric", "forge", "neoforge", "quilt":
			return []string{suffix}, nil
		default:
			return nil, fmt.Errorf("modrinth: mod content needs a fabric, forge, neoforge or quilt runtime, got %q", runtime)
		}
	default:
		return nil, fmt.Errorf("modrinth: unsupported content kind %q", kind)
	}
}

func resolveRequirement(ctx context.Context, opts Options, spec workloadSpec, requirement v1.ContentRequirement) (v1.ResolvedContentEntry, bool, error) {
	loaders, err := loadersFor(spec.Runtime, requirement.Kind)
	if err != nil {
		return v1.ResolvedContentEntry{}, false, err
	}
	if strings.TrimSpace(spec.Server.Version) == "" {
		return v1.ResolvedContentEntry{}, false, errors.New("modrinth: workload server.version is required to select game versions")
	}
	base := strings.TrimRight(opts.BaseURL, "/")
	if base == "" {
		base = DefaultBase
	}
	client := opts.Client
	if client == nil {
		client = http.DefaultClient
	}
	gameVersionsJSON, _ := json.Marshal([]string{spec.Server.Version})
	loadersJSON, _ := json.Marshal(loaders)
	endpoint := base + "/project/" + url.PathEscape(requirement.Name) + "/version?game_versions=" + url.QueryEscape(string(gameVersionsJSON)) + "&loaders=" + url.QueryEscape(string(loadersJSON))
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return v1.ResolvedContentEntry{}, false, fmt.Errorf("modrinth: build request for %s: %w", requirement.Name, err)
	}
	userAgent := opts.UserAgent
	if userAgent == "" {
		userAgent = DefaultAgent
	}
	request.Header.Set("User-Agent", userAgent)
	response, err := client.Do(request)
	if err != nil {
		return v1.ResolvedContentEntry{}, true, fmt.Errorf("modrinth: request %s %s@%s: %w", requirement.Name, requirement.Kind, requirement.Version, err)
	}
	defer response.Body.Close()
	if response.StatusCode == http.StatusNotFound {
		return v1.ResolvedContentEntry{}, false, fmt.Errorf("modrinth: project %q not found", requirement.Name)
	}
	if response.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(response.Body, 4096))
		retry := response.StatusCode >= 500 || response.StatusCode == http.StatusTooManyRequests
		return v1.ResolvedContentEntry{}, retry, fmt.Errorf("modrinth: %s %s@%s: server returned %s: %s", requirement.Name, requirement.Kind, requirement.Version, response.Status, strings.TrimSpace(string(body)))
	}
	var versions []projectVersion
	if err := json.NewDecoder(io.LimitReader(response.Body, 16<<20)).Decode(&versions); err != nil {
		return v1.ResolvedContentEntry{}, false, fmt.Errorf("modrinth: decode versions for %s: %w", requirement.Name, err)
	}
	var selected *projectVersion
	available := make([]string, 0, len(versions))
	for i := range versions {
		available = append(available, versions[i].VersionNumber)
		if versions[i].VersionNumber == requirement.Version || versions[i].ID == requirement.Version {
			selected = &versions[i]
			break
		}
	}
	if selected == nil {
		if len(available) == 0 {
			return v1.ResolvedContentEntry{}, false, fmt.Errorf("modrinth: %s has no %s version for Minecraft %s (%s)", requirement.Name, requirement.Kind, spec.Server.Version, strings.Join(loaders, "/"))
		}
		return v1.ResolvedContentEntry{}, false, fmt.Errorf("modrinth: %s version %q not available for Minecraft %s (%s); available: %s", requirement.Name, requirement.Version, spec.Server.Version, strings.Join(loaders, "/"), strings.Join(available, ", "))
	}
	var file *versionFile
	for i := range selected.Files {
		if selected.Files[i].Primary {
			file = &selected.Files[i]
			break
		}
	}
	if file == nil && len(selected.Files) > 0 {
		file = &selected.Files[0]
	}
	if file == nil || file.URL == "" {
		return v1.ResolvedContentEntry{}, false, fmt.Errorf("modrinth: %s %s has no downloadable file", requirement.Name, requirement.Version)
	}
	if file.Hashes.SHA512 == "" {
		return v1.ResolvedContentEntry{}, false, fmt.Errorf("modrinth: %s %s file has no sha512 checksum", requirement.Name, requirement.Version)
	}
	filename := path.Base(strings.ReplaceAll(file.Filename, "\\", "/"))
	folder := "plugins"
	if requirement.Kind == v1.ContentKindMod {
		folder = "mods"
	}
	target := folder + "/" + filename
	if err := v1.ValidateContentPath(target); err != nil {
		return v1.ResolvedContentEntry{}, false, fmt.Errorf("modrinth: unsafe file name %q: %w", file.Filename, err)
	}
	return v1.ResolvedContentEntry{
		Kind:    requirement.Kind,
		Name:    requirement.Name,
		Version: requirement.Version,
		Path:    target,
		URL:     file.URL,
		SHA512:  strings.ToLower(file.Hashes.SHA512),
	}, false, nil
}

func Supported(req v1.ContentRequirement) bool {
	return req.Provider == Provider && slices.Contains([]string{v1.ContentKindPlugin, v1.ContentKindMod}, req.Kind)
}
