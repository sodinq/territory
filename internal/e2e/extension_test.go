package e2e

import (
	"crypto/ed25519"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sodinq/territory/internal/api"
	"github.com/sodinq/territory/internal/extension"
	"github.com/sodinq/territory/internal/resource"
	"github.com/sodinq/territory/internal/storage"
)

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

func extensionControlPlane(t *testing.T) (string, *extension.Store) {
	t.Helper()
	store := storage.NewMemStore()
	t.Cleanup(func() { _ = store.Close() })
	extensions, err := extension.NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	server, err := api.New(api.Options{
		Addr:       "127.0.0.1:0",
		Resources:  resource.NewClient(store),
		Insecure:   true,
		Extensions: extensions,
	})
	if err != nil {
		t.Fatalf("api.New: %v", err)
	}
	httpServer := httptest.NewServer(server.Handler())
	t.Cleanup(httpServer.Close)
	return httpServer.URL, extensions
}

func writePackage(t *testing.T, dir, manifest string, files map[string]string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir package: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, extension.ManifestFileName), []byte(manifest), 0o600); err != nil {
		t.Fatalf("write manifest: %v", err)
	}
	for name, content := range files {
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatalf("mkdir for %s: %v", name, err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
	return dir
}

func TestExtensionLifecycleThroughTrctl(t *testing.T) {
	server, store := extensionControlPlane(t)
	dir := t.TempDir()
	v1 := writePackage(t, filepath.Join(dir, "v1"), extensionManifestHCL("minecraft.test", "0.1.0", "test-ext"), map[string]string{
		"test-ext":  "#!/bin/sh\necho v1\n",
		"notes.txt": "hello",
	})
	v2 := writePackage(t, filepath.Join(dir, "v2"), extensionManifestHCL("minecraft.test", "0.2.0", "test-ext"), map[string]string{
		"test-ext": "#!/bin/sh\necho v2\n",
	})
	out, err := runCLI(t, server, dir, "extension", "install", "minecraft.test", "--source", v1)
	if err != nil {
		t.Fatalf("install: %v\n%s", err, out)
	}
	if !strings.Contains(out, "extension/minecraft.test installed (0.1.0)") {
		t.Errorf("install output = %q", out)
	}
	if _, err := os.Stat(store.VersionDir("minecraft.test", "0.1.0")); err != nil {
		t.Errorf("package not installed on the control plane: %v", err)
	}
	out, err = runCLI(t, server, dir, "extension", "list")
	if err != nil {
		t.Fatalf("list: %v\n%s", err, out)
	}
	for _, want := range []string{"NAME", "minecraft.test", "0.1.0", "Agent", "Installed"} {
		if !strings.Contains(out, want) {
			t.Errorf("list output lacks %q:\n%s", want, out)
		}
	}
	out, err = runCLI(t, server, dir, "extension", "install", "minecraft.test", "--source", v1)
	if err != nil {
		t.Fatalf("re-install: %v\n%s", err, out)
	}
	if !strings.Contains(out, "extension/minecraft.test configured (0.1.0)") {
		t.Errorf("re-install output = %q", out)
	}
	out, err = runCLI(t, server, dir, "extension", "upgrade", "minecraft.test", "--source", v2)
	if err != nil {
		t.Fatalf("upgrade: %v\n%s", err, out)
	}
	if !strings.Contains(out, "extension/minecraft.test upgraded to 0.2.0") {
		t.Errorf("upgrade output = %q", out)
	}
	out, err = runCLI(t, server, dir, "get", "extension", "minecraft.test", "-o", "json")
	if err != nil {
		t.Fatalf("get extension: %v\n%s", err, out)
	}
	for _, want := range []string{`"version": "0.2.0"`, `"phase": "Installed"`} {
		if !strings.Contains(out, want) {
			t.Errorf("extension json lacks %s:\n%s", want, out)
		}
	}
	_, err = runCLI(t, server, dir, "extension", "upgrade", "minecraft.test", "--source", v2)
	if err == nil || !strings.Contains(err.Error(), "already at version 0.2.0") {
		t.Errorf("upgrade to same version error = %v", err)
	}
	workload := writeManifest(t, dir, "workload.json", `{
  "apiVersion": "io.github.sodinq.territory/v1",
  "kind": "Workload",
  "metadata": {"name": "survival"},
  "spec": {
    "runtime": "minecraft.test",
    "replicas": 1,
    "server": {"version": "1.21.11", "eula": true}
  }
}`)
	if out, err := runCLI(t, server, dir, "apply", "-f", workload); err != nil {
		t.Fatalf("apply workload: %v\n%s", err, out)
	}
	_, err = runCLI(t, server, dir, "extension", "uninstall", "minecraft.test")
	if err == nil || !strings.Contains(err.Error(), "in use by workload survival") {
		t.Errorf("uninstall in use error = %v", err)
	}
	if out, err := runCLI(t, server, dir, "delete", "workload", "survival"); err != nil {
		t.Fatalf("delete workload: %v\n%s", err, out)
	}
	out, err = runCLI(t, server, dir, "extension", "uninstall", "minecraft.test")
	if err != nil {
		t.Fatalf("uninstall: %v\n%s", err, out)
	}
	if !strings.Contains(out, `extension "minecraft.test" uninstalled`) {
		t.Errorf("uninstall output = %q", out)
	}
	if _, err := os.Stat(filepath.Join(store.Dir(), "minecraft.test")); !os.IsNotExist(err) {
		t.Errorf("package directory survived uninstall: %v", err)
	}
	_, err = runCLI(t, server, dir, "extension", "uninstall", "minecraft.test")
	if err == nil || !strings.Contains(err.Error(), "is not installed") {
		t.Errorf("uninstall missing error = %v", err)
	}
	_, err = runCLI(t, server, dir, "extension", "upgrade", "minecraft.test", "--source", v2)
	if err == nil || !strings.Contains(err.Error(), "is not installed") {
		t.Errorf("upgrade missing error = %v", err)
	}
}

func TestExtensionInstallRejectsBadPackages(t *testing.T) {
	server, _ := extensionControlPlane(t)
	dir := t.TempDir()
	missingManifest := filepath.Join(dir, "no-manifest")
	if err := os.MkdirAll(missingManifest, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	wrongID := writePackage(t, filepath.Join(dir, "wrong-id"), extensionManifestHCL("minecraft.other", "0.1.0", "test-ext"), map[string]string{
		"test-ext": "#!/bin/sh\n",
	})
	noEntrypoint := writePackage(t, filepath.Join(dir, "no-entrypoint"), extensionManifestHCL("minecraft.test", "0.1.0", "test-ext"), map[string]string{
		"something-else": "x",
	})
	tests := []struct {
		name   string
		id     string
		source string
		want   string
	}{
		{"missing manifest", "minecraft.test", missingManifest, "has no extension.hcl"},
		{"manifest id mismatch", "minecraft.test", wrongID, `declares extension "minecraft.other", not "minecraft.test"`},
		{"missing entrypoint", "minecraft.test", noEntrypoint, `has no entrypoint file "test-ext"`},
		{"no source flag", "minecraft.test", "", "--source is required"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			args := []string{"extension", "install", tc.id}
			if tc.source != "" {
				args = append(args, "--source", tc.source)
			}
			_, err := runCLI(t, server, dir, args...)
			if err == nil {
				t.Fatal("install succeeded")
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error = %v, want it to contain %q", err, tc.want)
			}
		})
	}
}

func TestExtensionNestedPackageAndSignatureThroughCLI(t *testing.T) {
	server, store := extensionControlPlane(t)
	dir := t.TempDir()
	manifest := `
extension "minecraft.nested" {
  version      = "0.1.0"
  platform     = "agent"
  entrypoint   = "bin/test-ext"
  capabilities = ["runtime.minecraft.nested"]
  requires     = ["filesystem.workload-dirs"]
}
`
	pkgDir := writePackage(t, filepath.Join(dir, "pkg"), manifest, map[string]string{
		"bin/test-ext":   "#!/bin/sh\necho nested\n",
		"lib/data.txt":   "data",
		"schemas/a.json": "{}",
	})
	keyPath := filepath.Join(dir, "signing.key")
	out, err := runCLI(t, server, dir, "extension", "sign", pkgDir, "--key", keyPath)
	if err != nil {
		t.Fatalf("extension sign: %v\n%s", err, out)
	}
	if !strings.Contains(out, "public key: base64:") || !strings.Contains(out, "signed minecraft.nested 0.1.0") {
		t.Fatalf("sign output = %q", out)
	}
	keyData, err := os.ReadFile(keyPath)
	if err != nil {
		t.Fatalf("read signing key: %v", err)
	}
	privateKey, err := extension.ParsePrivateKeyPEM(keyData)
	if err != nil {
		t.Fatalf("parse signing key: %v", err)
	}
	publicKey := privateKey.Public().(ed25519.PublicKey)
	digest, err := extension.DigestDirectory(pkgDir)
	if err != nil {
		t.Fatalf("DigestDirectory: %v", err)
	}
	sigPath := filepath.Join(pkgDir, extension.SignatureFileName)
	sigData, err := os.ReadFile(sigPath)
	if err != nil {
		t.Fatalf("read signature: %v", err)
	}
	if signed, signer, err := extension.CheckPackage(&extension.Verification{RequireSignature: true, TrustedKeys: []ed25519.PublicKey{publicKey}}, digest, strings.TrimSpace(string(sigData))); err != nil || !signed || signer != extension.PublicKeySpec(publicKey) {
		t.Fatalf("signature check = signed %v signer %q err %v", signed, signer, err)
	}
	out, err = runCLI(t, server, dir, "extension", "install", "minecraft.nested", "--source", pkgDir)
	if err != nil {
		t.Fatalf("install nested signed: %v\n%s", err, out)
	}
	if !strings.Contains(out, "extension/minecraft.nested installed (0.1.0)") {
		t.Errorf("install output = %q", out)
	}
	for _, name := range []string{"bin/test-ext", "lib/data.txt", "schemas/a.json", extension.SignatureFileName} {
		if _, err := os.Stat(filepath.Join(store.VersionDir("minecraft.nested", "0.1.0"), filepath.FromSlash(name))); err != nil {
			t.Errorf("installed %s missing: %v", name, err)
		}
	}
	out, err = runCLI(t, server, dir, "get", "extension", "minecraft.nested", "-o", "json")
	if err != nil {
		t.Fatalf("get extension: %v\n%s", err, out)
	}
	for _, want := range []string{`"signed": true`, `"executablePath": "bin/test-ext"`} {
		if !strings.Contains(out, want) {
			t.Errorf("extension json lacks %s:\n%s", want, out)
		}
	}
	out, err = runCLI(t, server, dir, "extension", "list")
	if err != nil {
		t.Fatalf("extension list: %v\n%s", err, out)
	}
	if !strings.Contains(out, "SIGNED") || !strings.Contains(out, "unverified") {
		t.Errorf("list output lacks signature state:\n%s", out)
	}
}
