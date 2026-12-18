package e2e

import (
	"strings"
	"testing"

	"github.com/sodinq/territory/api/v1alpha1"
	"github.com/sodinq/territory/internal/resource"
	"github.com/sodinq/territory/internal/version"
)

func addNodeWithAgentVersion(t *testing.T, resources *resource.Client, name, agentVersion string) {
	t.Helper()
	node := &v1alpha1.Node{TypeMeta: v1alpha1.TypeMeta{APIVersion: v1alpha1.GroupVersion, Kind: v1alpha1.KindNode}}
	node.ObjectMeta.Name = name
	snapshot, err := resources.Create(t.Context(), node)
	if err != nil {
		t.Fatalf("create node %s: %v", name, err)
	}
	object := snapshot.Object.(*v1alpha1.Node)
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
