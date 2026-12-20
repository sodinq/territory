package e2e

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/sodinq/territory/api/v1"
)

func TestWorkloadContentStagedBeforeRuntime(t *testing.T) {
	cluster := startCluster(t)
	payload := "plugin-jar-bytes"
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		_, _ = w.Write([]byte(payload))
	}))
	defer server.Close()
	sum := sha256.Sum256([]byte(payload))
	workload := cluster.workload(t)
	workload.Spec.Files = []v1.ContentFile{
		{Path: "server.properties", Text: "motd=content-test\n"},
		{Path: "config/custom.yml", Text: "enabled: true\n"},
	}
	workload.Spec.Plugins = []v1.ContentFile{
		{Path: "LuckPerms.jar", URL: server.URL + "/LuckPerms.jar", SHA256: hex.EncodeToString(sum[:])},
	}
	snapshot, err := cluster.resources.Get(t.Context(), v1.KindWorkload, "survival")
	if err != nil {
		t.Fatalf("get workload: %v", err)
	}
	current := snapshot.Object.(*v1.Workload)
	current.Spec.Files = workload.Spec.Files
	current.Spec.Plugins = workload.Spec.Plugins
	if _, err := cluster.resources.Update(t.Context(), current, snapshot.Revision); err != nil {
		t.Fatalf("update workload content: %v", err)
	}
	waitFor(t, "allocation running with staged content", func() bool {
		allocation := cluster.allocation(t, "survival-0")
		if allocation == nil || allocation.Status.Phase != v1.AllocationPhaseRunning || allocation.Status.WorkDir == "" {
			return false
		}
		got, err := os.ReadFile(filepath.Join(allocation.Status.WorkDir, "server.properties"))
		if err != nil || string(got) != "motd=content-test\n" {
			return false
		}
		got, err = os.ReadFile(filepath.Join(allocation.Status.WorkDir, "config", "custom.yml"))
		if err != nil || string(got) != "enabled: true\n" {
			return false
		}
		got, err = os.ReadFile(filepath.Join(allocation.Status.WorkDir, "plugins", "LuckPerms.jar"))
		return err == nil && string(got) == payload
	})
	if requests != 1 {
		t.Fatalf("plugin requests = %d, want 1", requests)
	}
	allocation := cluster.allocation(t, "survival-0")
	t.Cleanup(func() {
		if process, err := os.FindProcess(int(allocation.Status.PID)); err == nil {
			_ = process.Kill()
		}
		time.Sleep(300 * time.Millisecond)
	})
	if allocation.Status.RestoredSnapshot != "" || !allocation.Status.FreshWorld {
		t.Logf("world status: restored=%q fresh=%v", allocation.Status.RestoredSnapshot, allocation.Status.FreshWorld)
	}
}
