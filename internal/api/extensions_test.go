package api

import (
	"bytes"
	"crypto/ed25519"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"os"
	pathpkg "path"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sodinq/territory/api/v1"
	"github.com/sodinq/territory/internal/extension"
	"github.com/sodinq/territory/internal/resource"
	"github.com/sodinq/territory/internal/storage"
)

func extensionServer(t *testing.T) (*Server, *resource.Client, *extension.Store) {
	t.Helper()
	return extensionServerWithPolicy(t, nil)
}

func extensionServerWithPolicy(t *testing.T, policy *extension.Verification) (*Server, *resource.Client, *extension.Store) {
	t.Helper()
	store := storage.NewMemStore()
	t.Cleanup(func() { _ = store.Close() })
	client := resource.NewClient(store)
	extensions, err := extension.NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	server, err := New(Options{
		Addr:                  "127.0.0.1:0",
		Resources:             client,
		Insecure:              true,
		Extensions:            extensions,
		ExtensionVerification: policy,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return server, client, extensions
}

func extensionManifestHCL(id, version, entrypoint string) string {
	return fmt.Sprintf(`
extension %q {
  version      = %q
  platform     = "agent"
  entrypoint   = %q
  capabilities = ["runtime.%s"]
  requires     = ["filesystem.workload-dirs"]
}
`, id, version, entrypoint, id)
}

type packagePart struct {
	name    string
	content string
}

func packageUpload(t *testing.T, manifest any, files []packagePart) ([]byte, string) {
	t.Helper()
	return packageUploadSigned(t, manifest, files, "")
}

func packageUploadSigned(t *testing.T, manifest any, files []packagePart, signature string) ([]byte, string) {
	t.Helper()
	var buffer bytes.Buffer
	writer := multipart.NewWriter(&buffer)
	if manifest != nil {
		part, err := writer.CreateFormField("manifest")
		if err != nil {
			t.Fatalf("create manifest part: %v", err)
		}
		switch typed := manifest.(type) {
		case string:
			_, _ = part.Write([]byte(typed))
		case []byte:
			_, _ = part.Write(typed)
		}
	}
	if signature != "" {
		if err := writer.WriteField("signature", signature); err != nil {
			t.Fatalf("create signature part: %v", err)
		}
	}
	for _, file := range files {
		header := make(textproto.MIMEHeader)
		header.Set("Content-Disposition", mime.FormatMediaType("form-data", map[string]string{"name": "file", "filename": pathpkg.Base(file.name)}))
		header.Set("Content-Type", "application/octet-stream")
		header.Set("X-Territory-Path", file.name)
		part, err := writer.CreatePart(header)
		if err != nil {
			t.Fatalf("create file part %s: %v", file.name, err)
		}
		_, _ = part.Write([]byte(file.content))
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("close multipart: %v", err)
	}
	return buffer.Bytes(), writer.FormDataContentType()
}

func uploadPackage(t *testing.T, handler http.Handler, id string, manifest any, files []packagePart) *httptest.ResponseRecorder {
	t.Helper()
	return uploadPackageSigned(t, handler, id, manifest, files, "")
}

func uploadPackageSigned(t *testing.T, handler http.Handler, id string, manifest any, files []packagePart, signature string) *httptest.ResponseRecorder {
	t.Helper()
	body, contentType := packageUploadSigned(t, manifest, files, signature)
	req := httptest.NewRequest(http.MethodPost, apiPrefix+"/extensions/"+id+"/package", bytes.NewReader(body))
	req.Header.Set("Content-Type", contentType)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func TestExtensionPackageInstallUpgradeUninstall(t *testing.T) {
	server, _, store := extensionServer(t)
	handler := server.Handler()
	rec := uploadPackage(t, handler, "minecraft.test",
		extensionManifestHCL("minecraft.test", "0.1.0", "test-ext"),
		[]packagePart{{name: "test-ext", content: "#!/bin/sh\necho v1\n"}})
	if rec.Code != http.StatusCreated {
		t.Fatalf("install = %d: %s", rec.Code, rec.Body.String())
	}
	installed := decodeBodyInto[v1.Extension](t, rec.Body.Bytes())
	if installed.Spec.Version != "0.1.0" || installed.Spec.Platform != v1.PlatformAgent || installed.Spec.ExecutablePath != "test-ext" || installed.Spec.Checksum == "" {
		t.Errorf("installed spec = %+v", installed.Spec)
	}
	if installed.Spec.Manifest == nil || installed.Spec.Manifest.ID != "minecraft.test" || len(installed.Spec.Capabilities) != 1 {
		t.Errorf("installed manifest = %+v", installed.Spec.Manifest)
	}
	if installed.Status.Phase != v1.ExtensionPhaseInstalled || installed.Status.ObservedGeneration != installed.ObjectMeta.Generation {
		t.Errorf("installed status = %+v", installed.Status)
	}
	if len(installed.Status.Conditions) != 1 || installed.Status.Conditions[0].Type != v1.ConditionReady || installed.Status.Conditions[0].Reason != "Installed" {
		t.Errorf("installed conditions = %+v", installed.Status.Conditions)
	}
	for _, name := range []string{"test-ext", "extension.hcl"} {
		if _, err := os.Stat(filepath.Join(store.VersionDir("minecraft.test", "0.1.0"), name)); err != nil {
			t.Errorf("package file %s missing: %v", name, err)
		}
	}
	listed := decodeBodyInto[listResponse](t, do(t, handler, http.MethodGet, apiPrefix+"/extensions", nil).Body.Bytes())
	if len(listed.Items) != 1 {
		t.Errorf("extensions list = %+v", listed)
	}
	rec = uploadPackage(t, handler, "minecraft.test",
		extensionManifestHCL("minecraft.test", "0.1.0", "test-ext"),
		[]packagePart{{name: "test-ext", content: "#!/bin/sh\necho v1\n"}})
	if rec.Code != http.StatusOK {
		t.Fatalf("re-install = %d: %s", rec.Code, rec.Body.String())
	}
	again := decodeBodyInto[v1.Extension](t, rec.Body.Bytes())
	if again.ObjectMeta.Generation != installed.ObjectMeta.Generation {
		t.Errorf("generation changed on an identical re-install: %d -> %d", installed.ObjectMeta.Generation, again.ObjectMeta.Generation)
	}
	rec = uploadPackage(t, handler, "minecraft.test",
		extensionManifestHCL("minecraft.test", "0.2.0", "test-ext"),
		[]packagePart{{name: "test-ext", content: "#!/bin/sh\necho v2\n"}})
	if rec.Code != http.StatusOK {
		t.Fatalf("upgrade = %d: %s", rec.Code, rec.Body.String())
	}
	upgraded := decodeBodyInto[v1.Extension](t, rec.Body.Bytes())
	if upgraded.Spec.Version != "0.2.0" || upgraded.ObjectMeta.Generation != 2 {
		t.Errorf("upgraded = version %s generation %d", upgraded.Spec.Version, upgraded.ObjectMeta.Generation)
	}
	if upgraded.Status.ObservedGeneration != 2 {
		t.Errorf("observedGeneration = %d, want 2", upgraded.Status.ObservedGeneration)
	}
	for _, version := range []string{"0.1.0", "0.2.0"} {
		if _, err := os.Stat(store.VersionDir("minecraft.test", version)); err != nil {
			t.Errorf("version directory %s missing: %v", version, err)
		}
	}
	rec = uploadPackage(t, handler, "minecraft.test",
		extensionManifestHCL("minecraft.test", "0.1.0", "test-ext"),
		[]packagePart{{name: "test-ext", content: "#!/bin/sh\necho v1\n"}})
	if rec.Code != http.StatusOK {
		t.Fatalf("rollback = %d: %s", rec.Code, rec.Body.String())
	}
	rolledBack := decodeBodyInto[v1.Extension](t, rec.Body.Bytes())
	if rolledBack.Spec.Version != "0.1.0" {
		t.Errorf("rollback version = %s", rolledBack.Spec.Version)
	}
	rec = uploadPackage(t, handler, "minecraft.test",
		extensionManifestHCL("minecraft.test", "0.2.0", "test-ext"),
		[]packagePart{{name: "test-ext", content: "#!/bin/sh\necho tampered\n"}})
	if rec.Code != http.StatusConflict {
		t.Fatalf("conflicting version = %d, want 409: %s", rec.Code, rec.Body.String())
	}
	if rec := do(t, handler, http.MethodDelete, apiPrefix+"/extensions/minecraft.test", nil); rec.Code != http.StatusOK {
		t.Fatalf("delete extension = %d: %s", rec.Code, rec.Body.String())
	}
	if _, err := os.Stat(filepath.Join(store.Dir(), "minecraft.test")); !os.IsNotExist(err) {
		t.Errorf("package directory still exists after uninstall: %v", err)
	}
	if rec := do(t, handler, http.MethodGet, apiPrefix+"/extensions/minecraft.test", nil); rec.Code != http.StatusNotFound {
		t.Errorf("extension still readable after delete: %d", rec.Code)
	}
}

func TestExtensionPackageRejections(t *testing.T) {
	server, _, _ := extensionServer(t)
	handler := server.Handler()
	tests := []struct {
		name     string
		id       string
		manifest any
		files    []packagePart
		wantCode int
		want     string
	}{
		{
			name:     "missing manifest",
			id:       "minecraft.test",
			manifest: nil,
			wantCode: http.StatusUnprocessableEntity,
			want:     "no manifest part",
		},
		{
			name:     "manifest id mismatches path",
			id:       "minecraft.other",
			manifest: extensionManifestHCL("minecraft.test", "0.1.0", "test-ext"),
			files:    []packagePart{{name: "test-ext", content: "x"}},
			wantCode: http.StatusUnprocessableEntity,
			want:     `declares extension "minecraft.test" but the request installs "minecraft.other"`,
		},
		{
			name:     "invalid manifest",
			id:       "minecraft.test",
			manifest: "extension \"minecraft.test\" {\n  version = \"0.1.0\"\n  entrypoint = \"../escape\"\n}\n",
			files:    []packagePart{{name: "test-ext", content: "x"}},
			wantCode: http.StatusUnprocessableEntity,
			want:     "entrypoint",
		},
		{
			name:     "missing entrypoint file",
			id:       "minecraft.test",
			manifest: extensionManifestHCL("minecraft.test", "0.1.0", "test-ext"),
			files:    []packagePart{{name: "other-file", content: "x"}},
			wantCode: http.StatusUnprocessableEntity,
			want:     `no entrypoint file "test-ext"`,
		},
		{
			name:     "unexpected form field",
			id:       "minecraft.test",
			manifest: extensionManifestHCL("minecraft.test", "0.1.0", "test-ext"),
			files:    []packagePart{{name: "test-ext", content: "x"}},
			wantCode: http.StatusCreated,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			rec := uploadPackage(t, handler, tc.id, tc.manifest, tc.files)
			if rec.Code != tc.wantCode {
				t.Fatalf("status = %d, want %d: %s", rec.Code, tc.wantCode, rec.Body.String())
			}
			if tc.want != "" {
				status := decodeBodyInto[statusResponse](t, rec.Body.Bytes())
				if !strings.Contains(status.Message, tc.want) {
					t.Errorf("message = %q, want it to contain %q", status.Message, tc.want)
				}
			}
		})
	}
	// A package with the manifest part after a file part is refused.
	var buffer bytes.Buffer
	writer := multipart.NewWriter(&buffer)
	part, _ := writer.CreateFormFile("file", "test-ext")
	_, _ = part.Write([]byte("x"))
	manifestPart, _ := writer.CreateFormField("manifest")
	_, _ = manifestPart.Write([]byte(extensionManifestHCL("minecraft.test", "0.1.0", "test-ext")))
	_ = writer.Close()
	req := httptest.NewRequest(http.MethodPost, apiPrefix+"/extensions/minecraft.test/package", &buffer)
	req.Header.Set("Content-Type", writer.FormDataContentType())
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "send the manifest part before the file parts") {
		t.Errorf("out-of-order upload = %d: %s", rec.Code, rec.Body.String())
	}
	rec = do(t, handler, http.MethodPost, apiPrefix+"/extensions/minecraft.test/package", []byte(`{"manifest":{}}`))
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "multipart/form-data") {
		t.Errorf("json upload = %d: %s", rec.Code, rec.Body.String())
	}
}

func TestExtensionPackageDownload(t *testing.T) {
	server, _, _ := extensionServer(t)
	handler := server.Handler()
	if rec := uploadPackage(t, handler, "minecraft.test",
		extensionManifestHCL("minecraft.test", "0.1.0", "test-ext"),
		[]packagePart{{name: "test-ext", content: "v1-bytes"}, {name: "notes.txt", content: "hello"}}); rec.Code != http.StatusCreated {
		t.Fatalf("install = %d: %s", rec.Code, rec.Body.String())
	}
	if rec := uploadPackage(t, handler, "minecraft.test",
		extensionManifestHCL("minecraft.test", "0.2.0", "test-ext"),
		[]packagePart{{name: "test-ext", content: "v2-bytes"}}); rec.Code != http.StatusOK {
		t.Fatalf("upgrade = %d: %s", rec.Code, rec.Body.String())
	}
	readPackage := func(version string) (manifest string, files map[string]string) {
		t.Helper()
		path := apiPrefix + "/extensions/minecraft.test/package"
		if version != "" {
			path += "?version=" + version
		}
		rec := do(t, handler, http.MethodGet, path, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("download %q = %d: %s", version, rec.Code, rec.Body.String())
		}
		mediaType, params, err := mime.ParseMediaType(rec.Header().Get("Content-Type"))
		if err != nil || mediaType != "multipart/form-data" {
			t.Fatalf("content type = %q (%v)", rec.Header().Get("Content-Type"), err)
		}
		files = map[string]string{}
		reader := multipart.NewReader(bytes.NewReader(rec.Body.Bytes()), params["boundary"])
		for {
			part, err := reader.NextPart()
			if err == io.EOF {
				break
			}
			if err != nil {
				t.Fatalf("read part: %v", err)
			}
			data, _ := io.ReadAll(part)
			switch {
			case part.FormName() == "manifest":
				manifest = string(data)
			case part.FileName() != "":
				name := part.Header.Get("X-Territory-Path")
				if name == "" {
					name = part.FileName()
				}
				files[name] = string(data)
			}
			_ = part.Close()
		}
		return manifest, files
	}
	manifest, files := readPackage("")
	if !strings.Contains(manifest, `version      = "0.2.0"`) || files["test-ext"] != "v2-bytes" {
		t.Errorf("default download = manifest %q files %v", manifest, files)
	}
	manifest, files = readPackage("0.1.0")
	if !strings.Contains(manifest, `version      = "0.1.0"`) || files["test-ext"] != "v1-bytes" || files["notes.txt"] != "hello" {
		t.Errorf("versioned download = manifest %q files %v", manifest, files)
	}
	if rec := do(t, handler, http.MethodGet, apiPrefix+"/extensions/minecraft.test/package?version=9.9.9", nil); rec.Code != http.StatusNotFound {
		t.Errorf("unknown version = %d: %s", rec.Code, rec.Body.String())
	} else if status := decodeBodyInto[statusResponse](t, rec.Body.Bytes()); !strings.Contains(status.Message, `version "9.9.9" is not installed`) {
		t.Errorf("unknown version message = %q", status.Message)
	}
	if rec := do(t, handler, http.MethodGet, apiPrefix+"/extensions/minecraft.missing/package", nil); rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), "is not installed") {
		t.Errorf("unknown extension = %d: %s", rec.Code, rec.Body.String())
	}
	noStore, _ := testServer(t)
	if rec := do(t, noStore.Handler(), http.MethodGet, apiPrefix+"/extensions/minecraft.test/package", nil); rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), "downloads are disabled") {
		t.Errorf("download without a store = %d: %s", rec.Code, rec.Body.String())
	}
}

func TestExtensionPackageNeedsAStore(t *testing.T) {
	server, _ := testServer(t)
	rec := uploadPackage(t, server.Handler(), "minecraft.test",
		extensionManifestHCL("minecraft.test", "0.1.0", "test-ext"),
		[]packagePart{{name: "test-ext", content: "x"}})
	if rec.Code != http.StatusNotFound {
		t.Fatalf("upload without a store = %d, want 404: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "extension package installs are disabled") {
		t.Errorf("message = %s", rec.Body.String())
	}
}

func TestExtensionDeleteRefusedWhileInUse(t *testing.T) {
	server, _, _ := extensionServer(t)
	handler := server.Handler()
	rec := uploadPackage(t, handler, "minecraft.test",
		extensionManifestHCL("minecraft.test", "0.1.0", "test-ext"),
		[]packagePart{{name: "test-ext", content: "x"}})
	if rec.Code != http.StatusCreated {
		t.Fatalf("install = %d: %s", rec.Code, rec.Body.String())
	}
	workload := &v1.Workload{TypeMeta: v1.TypeMeta{APIVersion: v1.GroupVersion, Kind: v1.KindWorkload}}
	workload.ObjectMeta.Name = "uses-runtime"
	workload.Spec.Runtime = "minecraft.test"
	workload.Spec.Replicas = 1
	workload.Spec.Server.Version = "1.21.11"
	body, _ := json.Marshal(workload)
	if rec := do(t, handler, http.MethodPost, apiPrefix+"/workloads", body); rec.Code != http.StatusCreated {
		t.Fatalf("create workload = %d: %s", rec.Code, rec.Body.String())
	}
	rec = do(t, handler, http.MethodDelete, apiPrefix+"/extensions/minecraft.test", nil)
	if rec.Code != http.StatusConflict {
		t.Fatalf("delete in use = %d, want 409: %s", rec.Code, rec.Body.String())
	}
	status := decodeBodyInto[statusResponse](t, rec.Body.Bytes())
	for _, want := range []string{"in use by workload uses-runtime", "remove it first"} {
		if !strings.Contains(status.Message, want) {
			t.Errorf("message = %q, want it to contain %q", status.Message, want)
		}
	}
	if rec := do(t, handler, http.MethodDelete, apiPrefix+"/workloads/uses-runtime", nil); rec.Code != http.StatusOK {
		t.Fatalf("delete workload = %d: %s", rec.Code, rec.Body.String())
	}
	requiring := &v1.Workload{TypeMeta: v1.TypeMeta{APIVersion: v1.GroupVersion, Kind: v1.KindWorkload}}
	requiring.ObjectMeta.Name = "requires-ext"
	requiring.Spec.Runtime = "minecraft.paper"
	requiring.Spec.Replicas = 1
	requiring.Spec.Server.Version = "1.21.11"
	requiring.Spec.Extensions = map[string]v1.ExtensionRequirement{"minecraft.test": {Version: "0.1.0"}}
	body, _ = json.Marshal(requiring)
	if rec := do(t, handler, http.MethodPost, apiPrefix+"/workloads", body); rec.Code != http.StatusCreated {
		t.Fatalf("create requiring workload = %d: %s", rec.Code, rec.Body.String())
	}
	if rec := do(t, handler, http.MethodPost, apiPrefix+"/resourcedefinitions", definitionBody(t, "proxygroups.networking.io.github.sodinq.territory", func(spec *v1.ResourceDefinitionSpec) {
		spec.OwnerExtension = "minecraft.test"
	})); rec.Code != http.StatusCreated {
		t.Fatalf("create definition = %d: %s", rec.Code, rec.Body.String())
	}
	rec = do(t, handler, http.MethodDelete, apiPrefix+"/extensions/minecraft.test", nil)
	if rec.Code != http.StatusConflict {
		t.Fatalf("delete with two dependents = %d, want 409: %s", rec.Code, rec.Body.String())
	}
	status = decodeBodyInto[statusResponse](t, rec.Body.Bytes())
	for _, want := range []string{"workload requires-ext", "resourcedefinition proxygroups.networking.io.github.sodinq.territory", "remove them first"} {
		if !strings.Contains(status.Message, want) {
			t.Errorf("message = %q, want it to contain %q", status.Message, want)
		}
	}
	if rec := do(t, handler, http.MethodDelete, apiPrefix+"/workloads/requires-ext", nil); rec.Code != http.StatusOK {
		t.Fatalf("delete requiring workload = %d", rec.Code)
	}
	if rec := do(t, handler, http.MethodDelete, apiPrefix+"/resourcedefinitions/proxygroups.networking.io.github.sodinq.territory", nil); rec.Code != http.StatusOK {
		t.Fatalf("delete definition = %d", rec.Code)
	}
	if rec := do(t, handler, http.MethodDelete, apiPrefix+"/extensions/minecraft.test", nil); rec.Code != http.StatusOK {
		t.Fatalf("delete after dependents gone = %d: %s", rec.Code, rec.Body.String())
	}
}

func TestExtensionNestedPackageUploadDownload(t *testing.T) {
	server, _, store := extensionServer(t)
	handler := server.Handler()
	manifest := extensionManifestHCL("minecraft.test", "0.1.0", "bin/test-ext")
	rec := uploadPackage(t, handler, "minecraft.test", manifest, []packagePart{
		{name: "bin/test-ext", content: "#!/bin/sh\necho nested\n"},
		{name: "lib/data.txt", content: "data"},
		{name: "schemas/a.json", content: "{}"},
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("install nested = %d: %s", rec.Code, rec.Body.String())
	}
	installed := decodeBodyInto[v1.Extension](t, rec.Body.Bytes())
	if installed.Spec.ExecutablePath != "bin/test-ext" || installed.Spec.Checksum == "" {
		t.Errorf("installed spec = %+v", installed.Spec)
	}
	for _, name := range []string{"bin/test-ext", "lib/data.txt", "schemas/a.json"} {
		if _, err := os.Stat(filepath.Join(store.VersionDir("minecraft.test", "0.1.0"), filepath.FromSlash(name))); err != nil {
			t.Errorf("installed nested file %s: %v", name, err)
		}
	}
	rec = do(t, handler, http.MethodGet, apiPrefix+"/extensions/minecraft.test/package", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("download = %d: %s", rec.Code, rec.Body.String())
	}
	mediaType, params, err := mime.ParseMediaType(rec.Header().Get("Content-Type"))
	if err != nil || mediaType != "multipart/form-data" {
		t.Fatalf("content type = %q (%v)", rec.Header().Get("Content-Type"), err)
	}
	files := map[string]string{}
	reader := multipart.NewReader(bytes.NewReader(rec.Body.Bytes()), params["boundary"])
	for {
		part, err := reader.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("read part: %v", err)
		}
		if part.FileName() != "" {
			name := part.Header.Get("X-Territory-Path")
			if name == "" {
				name = part.FileName()
			}
			data, _ := io.ReadAll(part)
			files[name] = string(data)
		}
		_ = part.Close()
	}
	for name, want := range map[string]string{"bin/test-ext": "#!/bin/sh\necho nested\n", "lib/data.txt": "data", "schemas/a.json": "{}"} {
		if files[name] != want {
			t.Errorf("downloaded %s = %q, want %q", name, files[name], want)
		}
	}
}

func TestExtensionSignaturePolicy(t *testing.T) {
	privateKey, publicKey, err := extension.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	otherPrivate, _, err := extension.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	policy := &extension.Verification{RequireSignature: true, TrustedKeys: []ed25519.PublicKey{publicKey}}
	server, _, store := extensionServerWithPolicy(t, policy)
	handler := server.Handler()
	manifest := extensionManifestHCL("minecraft.test", "0.1.0", "test-ext")
	files := []packagePart{{name: "test-ext", content: "#!/bin/sh\necho signed\n"}, {name: "lib/data.txt", content: "data"}}
	rec := uploadPackage(t, handler, "minecraft.test", manifest, files)
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "unsigned") {
		t.Fatalf("strict unsigned = %d: %s", rec.Code, rec.Body.String())
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, extension.ManifestFileName), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "lib"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, file := range files {
		if err := os.WriteFile(filepath.Join(dir, filepath.FromSlash(file.name)), []byte(file.content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	digest, err := extension.DigestDirectory(dir)
	if err != nil {
		t.Fatalf("DigestDirectory: %v", err)
	}
	rec = uploadPackageSigned(t, handler, "minecraft.test", manifest, files, extension.SignPackage(otherPrivate, digest))
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "trusted_keys") {
		t.Fatalf("strict unknown key = %d: %s", rec.Code, rec.Body.String())
	}
	rec = uploadPackageSigned(t, handler, "minecraft.test", manifest, files, extension.SignPackage(privateKey, digest))
	if rec.Code != http.StatusCreated {
		t.Fatalf("strict valid signature = %d: %s", rec.Code, rec.Body.String())
	}
	installed := decodeBodyInto[v1.Extension](t, rec.Body.Bytes())
	if !installed.Spec.Signed || installed.Spec.SignerKey != extension.PublicKeySpec(publicKey) {
		t.Errorf("installed signature fields = %+v", installed.Spec)
	}
	if installed.Spec.Checksum != digest {
		t.Errorf("checksum = %q, want %q", installed.Spec.Checksum, digest)
	}
	pkg, err := store.Read("minecraft.test", "0.1.0")
	if err != nil || pkg.Signature != extension.SignPackage(privateKey, digest) {
		t.Errorf("stored signature = %q err=%v", pkg.Signature, err)
	}

	loose, _, _ := extensionServerWithPolicy(t, &extension.Verification{TrustedKeys: []ed25519.PublicKey{publicKey}})
	looseHandler := loose.Handler()
	rec = uploadPackage(t, looseHandler, "minecraft.test", manifest, files)
	if rec.Code != http.StatusCreated {
		t.Fatalf("loose unsigned = %d: %s", rec.Code, rec.Body.String())
	}
	unsigned := decodeBodyInto[v1.Extension](t, rec.Body.Bytes())
	if unsigned.Spec.Signed || unsigned.Spec.SignerKey != "" {
		t.Errorf("loose unsigned signature fields = %+v", unsigned.Spec)
	}
	rec = uploadPackageSigned(t, looseHandler, "minecraft.other", extensionManifestHCL("minecraft.other", "0.1.0", "test-ext"), files, extension.SignPackage(otherPrivate, digest))
	if rec.Code != http.StatusCreated {
		t.Fatalf("loose unknown key = %d: %s", rec.Code, rec.Body.String())
	}
	unknown := decodeBodyInto[v1.Extension](t, rec.Body.Bytes())
	if !unknown.Spec.Signed || unknown.Spec.SignerKey != "" {
		t.Errorf("loose unknown signature fields = %+v", unknown.Spec)
	}
}
