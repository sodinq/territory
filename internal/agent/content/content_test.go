package content

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sodinq/territory/api/v1"
)

func digest(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(data)
}

func TestStageInlineAndRemoteWithCache(t *testing.T) {
	payload := "plugin-bytes-1"
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		_, _ = w.Write([]byte(payload))
	}))
	defer server.Close()
	artifactDir := t.TempDir()
	workDir := t.TempDir()
	stager := New()
	files := []v1.ContentFile{
		{Path: "server.properties", Text: "motd=Hello\n"},
		{Path: "config/custom.yml", Text: "enabled: true\n"},
	}
	plugins := []v1.ContentFile{
		{Path: "LuckPerms.jar", URL: server.URL + "/LuckPerms.jar", SHA256: digest(payload)},
	}
	if err := stager.Stage(t.Context(), artifactDir, workDir, files, plugins); err != nil {
		t.Fatalf("Stage: %v", err)
	}
	if got := readFile(t, filepath.Join(workDir, "server.properties")); got != "motd=Hello\n" {
		t.Errorf("server.properties = %q", got)
	}
	if got := readFile(t, filepath.Join(workDir, "config", "custom.yml")); got != "enabled: true\n" {
		t.Errorf("custom.yml = %q", got)
	}
	if got := readFile(t, filepath.Join(workDir, "plugins", "LuckPerms.jar")); got != payload {
		t.Errorf("plugin = %q", got)
	}
	if got := readFile(t, filepath.Join(artifactDir, "content", digest(payload))); got != payload {
		t.Errorf("cache entry = %q", got)
	}
	if requests.Load() != 1 {
		t.Fatalf("requests = %d, want 1", requests.Load())
	}
	files[0].Text = "motd=Updated\n"
	if err := stager.Stage(t.Context(), artifactDir, workDir, files, plugins); err != nil {
		t.Fatalf("second Stage: %v", err)
	}
	if got := readFile(t, filepath.Join(workDir, "server.properties")); got != "motd=Updated\n" {
		t.Errorf("updated server.properties = %q", got)
	}
	if requests.Load() != 1 {
		t.Errorf("cache miss on second stage: requests = %d", requests.Load())
	}
	assertNoTemps(t, workDir)
}

func TestStageRemoteFailureKeepsExistingContent(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("tampered"))
	}))
	defer server.Close()
	workDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(workDir, "plugins"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workDir, "server.properties"), []byte("old-properties"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workDir, "plugins", "LuckPerms.jar"), []byte("old-plugin"), 0o644); err != nil {
		t.Fatal(err)
	}
	stager := New()
	files := []v1.ContentFile{{Path: "server.properties", Text: "new-properties"}}
	plugins := []v1.ContentFile{{Path: "LuckPerms.jar", URL: server.URL + "/plugin.jar", SHA256: digest("expected")}}
	err := stager.Stage(t.Context(), t.TempDir(), workDir, files, plugins)
	if err == nil || !strings.Contains(err.Error(), "sha256 mismatch") {
		t.Fatalf("Stage error = %v, want checksum mismatch", err)
	}
	if got := readFile(t, filepath.Join(workDir, "server.properties")); got != "old-properties" {
		t.Errorf("server.properties changed before failure: %q", got)
	}
	if got := readFile(t, filepath.Join(workDir, "plugins", "LuckPerms.jar")); got != "old-plugin" {
		t.Errorf("plugin changed before failure: %q", got)
	}
	assertNoTemps(t, workDir)
}

func TestStageInlineChecksumMismatchKeepsDestination(t *testing.T) {
	workDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(workDir, "config.yml"), []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	err := New().Stage(t.Context(), t.TempDir(), workDir, []v1.ContentFile{{Path: "config.yml", Text: "new", SHA256: digest("other")}}, nil)
	if err == nil || !strings.Contains(err.Error(), "sha256 mismatch") {
		t.Fatalf("Stage error = %v, want checksum mismatch", err)
	}
	if got := readFile(t, filepath.Join(workDir, "config.yml")); got != "old" {
		t.Errorf("destination changed: %q", got)
	}
	assertNoTemps(t, workDir)
}

func TestStageRejectsEscapesAndSymlinks(t *testing.T) {
	outside := t.TempDir()
	if err := New().Stage(t.Context(), t.TempDir(), t.TempDir(), []v1.ContentFile{{Path: "../escape.txt", Text: "x"}}, nil); err == nil || !strings.Contains(err.Error(), "path") {
		t.Fatalf("traversal error = %v", err)
	}
	if _, err := os.Stat(filepath.Join(outside, "escape.txt")); !os.IsNotExist(err) {
		t.Fatal("traversal wrote outside work directory")
	}
	if err := os.Symlink(outside, filepath.Join(outside, "link-source")); err != nil {
		t.Skipf("symlinks unavailable on this host: %v", err)
	}
	workDir := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(workDir, "config")); err != nil {
		t.Skipf("symlink creation failed: %v", err)
	}
	err := New().Stage(t.Context(), t.TempDir(), workDir, []v1.ContentFile{{Path: "config/evil.yml", Text: "x"}}, nil)
	if err == nil || !strings.Contains(err.Error(), "symlinked directory") {
		t.Fatalf("symlinked directory error = %v", err)
	}
	if _, err := os.Stat(filepath.Join(outside, "evil.yml")); !os.IsNotExist(err) {
		t.Fatal("content written through symlinked directory")
	}

	workDir = t.TempDir()
	if err := os.MkdirAll(filepath.Join(workDir, "plugins"), 0o755); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(outside, "secret.jar")
	if err := os.WriteFile(target, []byte("secret"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(workDir, "plugins", "LuckPerms.jar")); err != nil {
		t.Skipf("symlink creation failed: %v", err)
	}
	err = New().Stage(t.Context(), t.TempDir(), workDir, nil, []v1.ContentFile{{Path: "LuckPerms.jar", Text: "replacement"}})
	if err == nil || !strings.Contains(err.Error(), "symlinked destination") {
		t.Fatalf("symlinked destination error = %v", err)
	}
	if got := readFile(t, target); got != "secret" {
		t.Fatalf("outside symlink target modified: %q", got)
	}
}

func TestStageRejectsOversizedRemoteContent(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", strconv.FormatInt(v1.MaxRemoteContentBytes+1, 10))
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()
	err := New().Stage(t.Context(), t.TempDir(), t.TempDir(), nil, []v1.ContentFile{{
		Path: "huge.jar", URL: server.URL + "/huge.jar", SHA256: digest("x"),
	}})
	if err == nil || !strings.Contains(err.Error(), "larger than") {
		t.Fatalf("oversized download error = %v", err)
	}
}

func assertNoTemps(t *testing.T, root string) {
	t.Helper()
	_ = filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			t.Fatalf("walk: %v", err)
		}
		if strings.HasPrefix(entry.Name(), ".territory-content-") || strings.HasPrefix(entry.Name(), ".download-") {
			t.Errorf("leftover temp file %s", path)
		}
		return nil
	})
}
