package e2e

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const workloadManifestJSON = `{
  "apiVersion": "io.github.sodinq.territory/v1alpha1",
  "kind": "Workload",
  "metadata": {"name": "%s"},
  "spec": {
    "runtime": "minecraft.paper",
    "replicas": 1,
    "server": {"version": "1.21.11", "eula": true}
  }
}`

func TestBackupAndRestoreThroughTrctl(t *testing.T) {
	server := dynamicServer(t)
	dir := t.TempDir()
	survival := writeManifest(t, dir, "survival.json", strings.Replace(workloadManifestJSON, "%s", "survival", 1))
	keep := writeManifest(t, dir, "keep.json", strings.Replace(workloadManifestJSON, "%s", "keep", 1))

	if out, err := runCLI(t, server, dir, "apply", "-f", survival); err != nil {
		t.Fatalf("apply survival: %v\n%s", err, out)
	}
	backupFile := filepath.Join(dir, "backup.json")
	out, err := runCLI(t, server, dir, "backup", "--file", backupFile)
	if err != nil {
		t.Fatalf("backup: %v\n%s", err, out)
	}
	if !strings.Contains(out, "records to "+backupFile) {
		t.Errorf("backup output = %q", out)
	}
	data, err := os.ReadFile(backupFile)
	if err != nil {
		t.Fatalf("read backup: %v", err)
	}
	if !json.Valid(data) || !strings.Contains(string(data), `"/territory/workloads/survival"`) {
		t.Errorf("backup file is not the expected document:\n%s", data)
	}

	// Change the cluster after the backup.
	if out, err := runCLI(t, server, dir, "delete", "workload", "survival"); err != nil {
		t.Fatalf("delete survival: %v\n%s", err, out)
	}
	if out, err := runCLI(t, server, dir, "apply", "-f", keep); err != nil {
		t.Fatalf("apply keep: %v\n%s", err, out)
	}

	// A non-empty cluster refuses a restore without --force.
	_, err = runCLI(t, server, dir, "restore", "--file", backupFile)
	if err == nil || !strings.Contains(err.Error(), "not empty") {
		t.Errorf("restore without --force error = %v, want a non-empty refusal", err)
	}

	out, err = runCLI(t, server, dir, "restore", "--file", backupFile, "--force")
	if err != nil {
		t.Fatalf("restore --force: %v\n%s", err, out)
	}
	if !strings.Contains(out, "restored") {
		t.Errorf("restore output = %q", out)
	}
	out, err = runCLI(t, server, dir, "get", "workloads")
	if err != nil {
		t.Fatalf("get workloads: %v\n%s", err, out)
	}
	if !strings.Contains(out, "survival") || strings.Contains(out, "keep") {
		t.Errorf("workloads after restore = %q, want only survival", out)
	}

	if _, err := runCLI(t, server, dir, "backup"); err == nil || !strings.Contains(err.Error(), "--file is required") {
		t.Errorf("backup without --file error = %v", err)
	}
	badFile := writeManifest(t, dir, "bad.json", "{}")
	if _, err := runCLI(t, server, dir, "restore", "--file", badFile); err == nil || !strings.Contains(err.Error(), "format version") {
		t.Errorf("restore of an empty document error = %v", err)
	}
}
