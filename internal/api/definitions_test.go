package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sodinq/territory/api/v1alpha1"
	"github.com/sodinq/territory/internal/resource"
	"github.com/sodinq/territory/internal/storage"
)

const apiProxyGroupSchema = `{
  "type": "object",
  "required": ["members"],
  "additionalProperties": false,
  "properties": {
    "members": {"type": "array", "items": {"type": "string"}, "minItems": 1},
    "region": {"type": "string", "enum": ["eu", "us"]}
  }
}`

func definitionBody(t *testing.T, name string, mutate func(*v1alpha1.ResourceDefinitionSpec)) []byte {
	t.Helper()
	definition := &v1alpha1.ResourceDefinition{
		TypeMeta: v1alpha1.TypeMeta{APIVersion: v1alpha1.GroupVersion, Kind: v1alpha1.KindResourceDefinition},
		Spec: v1alpha1.ResourceDefinitionSpec{
			Group:             "networking.io.github.sodinq.territory",
			Version:           "v1",
			Kind:              "ProxyGroup",
			Plural:            "proxygroups",
			Singular:          "proxygroup",
			ShortNames:        []string{"pg"},
			Scope:             v1alpha1.ScopeCluster,
			StatusSubresource: true,
			Schema:            []byte(apiProxyGroupSchema),
		},
	}
	definition.ObjectMeta.Name = name
	if mutate != nil {
		mutate(&definition.Spec)
	}
	body, err := json.Marshal(definition)
	if err != nil {
		t.Fatalf("marshal definition: %v", err)
	}
	return body
}

func proxyGroupBody(t *testing.T, name string, spec map[string]any) []byte {
	t.Helper()
	object := map[string]any{
		"apiVersion": "networking.io.github.sodinq.territory/v1",
		"kind":       "ProxyGroup",
		"metadata":   map[string]any{"name": name},
		"spec":       spec,
	}
	body, err := json.Marshal(object)
	if err != nil {
		t.Fatalf("marshal proxygroup: %v", err)
	}
	return body
}

func decodeBodyInto[T any](t *testing.T, body []byte) T {
	t.Helper()
	var out T
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatalf("decode response: %v\n%s", err, body)
	}
	return out
}

func TestResourceDefinitionServesAndDiscoversKind(t *testing.T) {
	server, _ := testServer(t)
	handler := server.Handler()

	rec := do(t, handler, http.MethodPost, apiPrefix+"/resourcedefinitions", definitionBody(t, "proxygroups.networking.io.github.sodinq.territory", nil))
	if rec.Code != http.StatusCreated {
		t.Fatalf("create definition = %d: %s", rec.Code, rec.Body.String())
	}

	// Discovery: group list, group, and the version's resources.
	groups := decodeBodyInto[apiGroupList](t, do(t, handler, http.MethodGet, "/apis", nil).Body.Bytes())
	foundGroup := false
	for _, group := range groups.Groups {
		if group.Name == "networking.io.github.sodinq.territory" {
			foundGroup = true
			if group.PreferredVersion.GroupVersion != "networking.io.github.sodinq.territory/v1" {
				t.Errorf("preferred version = %+v", group.PreferredVersion)
			}
		}
	}
	if !foundGroup {
		t.Fatalf("group list lacks networking.io.github.sodinq.territory: %+v", groups)
	}
	if rec := do(t, handler, http.MethodGet, "/apis/networking.io.github.sodinq.territory", nil); rec.Code != http.StatusOK {
		t.Errorf("GET /apis/networking.io.github.sodinq.territory = %d, want 200", rec.Code)
	}
	resources := decodeBodyInto[apiResourceList](t, do(t, handler, http.MethodGet, "/apis/networking.io.github.sodinq.territory/v1", nil).Body.Bytes())
	var proxyGroups *apiResource
	var statusSubresource *apiResource
	for i := range resources.Resources {
		switch resources.Resources[i].Name {
		case "proxygroups":
			proxyGroups = &resources.Resources[i]
		case "proxygroups/status":
			statusSubresource = &resources.Resources[i]
		}
	}
	if proxyGroups == nil || proxyGroups.Kind != "ProxyGroup" || proxyGroups.SingularName != "proxygroup" || len(proxyGroups.ShortNames) != 1 || proxyGroups.ShortNames[0] != "pg" {
		t.Fatalf("proxygroups discovery entry = %+v", proxyGroups)
	}
	if statusSubresource == nil {
		t.Error("discovery lacks proxygroups/status")
	}
	if rec := do(t, handler, http.MethodGet, "/apis/other.io/v1", nil); rec.Code != http.StatusNotFound {
		t.Errorf("unknown group/version = %d, want 404", rec.Code)
	}

	// CRUD through the generic routes.
	rec = do(t, handler, http.MethodPost, "/apis/networking.io.github.sodinq.territory/v1/proxygroups", proxyGroupBody(t, "tennismatch", map[string]any{
		"members": []string{"alice", "bob"}, "region": "eu",
	}))
	if rec.Code != http.StatusCreated {
		t.Fatalf("create instance = %d: %s", rec.Code, rec.Body.String())
	}
	created := decodeBodyInto[map[string]any](t, rec.Body.Bytes())
	if created["apiVersion"] != "networking.io.github.sodinq.territory/v1" || created["kind"] != "ProxyGroup" {
		t.Errorf("created object type = %v/%v", created["apiVersion"], created["kind"])
	}

	got := do(t, handler, http.MethodGet, "/apis/networking.io.github.sodinq.territory/v1/proxygroups/tennismatch", nil)
	if got.Code != http.StatusOK {
		t.Fatalf("get instance = %d: %s", got.Code, got.Body.String())
	}
	listed := decodeBodyInto[listResponse](t, do(t, handler, http.MethodGet, "/apis/networking.io.github.sodinq.territory/v1/proxygroups", nil).Body.Bytes())
	if len(listed.Items) != 1 || listed.APIVersion != "networking.io.github.sodinq.territory/v1" || listed.Kind != "ProxyGroupList" {
		t.Errorf("list = %+v", listed)
	}

	// Labels and label selection on a dynamic kind.
	labelled := proxyGroupBody(t, "pvp", map[string]any{"members": []string{"carol"}})
	var document map[string]any
	if err := json.Unmarshal(labelled, &document); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	document["metadata"].(map[string]any)["labels"] = map[string]any{"app": "pvp"}
	labelled, _ = json.Marshal(document)
	if rec := do(t, handler, http.MethodPost, "/apis/networking.io.github.sodinq.territory/v1/proxygroups", labelled); rec.Code != http.StatusCreated {
		t.Fatalf("create labelled instance = %d: %s", rec.Code, rec.Body.String())
	}
	selected := decodeBodyInto[listResponse](t, do(t, handler, http.MethodGet, "/apis/networking.io.github.sodinq.territory/v1/proxygroups?labelSelector=app%3Dpvp", nil).Body.Bytes())
	if len(selected.Items) != 1 {
		t.Errorf("label selected %d items, want 1", len(selected.Items))
	}

	// Status subresource.
	status := []byte(`{"apiVersion":"networking.io.github.sodinq.territory/v1","kind":"ProxyGroup","metadata":{"name":"tennismatch"},"status":{"ready":true}}`)
	if rec := do(t, handler, http.MethodPut, "/apis/networking.io.github.sodinq.territory/v1/proxygroups/tennismatch/status", status); rec.Code != http.StatusOK {
		t.Fatalf("put status = %d: %s", rec.Code, rec.Body.String())
	}
	withStatus := decodeBodyInto[map[string]any](t, do(t, handler, http.MethodGet, "/apis/networking.io.github.sodinq.territory/v1/proxygroups/tennismatch", nil).Body.Bytes())
	statusObj, _ := withStatus["status"].(map[string]any)
	if statusObj["ready"] != true {
		t.Errorf("status after put = %v", withStatus["status"])
	}

	// Definition status counts instances.
	definition := decodeBodyInto[v1alpha1.ResourceDefinition](t, do(t, handler, http.MethodGet, apiPrefix+"/resourcedefinitions/proxygroups.networking.io.github.sodinq.territory", nil).Body.Bytes())
	if definition.Status.Phase != v1alpha1.DefinitionPhaseEstablished || definition.Status.InstanceCount != 2 {
		t.Errorf("definition status = %+v", definition.Status)
	}
	if len(definition.Status.Conditions) != 1 || definition.Status.Conditions[0].Type != "Established" || definition.Status.Conditions[0].Status != v1alpha1.ConditionTrue {
		t.Errorf("definition conditions = %+v", definition.Status.Conditions)
	}
}

func TestDynamicKindSchemaViolations(t *testing.T) {
	server, _ := testServer(t)
	handler := server.Handler()
	if rec := do(t, handler, http.MethodPost, apiPrefix+"/resourcedefinitions", definitionBody(t, "proxygroups.networking.io.github.sodinq.territory", nil)); rec.Code != http.StatusCreated {
		t.Fatalf("create definition = %d", rec.Code)
	}

	tests := []struct {
		name string
		spec map[string]any
		want string
	}{
		{"wrong type", map[string]any{"members": "alice"}, "spec.members: got string, want array"},
		{"missing required", map[string]any{"region": "eu"}, "missing required field \"members\""},
		{"enum", map[string]any{"members": []string{"a"}, "region": "mars"}, "spec.region: must be one of \"eu\", \"us\""},
		{"unknown field", map[string]any{"members": []string{"a"}, "bogus": true}, `spec: unexpected field "bogus"`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			rec := do(t, handler, http.MethodPost, "/apis/networking.io.github.sodinq.territory/v1/proxygroups", proxyGroupBody(t, "bad", tc.spec))
			if rec.Code != http.StatusUnprocessableEntity {
				t.Fatalf("create = %d, want 422: %s", rec.Code, rec.Body.String())
			}
			status := decodeBodyInto[statusResponse](t, rec.Body.Bytes())
			if status.Reason != reasonInvalid {
				t.Errorf("reason = %q, want Invalid", status.Reason)
			}
			if !strings.Contains(status.Message, tc.want) {
				t.Errorf("message = %q, want it to contain %q", status.Message, tc.want)
			}
		})
	}
}

func TestDefinitionDeleteIsRefusedWhileInstancesExist(t *testing.T) {
	server, _ := testServer(t)
	handler := server.Handler()
	if rec := do(t, handler, http.MethodPost, apiPrefix+"/resourcedefinitions", definitionBody(t, "proxygroups.networking.io.github.sodinq.territory", nil)); rec.Code != http.StatusCreated {
		t.Fatalf("create definition = %d", rec.Code)
	}
	for _, name := range []string{"one", "two"} {
		if rec := do(t, handler, http.MethodPost, "/apis/networking.io.github.sodinq.territory/v1/proxygroups", proxyGroupBody(t, name, map[string]any{"members": []string{"a"}})); rec.Code != http.StatusCreated {
			t.Fatalf("create %s = %d: %s", name, rec.Code, rec.Body.String())
		}
	}
	rec := do(t, handler, http.MethodDelete, apiPrefix+"/resourcedefinitions/proxygroups.networking.io.github.sodinq.territory", nil)
	if rec.Code != http.StatusConflict {
		t.Fatalf("delete with instances = %d, want 409: %s", rec.Code, rec.Body.String())
	}
	status := decodeBodyInto[statusResponse](t, rec.Body.Bytes())
	for _, want := range []string{"2 ProxyGroup objects", "delete them first"} {
		if !strings.Contains(status.Message, want) {
			t.Errorf("message = %q, want it to contain %q", status.Message, want)
		}
	}
	if rec := do(t, handler, http.MethodGet, "/apis/networking.io.github.sodinq.territory/v1/proxygroups/one", nil); rec.Code != http.StatusOK {
		t.Fatalf("instance vanished with the refused delete: %d", rec.Code)
	}

	for _, name := range []string{"one", "two"} {
		if rec := do(t, handler, http.MethodDelete, "/apis/networking.io.github.sodinq.territory/v1/proxygroups/"+name, nil); rec.Code != http.StatusOK {
			t.Fatalf("delete %s = %d: %s", name, rec.Code, rec.Body.String())
		}
	}
	if rec := do(t, handler, http.MethodDelete, apiPrefix+"/resourcedefinitions/proxygroups.networking.io.github.sodinq.territory", nil); rec.Code != http.StatusOK {
		t.Fatalf("delete definition = %d: %s", rec.Code, rec.Body.String())
	}
	if rec := do(t, handler, http.MethodGet, "/apis/networking.io.github.sodinq.territory/v1/proxygroups", nil); rec.Code != http.StatusNotFound {
		t.Errorf("kind still served after its definition was deleted: %d", rec.Code)
	}
	groups := decodeBodyInto[apiGroupList](t, do(t, handler, http.MethodGet, "/apis", nil).Body.Bytes())
	for _, group := range groups.Groups {
		if group.Name == "networking.io.github.sodinq.territory" {
			t.Errorf("group still discovered after its only definition was deleted: %+v", group)
		}
	}
}

func TestDefinitionsWatchSyncsReplicas(t *testing.T) {
	store := storage.NewMemStore()
	t.Cleanup(func() { _ = store.Close() })
	// Two API servers on one store, each with its own resource client and so
	// its own kind registry: exactly the two-replica situation.
	clientA := resource.NewClient(store)
	clientB := resource.NewClient(store)
	serverA, err := New(Options{Addr: "127.0.0.1:0", Resources: clientA, Insecure: true})
	if err != nil {
		t.Fatalf("New A: %v", err)
	}
	serverB, err := New(Options{Addr: "127.0.0.1:0", Resources: clientB, Insecure: true})
	if err != nil {
		t.Fatalf("New B: %v", err)
	}
	handlerA, handlerB := serverA.Handler(), serverB.Handler()
	watchCtx, stopWatch := context.WithCancel(t.Context())
	defer stopWatch()
	go func() { _ = WatchDefinitions(watchCtx, clientB, nil) }()

	// A writes the definition; B must serve the kind without a restart.
	if rec := do(t, handlerA, http.MethodPost, apiPrefix+"/resourcedefinitions", definitionBody(t, "proxygroups.networking.io.github.sodinq.territory", nil)); rec.Code != http.StatusCreated {
		t.Fatalf("create definition on A = %d: %s", rec.Code, rec.Body.String())
	}
	waitFor(t, "replica B to serve the kind", func() bool {
		return do(t, handlerB, http.MethodGet, "/apis/networking.io.github.sodinq.territory/v1", nil).Code == http.StatusOK
	})

	// Instances written through A are readable through B.
	group := proxyGroupBody(t, "tennismatch", map[string]any{"members": []string{"alice"}})
	if rec := do(t, handlerA, http.MethodPost, "/apis/networking.io.github.sodinq.territory/v1/proxygroups", group); rec.Code != http.StatusCreated {
		t.Fatalf("create instance on A = %d: %s", rec.Code, rec.Body.String())
	}
	if rec := do(t, handlerB, http.MethodGet, "/apis/networking.io.github.sodinq.territory/v1/proxygroups/tennismatch", nil); rec.Code != http.StatusOK {
		t.Errorf("read instance through B = %d: %s", rec.Code, rec.Body.String())
	}

	// Deleting the definition (and its sole instance first) unserves the kind
	// on B as well.
	if rec := do(t, handlerA, http.MethodDelete, "/apis/networking.io.github.sodinq.territory/v1/proxygroups/tennismatch", nil); rec.Code != http.StatusOK {
		t.Fatalf("delete instance on A = %d", rec.Code)
	}
	if rec := do(t, handlerA, http.MethodDelete, apiPrefix+"/resourcedefinitions/proxygroups.networking.io.github.sodinq.territory", nil); rec.Code != http.StatusOK {
		t.Fatalf("delete definition on A = %d", rec.Code)
	}
	waitFor(t, "replica B to forget the kind", func() bool {
		return do(t, handlerB, http.MethodGet, "/apis/networking.io.github.sodinq.territory/v1", nil).Code == http.StatusNotFound
	})
}

func waitFor(t *testing.T, what string, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !condition() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestTerminatingDefinitionStaysServedUntilFinalized(t *testing.T) {
	server, client := testServer(t)
	handler := server.Handler()
	if rec := do(t, handler, http.MethodPost, apiPrefix+"/resourcedefinitions", definitionBody(t, "proxygroups.networking.io.github.sodinq.territory", nil)); rec.Code != http.StatusCreated {
		t.Fatalf("create definition = %d: %s", rec.Code, rec.Body.String())
	}
	snapshot, err := client.Get(t.Context(), v1alpha1.KindResourceDefinition, "proxygroups.networking.io.github.sodinq.territory")
	if err != nil {
		t.Fatalf("get definition: %v", err)
	}
	definition := snapshot.Object.(*v1alpha1.ResourceDefinition)
	definition.ObjectMeta.AddFinalizer("io.github.sodinq.territory/resourcedefinition-protect")
	if _, err := client.Update(t.Context(), definition, snapshot.Revision); err != nil {
		t.Fatalf("add finalizer: %v", err)
	}

	if rec := do(t, handler, http.MethodDelete, apiPrefix+"/resourcedefinitions/proxygroups.networking.io.github.sodinq.territory", nil); rec.Code != http.StatusOK {
		t.Fatalf("delete definition = %d: %s", rec.Code, rec.Body.String())
	}
	snapshot, err = client.Get(t.Context(), v1alpha1.KindResourceDefinition, "proxygroups.networking.io.github.sodinq.territory")
	if err != nil {
		t.Fatalf("definition disappeared despite its finalizer: %v", err)
	}
	if snapshot.Object.(*v1alpha1.ResourceDefinition).ObjectMeta.DeletionTimestamp == nil {
		t.Error("definition is not marked for deletion")
	}
	if rec := do(t, handler, http.MethodGet, "/apis/networking.io.github.sodinq.territory/v1/proxygroups", nil); rec.Code != http.StatusOK {
		t.Errorf("terminating kind is no longer served: %d", rec.Code)
	}
}

func TestInvalidDefinitionReportsStatusAndIsNotServed(t *testing.T) {
	server, _ := testServer(t)
	handler := server.Handler()

	rec := do(t, handler, http.MethodPost, apiPrefix+"/resourcedefinitions", definitionBody(t, "proxygroups.networking.io.github.sodinq.territory", func(spec *v1alpha1.ResourceDefinitionSpec) {
		spec.Schema = []byte(`{"type": "object", "required": 3}`)
	}))
	if rec.Code != http.StatusCreated {
		t.Fatalf("invalid definition create = %d, want 201 (status carries the error): %s", rec.Code, rec.Body.String())
	}
	definition := decodeBodyInto[v1alpha1.ResourceDefinition](t, do(t, handler, http.MethodGet, apiPrefix+"/resourcedefinitions/proxygroups.networking.io.github.sodinq.territory", nil).Body.Bytes())
	if definition.Status.Phase != v1alpha1.DefinitionPhaseInvalid {
		t.Fatalf("phase = %q, want Invalid", definition.Status.Phase)
	}
	if len(definition.Status.Conditions) != 1 || definition.Status.Conditions[0].Status != v1alpha1.ConditionFalse || definition.Status.Conditions[0].Reason != "Invalid" {
		t.Errorf("conditions = %+v", definition.Status.Conditions)
	}
	if rec := do(t, handler, http.MethodGet, "/apis/networking.io.github.sodinq.territory/v1", nil); rec.Code != http.StatusNotFound {
		t.Errorf("invalid definition still serves its kind: %d", rec.Code)
	}

	// Fixing the schema through an update establishes it.
	fixed := decodeBodyInto[map[string]any](t, do(t, handler, http.MethodGet, apiPrefix+"/resourcedefinitions/proxygroups.networking.io.github.sodinq.territory", nil).Body.Bytes())
	metadata := fixed["metadata"].(map[string]any)
	metadata["resourceVersion"] = definition.ResourceVersion
	fixed["spec"].(map[string]any)["schema"] = json.RawMessage([]byte(apiProxyGroupSchema))
	body, _ := json.Marshal(fixed)
	if rec := do(t, handler, http.MethodPut, apiPrefix+"/resourcedefinitions/proxygroups.networking.io.github.sodinq.territory", body); rec.Code != http.StatusOK {
		t.Fatalf("fix definition = %d: %s", rec.Code, rec.Body.String())
	}
	definition = decodeBodyInto[v1alpha1.ResourceDefinition](t, do(t, handler, http.MethodGet, apiPrefix+"/resourcedefinitions/proxygroups.networking.io.github.sodinq.territory", nil).Body.Bytes())
	if definition.Status.Phase != v1alpha1.DefinitionPhaseEstablished {
		t.Errorf("phase after fix = %q, want Established", definition.Status.Phase)
	}
	if rec := do(t, handler, http.MethodGet, "/apis/networking.io.github.sodinq.territory/v1", nil); rec.Code != http.StatusOK {
		t.Errorf("fixed definition not served: %d", rec.Code)
	}
}

func TestDefinitionCollidingWithBuiltinIsRejected(t *testing.T) {
	server, _ := testServer(t)
	handler := server.Handler()
	rec := do(t, handler, http.MethodPost, apiPrefix+"/resourcedefinitions", definitionBody(t, "workloads.other.io", func(spec *v1alpha1.ResourceDefinitionSpec) {
		spec.Group = "other.io"
		spec.Kind = "OtherWorkload"
		spec.Plural = "workloads"
		spec.Singular = "otherworkload"
		spec.ShortNames = nil
	}))
	if rec.Code != http.StatusCreated {
		t.Fatalf("create = %d", rec.Code)
	}
	definition := decodeBodyInto[v1alpha1.ResourceDefinition](t, do(t, handler, http.MethodGet, apiPrefix+"/resourcedefinitions/workloads.other.io", nil).Body.Bytes())
	if definition.Status.Phase != v1alpha1.DefinitionPhaseInvalid {
		t.Errorf("phase = %q, want Invalid", definition.Status.Phase)
	}
	message := definition.Status.Conditions[0].Message
	if !strings.Contains(message, `plural "workloads" is already served`) {
		t.Errorf("collision message = %q", message)
	}
	// The built-in kind still works.
	if rec := do(t, handler, http.MethodGet, apiPrefix+"/workloads", nil); rec.Code != http.StatusOK {
		t.Errorf("built-in workloads = %d after colliding definition", rec.Code)
	}
}
