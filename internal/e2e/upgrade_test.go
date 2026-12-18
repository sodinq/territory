package e2e

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/sodinq/territory/api/v1"
	"github.com/sodinq/territory/internal/resource"
	"github.com/sodinq/territory/internal/storage"
	"github.com/sodinq/territory/internal/version"
)

func addNodeWithAgentVersion(t *testing.T, resources *resource.Client, name, agentVersion string) {
	t.Helper()
	node := &v1.Node{TypeMeta: v1.TypeMeta{APIVersion: v1.GroupVersion, Kind: v1.KindNode}}
	node.ObjectMeta.Name = name
	snapshot, err := resources.Create(t.Context(), node)
	if err != nil {
		t.Fatalf("create node %s: %v", name, err)
	}
	object := snapshot.Object.(*v1.Node)
	object.Status.Agent.Version = agentVersion
	if _, err := resources.UpdateStatus(t.Context(), object, 0); err != nil {
		t.Fatalf("set agent version of %s: %v", name, err)
	}
}

func TestUpgradePreflight(t *testing.T) {
	resources, server := resetFixture(t)
	dir := t.TempDir()

	// No agents yet.
	out, err := runCLI(t, server, dir, "upgrade")
	if err != nil {
		t.Fatalf("upgrade: %v\n%s", err, out)
	}
	for _, want := range []string{"control plane: " + version.Version, "storage:       reachable", "agents:        0 node(s)", "no agents registered yet", "no changes made"} {
		if !strings.Contains(out, want) {
			t.Errorf("upgrade output lacks %q:\n%s", want, out)
		}
	}

	// Matching agents.
	addNodeWithAgentVersion(t, resources, "node-01", version.Version)
	addNodeWithAgentVersion(t, resources, "node-02", version.Version)
	out, err = runCLI(t, server, dir, "upgrade")
	if err != nil {
		t.Fatalf("upgrade: %v\n%s", err, out)
	}
	for _, want := range []string{"agents:        2 node(s)", "every agent matches the control plane version", "node-01, node-02"} {
		if !strings.Contains(out, want) {
			t.Errorf("upgrade output lacks %q:\n%s", want, out)
		}
	}

	// A skewed agent is called out by version and node name.
	addNodeWithAgentVersion(t, resources, "node-03", "v0.0.1")
	out, err = runCLI(t, server, dir, "upgrade")
	if err != nil {
		t.Fatalf("upgrade: %v\n%s", err, out)
	}
	for _, want := range []string{"agents:        3 node(s)", "warning: versions differ", "v0.0.1", "node-03"} {
		if !strings.Contains(out, want) {
			t.Errorf("upgrade output lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "every agent matches") {
		t.Errorf("skewed cluster reported as matching:\n%s", out)
	}
}

func TestUpgradeMigratesStoredRecords(t *testing.T) {
	resources, server := resetFixture(t)
	backupStore, ok := resources.Store().(storage.BackupStore)
	if !ok {
		t.Fatalf("fixture store does not implement BackupStore")
	}
	legacyObject := []byte(`{"apiVersion":"` + v1.GroupName + `/v1alpha1","kind":"Workload","metadata":{"name":"legacy","uid":"uid-legacy"},"spec":{"runtime":"minecraft.paper","replicas":1,"server":{"version":"1.21.11","eula":true}}}`)
	legacyStatus := []byte(`{"apiVersion":"` + v1.GroupName + `/v1alpha1","kind":"Workload","metadata":{"name":"legacy","uid":"uid-legacy"},"status":{"phase":"Running","replicas":1,"readyReplicas":1,"allocations":["legacy-0"]}}`)
	if err := backupStore.PutRaw(t.Context(), "/territory/workloads/legacy", legacyObject); err != nil {
		t.Fatalf("seed legacy object: %v", err)
	}
	if err := backupStore.PutRaw(t.Context(), "/territory/workloads/legacy/status", legacyStatus); err != nil {
		t.Fatalf("seed legacy status: %v", err)
	}
	dir := t.TempDir()

	out, err := runCLI(t, server, dir, "upgrade", "--api-version", "v1")
	if err != nil {
		t.Fatalf("upgrade --api-version v1: %v\n%s", err, out)
	}
	for _, want := range []string{
		"migrated stored records to " + v1.GroupVersion,
		"Workload",
		"already current:",
		"skipped:",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("migration output lacks %q:\n%s", want, out)
		}
	}

	raw, err := resources.Store().Get(t.Context(), storage.Ref{Kind: v1.KindWorkload, Name: "legacy", Section: storage.SectionObject})
	if err != nil {
		t.Fatalf("read migrated record: %v", err)
	}
	var stored struct {
		APIVersion string `json:"apiVersion"`
	}
	if err := json.Unmarshal(raw.Data, &stored); err != nil {
		t.Fatalf("decode migrated record: %v", err)
	}
	if stored.APIVersion != v1.GroupVersion {
		t.Fatalf("migrated record apiVersion = %q, want %q", stored.APIVersion, v1.GroupVersion)
	}

	out, err = runCLI(t, server, dir, "get", "workloads")
	if err != nil {
		t.Fatalf("get workloads: %v\n%s", err, out)
	}
	if !strings.Contains(out, "legacy") || !strings.Contains(out, "Running") {
		t.Errorf("migrated workload lost status: \n%s", out)
	}

	out, err = runCLI(t, server, dir, "upgrade", "--api-version", "v1")
	if err != nil {
		t.Fatalf("second upgrade --api-version v1: %v\n%s", err, out)
	}
	if !strings.Contains(out, "nothing to migrate") {
		t.Errorf("second migration was not a no-op:\n%s", out)
	}

	if _, err := runCLI(t, server, dir, "upgrade", "--api-version", "v2"); err == nil || !strings.Contains(err.Error(), "only v1 is supported") {
		t.Fatalf("unsupported api version error = %v", err)
	}
}

func TestApplyAcceptsDeprecatedManifestVersion(t *testing.T) {
	resources, server := resetFixture(t)
	dir := t.TempDir()
	manifest := writeManifest(t, dir, "workload.json", `{
  "apiVersion": "`+v1.GroupName+`/v1alpha1",
  "kind": "Workload",
  "metadata": {"name": "legacy-manifest"},
  "spec": {"runtime": "minecraft.paper", "replicas": 1, "server": {"version": "1.21.11", "eula": true}}
}`)
	out, err := runCLI(t, server, dir, "apply", "-f", manifest)
	if err != nil {
		t.Fatalf("apply legacy manifest: %v\n%s", err, out)
	}
	if !strings.Contains(out, "workloads/legacy-manifest created") {
		t.Errorf("apply output: %s", out)
	}
	snapshot, err := resources.Get(t.Context(), v1.KindWorkload, "legacy-manifest")
	if err != nil {
		t.Fatalf("read applied workload: %v", err)
	}
	if snapshot.Object.GetTypeMeta().APIVersion != v1.GroupVersion {
		t.Fatalf("stored apiVersion = %q, want %q", snapshot.Object.GetTypeMeta().APIVersion, v1.GroupVersion)
	}
}
