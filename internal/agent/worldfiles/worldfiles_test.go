package worldfiles

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sodinq/territory/api/v1"
)

func digest(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func writeFile(t *testing.T, root, relative, content string) {
	t.Helper()
	path := filepath.Join(root, filepath.FromSlash(relative))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", relative, err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", relative, err)
	}
}

func worldSpec(world string) v1.AllocationSpec {
	spec := v1.AllocationSpec{Runtime: "minecraft.paper"}
	spec.Server.Version = "1.21.11"
	spec.Server.EULA = true
	spec.Server.WorldName = world
	return spec
}

func seedWorld(t *testing.T, workDir string) {
	t.Helper()
	files := map[string]string{
		"world/level.dat":                            "level",
		"world/region/r.0.0.mca":                     "anvil-region",
		"world/entities/r.0.0.mca":                   "entities",
		"world/poi/r.0.0.mca":                        "poi",
		"world/data/raids.dat":                       "raids",
		"world/playerdata/11111111-2222.dat":         "inventory-and-position",
		"world/stats/11111111-2222.json":             "{\"mined\":10}",
		"world/advancements/11111111-2222.json":      "{\"story/root\":true}",
		"world/datapacks/pack/pack.mcfunction":       "say hi",
		"world_nether/DIM-1/region/r.0.0.mca":        "nether-region",
		"world_nether/playerdata/11111111-2222.dat":  "nether-player",
		"world_the_end/DIM1/region/r.0.0.mca":        "end-region",
		"world_the_end/playerdata/11111111-2222.dat": "end-player",
		"server.jar":                 "not-world",
		"server.properties":          "level-name=world\n",
		"logs/latest.log":            "log",
		"plugins/example.jar":        "plugin",
		"plugins/example/config.yml": "plugin-config",
	}
	for name, content := range files {
		writeFile(t, workDir, name, content)
	}
}

func TestArchiveIncludesPlayerDataAndRestoresAllWorldDirs(t *testing.T) {
	workDir := t.TempDir()
	seedWorld(t, workDir)
	spec := worldSpec("world")
	dirs, err := WorldDirs(workDir, spec)
	if err != nil {
		t.Fatalf("WorldDirs: %v", err)
	}
	if strings.Join(dirs, ",") != "world,world_nether,world_the_end" {
		t.Fatalf("WorldDirs = %v", dirs)
	}
	var archive bytes.Buffer
	size, sha, err := Archive(t.Context(), workDir, spec, &archive)
	if err != nil {
		t.Fatalf("Archive: %v", err)
	}
	if size != int64(archive.Len()) || sha != digest(archive.Bytes()) {
		t.Fatalf("size/digest = %d/%s, want %d/%s", size, sha, archive.Len(), digest(archive.Bytes()))
	}
	// Deterministic: same content gives byte-identical archive.
	var second bytes.Buffer
	_, secondSHA, err := Archive(t.Context(), workDir, spec, &second)
	if err != nil || secondSHA != sha || !bytes.Equal(second.Bytes(), archive.Bytes()) {
		t.Fatalf("archive not deterministic: %s vs %s err=%v", secondSHA, sha, err)
	}

	names := archiveEntries(t, archive.Bytes())
	for _, want := range []string{
		"world/level.dat", "world/region/r.0.0.mca", "world/entities/r.0.0.mca",
		"world/poi/r.0.0.mca", "world/data/raids.dat",
		"world/playerdata/11111111-2222.dat", "world/stats/11111111-2222.json",
		"world/advancements/11111111-2222.json", "world/datapacks/pack/pack.mcfunction",
		"world_nether/DIM-1/region/r.0.0.mca", "world_nether/playerdata/11111111-2222.dat",
		"world_the_end/DIM1/region/r.0.0.mca", "world_the_end/playerdata/11111111-2222.dat",
	} {
		if !names[want] {
			t.Errorf("archive missing %s", want)
		}
	}
	for _, excluded := range []string{"server.jar", "server.properties", "logs/latest.log", "plugins/example.jar", "plugins/example/config.yml"} {
		if names[excluded] {
			t.Errorf("archive unexpectedly contains %s", excluded)
		}
	}

	restored := t.TempDir()
	if err := Restore(t.Context(), restored, spec, bytes.NewReader(archive.Bytes()), sha, size); err != nil {
		t.Fatalf("Restore: %v", err)
	}
	for _, check := range []struct{ path, content string }{
		{"world/region/r.0.0.mca", "anvil-region"},
		{"world/playerdata/11111111-2222.dat", "inventory-and-position"},
		{"world/stats/11111111-2222.json", "{\"mined\":10}"},
		{"world/advancements/11111111-2222.json", "{\"story/root\":true}"},
		{"world_nether/playerdata/11111111-2222.dat", "nether-player"},
		{"world_the_end/DIM1/region/r.0.0.mca", "end-region"},
	} {
		data, err := os.ReadFile(filepath.Join(restored, filepath.FromSlash(check.path)))
		if err != nil || string(data) != check.content {
			t.Errorf("restored %s = %q, %v; want %q", check.path, data, err, check.content)
		}
	}
	for _, excluded := range []string{"server.jar", "server.properties", "logs", "plugins"} {
		if _, err := os.Stat(filepath.Join(restored, excluded)); !os.IsNotExist(err) {
			t.Errorf("restore recreated %s", excluded)
		}
	}
	if exists, _ := HasWorldData(restored, spec); !exists {
		t.Fatal("restored world not detected")
	}
	if err := Restore(t.Context(), restored, spec, bytes.NewReader(archive.Bytes()), sha, size); !errors.Is(err, ErrWorldExists) {
		t.Fatalf("second restore error = %v, want ErrWorldExists", err)
	}
}

func archiveEntries(t *testing.T, data []byte) map[string]bool {
	t.Helper()
	names := map[string]bool{}
	reader := tar.NewReader(bytes.NewReader(data))
	for {
		header, err := reader.Next()
		if errors.Is(err, io.EOF) {
			return names
		}
		if err != nil {
			t.Fatalf("read archive: %v", err)
		}
		if header.Typeflag == tar.TypeReg {
			names[header.Name] = true
		}
	}
}

func TestArchiveUsesLevelNameFromPropertiesAndCustomName(t *testing.T) {
	workDir := t.TempDir()
	writeFile(t, workDir, "server.properties", "level-name=custom\n")
	writeFile(t, workDir, "custom/level.dat", "custom-world")
	writeFile(t, workDir, "world/level.dat", "wrong")
	// Properties override spec.server.worldName.
	var archive bytes.Buffer
	if _, _, err := Archive(t.Context(), workDir, worldSpec("specworld"), &archive); err != nil {
		t.Fatalf("Archive: %v", err)
	}
	names := archiveEntries(t, archive.Bytes())
	if !names["custom/level.dat"] || names["world/level.dat"] {
		t.Fatalf("archive entries = %v", names)
	}
	if err := Restore(t.Context(), t.TempDir(), worldSpec("custom"), bytes.NewReader(archive.Bytes()), "", 0); err != nil {
		t.Fatalf("Restore using metadata-less test: %v", err)
	}

	empty := t.TempDir()
	if _, _, err := Archive(t.Context(), empty, worldSpec("world"), &bytes.Buffer{}); !errors.Is(err, ErrNoWorldDirs) {
		t.Fatalf("empty Archive error = %v, want ErrNoWorldDirs", err)
	}
}

func buildMaliciousTar(t *testing.T, entries []*tar.Header, payloads map[string]string) []byte {
	t.Helper()
	var buffer bytes.Buffer
	writer := tar.NewWriter(&buffer)
	for _, header := range entries {
		content := payloads[header.Name]
		header.Size = int64(len(content))
		if header.Typeflag == 0 {
			header.Typeflag = tar.TypeReg
		}
		if header.Typeflag == tar.TypeDir {
			header.Size = 0
		}
		if err := writer.WriteHeader(header); err != nil {
			t.Fatalf("write header %s: %v", header.Name, err)
		}
		if header.Typeflag == tar.TypeReg {
			if _, err := writer.Write([]byte(content)); err != nil {
				t.Fatalf("write %s: %v", header.Name, err)
			}
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("close tar: %v", err)
	}
	return buffer.Bytes()
}

func TestRestoreRejectsUnsafeArchives(t *testing.T) {
	good := buildMaliciousTar(t, []*tar.Header{{Name: "world/level.dat"}}, map[string]string{"world/level.dat": "ok"})
	cases := []struct {
		name string
		data []byte
		sha  string
		size int64
		want error
	}{
		{"absolute path", buildMaliciousTar(t, []*tar.Header{{Name: "/etc/passwd"}}, nil), "", 0, ErrUnsafeArchive},
		{"dotdot", buildMaliciousTar(t, []*tar.Header{{Name: "world/../../escape"}}, nil), "", 0, ErrUnsafeArchive},
		{"outside world", buildMaliciousTar(t, []*tar.Header{{Name: "plugins/evil.jar"}}, nil), "", 0, ErrUnsafeArchive},
		{"backslash", buildMaliciousTar(t, []*tar.Header{{Name: "world\\..\\evil"}}, nil), "", 0, ErrUnsafeArchive},
		{"symlink", buildMaliciousTar(t, []*tar.Header{{Name: "world/link", Typeflag: tar.TypeSymlink, Linkname: "/etc/passwd"}}, nil), "", 0, ErrUnsafeArchive},
		{"hardlink", buildMaliciousTar(t, []*tar.Header{{Name: "world/link", Typeflag: tar.TypeLink, Linkname: "world/level.dat"}}, nil), "", 0, ErrUnsafeArchive},
		{"wrong digest", good, digest([]byte("other")), int64(len(good)), ErrArchiveDigest},
		{"wrong size", good, digest(good), int64(len(good) + 1), ErrArchiveSize},
		{"truncated", good[:513], "", 0, ErrMalformedTar},
		{"empty archive", buildMaliciousTar(t, nil, nil), "", 0, ErrMalformedTar},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			workDir := t.TempDir()
			err := Restore(t.Context(), workDir, worldSpec("world"), bytes.NewReader(tc.data), tc.sha, tc.size)
			if err == nil {
				t.Fatalf("Restore accepted archive")
			}
			if !errors.Is(err, tc.want) && !errors.Is(err, ErrMalformedTar) && !errors.Is(err, ErrUnsafeArchive) {
				t.Fatalf("error = %v, want %v", err, tc.want)
			}
			entries, readErr := os.ReadDir(workDir)
			if readErr != nil {
				t.Fatalf("ReadDir: %v", readErr)
			}
			if len(entries) != 0 {
				t.Fatalf("rejected restore left files: %v", entries)
			}
		})
	}
}

func TestArchiveHonoursContext(t *testing.T) {
	workDir := t.TempDir()
	seedWorld(t, workDir)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, _, err := Archive(ctx, workDir, worldSpec("world"), &bytes.Buffer{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("Archive cancelled error = %v", err)
	}
}
