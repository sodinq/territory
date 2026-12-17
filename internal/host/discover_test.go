package host

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeInstalledPackage(t *testing.T, root, id, version, platform string) string {
	t.Helper()
	dir := filepath.Join(root, id, version)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	manifest := "\nextension \"" + id + "\" {\n  version = \"" + version + "\"\n  platform = \"" + platform + "\"\n  entrypoint = \"ext\"\n  capabilities = [\"runtime." + id + "\"]\n  requires = [\"filesystem.workload-dirs\"]\n}\n"
	if err := os.WriteFile(filepath.Join(dir, "extension.hcl"), []byte(manifest), 0o644); err != nil {
		t.Fatalf("write manifest: %v", err)
	}
	return dir
}

func TestDiscoverAndLatest(t *testing.T) {
	root := t.TempDir()
	for _, version := range []string{"0.9.0", "0.10.0", "0.2.0"} {
		writeInstalledPackage(t, root, "minecraft.test", version, "agent")
	}
	writeInstalledPackage(t, root, "minecraft.other", "1.0.0", "control-plane")
	// Dot directories are staging leftovers and are ignored.
	if err := os.MkdirAll(filepath.Join(root, "minecraft.test", ".staging-0.11.0-x"), 0o755); err != nil {
		t.Fatalf("mkdir staging: %v", err)
	}

	found, err := Discover(root)
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}
	if len(found) != 4 {
		t.Fatalf("Discover found %d packages, want 4", len(found))
	}
	latest := Latest(found)
	if len(latest) != 2 {
		t.Fatalf("Latest returned %d packages, want 2", len(latest))
	}
	if latest[0].Manifest.ID != "minecraft.other" || latest[0].Manifest.Version != "1.0.0" {
		t.Errorf("latest[0] = %s %s", latest[0].Manifest.ID, latest[0].Manifest.Version)
	}
	if latest[1].Manifest.ID != "minecraft.test" || latest[1].Manifest.Version != "0.10.0" {
		t.Errorf("latest[1] = %s %s, want 0.10.0 (numeric, not lexical)", latest[1].Manifest.ID, latest[1].Manifest.Version)
	}
	if !strings.HasSuffix(latest[1].Dir, filepath.Join("minecraft.test", "0.10.0")) {
		t.Errorf("dir = %q", latest[1].Dir)
	}

	if found, err := Discover(filepath.Join(root, "missing")); err != nil || len(found) != 0 {
		t.Errorf("Discover(missing) = %v, %v; want none and no error", found, err)
	}
}

func TestDiscoverRejectsBrokenPackages(t *testing.T) {
	tests := []struct {
		name  string
		setup func(t *testing.T, root string)
		want  string
	}{
		{
			name: "manifest version does not match directory",
			setup: func(t *testing.T, root string) {
				dir := writeInstalledPackage(t, root, "minecraft.test", "0.1.0", "agent")
				content, _ := os.ReadFile(filepath.Join(dir, "extension.hcl"))
				if err := os.WriteFile(filepath.Join(dir, "extension.hcl"), []byte(strings.Replace(string(content), `version = "0.1.0"`, `version = "0.2.0"`, 1)), 0o644); err != nil {
					t.Fatalf("write: %v", err)
				}
			},
			want: "manifest.version",
		},
		{
			name: "manifest id does not match directory",
			setup: func(t *testing.T, root string) {
				writeInstalledPackage(t, root, "minecraft.test", "0.1.0", "agent")
				dir := filepath.Join(root, "minecraft.test")
				if err := os.Rename(dir, filepath.Join(root, "minecraft.renamed")); err != nil {
					t.Fatalf("rename: %v", err)
				}
			},
			want: "manifest.id",
		},
		{
			name: "invalid manifest",
			setup: func(t *testing.T, root string) {
				dir := filepath.Join(root, "minecraft.test", "0.1.0")
				if err := os.MkdirAll(dir, 0o755); err != nil {
					t.Fatalf("mkdir: %v", err)
				}
				if err := os.WriteFile(filepath.Join(dir, "extension.hcl"), []byte("not hcl"), 0o644); err != nil {
					t.Fatalf("write: %v", err)
				}
			},
			want: "extension package",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			tc.setup(t, root)
			_, err := Discover(root)
			if err == nil {
				t.Fatal("Discover accepted a broken package")
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error = %q, want it to contain %q", err, tc.want)
			}
		})
	}

	// A version directory without a manifest is skipped, not an error.
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "minecraft.test", "0.1.0"), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if found, err := Discover(root); err != nil || len(found) != 0 {
		t.Errorf("Discover with a manifestless directory = %v, %v", found, err)
	}
}
