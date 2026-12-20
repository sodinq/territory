package modrinth

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sodinq/territory/api/v1"
	"github.com/sodinq/territory/internal/controllerhost"
)

const sha512Hex = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func workloadRaw(t *testing.T, runtime, serverVersion string, content []v1.ContentRequirement, annotations map[string]string) []byte {
	t.Helper()
	workload := &v1.Workload{}
	workload.APIVersion = v1.GroupVersion
	workload.Kind = v1.KindWorkload
	workload.ObjectMeta.Name = "survival"
	workload.ObjectMeta.Annotations = annotations
	workload.Spec.Runtime = runtime
	workload.Spec.Server.Version = serverVersion
	workload.Spec.Content = content
	raw, err := json.Marshal(workload)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestReconcileResolvesPluginAndPatchesAnnotation(t *testing.T) {
	var requests []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests = append(requests, r.URL.RequestURI())
		if !strings.HasSuffix(r.URL.Path, "/project/huskhomes/version") {
			http.NotFound(w, r)
			return
		}
		_, _ = io.WriteString(w, `[{
  "id": "A0oGHR45",
  "version_number": "4.11.2-bf75bcb",
  "game_versions": ["1.21.11"],
  "loaders": ["paper"],
  "files": [{
    "filename": "HuskHomes-Paper-4.11.2-bf75bcb.jar",
    "url": "https://cdn.modrinth.com/data/J6U9o3JG/versions/A0oGHR45/HuskHomes-Paper-4.11.2-bf75bcb.jar",
    "primary": true,
    "hashes": {"sha1": "de87fc", "sha512": "`+sha512Hex+`"}
  }]
}]`)
	}))
	t.Cleanup(server.Close)
	raw := workloadRaw(t, "minecraft.paper", "1.21.11", []v1.ContentRequirement{{
		Provider: Provider, Kind: v1.ContentKindPlugin, Name: "huskhomes", Version: "4.11.2-bf75bcb",
	}}, nil)
	result, err := Reconcile(t.Context(), controllerhost.Object{Kind: v1.KindWorkload, Name: "survival", Raw: raw}, Options{BaseURL: server.URL})
	if err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	if len(requests) != 1 || !strings.Contains(requests[0], "game_versions=%5B%221.21.11%22%5D") || !strings.Contains(requests[0], "loaders=%5B%22paper%22%5D") {
		t.Fatalf("requests = %v", requests)
	}
	if len(result.Writes) != 1 || result.Writes[0].Operation != controllerhost.OperationPatchMetadata {
		t.Fatalf("writes = %+v", result.Writes)
	}
	var patch struct {
		Metadata struct {
			Name        string            `json:"name"`
			Annotations map[string]string `json:"annotations"`
		} `json:"metadata"`
	}
	if err := json.Unmarshal(result.Writes[0].Object, &patch); err != nil {
		t.Fatalf("decode patch: %v", err)
	}
	if patch.Metadata.Name != "survival" {
		t.Errorf("patch name = %q", patch.Metadata.Name)
	}
	value := patch.Metadata.Annotations[v1.ContentAnnotationKey(Provider)]
	if value == "" {
		t.Fatalf("patch annotations = %+v", patch.Metadata.Annotations)
	}
	var entries []v1.ResolvedContentEntry
	if err := json.Unmarshal([]byte(value), &entries); err != nil {
		t.Fatalf("decode entries: %v", err)
	}
	if len(entries) != 1 || entries[0].Path != "plugins/HuskHomes-Paper-4.11.2-bf75bcb.jar" || entries[0].SHA512 != sha512Hex || !strings.HasPrefix(entries[0].URL, "https://cdn.modrinth.com/") {
		t.Fatalf("entries = %+v", entries)
	}
	patched := workloadRaw(t, "minecraft.paper", "1.21.11", []v1.ContentRequirement{{
		Provider: Provider, Kind: v1.ContentKindPlugin, Name: "huskhomes", Version: "4.11.2-bf75bcb",
	}}, map[string]string{v1.ContentAnnotationKey(Provider): value})
	var workload v1.Workload
	if err := json.Unmarshal(patched, &workload); err != nil {
		t.Fatal(err)
	}
	files, missing, err := v1.WorkloadFiles(&workload)
	if err != nil || len(missing) != 0 || len(files) != 1 || files[0].Path != entries[0].Path {
		t.Fatalf("WorkloadFiles = %+v missing=%+v err=%v", files, missing, err)
	}
	result, err = Reconcile(t.Context(), controllerhost.Object{Kind: v1.KindWorkload, Name: "survival", Raw: patched}, Options{BaseURL: server.URL})
	if err != nil || len(result.Writes) != 0 {
		t.Fatalf("idempotent reconcile = %+v err=%v", result, err)
	}
}

func TestReconcileModsAndMissingVersion(t *testing.T) {
	var requests []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests = append(requests, r.URL.RequestURI())
		if strings.Contains(r.URL.Path, "fabric-api") {
			_, _ = io.WriteString(w, `[{
  "id": "abc",
  "version_number": "0.100.0+1.21.11",
  "game_versions": ["1.21.11"],
  "loaders": ["fabric"],
  "files": [{"filename":"fabric-api-0.100.0.jar","url":"https://cdn.modrinth.com/data/fabric-api.jar","primary":true,"hashes":{"sha512":"`+sha512Hex+`"}}]
}]`)
			return
		}
		_, _ = io.WriteString(w, `[]`)
	}))
	defer server.Close()
	raw := workloadRaw(t, "minecraft.fabric", "1.21.11", []v1.ContentRequirement{
		{Provider: Provider, Kind: v1.ContentKindMod, Name: "fabric-api", Version: "0.100.0+1.21.11"},
		{Provider: Provider, Kind: v1.ContentKindMod, Name: "missing", Version: "1.0.0"},
	}, nil)
	result, err := Reconcile(t.Context(), controllerhost.Object{Kind: v1.KindWorkload, Name: "survival", Raw: raw}, Options{BaseURL: server.URL})
	if err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	if len(result.Writes) != 0 || !strings.Contains(result.Message, "modrinth: missing has no mod version") {
		t.Fatalf("missing version result = %+v", result)
	}
	if len(requests) == 0 || !strings.Contains(requests[0], "loaders=%5B%22fabric%22%5D") {
		t.Fatalf("requests = %v", requests)
	}
	raw = workloadRaw(t, "minecraft.fabric", "1.21.11", []v1.ContentRequirement{
		{Provider: Provider, Kind: v1.ContentKindMod, Name: "fabric-api", Version: "0.100.0+1.21.11"},
	}, nil)
	result, err = Reconcile(t.Context(), controllerhost.Object{Kind: v1.KindWorkload, Name: "survival", Raw: raw}, Options{BaseURL: server.URL})
	if err != nil || len(result.Writes) != 1 {
		t.Fatalf("mod reconcile = %+v err=%v", result, err)
	}
	var patch struct {
		Metadata struct {
			Annotations map[string]string `json:"annotations"`
		} `json:"metadata"`
	}
	_ = json.Unmarshal(result.Writes[0].Object, &patch)
	if !strings.Contains(patch.Metadata.Annotations[v1.ContentAnnotationKey(Provider)], `"path":"mods/fabric-api-0.100.0.jar"`) {
		t.Fatalf("mod annotation = %s", patch.Metadata.Annotations[v1.ContentAnnotationKey(Provider)])
	}
}

func TestReconcileNoRequirementsRemovesAnnotation(t *testing.T) {
	raw := workloadRaw(t, "minecraft.paper", "1.21.11", nil, map[string]string{v1.ContentAnnotationKey(Provider): `[]`})
	result, err := Reconcile(t.Context(), controllerhost.Object{Kind: v1.KindWorkload, Name: "survival", Raw: raw}, Options{})
	if err != nil || len(result.Writes) != 1 || result.Writes[0].Operation != controllerhost.OperationPatchMetadata {
		t.Fatalf("clear result = %+v err=%v", result, err)
	}
}
