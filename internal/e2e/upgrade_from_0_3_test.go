package e2e

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sodinq/territory/api/v1"
	"github.com/sodinq/territory/internal/resource"
	"github.com/sodinq/territory/internal/storage"
)

func TestUpgradeFrom03StoragePassesEndToEnd(t *testing.T) {
	resources, server := resetFixture(t)
	backupStore, ok := resources.Store().(storage.BackupStore)
	if !ok {
		t.Fatalf("fixture store does not implement BackupStore")
	}
	legacyGV := v1.GroupName + "/v1alpha1"
	seed := map[string]string{
		"/territory/nodes/node-01":                     `{"apiVersion":"` + legacyGV + `","kind":"Node","metadata":{"name":"node-01","uid":"uid-node-01","creationTimestamp":"2026-12-17T10:00:00Z"},"spec":{"region":"local","zone":"a","capacity":{"cpuMillicores":4000,"memoryBytes":8589934592}}}`,
		"/territory/nodes/node-01/status":              `{"apiVersion":"` + legacyGV + `","kind":"Node","metadata":{"name":"node-01","uid":"uid-node-01"},"status":{"phase":"Ready","runningAllocations":1,"agent":{"version":"v0.3.2","os":"linux","arch":"amd64","runtimes":["minecraft.paper"]},"conditions":[{"type":"Ready","status":"True","reason":"AgentConnected"}]}}`,
		"/territory/workloads/survival":                `{"apiVersion":"` + legacyGV + `","kind":"Workload","metadata":{"name":"survival","uid":"uid-survival"},"spec":{"runtime":"minecraft.paper","replicas":1,"java":{"version":"21","memory":"2Gi"},"server":{"version":"1.21.11","port":25565,"eula":true},"restart":{"policy":"Always"}}}`,
		"/territory/workloads/survival/status":         `{"apiVersion":"` + legacyGV + `","kind":"Workload","metadata":{"name":"survival","uid":"uid-survival"},"status":{"phase":"Running","observedGeneration":1,"replicas":1,"readyReplicas":1,"allocations":["survival-0"]}}`,
		"/territory/allocations/survival-0":            `{"apiVersion":"` + legacyGV + `","kind":"Allocation","metadata":{"name":"survival-0","uid":"uid-survival-0"},"spec":{"workloadName":"survival","nodeName":"node-01","ordinal":0,"runtime":"minecraft.paper"}}`,
		"/territory/allocations/survival-0/status":     `{"apiVersion":"` + legacyGV + `","kind":"Allocation","metadata":{"name":"survival-0","uid":"uid-survival-0"},"status":{"phase":"Running","observedGeneration":1,"pid":4242}}`,
		"/territory/extensions/minecraft.paper":        `{"apiVersion":"` + legacyGV + `","kind":"Extension","metadata":{"name":"minecraft.paper","uid":"uid-ext"},"spec":{"version":"0.1.0","platform":"Agent","capabilities":["filesystem.workload-dirs"]}}`,
		"/territory/extensions/minecraft.paper/status": `{"apiVersion":"` + legacyGV + `","kind":"Extension","metadata":{"name":"minecraft.paper","uid":"uid-ext"},"status":{"phase":"Running","observedGeneration":1,"installedNodes":["node-01"]}}`,
	}
	for key, data := range seed {
		if err := backupStore.PutRaw(t.Context(), key, []byte(data)); err != nil {
			t.Fatalf("seed %s: %v", key, err)
		}
	}
	dir := t.TempDir()

	// Pre-migration the v1alpha1 view serves the legacy records and v1 is
	// already readable through the same storage.
	for _, path := range []string{
		"/apis/" + v1.GroupName + "/v1alpha1/workloads/survival",
		"/apis/" + v1.GroupName + "/v1/workloads/survival",
	} {
		response, err := http.Get(server + path)
		if err != nil {
			t.Fatalf("GET %s: %v", path, err)
		}
		body, _ := io.ReadAll(response.Body)
		response.Body.Close()
		if response.StatusCode != http.StatusOK {
			t.Fatalf("GET %s = %d: %s", path, response.StatusCode, body)
		}
	}

	out, err := runCLI(t, server, dir, "upgrade", "--api-version", "v1")
	if err != nil {
		t.Fatalf("upgrade --api-version v1: %v\n%s", err, out)
	}
	for _, want := range []string{
		"migrated stored records to " + v1.GroupVersion,
		"Workload",
		"Node",
		"Allocation",
		"Extension",
		"already current:",
		"skipped:",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("migration output lacks %q:\n%s", want, out)
		}
	}

	// Every seeded kind and status survived the rewrite on v1 storage.
	for _, tc := range []struct {
		kind  string
		name  string
		check func(t *testing.T, obj v1.Object)
	}{
		{v1.KindNode, "node-01", func(t *testing.T, obj v1.Object) {
			node := obj.(*v1.Node)
			if node.Status.Phase != v1.NodePhaseReady || node.Status.Agent.Version != "v0.3.2" {
				t.Errorf("node status = %+v", node.Status)
			}
		}},
		{v1.KindWorkload, "survival", func(t *testing.T, obj v1.Object) {
			workload := obj.(*v1.Workload)
			if workload.Status.Phase != v1.WorkloadPhaseRunning || len(workload.Status.Allocations) != 1 || workload.Spec.Server.Port != 25565 {
				t.Errorf("workload = %+v", workload)
			}
		}},
		{v1.KindAllocation, "survival-0", func(t *testing.T, obj v1.Object) {
			allocation := obj.(*v1.Allocation)
			if allocation.Status.Phase != v1.AllocationPhaseRunning || allocation.Status.PID != 4242 {
				t.Errorf("allocation status = %+v", allocation.Status)
			}
		}},
		{v1.KindExtension, "minecraft.paper", func(t *testing.T, obj v1.Object) {
			extension := obj.(*v1.Extension)
			if extension.Status.Phase != v1.ExtensionPhaseRunning || len(extension.Status.InstalledNodes) != 1 {
				t.Errorf("extension status = %+v", extension.Status)
			}
		}},
	} {
		snapshot, err := resources.Get(t.Context(), tc.kind, tc.name)
		if err != nil {
			t.Fatalf("get %s %s: %v", tc.kind, tc.name, err)
		}
		if snapshot.Object.GetTypeMeta().APIVersion != v1.GroupVersion {
			t.Errorf("%s stored apiVersion = %q", tc.kind, snapshot.Object.GetTypeMeta().APIVersion)
		}
		tc.check(t, snapshot.Object)
	}

	// Both HTTP versions remain readable after migration.
	for _, version := range []string{v1.Version, "v1alpha1"} {
		response, err := http.Get(server + "/apis/" + v1.GroupName + "/" + version + "/workloads/survival")
		if err != nil {
			t.Fatalf("GET %s workload: %v", version, err)
		}
		body, _ := io.ReadAll(response.Body)
		response.Body.Close()
		if response.StatusCode != http.StatusOK {
			t.Fatalf("GET %s workload = %d: %s", version, response.StatusCode, body)
		}
		var object struct {
			APIVersion string `json:"apiVersion"`
			Status     struct {
				Phase string `json:"phase"`
			} `json:"status"`
		}
		if err := json.Unmarshal(body, &object); err != nil {
			t.Fatalf("decode %s workload: %v", version, err)
		}
		if object.APIVersion != v1.GroupName+"/"+version || object.Status.Phase != string(v1.WorkloadPhaseRunning) {
			t.Errorf("%s read = %+v", version, object)
		}
	}

	// A second migration is a no-op.
	out, err = runCLI(t, server, dir, "upgrade", "--api-version", "v1")
	if err != nil {
		t.Fatalf("second upgrade --api-version v1: %v\n%s", err, out)
	}
	if !strings.Contains(out, "nothing to migrate") {
		t.Errorf("second migration was not a no-op:\n%s", out)
	}

	// Normal operations continue on the migrated cluster: CLI reads, apply,
	// delete, roles and audit.
	for _, kind := range []string{"nodes", "workloads", "allocations", "extensions"} {
		out, err := runCLI(t, server, dir, "get", kind)
		if err != nil {
			t.Fatalf("get %s: %v\n%s", kind, err, out)
		}
		if strings.Contains(out, "No ") {
			t.Errorf("get %s after migration is empty:\n%s", kind, out)
		}
	}
	fresh := writeManifest(t, dir, "fresh.json", `{
  "apiVersion": "`+v1.GroupVersion+`",
  "kind": "Workload",
  "metadata": {"name": "fresh"},
  "spec": {"runtime": "minecraft.paper", "replicas": 1, "server": {"version": "1.21.11", "eula": true}}
}`)
	if out, err := runCLI(t, server, dir, "apply", "-f", fresh); err != nil {
		t.Fatalf("apply fresh after migration: %v\n%s", err, out)
	}
	out, err = runCLI(t, server, dir, "get", "workloads")
	if err != nil || !strings.Contains(out, "fresh") || !strings.Contains(out, "survival") {
		t.Fatalf("get workloads after migration: err=%v\n%s", err, out)
	}
	if out, err := runCLI(t, server, dir, "delete", "workload", "fresh"); err != nil {
		t.Fatalf("delete fresh after migration: %v\n%s", err, out)
	} else if !strings.Contains(out, `workload "fresh" deleted`) {
		t.Errorf("delete output = %s", out)
	}
	roleFile := writeManifest(t, dir, "role.hcl", `role "release-manager" {
  rule {
    verbs = ["get", "list", "watch", "create", "update"]
    kinds = ["Workload", "Allocation"]
  }
}
`)
	if out, err := runCLI(t, server, dir, "apply", "-f", roleFile); err != nil {
		t.Fatalf("apply role after migration: %v\n%s", err, out)
	}
	out, err = runCLI(t, server, dir, "get", "roles")
	if err != nil || !strings.Contains(out, "release-manager") {
		t.Fatalf("get roles after migration: err=%v\n%s", err, out)
	}

	// Audit records were written for the post-migration mutations.
	deadline := time.Now().Add(3 * time.Second)
	for {
		snapshots, listErr := resources.List(t.Context(), v1.KindAuditRecord, resource.ListOptions{})
		if listErr != nil {
			t.Fatalf("list audit records: %v", listErr)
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
	if err != nil || !strings.Contains(out, "fresh") || !strings.Contains(out, "Success") {
		t.Fatalf("get audit after migration: err=%v\n%s", err, out)
	}
}
