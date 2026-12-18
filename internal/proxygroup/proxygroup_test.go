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
		"apiVersion": "networking.io.github.sodinq.territory/v1",
		"kind":       "ProxyGroup",
		"metadata":   map[string]any{"name": name, "generation": 1},
		"spec":       json.RawMessage(spec),
	})
	if err != nil {
		t.Fatalf("marshal ProxyGroup: %v", err)
	}
	return controllerhost.Object{Kind: "ProxyGroup", Name: name, Generation: 1, Raw: raw}
}

func decodeWrite(t *testing.T, write controllerhost.Write) map[string]any {
	t.Helper()
	var object map[string]any
	if err := json.Unmarshal(write.Object, &object); err != nil {
		t.Fatalf("decode write: %v", err)
	}
	return object
}

func writeNames(t *testing.T, writes []controllerhost.Write) []string {
	t.Helper()
	names := make([]string, 0, len(writes))
	for _, write := range writes {
		object := decodeWrite(t, write)
		names = append(names, object["metadata"].(map[string]any)["name"].(string))
	}
	return names
}

func TestReconcileAppliesMembersAndProxy(t *testing.T) {
	result, err := Reconcile(t.Context(), groupObject(t, "tennismatch", `{"members":["alice","bob"]}`))
	if err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	if !strings.Contains(result.Message, "2 member server(s)") {
		t.Errorf("message = %q", result.Message)
	}
	if len(result.Writes) != 3 {
		t.Fatalf("writes = %d, want 3 (two members + proxy)", len(result.Writes))
	}
	for _, write := range result.Writes {
		if write.Operation != controllerhost.OperationApply {
			t.Errorf("operation = %q, want APPLY", write.Operation)
		}
	}
	if names := writeNames(t, result.Writes); strings.Join(names, ",") != "tennismatch-alice,tennismatch-bob,proxy-tennismatch" {
		t.Errorf("write names = %v", names)
	}

	alice := decodeWrite(t, result.Writes[0])
	if alice["kind"] != v1alpha1.KindWorkload || alice["apiVersion"] != v1alpha1.GroupVersion {
		t.Errorf("alice type = %v/%v", alice["apiVersion"], alice["kind"])
	}
	owners := alice["metadata"].(map[string]any)["ownerReferences"].([]any)
	owner := owners[0].(map[string]any)
	if owner["kind"] != "ProxyGroup" || owner["name"] != "tennismatch" || owner["controller"] != true {
		t.Errorf("owner reference = %v", owner)
	}
	aliceSpec := alice["spec"].(map[string]any)
	if aliceSpec["runtime"] != "minecraft.paper" || aliceSpec["replicas"] != float64(1) {
		t.Errorf("alice spec = %v", aliceSpec)
	}
	aliceServer := aliceSpec["server"].(map[string]any)
	if aliceServer["version"] != ServerVersion || aliceServer["port"] != float64(25566) || aliceServer["motd"] != "alice" || aliceServer["eula"] != true {
		t.Errorf("alice server = %v", aliceServer)
	}
	if aliceSpec["network"].(map[string]any)["proxyGroup"] != "tennismatch" {
		t.Errorf("alice network = %v", aliceSpec["network"])
	}
	bobServer := decodeWrite(t, result.Writes[1])["spec"].(map[string]any)["server"].(map[string]any)
	if bobServer["port"] != float64(25567) || bobServer["motd"] != "bob" {
		t.Errorf("bob server = %v", bobServer)
	}

	proxy := decodeWrite(t, result.Writes[2])
	proxySpec := proxy["spec"].(map[string]any)
	if proxySpec["runtime"] != VelocityExtension {
		t.Errorf("proxy runtime = %v, want %s", proxySpec["runtime"], VelocityExtension)
	}
	proxyServer := proxySpec["server"].(map[string]any)
	if proxyServer["version"] != VelocityVersion || proxyServer["port"] != float64(DefaultProxyPort) || proxyServer["motd"] != "2 members" {
		t.Errorf("proxy server = %v", proxyServer)
	}
	if proxySpec["network"].(map[string]any)["proxyGroup"] != "tennismatch" {
		t.Errorf("proxy network = %v", proxySpec["network"])
	}
	extension := proxySpec["extensions"].(map[string]any)[VelocityExtension].(map[string]any)
	if extension["version"] != VelocityExtensionVersion {
		t.Errorf("velocity extension requirement = %v", extension)
	}
	config := extension["config"].(map[string]any)
	backends := config["backends"].(map[string]any)
	if backends["alice"] != "127.0.0.1:25566" || backends["bob"] != "127.0.0.1:25567" {
		t.Errorf("backends = %v", backends)
	}
	try := config["try"].([]any)
	if len(try) != 2 || try[0] != "alice" || try[1] != "bob" {
		t.Errorf("try order = %v", try)
	}
}

func TestReconcileUsesRequestedPort(t *testing.T) {
	result, err := Reconcile(t.Context(), groupObject(t, "pvp", `{"members":["alice"],"port":26000}`))
	if err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	member := decodeWrite(t, result.Writes[0])["spec"].(map[string]any)["server"].(map[string]any)
	if member["port"] != float64(26001) {
		t.Errorf("member port = %v, want 26001", member["port"])
	}
	proxy := decodeWrite(t, result.Writes[1])["spec"].(map[string]any)["server"].(map[string]any)
	if proxy["port"] != float64(26000) {
		t.Errorf("proxy port = %v, want 26000", proxy["port"])
	}
}

func TestReconcileReportsBadGroups(t *testing.T) {
	tests := []struct {
		name string
		spec string
		want string
	}{
		{"no members", `{"members":[]}`, "has no members"},
		{"duplicate member", `{"members":["alice","alice"]}`, `member "alice" is listed twice`},
		{"invalid member name", `{"members":["Bad_Name"]}`, "is not a valid workload name"},
		{"no room for member ports", `{"members":["alice","bob"],"port":65535}`, "leaves no room"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			result, err := Reconcile(t.Context(), groupObject(t, "tennismatch", tc.spec))
			if err != nil {
				t.Fatalf("Reconcile: %v", err)
			}
			if len(result.Writes) != 0 {
				t.Errorf("writes = %d, want none", len(result.Writes))
			}
			if !strings.Contains(result.Message, tc.want) {
				t.Errorf("message = %q, want it to contain %q", result.Message, tc.want)
			}
		})
	}
}

func TestReconcileDeletesProxyAndMembers(t *testing.T) {
	applied := groupObject(t, "tennismatch", `{"members":["alice","bob"]}`)
	deleted := controllerhost.Object{Kind: "ProxyGroup", Name: "tennismatch", Deleted: true, Raw: applied.Raw}
	result, err := Reconcile(t.Context(), deleted)
	if err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	if len(result.Writes) != 3 {
		t.Fatalf("writes = %d, want 3 (proxy + two members)", len(result.Writes))
	}
	for _, write := range result.Writes {
		if write.Operation != controllerhost.OperationDelete {
			t.Errorf("operation = %q, want DELETE", write.Operation)
		}
		if object := decodeWrite(t, write); object["kind"] != v1alpha1.KindWorkload {
			t.Errorf("delete target kind = %v", object["kind"])
		}
	}
	if names := writeNames(t, result.Writes); strings.Join(names, ",") != "proxy-tennismatch,tennismatch-alice,tennismatch-bob" {
		t.Errorf("delete names = %v", names)
	}

	// Without the last object only the proxy can be named.
	bare, err := Reconcile(t.Context(), controllerhost.Object{Kind: "ProxyGroup", Name: "tennismatch", Deleted: true})
	if err != nil {
		t.Fatalf("Reconcile bare delete: %v", err)
	}
	if len(bare.Writes) != 1 || writeNames(t, bare.Writes)[0] != "proxy-tennismatch" {
		t.Errorf("bare delete writes = %v", writeNames(t, bare.Writes))
	}
}

func TestReconcileIgnoresOtherKindsAndRejectsGarbage(t *testing.T) {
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
