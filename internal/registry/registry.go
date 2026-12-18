// Package registry answers what a kind name means. Built-in kinds come from
// api/v1; kinds defined at runtime come from ResourceDefinition objects and
// are stored under their own group's path. The deprecated v1alpha1 view of
// the built-in kinds is served from the same entries unless disabled.
package registry

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/sodinq/territory/api/v1"
	"github.com/sodinq/territory/internal/schema"
	"github.com/sodinq/territory/internal/storage"
)

var ErrUnknownKind = errors.New("registry: unknown kind")

var (
	versionPattern = regexp.MustCompile(`^[a-z][a-z0-9]*$`)
	kindPattern    = regexp.MustCompile(`^[A-Z][A-Za-z0-9]*$`)
	pluralPattern  = regexp.MustCompile(`^[a-z][a-z0-9]*$`)
)

// Kind is one servable resource kind.
type Kind struct {
	Group             string
	Version           string
	Kind              string
	Plural            string
	Singular          string
	ShortNames        []string
	Scope             v1.Scope
	StatusSubresource bool
	Builtin           bool
	Schema            []byte
	NewObject         func() v1.Object
	NewList           func() v1.ListObject
}

func (k Kind) GroupVersion() string { return k.Group + "/" + k.Version }

// ScopeNamespaced reports whether objects of the kind carry a namespace.
func (k Kind) ScopeNamespaced() bool { return k.Scope == v1.ScopeNamespaced }

// Key identifies the kind's HTTP collection and its entry in a registry.
func (k Kind) Key() string { return k.GroupVersion() + "/" + k.Plural }

// Prefix is the record prefix the kind's objects live under.
func (k Kind) Prefix() string {
	if k.Builtin {
		return storage.RootPrefix + "/" + k.Plural + "/"
	}
	return storage.DynamicPrefix(k.Group, k.Version, k.Plural)
}

// DefinitionPrefix is where a definition's instances live, or "" when its
// identity fields could not have produced any (an invalid definition).
// Controllers use it to count instances of a kind the registry no longer
// serves, for example while the definition is terminating.
func DefinitionPrefix(spec v1.ResourceDefinitionSpec) string {
	if spec.Group == v1.GroupName || !strings.Contains(spec.Group, ".") {
		return ""
	}
	if v1.ValidateName(spec.Group) != nil {
		return ""
	}
	if !versionPattern.MatchString(spec.Version) || !pluralPattern.MatchString(spec.Plural) || !kindPattern.MatchString(spec.Kind) {
		return ""
	}
	return storage.DynamicPrefix(spec.Group, spec.Version, spec.Plural)
}

// GroupVersion is one served group/version pair.
type GroupVersion struct {
	Group   string
	Version string
}

func (g GroupVersion) String() string { return g.Group + "/" + g.Version }

type entry struct {
	kind       Kind
	definition string
	validator  *schema.Validator
}

// Registry is safe for concurrent use, so the API server can keep serving
// while definitions are added and removed.
// LegacyVersion is the deprecated version of the built-in group. It is
// served as a view over the v1 entries and removed in the release after 1.0.
const LegacyVersion = "v1alpha1"

type Registry struct {
	mu       sync.RWMutex
	builtins []Kind
	byKey    map[string]*entry
	legacy   bool
}

// New returns a registry holding the built-in kinds, including the deprecated
// v1alpha1 view.
func New() *Registry {
	return newRegistry(true)
}

// NewWithoutLegacy returns a registry that serves only the canonical versions
// of the built-in kinds; v1alpha1 routes and discovery entries disappear.
func NewWithoutLegacy() *Registry {
	return newRegistry(false)
}

func newRegistry(legacy bool) *Registry {
	r := &Registry{byKey: map[string]*entry{}, legacy: legacy}
	for _, info := range v1.Kinds() {
		kind := Kind{
			Group:             v1.GroupName,
			Version:           v1.Version,
			Kind:              info.Kind,
			Plural:            info.Plural,
			Singular:          info.Singular,
			ShortNames:        info.ShortNames,
			Scope:             info.Scope,
			StatusSubresource: info.StatusSubresource,
			Builtin:           true,
			NewObject:         info.NewObject,
			NewList:           info.NewList,
		}
		r.builtins = append(r.builtins, kind)
		r.byKey[kind.Key()] = &entry{kind: kind}
	}
	return r
}

// Legacy returns whether the deprecated v1alpha1 view is served.
func (r *Registry) Legacy() bool { return r.legacy }

// builtinForVersion returns the built-in kinds in the requested version of
// the reserved group, or the stored kinds for any other group/version.
func (r *Registry) builtinsForVersion(version string) ([]Kind, bool) {
	if version != v1.Version && !(r.legacy && version == LegacyVersion) {
		return nil, false
	}
	out := make([]Kind, len(r.builtins))
	for i, kind := range r.builtins {
		kind.Version = version
		out[i] = kind
	}
	return out, true
}

// AddDefinition validates a ResourceDefinition and serves its kind. Adding
// the same definition again replaces the previous entry, so definitions are
// idempotent to sync.
func (r *Registry) AddDefinition(def *v1.ResourceDefinition) error {
	kind, err := kindFromDefinition(def)
	if err != nil {
		return err
	}
	var validator *schema.Validator
	if len(strings.TrimSpace(string(def.Spec.Schema))) > 0 {
		validator, err = schema.Compile(def.Spec.Schema)
		if err != nil {
			return err
		}
	}
	name := def.ObjectMeta.Name
	if name == "" {
		name = kind.Plural + "." + kind.Group
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	for key, existing := range r.byKey {
		if existing.definition == name {
			continue
		}
		_ = key
		if err := collision(kind, existing.kind); err != nil {
			return err
		}
	}
	for key, existing := range r.byKey {
		if existing.definition == name && key != kind.Key() {
			delete(r.byKey, key)
		}
	}
	r.byKey[kind.Key()] = &entry{kind: kind, definition: name, validator: validator}
	return nil
}

// Definitions names the ResourceDefinitions that currently own a kind.
func (r *Registry) Definitions() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	seen := map[string]bool{}
	for _, existing := range r.byKey {
		if existing.definition != "" {
			seen[existing.definition] = true
		}
	}
	out := make([]string, 0, len(seen))
	for name := range seen {
		out = append(out, name)
	}
	slices.Sort(out)
	return out
}

// RemoveDefinition stops serving the kind owned by the named definition.
func (r *Registry) RemoveDefinition(name string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for key, existing := range r.byKey {
		if existing.definition == name {
			delete(r.byKey, key)
		}
	}
}

// Resolve finds a kind by kind name, plural, singular or short name.
func (r *Registry) Resolve(name string) (Kind, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	var matches []Kind
	for _, existing := range r.allLocked() {
		kind := existing.kind
		if kind.Kind == name || kind.Plural == name || kind.Singular == name || slices.Contains(kind.ShortNames, name) {
			matches = append(matches, kind)
		}
	}
	switch len(matches) {
	case 0:
		return Kind{}, fmt.Errorf("%w %q", ErrUnknownKind, name)
	case 1:
		return matches[0], nil
	default:
		return Kind{}, fmt.Errorf("registry: %q is ambiguous: it names %s", name, strings.Join(kindKeys(matches), " and "))
	}
}

// ByResource is the routing lookup: a group, version and plural from a URL.
func (r *Registry) ByResource(group, version, plural string) (Kind, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if group == v1.GroupName {
		if kinds, ok := r.builtinsForVersion(version); ok {
			for _, kind := range kinds {
				if kind.Plural == plural {
					return kind, nil
				}
			}
			return Kind{}, fmt.Errorf("%w %s/%s/%s", ErrUnknownKind, group, version, plural)
		}
	}
	if existing, ok := r.byKey[group+"/"+version+"/"+plural]; ok {
		return existing.kind, nil
	}
	return Kind{}, fmt.Errorf("%w %s/%s/%s", ErrUnknownKind, group, version, plural)
}

// HasGroupVersion reports whether a group/version is served at all.
func (r *Registry) HasGroupVersion(group, version string) bool {
	if group == v1.GroupName {
		_, ok := r.builtinsForVersion(version)
		return ok
	}
	return len(r.ForGroupVersion(group, version)) > 0
}

func (r *Registry) ForGroupVersion(group, version string) []Kind {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if group == v1.GroupName {
		if kinds, ok := r.builtinsForVersion(version); ok {
			return kinds
		}
		return nil
	}
	var out []Kind
	for _, existing := range r.allLocked() {
		if existing.kind.Group == group && existing.kind.Version == version {
			out = append(out, existing.kind)
		}
	}
	return out
}

// Kinds lists every served kind: built-ins in their documented order, then
// runtime kinds sorted by group and kind name.
func (r *Registry) Kinds() []Kind {
	r.mu.RLock()
	defer r.mu.RUnlock()
	all := r.allLocked()
	out := make([]Kind, len(all))
	for i, existing := range all {
		out[i] = existing.kind
	}
	return out
}

// GroupVersions lists every served group/version, sorted, which is also the
// order discovery reports them in.
func (r *Registry) GroupVersions() []GroupVersion {
	seen := map[GroupVersion]bool{}
	for _, kind := range r.Kinds() {
		seen[GroupVersion{Group: kind.Group, Version: kind.Version}] = true
	}
	if r.legacy {
		seen[GroupVersion{Group: v1.GroupName, Version: LegacyVersion}] = true
	}
	out := make([]GroupVersion, 0, len(seen))
	for gv := range seen {
		out = append(out, gv)
	}
	slices.SortFunc(out, func(a, b GroupVersion) int {
		return cmp.Or(cmp.Compare(a.Group, b.Group), cmp.Compare(a.Version, b.Version))
	})
	return out
}

// PreferredVersion picks the canonical version of a group: v1 when served,
// otherwise the last version in sorted order.
func (r *Registry) PreferredVersion(group string) string {
	versions := r.GroupVersions()
	preferred := ""
	for _, gv := range versions {
		if gv.Group != group {
			continue
		}
		if gv.Version == v1.Version {
			return gv.Version
		}
		preferred = gv.Version
	}
	return preferred
}

// Validate checks an object's spec against the schema of the kind that
// defined it. Built-in kinds validate themselves; unknown kinds pass through
// here because the caller has already resolved them.
func (r *Registry) Validate(kind Kind, obj v1.Object) error {
	r.mu.RLock()
	existing, ok := r.byKey[kind.Key()]
	r.mu.RUnlock()
	if !ok || existing.validator == nil {
		return nil
	}
	if err := existing.validator.Validate(specOf(obj)); err != nil {
		return fmt.Errorf("%s does not match the schema in resourcedefinition %q: %w", kind.Kind, existing.definition, err)
	}
	return nil
}

func (r *Registry) allLocked() []*entry {
	builtins := make([]*entry, 0, len(r.builtins))
	for _, kind := range r.builtins {
		builtins = append(builtins, r.byKey[kind.Key()])
	}
	dynamic := make([]*entry, 0, len(r.byKey))
	for _, existing := range r.byKey {
		if !existing.kind.Builtin {
			dynamic = append(dynamic, existing)
		}
	}
	slices.SortFunc(dynamic, func(a, b *entry) int {
		return cmp.Or(
			cmp.Compare(a.kind.Group, b.kind.Group),
			cmp.Compare(a.kind.Kind, b.kind.Kind),
			cmp.Compare(a.kind.Version, b.kind.Version),
		)
	})
	return append(builtins, dynamic...)
}

func collision(candidate, existing Kind) error {
	if existing.Builtin && candidate.Group == v1.GroupName {
		return fmt.Errorf("group %q is reserved for built-in kinds", v1.GroupName)
	}
	for _, pair := range []struct {
		what       string
		ours, them string
	}{
		{"kind", candidate.Kind, existing.Kind},
		{"plural", candidate.Plural, existing.Plural},
		{"singular", candidate.Singular, existing.Singular},
	} {
		if pair.ours == pair.them {
			return fmt.Errorf("%s %q is already served by %s (%s)", pair.what, pair.ours, existing.Kind, existing.Key())
		}
	}
	for _, short := range candidate.ShortNames {
		if short == existing.Kind || short == existing.Plural || short == existing.Singular || slices.Contains(existing.ShortNames, short) {
			return fmt.Errorf("short name %q is already served by %s (%s)", short, existing.Kind, existing.Key())
		}
	}
	for _, short := range existing.ShortNames {
		if short == candidate.Kind || short == candidate.Plural || short == candidate.Singular {
			return fmt.Errorf("%q collides with the short name of %s (%s)", short, existing.Kind, existing.Key())
		}
	}
	return nil
}

func kindFromDefinition(def *v1.ResourceDefinition) (Kind, error) {
	spec := def.Spec
	if spec.Builtin {
		return Kind{}, fmt.Errorf("built-in kinds cannot be redefined")
	}
	if spec.Group == v1.GroupName {
		return Kind{}, fmt.Errorf("group %q is reserved for built-in kinds", v1.GroupName)
	}
	if err := v1.ValidateName(spec.Group); err != nil || !strings.Contains(spec.Group, ".") {
		return Kind{}, fmt.Errorf("spec.group %q must be a DNS subdomain with a dot, e.g. networking.io.github.sodinq.territory", spec.Group)
	}
	if !versionPattern.MatchString(spec.Version) {
		return Kind{}, fmt.Errorf("spec.version %q must be lowercase letters and digits, starting with a letter", spec.Version)
	}
	if !kindPattern.MatchString(spec.Kind) {
		return Kind{}, fmt.Errorf("spec.kind %q must start with an uppercase letter", spec.Kind)
	}
	if !pluralPattern.MatchString(spec.Plural) {
		return Kind{}, fmt.Errorf("spec.plural %q must be lowercase letters and digits", spec.Plural)
	}
	singular := spec.Singular
	if singular == "" {
		singular = strings.ToLower(spec.Kind)
	}
	if !pluralPattern.MatchString(singular) {
		return Kind{}, fmt.Errorf("spec.singular %q must be lowercase letters and digits", singular)
	}
	scope := spec.Scope
	if scope == "" {
		scope = v1.ScopeCluster
	}
	if scope != v1.ScopeCluster {
		return Kind{}, fmt.Errorf("spec.scope %q is not supported: kinds registered at runtime are cluster-scoped", scope)
	}
	if len(strings.TrimSpace(string(spec.Schema))) == 0 {
		return Kind{}, fmt.Errorf("spec.schema is required: a kind must declare which specs it accepts")
	}
	for _, short := range spec.ShortNames {
		if !pluralPattern.MatchString(short) {
			return Kind{}, fmt.Errorf("spec.shortNames %q must be lowercase letters and digits", short)
		}
	}
	groupVersion := spec.Group + "/" + spec.Version
	kindName := spec.Kind
	return Kind{
		Group:             spec.Group,
		Version:           spec.Version,
		Kind:              kindName,
		Plural:            spec.Plural,
		Singular:          singular,
		ShortNames:        slices.Clone(spec.ShortNames),
		Scope:             scope,
		StatusSubresource: spec.StatusSubresource,
		Schema:            slices.Clone(spec.Schema),
		NewObject:         func() v1.Object { return v1.NewUnstructured(groupVersion, kindName) },
		NewList:           func() v1.ListObject { return &v1.UnstructuredList{} },
	}, nil
}

func specOf(obj v1.Object) []byte {
	if unstructured, ok := obj.(*v1.Unstructured); ok {
		return unstructured.Spec
	}
	data, err := json.Marshal(obj)
	if err != nil {
		return nil
	}
	var document struct {
		Spec json.RawMessage `json:"spec"`
	}
	if err := json.Unmarshal(data, &document); err != nil {
		return nil
	}
	return document.Spec
}

func kindKeys(kinds []Kind) []string {
	out := make([]string, len(kinds))
	for i, kind := range kinds {
		out[i] = kind.Key()
	}
	return out
}
