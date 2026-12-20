package v1

import (
	"encoding/json"
	"strings"
	"testing"
)

func contentWorkload(files, plugins []ContentFile) *Workload {
	w := &Workload{TypeMeta: TypeMeta{APIVersion: GroupVersion, Kind: KindWorkload}}
	w.ObjectMeta.Name = "survival"
	w.Spec.Runtime = "minecraft.paper"
	w.Spec.Replicas = 1
	w.Spec.Server.Version = "1.21.11"
	w.Spec.Files = files
	w.Spec.Plugins = plugins
	return w
}

func TestValidateContentAcceptsSafeEntries(t *testing.T) {
	digest := strings.Repeat("a", 64)
	files := []ContentFile{
		{Path: "server.properties", Text: "view-distance=8\n"},
		{Path: "config/custom.yml", Text: "enabled: true\n"},
		{Path: "datapacks/sample.zip", URL: "https://example.invalid/sample.zip", SHA256: digest},
		{Path: "data/literal.txt", Text: "ok", SHA256: digest},
	}
	plugins := []ContentFile{
		{Path: "LuckPerms.jar", URL: "https://example.invalid/LuckPerms.jar", SHA256: digest},
		{Path: "nested/Extra.jar", Text: "not really a jar"},
	}
	w := contentWorkload(files, plugins)
	if err := w.Validate(); err != nil {
		t.Fatalf("valid content rejected: %v", err)
	}
	if err := ValidateContent(nil, nil); err != nil {
		t.Fatalf("empty content rejected: %v", err)
	}
}

func TestValidateContentRejectsUnsafeOrInvalidEntries(t *testing.T) {
	digest := strings.Repeat("a", 64)
	base := func(files, plugins []ContentFile) error {
		return contentWorkload(files, plugins).Validate()
	}
	tests := []struct {
		name string
		err  error
		want string
	}{
		{"empty path", base([]ContentFile{{Path: "", Text: "x"}}, nil), "spec.files[0]"},
		{"absolute path", base([]ContentFile{{Path: "/etc/passwd", Text: "x"}}, nil), "must be relative"},
		{"parent traversal", base([]ContentFile{{Path: "../escape", Text: "x"}}, nil), "path segments"},
		{"inner traversal", base([]ContentFile{{Path: "config/../../escape", Text: "x"}}, nil), "path segments"},
		{"dot segment", base([]ContentFile{{Path: "config/./a.yml", Text: "x"}}, nil), "path segments"},
		{"empty segment", base([]ContentFile{{Path: "config//a.yml", Text: "x"}}, nil), "path segments"},
		{"trailing slash", base([]ContentFile{{Path: "config/", Text: "x"}}, nil), "path segments"},
		{"backslash", base([]ContentFile{{Path: `config\a.yml`, Text: "x"}}, nil), "backslashes"},
		{"drive colon", base([]ContentFile{{Path: "C:/evil.txt", Text: "x"}}, nil), "colons"},
		{"NUL", base([]ContentFile{{Path: "a\x00b", Text: "x"}}, nil), "NUL"},
		{"too long path", base([]ContentFile{{Path: strings.Repeat("a", MaxContentPathLength+1), Text: "x"}}, nil), "longer than"},
		{"no source", base([]ContentFile{{Path: "a.txt"}}, nil), "url or text is required"},
		{"both sources", base([]ContentFile{{Path: "a.txt", Text: "x", URL: "https://example.invalid/a", SHA256: digest}}, nil), "either url or text"},
		{"remote without sha", base([]ContentFile{{Path: "a.jar", URL: "https://example.invalid/a.jar"}}, nil), "sha256 is required"},
		{"bad sha length", base([]ContentFile{{Path: "a.jar", URL: "https://example.invalid/a.jar", SHA256: "abc"}}, nil), "64 lowercase"},
		{"uppercase sha", base([]ContentFile{{Path: "a.jar", URL: "https://example.invalid/a.jar", SHA256: strings.Repeat("A", 64)}}, nil), "64 lowercase"},
		{"relative url", base([]ContentFile{{Path: "a.jar", URL: "/a.jar", SHA256: digest}}, nil), "absolute http or https"},
		{"file scheme", base([]ContentFile{{Path: "a.jar", URL: "file:///tmp/a.jar", SHA256: digest}}, nil), "absolute http or https"},
		{"credentials in url", base([]ContentFile{{Path: "a.jar", URL: "https://user:pass@example.invalid/a.jar", SHA256: digest}}, nil), "without credentials"},
		{"url too long", base([]ContentFile{{Path: "a.jar", URL: "https://example.invalid/" + strings.Repeat("x", MaxContentURLLength), SHA256: digest}}, nil), "longer than"},
		{"inline too large", base([]ContentFile{{Path: "big.txt", Text: strings.Repeat("x", MaxInlineContentBytes+1)}}, nil), "larger than"},
		{"duplicate files", base([]ContentFile{{Path: "a.txt", Text: "a"}, {Path: "a.txt", Text: "b"}}, nil), "duplicates"},
		{"file collides with directory", base([]ContentFile{{Path: "config", Text: "a"}, {Path: "config/a.yml", Text: "b"}}, nil), "collides"},
		{"plugin collides with file under plugins", base([]ContentFile{{Path: "plugins/x.jar", Text: "a"}}, []ContentFile{{Path: "x.jar", Text: "b"}}), "duplicates"},
		{"plugin and file directory collision", base([]ContentFile{{Path: "plugins/x", Text: "a"}}, []ContentFile{{Path: "x/y.jar", Text: "b"}}), "collides"},
		{"duplicate plugins", base(nil, []ContentFile{{Path: "a.jar", Text: "a"}, {Path: "a.jar", Text: "b"}}), "duplicates"},
		{"inline total too large", base([]ContentFile{
			{Path: "a.txt", Text: strings.Repeat("x", MaxInlineContentBytes)},
			{Path: "b.txt", Text: strings.Repeat("y", MaxInlineContentBytes)},
			{Path: "c.txt", Text: strings.Repeat("z", MaxInlineContentBytes)},
			{Path: "d.txt", Text: strings.Repeat("w", MaxInlineContentBytes)},
			{Path: "e.txt", Text: "overflow"},
		}, nil), "total"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if tc.err == nil {
				t.Fatal("content accepted")
			}
			if !strings.Contains(tc.err.Error(), tc.want) {
				t.Errorf("error = %q, want %q", tc.err.Error(), tc.want)
			}
		})
	}
	entries := make([]ContentFile, MaxContentEntries+1)
	for i := range entries {
		entries[i] = ContentFile{Path: "f" + strings.Repeat("a", i) + ".txt", Text: "x"}
	}
	if err := ValidateContent(entries, nil); err == nil || !strings.Contains(err.Error(), "at most") {
		t.Errorf("too many entries error = %v", err)
	}
}

func TestAllocationValidateChecksContent(t *testing.T) {
	a := &Allocation{TypeMeta: TypeMeta{APIVersion: GroupVersion, Kind: KindAllocation}}
	a.ObjectMeta.Name = "survival-0"
	a.Spec.WorkloadName = "survival"
	a.Spec.NodeName = "node-01"
	a.Spec.Runtime = "minecraft.paper"
	a.Spec.Files = []ContentFile{{Path: "../escape", Text: "x"}}
	if err := a.Validate(); err == nil || !strings.Contains(err.Error(), "spec.files[0]") {
		t.Fatalf("invalid allocation content error = %v", err)
	}
}

func TestValidateContentRequirements(t *testing.T) {
	if err := ValidateContentRequirements(nil); err != nil {
		t.Fatalf("empty requirements rejected: %v", err)
	}
	valid := []ContentRequirement{
		{Provider: "content.modrinth", Kind: ContentKindPlugin, Name: "huskhomes", Version: "4.11.2-bf75bcb"},
		{Provider: "content.curseforge", Kind: ContentKindMod, Name: "fabric-api", Version: "0.100.0+1.21.11"},
	}
	if err := ValidateContentRequirements(valid); err != nil {
		t.Fatalf("valid requirements rejected: %v", err)
	}
	tests := []struct {
		name string
		req  ContentRequirement
		want string
	}{
		{"empty provider", ContentRequirement{Kind: ContentKindPlugin, Name: "x", Version: "1"}, "provider"},
		{"bad provider", ContentRequirement{Provider: "Bad Provider", Kind: ContentKindPlugin, Name: "x", Version: "1"}, "provider"},
		{"bad kind", ContentRequirement{Provider: "content.modrinth", Kind: "file", Name: "x", Version: "1"}, "kind"},
		{"bad name", ContentRequirement{Provider: "content.modrinth", Kind: ContentKindPlugin, Name: "../escape", Version: "1"}, "name"},
		{"bad version", ContentRequirement{Provider: "content.modrinth", Kind: ContentKindPlugin, Name: "x", Version: "1 2"}, "version"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateContentRequirements([]ContentRequirement{tc.req})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want %q", err, tc.want)
			}
		})
	}
	duplicate := []ContentRequirement{valid[0], valid[0]}
	if err := ValidateContentRequirements(duplicate); err == nil || !strings.Contains(err.Error(), "duplicates") {
		t.Fatalf("duplicate error = %v", err)
	}
}

func TestWorkloadResolvedContentFiles(t *testing.T) {
	sha512 := strings.Repeat("a", 128)
	req := ContentRequirement{Provider: "content.modrinth", Kind: ContentKindPlugin, Name: "huskhomes", Version: "4.11.2"}
	w := contentWorkload(nil, nil)
	w.Spec.Content = []ContentRequirement{req}
	if err := w.Validate(); err != nil {
		t.Fatalf("workload with content requirement invalid: %v", err)
	}
	files, missing, err := WorkloadFiles(w)
	if err != nil || len(files) != 0 || len(missing) != 1 {
		t.Fatalf("unresolved WorkloadFiles = %+v missing=%+v err=%v", files, missing, err)
	}
	annotationValue, _ := json.Marshal([]ResolvedContentEntry{{
		Kind: ContentKindPlugin, Name: "huskhomes", Version: "4.11.2",
		Path: "plugins/HuskHomes.jar", URL: "https://cdn.modrinth.com/data/x/HuskHomes.jar", SHA512: sha512,
	}})
	w.ObjectMeta.Annotations = map[string]string{ContentAnnotationKey("content.modrinth"): string(annotationValue)}
	files, missing, err = WorkloadFiles(w)
	if err != nil || len(missing) != 0 || len(files) != 1 || files[0].Path != "plugins/HuskHomes.jar" || files[0].SHA512 != sha512 {
		t.Fatalf("resolved WorkloadFiles = %+v missing=%+v err=%v", files, missing, err)
	}
	// Missing sha requirement is caught once resolved.
	bad := map[string]string{ContentAnnotationKey("content.modrinth"): `[{"kind":"plugin","name":"huskhomes","version":"4.11.2","path":"../escape","url":"https://example.invalid/a.jar","sha512":"` + sha512 + `"}]`}
	w.ObjectMeta.Annotations = bad
	if _, _, err := WorkloadFiles(w); err == nil || !strings.Contains(err.Error(), "resolved content") {
		t.Fatalf("unsafe resolved path error = %v", err)
	}
}

func TestWorkloadFilesCombinesMultipleProviders(t *testing.T) {
	sha512 := strings.Repeat("b", 128)
	w := contentWorkload(nil, nil)
	w.Spec.Content = []ContentRequirement{
		{Provider: "content.modrinth", Kind: ContentKindPlugin, Name: "huskhomes", Version: "4.11.2"},
		{Provider: "content.curseforge", Kind: ContentKindMod, Name: "fabric-api", Version: "0.100.0"},
	}
	if err := w.Validate(); err != nil {
		t.Fatalf("multi-provider requirements invalid: %v", err)
	}
	modrinthValue, _ := json.Marshal([]ResolvedContentEntry{{
		Kind: ContentKindPlugin, Name: "huskhomes", Version: "4.11.2",
		Path: "plugins/HuskHomes.jar", URL: "https://cdn.modrinth.com/data/x/HuskHomes.jar", SHA512: sha512,
	}})
	curseforgeValue, _ := json.Marshal([]ResolvedContentEntry{{
		Kind: ContentKindMod, Name: "fabric-api", Version: "0.100.0",
		Path: "mods/fabric-api.jar", URL: "https://edge.forgecdn.net/files/x/fabric-api.jar", SHA512: sha512,
	}})
	w.ObjectMeta.Annotations = map[string]string{
		ContentAnnotationKey("content.modrinth"):   string(modrinthValue),
		ContentAnnotationKey("content.curseforge"): string(curseforgeValue),
	}
	files, missing, err := WorkloadFiles(w)
	if err != nil || len(missing) != 0 || len(files) != 2 {
		t.Fatalf("multi-provider WorkloadFiles = %+v missing=%+v err=%v", files, missing, err)
	}
	if files[0].Path != "mods/fabric-api.jar" || files[1].Path != "plugins/HuskHomes.jar" {
		t.Errorf("resolved paths = %q, %q", files[0].Path, files[1].Path)
	}
	// One provider resolved is not enough; the missing requirement keeps the workload pending.
	delete(w.ObjectMeta.Annotations, ContentAnnotationKey("content.curseforge"))
	_, missing, err = WorkloadFiles(w)
	if err != nil || len(missing) != 1 || missing[0].Provider != "content.curseforge" {
		t.Fatalf("partial resolution missing=%+v err=%v", missing, err)
	}
}
