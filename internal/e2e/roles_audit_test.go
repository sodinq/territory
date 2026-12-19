package e2e

import (
	"strings"
	"testing"
	"time"

	"github.com/sodinq/territory/api/v1"
	"github.com/sodinq/territory/internal/resource"
)

func TestRolesAuditAndTokenRoleThroughTrctl(t *testing.T) {
	resources, server := resetFixture(t)
	dir := t.TempDir()

	roleFile := writeManifest(t, dir, "role.hcl", `role "release-manager" {
  rule {
    verbs = ["get", "list", "watch", "create", "update"]
    kinds = ["Workload", "Allocation"]
  }
  rule {
    verbs = ["get", "list", "watch"]
    kinds = ["Node"]
  }
}
`)
	out, err := runCLI(t, server, dir, "apply", "-f", roleFile)
	if err != nil {
		t.Fatalf("apply role: %v\n%s", err, out)
	}
	if !strings.Contains(out, "roles/release-manager created") {
		t.Errorf("apply role output: %s", out)
	}
	out, err = runCLI(t, server, dir, "get", "roles")
	if err != nil || !strings.Contains(out, "release-manager") {
		t.Fatalf("get roles: err=%v out=%s", err, out)
	}

	out, err = runCLI(t, server, dir, "token", "create", "--role", "release-manager", "--ttl", "1h")
	if err != nil {
		t.Fatalf("token create --role: %v\n%s", err, out)
	}
	if !strings.Contains(out, "binds role release-manager") {
		t.Errorf("token create output lacks role note: %s", out)
	}
	tokens, err := resources.List(t.Context(), v1.KindBootstrapToken, resource.ListOptions{})
	if err != nil || len(tokens) != 1 || tokens[0].Object.(*v1.BootstrapToken).Spec.Role != "release-manager" {
		t.Fatalf("stored token role: %v err=%v", tokens, err)
	}
	if _, err := runCLI(t, server, dir, "token", "create", "--role", "ghost"); err == nil || !strings.Contains(err.Error(), "does not exist") {
		t.Fatalf("token create for missing role error = %v", err)
	}

	workloadFile := writeManifest(t, dir, "workload.json", `{
  "apiVersion": "`+v1.GroupVersion+`",
  "kind": "Workload",
  "metadata": {"name": "survival"},
  "spec": {"runtime": "minecraft.paper", "replicas": 1, "server": {"version": "1.21.11", "eula": true}}
}`)
	if out, err := runCLI(t, server, dir, "apply", "-f", workloadFile); err != nil {
		t.Fatalf("apply workload: %v\n%s", err, out)
	}

	// Audit records are written asynchronously; wait for at least the role,
	// token and workload mutations before querying.
	deadline := time.Now().Add(3 * time.Second)
	for {
		snapshots, err := resources.List(t.Context(), v1.KindAuditRecord, resource.ListOptions{})
		if err != nil {
			t.Fatalf("list audit records: %v", err)
		}
		if len(snapshots) >= 3 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for audit records; have %d", len(snapshots))
		}
		time.Sleep(10 * time.Millisecond)
	}

	out, err = runCLI(t, server, dir, "get", "audit", "--kind", "Workload", "--since", "1h")
	if err != nil {
		t.Fatalf("get audit: %v\n%s", err, out)
	}
	for _, want := range []string{"survival", "create", "Workload", "system:anonymous", "201"} {
		if !strings.Contains(out, want) {
			t.Errorf("get audit output lacks %q:\n%s", want, out)
		}
	}
	out, err = runCLI(t, server, dir, "get", "audit", "--user", "system:anonymous", "--kind", "Role")
	if err != nil || !strings.Contains(out, "release-manager") {
		t.Fatalf("get audit --user --kind: err=%v out=%s", err, out)
	}
	if _, err := runCLI(t, server, dir, "get", "workloads", "--user", "someone"); err == nil || !strings.Contains(err.Error(), "only apply") {
		t.Fatalf("audit flags on non-audit kind error = %v", err)
	}
}
