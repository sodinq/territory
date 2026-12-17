package extension

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

const storeManifest = `
extension "minecraft.test" {
  version    = "0.1.0"
  platform   = "agent"
  entrypoint = "test-ext"
}
`

func newStore(t *testing.T) *Store {
	t.Helper()
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	return store
}

func stagePackage(t *testing.T, store *Store, id, version, manifest, entrypoint, entrypointContent string, extra map[string]string) (*Staging, error) {
	t.Helper()
	staging, err := store.Begin(id, version)
	if err != nil {
		return nil, err
	}
	for name, content := range extra {
		if err := staging.WriteFile(name, strings.NewReader(content), 0o644); err != nil {
			staging.Abort()
			return nil, err
		}
	}
	if entrypointContent != "" {
		if err := staging.WriteFile(entrypoint, strings.NewReader(entrypointContent), 0o644); err != nil {
			staging.Abort()
			return nil, err
		}
	}
	return staging, nil
}

func TestStoreInstallAndReinstall(t *testing.T) {
	store := newStore(t)
	staging, err := stagePackage(t, store, "minecraft.test", "0.1.0", storeManifest, "test-ext", "#!/bin/sh\necho hi\n", map[string]string{"notes.txt": "hello"})
	if err != nil {
		t.Fatalf("stage: %v", err)
	}
	installed, err := staging.Commit([]byte(storeManifest), "test-ext")
	if err != nil {
		t.Fatalf("Commit: %v", err)
	}
	if installed.Identical || installed.Checksum == "" || installed.Version != "0.1.0" {
		t.Errorf("installed = %+v", installed)
	}
	if installed.Dir != store.VersionDir("minecraft.test", "0.1.0") {
		t.Errorf("dir = %q", installed.Dir)
	}
	entrypoint := filepath.Join(installed.Dir, "test-ext")
	info, err := os.Stat(entrypoint)
	if err != nil {
		t.Fatalf("stat entrypoint: %v", err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm()&0o111 == 0 {
		t.Errorf("entrypoint mode = %v, want executable", info.Mode().Perm())
	}
	if _, err := os.Stat(filepath.Join(installed.Dir, ManifestFileName)); err != nil {
		t.Errorf("manifest not stored: %v", err)
	}
	if _, err := os.Stat(filepath.Join(installed.Dir, "notes.txt")); err != nil {
		t.Errorf("extra file not stored: %v", err)
	}

	// The same version with the same entrypoint is a no-op.
	again, err := stagePackage(t, store, "minecraft.test", "0.1.0", storeManifest, "test-ext", "#!/bin/sh\necho hi\n", map[string]string{"notes.txt": "hello"})
	if err != nil {
		t.Fatalf("stage again: %v", err)
	}
	second, err := again.Commit([]byte(storeManifest), "test-ext")
	if err != nil {
		t.Fatalf("Commit again: %v", err)
	}
	if !second.Identical || second.Checksum != installed.Checksum {
		t.Errorf("second install = %+v, want Identical with the same checksum", second)
	}

	// Same version, different entrypoint: refused.
	changed, err := stagePackage(t, store, "minecraft.test", "0.1.0", storeManifest, "test-ext", "#!/bin/sh\necho changed\n", nil)
	if err != nil {
		t.Fatalf("stage changed: %v", err)
	}
	if _, err := changed.Commit([]byte(storeManifest), "test-ext"); !errors.Is(err, ErrVersionExists) {
		t.Fatalf("changed Commit error = %v, want ErrVersionExists", err)
	}

	// A new version installs next to the old one.
	next, err := stagePackage(t, store, "minecraft.test", "0.2.0", storeManifest, "test-ext", "#!/bin/sh\necho v2\n", nil)
	if err != nil {
		t.Fatalf("stage v2: %v", err)
	}
	if _, err := next.Commit([]byte(storeManifest), "test-ext"); err != nil {
		t.Fatalf("Commit v2: %v", err)
	}
	versions, err := store.Versions("minecraft.test")
	if err != nil {
		t.Fatalf("Versions: %v", err)
	}
	if len(versions) != 2 || versions[0] != "0.1.0" || versions[1] != "0.2.0" {
		t.Errorf("versions = %v, want [0.1.0 0.2.0]", versions)
	}
}

func TestStoreRejectsUnsafePackages(t *testing.T) {
	store := newStore(t)
	tests := []struct {
		name string
		try  func(staging *Staging) error
	}{
		{"subdirectory name", func(staging *Staging) error {
			return staging.WriteFile("bin/test-ext", strings.NewReader("x"), 0o644)
		}},
		{"parent traversal", func(staging *Staging) error {
			return staging.WriteFile("../escape", strings.NewReader("x"), 0o644)
		}},
		{"dot file", func(staging *Staging) error {
			return staging.WriteFile(".hidden", strings.NewReader("x"), 0o644)
		}},
		{"windows separator", func(staging *Staging) error {
			return staging.WriteFile(`bin\test-ext`, strings.NewReader("x"), 0o644)
		}},
		{"manifest as a file", func(staging *Staging) error {
			return staging.WriteFile(ManifestFileName, strings.NewReader("x"), 0o644)
		}},
		{"empty name", func(staging *Staging) error {
			return staging.WriteFile("", strings.NewReader("x"), 0o644)
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			staging, err := store.Begin("minecraft.test", "0.1.0")
			if err != nil {
				t.Fatalf("Begin: %v", err)
			}
			defer staging.Abort()
			err = tc.try(staging)
			if err == nil {
				t.Fatal("WriteFile accepted an unsafe name")
			}
			if !errors.Is(err, ErrInvalid) {
				t.Errorf("error = %v, want ErrInvalid", err)
			}
		})
	}

	staging, err := store.Begin("minecraft.test", "0.1.0")
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	defer staging.Abort()
	if _, err := staging.Commit([]byte(storeManifest), "missing-entrypoint"); !errors.Is(err, ErrInvalid) {
		t.Errorf("missing entrypoint Commit error = %v, want ErrInvalid", err)
	}
	if _, err := store.Begin("Bad_ID", "0.1.0"); !errors.Is(err, ErrInvalid) {
		t.Errorf("bad id error = %v, want ErrInvalid", err)
	}
	if _, err := store.Begin("minecraft.test", "../0.1.0"); !errors.Is(err, ErrInvalid) {
		t.Errorf("bad version error = %v, want ErrInvalid", err)
	}
}

func TestResolveEntrypoint(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "tool"), []byte("x"), 0o755); err != nil {
		t.Fatalf("write tool: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "tool.exe"), []byte("x"), 0o755); err != nil {
		t.Fatalf("write tool.exe: %v", err)
	}
	want := filepath.Join(dir, "tool")
	if runtime.GOOS == "windows" {
		want += ".exe"
	}
	if got := ResolveEntrypoint(dir, "tool"); got != want {
		t.Errorf("ResolveEntrypoint = %q, want %q", got, want)
	}
	onlyBare := t.TempDir()
	if err := os.WriteFile(filepath.Join(onlyBare, "tool"), []byte("x"), 0o755); err != nil {
		t.Fatalf("write: %v", err)
	}
	if got := ResolveEntrypoint(onlyBare, "tool"); got != filepath.Join(onlyBare, "tool") {
		t.Errorf("ResolveEntrypoint without .exe = %q", got)
	}
}

func TestStoreRead(t *testing.T) {
	store := newStore(t)
	staging, err := stagePackage(t, store, "minecraft.test", "0.1.0", storeManifest, "test-ext", "#!/bin/sh\n", map[string]string{"b.txt": "b", "a.txt": "a"})
	if err != nil {
		t.Fatalf("stage: %v", err)
	}
	if _, err := staging.Commit([]byte(storeManifest), "test-ext"); err != nil {
		t.Fatalf("Commit: %v", err)
	}
	pkg, err := store.Read("minecraft.test", "0.1.0")
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if string(pkg.Manifest) != storeManifest {
		t.Errorf("manifest = %q", pkg.Manifest)
	}
	if len(pkg.Files) != 3 || pkg.Files[0].Name != "a.txt" || pkg.Files[1].Name != "b.txt" || pkg.Files[2].Name != "test-ext" {
		t.Errorf("files = %+v", pkg.Files)
	}
	if _, err := store.Read("minecraft.test", "9.9.9"); !errors.Is(err, ErrNotInstalled) {
		t.Errorf("missing version error = %v, want ErrNotInstalled", err)
	}
	if _, err := store.Read("minecraft.test", "../x"); !errors.Is(err, ErrInvalid) {
		t.Errorf("bad version error = %v, want ErrInvalid", err)
	}
}

func TestStoreAbortAndRemove(t *testing.T) {
	store := newStore(t)
	staging, err := stagePackage(t, store, "minecraft.test", "0.1.0", storeManifest, "test-ext", "#!/bin/sh\n", nil)
	if err != nil {
		t.Fatalf("stage: %v", err)
	}
	staging.Abort()
	if versions, _ := store.Versions("minecraft.test"); len(versions) != 0 {
		t.Errorf("versions after Abort = %v, want none", versions)
	}
	if _, err := staging.Commit([]byte(storeManifest), "test-ext"); err == nil {
		t.Fatal("Commit after Abort succeeded")
	}

	staging, err = stagePackage(t, store, "minecraft.test", "0.1.0", storeManifest, "test-ext", "#!/bin/sh\n", nil)
	if err != nil {
		t.Fatalf("stage: %v", err)
	}
	installed, err := staging.Commit([]byte(storeManifest), "test-ext")
	if err != nil {
		t.Fatalf("Commit: %v", err)
	}
	if err := store.Remove("minecraft.test"); err != nil {
		t.Fatalf("Remove: %v", err)
	}
	if _, err := os.Stat(installed.Dir); !os.IsNotExist(err) {
		t.Errorf("version directory still exists after Remove: %v", err)
	}
	if versions, _ := store.Versions("minecraft.test"); len(versions) != 0 {
		t.Errorf("versions after Remove = %v", versions)
	}
}
