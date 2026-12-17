package proxygroup

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/sodinq/territory/api/v1alpha1"
	"github.com/sodinq/territory/internal/controllerhost"
)

func groupObject(t *testing.T, name, spec string) controllerhost.Object {
	t.Helper()
	raw, err := json.Marshal(map[string]any{
		"apiVersion": "networking.io/v1",
		"kind":       "ProxyGroup",
		"metadata":   map[string]any{"name": name, "generation": 1},
		"spec":       json.RawMessage(spec),
	})
	if err != nil {
		t.Fatalf("marshal ProxyGroup: %v", err)
	}
	return controllerhost.Object{Kind: "ProxyGroup", Name: name, Generation: 1, Raw: raw}
}

func TestReconcileAppliesAWorkload(t *testing.T) {
	result, err := Reconcile(t.Context(), groupObject(t, "tennismatch", `{"members":["alice","bob"]}`))
	if err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	if len(result.Writes) != 1 || result.Writes[0].Operation != controllerhost.OperationApply {
		t.Fatalf("writes = %+v", result.Writes)
	}
	var workload map[string]any
	if err := json.Unmarshal(result.Writes[0].Object, &workload); err != nil {
		t.Fatalf("decode workload: %v", err)
	}
	if workload["kind"] != v1alpha1.KindWorkload || workload["apiVersion"] != v1alpha1.GroupVersion {
		t.Errorf("workload type = %v/%v", workload["apiVersion"], workload["kind"])
	}
	metadata := workload["metadata"].(map[string]any)
	if metadata["name"] != "proxy-tennismatch" {
		t.Errorf("workload name = %v", metadata["name"])
	}
	owners := metadata["ownerReferences"].([]any)
	owner := owners[0].(map[string]any)
	if owner["kind"] != "ProxyGroup" || owner["name"] != "tennismatch" || owner["controller"] != true {
		t.Errorf("owner reference = %v", owner)
	}
	spec := workload["spec"].(map[string]any)
	if spec["runtime"] != "minecraft.paper" || spec["replicas"] != float64(1) {
		t.Errorf("workload spec = %v", spec)
	}
	server := spec["server"].(map[string]any)
	if server["motd"] != "2 members" || server["eula"] != true || server["version"] != ServerVersion {
		t.Errorf("server spec = %v", server)
	}
	if network := spec["network"].(map[string]any); network["proxyGroup"] != "tennismatch" {
		t.Errorf("network spec = %v", network)
	}
}

func TestReconcileReportsEmptyGroups(t *testing.T) {
	result, err := Reconcile(t.Context(), groupObject(t, "empty", `{"members":[]}`))
	if err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	if len(result.Writes) != 0 {
		t.Errorf("writes = %+v, want none", result.Writes)
	}
	if !strings.Contains(result.Message, "has no members") || !strings.Contains(result.Message, "empty") {
		t.Errorf("message = %q", result.Message)
	}
}

func TestReconcileDeletesTheWorkload(t *testing.T) {
	result, err := Reconcile(t.Context(), controllerhost.Object{Kind: "ProxyGroup", Name: "tennismatch", Deleted: true})
	if err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	if len(result.Writes) != 1 || result.Writes[0].Operation != controllerhost.OperationDelete {
		t.Fatalf("writes = %+v", result.Writes)
	}
	var reference map[string]any
	if err := json.Unmarshal(result.Writes[0].Object, &reference); err != nil {
		t.Fatalf("decode reference: %v", err)
	}
	if reference["kind"] != v1alpha1.KindWorkload || reference["metadata"].(map[string]any)["name"] != "proxy-tennismatch" {
		t.Errorf("delete reference = %v", reference)
	}
}

func TestReconcileIgnoresOtherKinds(t *testing.T) {
	result, err := Reconcile(t.Context(), controllerhost.Object{Kind: "Workload", Name: "survival"})
	if err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	if len(result.Writes) != 0 || !strings.Contains(result.Message, "ignored Workload") {
		t.Errorf("result = %+v", result)
	}
	if _, err := Reconcile(t.Context(), controllerhost.Object{Kind: "ProxyGroup", Name: "bad", Raw: json.RawMessage(`{`)}); err == nil {
		t.Error("Reconcile accepted a malformed object")
	}
}
