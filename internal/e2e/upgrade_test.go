package e2e

import (
	"strings"
	"testing"

	"github.com/sodinq/territory/api/v1"
	"github.com/sodinq/territory/internal/resource"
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

func TestUpgradeAPIVersionExplainsMigrationPath(t *testing.T) {
	_, server := resetFixture(t)
	dir := t.TempDir()
	_, err := runCLI(t, server, dir, "upgrade", "--api-version", "v1")
	if err == nil {
		t.Fatal("upgrade --api-version v1 succeeded on 1.1")
	}
	for _, want := range []string{"removed in 1.1", "1.0 control plane", "docs/migrations/0.3-to-1.0.md"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q lacks %q", err, want)
		}
	}
	if _, err := runCLI(t, server, dir, "upgrade", "--api-version", "v2"); err == nil || !strings.Contains(err.Error(), "only v1 is supported") {
		t.Fatalf("unsupported api version error = %v", err)
	}
}

func TestApplyRejectsDeprecatedManifestVersion(t *testing.T) {
	resources, server := resetFixture(t)
	dir := t.TempDir()
	manifest := writeManifest(t, dir, "workload.json", `{
  "apiVersion": "`+v1.GroupName+`/v1alpha1",
  "kind": "Workload",
  "metadata": {"name": "legacy-manifest"},
  "spec": {"runtime": "minecraft.paper", "replicas": 1, "server": {"version": "1.21.11", "eula": true}}
}`)
	out, err := runCLI(t, server, dir, "apply", "-f", manifest)
	if err == nil {
		t.Fatalf("v1alpha1 manifest was accepted:\n%s", out)
	}
	if !strings.Contains(err.Error(), "not served") || !strings.Contains(err.Error(), v1.GroupVersion) {
		t.Fatalf("error = %v, want it to name the served version", err)
	}
	if _, err := resources.Get(t.Context(), v1.KindWorkload, "legacy-manifest"); err == nil {
		t.Fatal("rejected manifest still created the workload")
	}
}
