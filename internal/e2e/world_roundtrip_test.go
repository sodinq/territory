package e2e

import (
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sodinq/territory/internal/api"
	"github.com/sodinq/territory/internal/resource"
	"github.com/sodinq/territory/internal/storage"
	"github.com/sodinq/territory/internal/worlds"
)

func TestWorldImportExportCLI(t *testing.T) {
	store := storage.NewMemStore()
	t.Cleanup(func() { _ = store.Close() })
	resources := resource.NewClient(store)
	worldStore, err := worlds.New(t.TempDir())
	if err != nil {
		t.Fatalf("worlds.New: %v", err)
	}
	server, err := api.New(api.Options{Addr: "127.0.0.1:0", Resources: resources, Insecure: true, Worlds: worldStore})
	if err != nil {
		t.Fatalf("api.New: %v", err)
	}
	httpServer := httptest.NewServer(server.Handler())
	t.Cleanup(httpServer.Close)
	dir := t.TempDir()
	archive := filepath.Join(dir, "export.tar")
	payload := []byte("world-tar-bytes")
	if err := os.WriteFile(archive, payload, 0o600); err != nil {
		t.Fatalf("write archive: %v", err)
	}
	out, err := runCLI(t, httpServer.URL, dir, "world", "import", "--file", archive, "--workload", "survival", "--ordinal", "0")
	if err != nil {
		t.Fatalf("world import: %v\n%s", err, out)
	}
	start := strings.Index(out, `snapshot "`)
	if start < 0 {
		t.Fatalf("import output lacks snapshot name: %s", out)
	}
	rest := out[start+len(`snapshot "`):]
	end := strings.Index(rest, `"`)
	if end < 0 {
		t.Fatalf("import output has unterminated snapshot name: %s", out)
	}
	name := rest[:end]
	if !strings.Contains(out, "imported 15 bytes") || !strings.Contains(out, "deduplicated=false") {
		t.Errorf("import output = %s", out)
	}
	list, err := runCLI(t, httpServer.URL, dir, "world", "list")
	if err != nil || !strings.Contains(list, name) || !strings.Contains(list, "survival") {
		t.Fatalf("world list after import: err=%v out=%s", err, list)
	}
	exported := filepath.Join(dir, "restored.tar")
	out, err = runCLI(t, httpServer.URL, dir, "world", "export", name, "--file", exported)
	if err != nil || !strings.Contains(out, "wrote snapshot") {
		t.Fatalf("world export: err=%v out=%s", err, out)
	}
	got, err := os.ReadFile(exported)
	if err != nil || string(got) != string(payload) {
		t.Fatalf("exported archive = %q, %v; want %q", got, err, payload)
	}
}
