// Package extension parses and validates extension.hcl: identity, platform,
// capabilities it provides, capabilities it needs.
package extension

import (
	"fmt"
	"slices"
	"strings"

	"github.com/hashicorp/hcl/v2/hclsimple"

	"github.com/sodinq/territory/api/v1alpha1"
)

const ManifestFileName = "extension.hcl"

const HostAPIVersion = "v1"

type Manifest struct {
	ID           string          `hcl:"id,label"`
	Version      string          `hcl:"version"`
	Platform     string          `hcl:"platform,optional"`
	Entrypoint   string          `hcl:"entrypoint"`
	HostAPI      string          `hcl:"host_api,optional"`
	Capabilities []string        `hcl:"capabilities,optional"`
	Requires     []string        `hcl:"requires,optional"`
	Resources    []ResourceBlock `hcl:"resource,block"`
}

type ResourceBlock struct {
	Group   string `hcl:"group"`
	Version string `hcl:"version"`
	Kind    string `hcl:"kind"`
	Plural  string `hcl:"plural"`
	Scope   string `hcl:"scope,optional"`
}

type file struct {
	Extension Manifest `hcl:"extension,block"`
}

func Load(path string) (*Manifest, error) {
	var parsed file
	if err := hclsimple.DecodeFile(path, nil, &parsed); err != nil {
		return nil, fmt.Errorf("extension: parse %s: %w", path, err)
	}
	if err := parsed.Extension.Validate(); err != nil {
		return nil, fmt.Errorf("extension: %s: %w", path, err)
	}
	return &parsed.Extension, nil
}

// Validate checks the manifest's invariants.
func (m *Manifest) Validate() error {
	if err := v1alpha1.ValidateName(m.ID); err != nil {
		return fmt.Errorf("id: %w", err)
	}
	if strings.TrimSpace(m.Version) == "" {
		return fmt.Errorf("version is required")
	}
	if !slices.Contains([]string{"", "agent", "control-plane"}, m.Platform) {
		return fmt.Errorf("platform %q must be agent or control-plane", m.Platform)
	}
	if strings.TrimSpace(m.Entrypoint) == "" {
		return fmt.Errorf("entrypoint is required")
	}
	if strings.ContainsAny(m.Entrypoint, `/\`) {
		return fmt.Errorf("entrypoint %q must be a file name inside the package, not a path", m.Entrypoint)
	}
	if m.HostAPI != "" && m.HostAPI != HostAPIVersion {
		return fmt.Errorf("host_api %q is not supported by this build (%s)", m.HostAPI, HostAPIVersion)
	}
	for _, capability := range m.Capabilities {
		if strings.TrimSpace(capability) == "" {
			return fmt.Errorf("capabilities must not contain empty entries")
		}
	}
	for _, block := range m.Resources {
		if err := block.validate(); err != nil {
			return err
		}
	}
	return nil
}

func (b ResourceBlock) validate() error {
	if b.Group == "" || b.Version == "" || b.Kind == "" || b.Plural == "" {
		return fmt.Errorf("resource blocks need group, version, kind and plural")
	}
	if err := v1alpha1.ValidateName(b.Plural); err != nil {
		return fmt.Errorf("resource %s: plural: %w", b.Kind, err)
	}
	switch b.Scope {
	case "", string(v1alpha1.ScopeCluster), string(v1alpha1.ScopeNamespaced):
	default:
		return fmt.Errorf("resource %s: scope %q must be Cluster or Namespaced", b.Kind, b.Scope)
	}
	return nil
}

// ToAPI converts the manifest into the API type stored on the Extension
// object, so that the control plane keeps a record of exactly what was
// installed rather than re-reading a repository later.
func (m *Manifest) ToAPI() *v1alpha1.ExtensionManifest {
	platform := v1alpha1.PlatformAgent
	if m.Platform == "control-plane" {
		platform = v1alpha1.PlatformControlPlane
	}
	out := &v1alpha1.ExtensionManifest{
		ID:             m.ID,
		Version:        m.Version,
		Platform:       platform,
		Entrypoint:     m.Entrypoint,
		Capabilities:   slices.Clone(m.Capabilities),
		Requires:       slices.Clone(m.Requires),
		HostAPIVersion: m.HostAPI,
	}
	for _, block := range m.Resources {
		scope := v1alpha1.ScopeCluster
		if block.Scope == string(v1alpha1.ScopeNamespaced) {
			scope = v1alpha1.ScopeNamespaced
		}
		out.Resources = append(out.Resources, v1alpha1.ExtensionResource{
			Group:   block.Group,
			Version: block.Version,
			Kind:    block.Kind,
			Plural:  block.Plural,
			Scope:   scope,
		})
	}
	return out
}

func FromAPI(in *v1alpha1.ExtensionManifest) *Manifest {
	if in == nil {
		return nil
	}
	platform := "agent"
	if in.Platform == v1alpha1.PlatformControlPlane {
		platform = "control-plane"
	}
	out := &Manifest{
		ID:           in.ID,
		Version:      in.Version,
		Platform:     platform,
		Entrypoint:   in.Entrypoint,
		HostAPI:      in.HostAPIVersion,
		Capabilities: slices.Clone(in.Capabilities),
		Requires:     slices.Clone(in.Requires),
	}
	for _, resource := range in.Resources {
		out.Resources = append(out.Resources, ResourceBlock{
			Group:   resource.Group,
			Version: resource.Version,
			Kind:    resource.Kind,
			Plural:  resource.Plural,
			Scope:   string(resource.Scope),
		})
	}
	return out
}

// DecodeString parses a manifest from an in-memory document, for tests and
// for `trctl extension validate`.
func DecodeString(filename string, src []byte) (*Manifest, error) {
	var parsed file
	if err := hclsimple.Decode(filename, src, nil, &parsed); err != nil {
		return nil, fmt.Errorf("extension: parse %s: %w", filename, err)
	}
	if err := parsed.Extension.Validate(); err != nil {
		return nil, fmt.Errorf("extension: %s: %w", filename, err)
	}
	return &parsed.Extension, nil
}
