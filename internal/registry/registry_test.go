package registry

import (
	"errors"
	"strings"
	"testing"

	"github.com/sodinq/territory/api/v1"
)

const proxyGroupSchema = `{"type":"object","required":["members"],"properties":{"members":{"type":"array"}}}`

func definition(mutate func(*v1.ResourceDefinition)) *v1.ResourceDefinition {
	definition := &v1.ResourceDefinition{}
	definition.Name = "proxygroups.networking.io.github.sodinq.territory"
	definition.Spec = v1.ResourceDefinitionSpec{
		Group:             "networking.io.github.sodinq.territory",
		Version:           "v1",
		Kind:              "ProxyGroup",
		Plural:            "proxygroups",
		Singular:          "proxygroup",
		ShortNames:        []string{"pg"},
		Scope:             v1.ScopeCluster,
		StatusSubresource: true,
		Schema:            []byte(proxyGroupSchema),
	}
	if mutate != nil {
		mutate(definition)
	}
	return definition
}

func TestBuiltinsResolve(t *testing.T) {
	r := New()
	for _, name := range []string{"Workload", "workloads", "workload", "wl"} {
		kind, err := r.Resolve(name)
		if err != nil {
			t.Fatalf("Resolve(%q): %v", name, err)
		}
		if kind.Kind != v1.KindWorkload || kind.Group != v1.GroupName || !kind.Builtin {
			t.Errorf("Resolve(%q) = %+v", name, kind)
		}
		if kind.Prefix() != "/territory/workloads/" {
			t.Errorf("Prefix() = %q", kind.Prefix())
		}
	}
	if _, err := r.Resolve("proxygroups"); !errors.Is(err, ErrUnknownKind) {
		t.Errorf("Resolve(proxygroups) error = %v, want ErrUnknownKind", err)
	}
}

func TestDefinitionAddsAServedKind(t *testing.T) {
	r := New()
	if err := r.AddDefinition(definition(nil)); err != nil {
		t.Fatalf("AddDefinition: %v", err)
	}
	for _, name := range []string{"ProxyGroup", "proxygroups", "proxygroup", "pg"} {
		kind, err := r.Resolve(name)
		if err != nil {
			t.Fatalf("Resolve(%q): %v", name, err)
		}
		if kind.Key() != "networking.io.github.sodinq.territory/v1/proxygroups" {
			t.Errorf("Resolve(%q).Key() = %q", name, kind.Key())
		}
		if kind.Prefix() != "/territory/resources/networking.io.github.sodinq.territory/v1/proxygroups/" {
			t.Errorf("Prefix() = %q", kind.Prefix())
		}
		if kind.Builtin || !kind.StatusSubresource {
			t.Errorf("kind flags = builtin %v status %v", kind.Builtin, kind.StatusSubresource)
		}
		object := kind.NewObject()
		if _, ok := object.(*v1.Unstructured); !ok {
			t.Fatalf("NewObject returned %T, want *v1.Unstructured", object)
		}
		if object.GetTypeMeta().APIVersion != "networking.io.github.sodinq.territory/v1" || object.GetTypeMeta().Kind != "ProxyGroup" {
			t.Errorf("NewObject type = %+v", object.GetTypeMeta())
		}
	}
	byResource, err := r.ByResource("networking.io.github.sodinq.territory", "v1", "proxygroups")
	if err != nil || byResource.Kind != "ProxyGroup" {
		t.Errorf("ByResource = %+v, %v", byResource, err)
	}
	if _, err := r.ByResource("networking.io.github.sodinq.territory", "v2", "proxygroups"); !errors.Is(err, ErrUnknownKind) {
		t.Errorf("ByResource with wrong version error = %v", err)
	}
	groupVersions := r.GroupVersions()
	if len(groupVersions) != 3 || groupVersions[0].String() != "io.github.sodinq.territory/v1" || groupVersions[1].String() != "io.github.sodinq.territory/v1alpha1" || groupVersions[2].String() != "networking.io.github.sodinq.territory/v1" {
		t.Errorf("GroupVersions = %v", groupVersions)
	}
	kinds := r.Kinds()
	if kinds[0].Kind != v1.KindNode || kinds[len(kinds)-1].Kind != "ProxyGroup" {
		t.Errorf("Kinds order = %v", kinds)
	}
}

func TestAddDefinitionIsIdempotent(t *testing.T) {
	r := New()
	first := definition(nil)
	if err := r.AddDefinition(first); err != nil {
		t.Fatalf("first AddDefinition: %v", err)
	}
	updated := definition(func(d *v1.ResourceDefinition) {
		d.Spec.Plural = "proxies"
		d.Spec.Singular = "proxy"
		d.Spec.ShortNames = []string{"px"}
	})
	if err := r.AddDefinition(updated); err != nil {
		t.Fatalf("second AddDefinition: %v", err)
	}
	if _, err := r.Resolve("proxygroups"); !errors.Is(err, ErrUnknownKind) {
		t.Errorf("old plural still resolves: %v", err)
	}
	if kind, err := r.Resolve("proxies"); err != nil || kind.Prefix() != "/territory/resources/networking.io.github.sodinq.territory/v1/proxies/" {
		t.Errorf("Resolve(proxies) = %+v, %v", kind, err)
	}
	if definitions := r.Definitions(); len(definitions) != 1 || definitions[0] != "proxygroups.networking.io.github.sodinq.territory" {
		t.Errorf("Definitions = %v, want one owner", definitions)
	}
}

func TestAddDefinitionRejectsInvalidSpecs(t *testing.T) {
	tests := map[string]func(*v1.ResourceDefinition){
		"reserved group":       func(d *v1.ResourceDefinition) { d.Spec.Group = v1.GroupName },
		"group without dot":    func(d *v1.ResourceDefinition) { d.Spec.Group = "networking" },
		"upper case group":     func(d *v1.ResourceDefinition) { d.Spec.Group = "Networking.io" },
		"bad version":          func(d *v1.ResourceDefinition) { d.Spec.Version = "V1" },
		"bad kind":             func(d *v1.ResourceDefinition) { d.Spec.Kind = "proxyGroup" },
		"bad plural":           func(d *v1.ResourceDefinition) { d.Spec.Plural = "ProxyGroups" },
		"bad short name":       func(d *v1.ResourceDefinition) { d.Spec.ShortNames = []string{"P-G"} },
		"namespaced scope":     func(d *v1.ResourceDefinition) { d.Spec.Scope = v1.ScopeNamespaced },
		"missing schema":       func(d *v1.ResourceDefinition) { d.Spec.Schema = nil },
		"broken schema":        func(d *v1.ResourceDefinition) { d.Spec.Schema = []byte(`{"type":`) },
		"builtin flag":         func(d *v1.ResourceDefinition) { d.Spec.Builtin = true },
		"empty group":          func(d *v1.ResourceDefinition) { d.Spec.Group = "" },
		"schema is not schema": func(d *v1.ResourceDefinition) { d.Spec.Schema = []byte(`{"required": 3}`) },
	}
	for name, mutate := range tests {
		t.Run(name, func(t *testing.T) {
			r := New()
			err := r.AddDefinition(definition(mutate))
			if err == nil {
				t.Fatal("AddDefinition accepted the definition")
			}
			if _, resolveErr := r.Resolve(definition(mutate).Spec.Plural); !errors.Is(resolveErr, ErrUnknownKind) {
				t.Errorf("kind was served after a rejected definition: %v", resolveErr)
			}
		})
	}
}

func TestAddDefinitionRejectsCollisions(t *testing.T) {
	tests := map[string]func(*v1.ResourceDefinition){
		"kind name of a built-in": func(d *v1.ResourceDefinition) {
			d.Spec.Kind = v1.KindWorkload
			d.Spec.Plural = "otherworkloads"
			d.Spec.Singular = "otherworkload"
		},
		"plural of a built-in": func(d *v1.ResourceDefinition) { d.Spec.Plural = "workloads" },
		"short name of a built-in": func(d *v1.ResourceDefinition) {
			d.Spec.ShortNames = []string{"wl"}
		},
	}
	for name, mutate := range tests {
		t.Run(name, func(t *testing.T) {
			r := New()
			if err := r.AddDefinition(definition(mutate)); err == nil {
				t.Fatal("collision with a built-in was accepted")
			}
		})
	}

	r := New()
	if err := r.AddDefinition(definition(nil)); err != nil {
		t.Fatalf("AddDefinition: %v", err)
	}
	other := definition(func(d *v1.ResourceDefinition) {
		d.Name = "otherproxygroups.other.io"
		d.Spec.Group = "other.io"
	})
	if err := r.AddDefinition(other); err == nil || !strings.Contains(err.Error(), "ProxyGroup") {
		t.Errorf("same kind name in another group: err = %v, want a collision naming ProxyGroup", err)
	}
}

func TestRemoveDefinition(t *testing.T) {
	r := New()
	if err := r.AddDefinition(definition(nil)); err != nil {
		t.Fatalf("AddDefinition: %v", err)
	}
	r.RemoveDefinition("proxygroups.networking.io.github.sodinq.territory")
	if _, err := r.Resolve("proxygroups"); !errors.Is(err, ErrUnknownKind) {
		t.Errorf("Resolve after remove = %v, want ErrUnknownKind", err)
	}
	if len(r.Definitions()) != 0 {
		t.Errorf("Definitions = %v, want empty", r.Definitions())
	}
}

func TestDefinitionPrefix(t *testing.T) {
	valid := v1.ResourceDefinitionSpec{Group: "networking.io.github.sodinq.territory", Version: "v1", Kind: "ProxyGroup", Plural: "proxygroups"}
	if got := DefinitionPrefix(valid); got != "/territory/resources/networking.io.github.sodinq.territory/v1/proxygroups/" {
		t.Errorf("DefinitionPrefix(valid) = %q", got)
	}
	tests := map[string]v1.ResourceDefinitionSpec{
		"built-in group":  {Group: v1.GroupName, Version: "v1", Kind: "ProxyGroup", Plural: "proxygroups"},
		"no dot":          {Group: "networking", Version: "v1", Kind: "ProxyGroup", Plural: "proxygroups"},
		"bad version":     {Group: "networking.io.github.sodinq.territory", Version: "V1", Kind: "ProxyGroup", Plural: "proxygroups"},
		"bad plural":      {Group: "networking.io.github.sodinq.territory", Version: "v1", Kind: "ProxyGroup", Plural: "../x"},
		"bad kind":        {Group: "networking.io.github.sodinq.territory", Version: "v1", Kind: "proxygroup", Plural: "proxygroups"},
		"upper group":     {Group: "Networking.io", Version: "v1", Kind: "ProxyGroup", Plural: "proxygroups"},
		"empty plural":    {Group: "networking.io.github.sodinq.territory", Version: "v1", Kind: "ProxyGroup"},
		"slash in plural": {Group: "networking.io.github.sodinq.territory", Version: "v1", Kind: "ProxyGroup", Plural: "a/b"},
	}
	for name, spec := range tests {
		t.Run(name, func(t *testing.T) {
			if got := DefinitionPrefix(spec); got != "" {
				t.Errorf("DefinitionPrefix(%s) = %q, want empty", name, got)
			}
		})
	}
}

func TestValidateAppliesTheDefinitionSchema(t *testing.T) {
	r := New()
	if err := r.AddDefinition(definition(nil)); err != nil {
		t.Fatalf("AddDefinition: %v", err)
	}
	kind, err := r.Resolve("proxygroups")
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	valid := v1.NewUnstructured("networking.io.github.sodinq.territory/v1", "ProxyGroup")
	valid.Spec = []byte(`{"members":["alice"]}`)
	if err := r.Validate(kind, valid); err != nil {
		t.Errorf("valid object rejected: %v", err)
	}
	invalid := v1.NewUnstructured("networking.io.github.sodinq.territory/v1", "ProxyGroup")
	invalid.Spec = []byte(`{"members":"alice"}`)
	err = r.Validate(kind, invalid)
	if err == nil {
		t.Fatal("invalid object accepted")
	}
	for _, want := range []string{"ProxyGroup", "proxygroups.networking.io.github.sodinq.territory", "spec.members: got string, want array"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error = %q, want it to contain %q", err, want)
		}
	}
	workload, _ := r.Resolve("workloads")
	if err := r.Validate(workload, &v1.Workload{}); err != nil {
		t.Errorf("built-in kind validated against a schema: %v", err)
	}
}

func TestLegacyV1alpha1View(t *testing.T) {
	r := New()
	if !r.Legacy() {
		t.Fatal("New() should serve the legacy view by default")
	}
	canonical, err := r.ByResource(v1.GroupName, v1.Version, "workloads")
	if err != nil {
		t.Fatalf("canonical ByResource: %v", err)
	}
	legacy, err := r.ByResource(v1.GroupName, LegacyVersion, "workloads")
	if err != nil {
		t.Fatalf("legacy ByResource: %v", err)
	}
	if legacy.Version != LegacyVersion || legacy.Kind != v1.KindWorkload || !legacy.Builtin {
		t.Fatalf("legacy kind = %+v", legacy)
	}
	if legacy.Prefix() != canonical.Prefix() {
		t.Fatalf("legacy prefix = %q, canonical = %q", legacy.Prefix(), canonical.Prefix())
	}
	if got := r.PreferredVersion(v1.GroupName); got != v1.Version {
		t.Fatalf("PreferredVersion = %q, want %q", got, v1.Version)
	}
	if kinds := r.ForGroupVersion(v1.GroupName, LegacyVersion); len(kinds) != len(v1.Kinds()) {
		t.Fatalf("ForGroupVersion legacy returned %d kinds, want %d", len(kinds), len(v1.Kinds()))
	}
	if resolved, err := r.Resolve("Workload"); err != nil || resolved.Version != v1.Version {
		t.Fatalf("Resolve returned %q (err %v), want canonical v1", resolved.Version, err)
	}
	if _, err := r.ByResource(v1.GroupName, "v2", "workloads"); err == nil {
		t.Fatal("unknown version resolved")
	}
}

func TestLegacyViewCanBeDisabled(t *testing.T) {
	r := NewWithoutLegacy()
	if r.Legacy() {
		t.Fatal("NewWithoutLegacy still serves the legacy view")
	}
	if _, err := r.ByResource(v1.GroupName, LegacyVersion, "workloads"); !errors.Is(err, ErrUnknownKind) {
		t.Fatalf("legacy ByResource err = %v, want ErrUnknownKind", err)
	}
	if r.HasGroupVersion(v1.GroupName, LegacyVersion) {
		t.Fatal("HasGroupVersion reports the legacy version without the view")
	}
	for _, gv := range r.GroupVersions() {
		if gv.Version == LegacyVersion {
			t.Fatalf("GroupVersions still includes legacy: %+v", r.GroupVersions())
		}
	}
	if got := r.PreferredVersion(v1.GroupName); got != v1.Version {
		t.Fatalf("PreferredVersion = %q, want %q", got, v1.Version)
	}
	if _, err := r.ByResource(v1.GroupName, v1.Version, "workloads"); err != nil {
		t.Fatalf("canonical ByResource: %v", err)
	}
}
