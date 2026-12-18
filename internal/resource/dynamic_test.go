package resource

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/sodinq/territory/api/v1alpha1"
	"github.com/sodinq/territory/internal/registry"
	"github.com/sodinq/territory/internal/storage"
)

const proxyGroupSchema = `{
  "type": "object",
  "required": ["members"],
  "properties": {
    "members": {"type": "array", "items": {"type": "string"}},
    "maxPlayers": {"type": "integer", "minimum": 1}
  }
}`

func dynamicClient(t *testing.T) *Client {
	t.Helper()
	kinds := registry.New()
	definition := &v1alpha1.ResourceDefinition{}
	definition.Name = "proxygroups.networking.io.github.sodinq.territory"
	definition.Spec = v1alpha1.ResourceDefinitionSpec{
		Group:             "networking.io.github.sodinq.territory",
		Version:           "v1",
		Kind:              "ProxyGroup",
		Plural:            "proxygroups",
		StatusSubresource: true,
		Schema:            []byte(proxyGroupSchema),
	}
	if err := kinds.AddDefinition(definition); err != nil {
		t.Fatalf("AddDefinition: %v", err)
	}
	store := storage.NewMemStore()
	t.Cleanup(func() { _ = store.Close() })
	return NewClient(store).WithRegistry(kinds)
}

func proxyGroup(name, spec string) *v1alpha1.Unstructured {
	object := v1alpha1.NewUnstructured("networking.io.github.sodinq.territory/v1", "ProxyGroup")
	object.ObjectMeta.Name = name
	object.Spec = []byte(spec)
	return object
}

func TestDynamicKindRoundTrip(t *testing.T) {
	ctx := t.Context()
	client := dynamicClient(t)

	created, err := client.Create(ctx, proxyGroup("tennismatch", `{"members":["alice","bob"],"maxPlayers":20,"x-custom":"kept"}`))
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if created.Meta().Generation != 1 {
		t.Errorf("Generation = %d, want 1", created.Meta().Generation)
	}
	object := created.Object.(*v1alpha1.Unstructured)
	for _, want := range []string{`"x-custom":"kept"`, `"members":["alice","bob"]`} {
		if !strings.Contains(string(object.Spec), want) {
			t.Errorf("spec = %s, want it to keep %s", object.Spec, want)
		}
	}

	stored, err := client.Store().Get(ctx, client.ref(mustKind(t, client, "proxygroups"), "tennismatch", storage.SectionObject))
	if err != nil {
		t.Fatalf("record is not under the dynamic prefix: %v", err)
	}
	if stored.Key != "/territory/resources/networking.io.github.sodinq.territory/v1/proxygroups/tennismatch" {
		t.Errorf("key = %q", stored.Key)
	}

	fetched, err := client.Get(ctx, "ProxyGroup", "tennismatch")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	fetchedObject := fetched.Object.(*v1alpha1.Unstructured)
	if fetchedObject.GetTypeMeta().APIVersion != "networking.io.github.sodinq.territory/v1" || fetchedObject.GetTypeMeta().Kind != "ProxyGroup" {
		t.Errorf("TypeMeta = %+v", fetchedObject.GetTypeMeta())
	}
	if !strings.Contains(string(fetchedObject.Spec), `"maxPlayers":20`) {
		t.Errorf("fetched spec = %s", fetchedObject.Spec)
	}
}

func TestDynamicKindRejectsSchemaViolations(t *testing.T) {
	ctx := t.Context()
	client := dynamicClient(t)

	_, err := client.Create(ctx, proxyGroup("bad", `{"members":"alice"}`))
	if !errors.Is(err, ErrInvalid) {
		t.Fatalf("Create error = %v, want ErrInvalid", err)
	}
	if !strings.Contains(err.Error(), "spec.members: got string, want array") {
		t.Errorf("error = %q, want the failing field path", err)
	}
	if _, err := client.Get(ctx, "proxygroups", "bad"); !errors.Is(err, storage.ErrNotFound) {
		t.Errorf("invalid object was stored: %v", err)
	}

	created, err := client.Create(ctx, proxyGroup("tennismatch", `{"members":["alice"]}`))
	if err != nil {
		t.Fatalf("Create valid: %v", err)
	}
	update := proxyGroup("tennismatch", `{"members":["alice"],"maxPlayers":0}`)
	if _, err := client.Update(ctx, update, created.Revision); !errors.Is(err, ErrInvalid) {
		t.Errorf("Update error = %v, want ErrInvalid", err)
	}
}

func TestDynamicKindStatusSubresource(t *testing.T) {
	ctx := t.Context()
	client := dynamicClient(t)

	created, err := client.Create(ctx, proxyGroup("tennismatch", `{"members":["alice"]}`))
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	object := created.Object.(*v1alpha1.Unstructured)
	if err := object.SetStatusJSON([]byte(`{"ready":true}`)); err != nil {
		t.Fatalf("SetStatusJSON: %v", err)
	}
	if _, err := client.UpdateStatus(ctx, object, 0); err != nil {
		t.Fatalf("UpdateStatus: %v", err)
	}
	fetched, err := client.Get(ctx, "proxygroups", "tennismatch")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	status := string(fetched.Object.(*v1alpha1.Unstructured).Status)
	if status != `{"ready":true}` {
		t.Errorf("status = %s", status)
	}
	if fetched.StatusRevision == 0 {
		t.Error("StatusRevision is 0 after a status write")
	}
	if string(fetched.Object.(*v1alpha1.Unstructured).Spec) == "" {
		t.Error("spec was lost on status read")
	}
}

func TestDynamicKindListWatchAndDelete(t *testing.T) {
	ctx := t.Context()
	client := dynamicClient(t)

	for _, name := range []string{"alpha", "beta"} {
		if _, err := client.Create(ctx, proxyGroup(name, `{"members":["alice"]}`)); err != nil {
			t.Fatalf("Create %s: %v", name, err)
		}
	}
	events, stop, err := client.Watch(ctx, "proxygroups", WatchOptions{AfterRevision: 0})
	if err != nil {
		t.Fatalf("Watch: %v", err)
	}
	defer stop()

	gamma, err := client.Create(ctx, proxyGroup("gamma", `{"members":["alice"]}`))
	if err != nil {
		t.Fatalf("Create gamma: %v", err)
	}
	select {
	case event := <-events:
		if event.Type != EventAdded || event.Snapshot.Name() != "gamma" {
			t.Errorf("watch event = %+v", event)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no watch event for a dynamic kind")
	}

	objects, err := client.List(ctx, "proxygroups", ListOptions{})
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(objects) != 3 {
		t.Errorf("List returned %d objects, want 3", len(objects))
	}
	if err := client.Delete(ctx, "proxygroups", "gamma", gamma.Revision); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, err := client.Get(ctx, "proxygroups", "gamma"); !errors.Is(err, storage.ErrNotFound) {
		t.Errorf("Get after Delete error = %v, want ErrNotFound", err)
	}
}

func mustKind(t *testing.T, client *Client, name string) registry.Kind {
	t.Helper()
	kind, err := client.Registry().Resolve(name)
	if err != nil {
		t.Fatalf("Resolve(%q): %v", name, err)
	}
	return kind
}
