package v1alpha1

import (
	"fmt"
	"regexp"
	"strings"
)

var (
	dns1123Subdomain = regexp.MustCompile(`^[a-z0-9]([-a-z0-9.]*[a-z0-9])?$`)
	labelName        = regexp.MustCompile(`^[A-Za-z0-9]([-A-Za-z0-9_.]*[A-Za-z0-9])?$`)
)

func ValidateName(name string) error {
	if name == "" {
		return fmt.Errorf("name must not be empty")
	}
	if len(name) > 253 {
		return fmt.Errorf("name %q is longer than 253 characters", name)
	}
	if !dns1123Subdomain.MatchString(name) {
		return fmt.Errorf("name %q must be a lowercase DNS-1123 subdomain ([a-z0-9.-], starting and ending alphanumeric)", name)
	}
	return nil
}

func ValidateObjectMeta(meta *ObjectMeta) error {
	if err := ValidateName(meta.Name); err != nil {
		return err
	}
	for key, value := range meta.Labels {
		if err := validateLabelKey(key); err != nil {
			return err
		}
		if len(value) > 63 {
			return fmt.Errorf("label %q: value is longer than 63 characters", key)
		}
	}
	return nil
}

func validateLabelKey(key string) error {
	name := key
	if prefix, rest, found := strings.Cut(key, "/"); found {
		if prefix == "" || len(prefix) > 253 {
			return fmt.Errorf("label %q: invalid prefix", key)
		}
		if err := ValidateName(prefix); err != nil {
			return fmt.Errorf("label %q: invalid prefix: %w", key, err)
		}
		name = rest
	}
	if name == "" || len(name) > 63 {
		return fmt.Errorf("label %q: name must be 1-63 characters", key)
	}
	if !labelName.MatchString(name) {
		return fmt.Errorf("label %q: invalid name %q", key, name)
	}
	return nil
}

func (w *Workload) Validate() error {
	if err := ValidateObjectMeta(&w.ObjectMeta); err != nil {
		return err
	}
	if strings.TrimSpace(w.Spec.Runtime) == "" {
		return fmt.Errorf("spec.runtime is required")
	}
	if w.Spec.Replicas < 0 {
		return fmt.Errorf("spec.replicas must be >= 0, got %d", w.Spec.Replicas)
	}
	if strings.TrimSpace(w.Spec.Server.Version) == "" {
		return fmt.Errorf("spec.server.version is required")
	}
	if port := w.Spec.Server.Port; port < 0 || port > 65535 {
		return fmt.Errorf("spec.server.port must be within 0-65535, got %d", port)
	}
	switch w.Spec.Restart.Policy {
	case "", RestartAlways, RestartOnFailure, RestartNever:
	default:
		return fmt.Errorf("spec.restart.policy %q is not one of Always, OnFailure, Never", w.Spec.Restart.Policy)
	}
	return nil
}

func (n *Node) Validate() error {
	if err := ValidateObjectMeta(&n.ObjectMeta); err != nil {
		return err
	}
	if n.Spec.Capacity.CPUMillicores < 0 || n.Spec.Capacity.MemoryBytes < 0 || n.Spec.Capacity.DiskBytes < 0 {
		return fmt.Errorf("spec.capacity values must not be negative")
	}
	return nil
}

func (e *Extension) Validate() error {
	if err := ValidateObjectMeta(&e.ObjectMeta); err != nil {
		return err
	}
	if strings.TrimSpace(e.Spec.Version) == "" {
		return fmt.Errorf("spec.version is required")
	}
	switch e.Spec.Platform {
	case PlatformAgent, PlatformControlPlane:
	default:
		return fmt.Errorf("spec.platform must be Agent or ControlPlane, got %q", e.Spec.Platform)
	}
	if manifest := e.Spec.Manifest; manifest != nil {
		if manifest.ID != e.ObjectMeta.Name {
			return fmt.Errorf("spec.manifest.id %q does not match metadata.name %q", manifest.ID, e.ObjectMeta.Name)
		}
		if manifest.Version != e.Spec.Version {
			return fmt.Errorf("spec.manifest.version %q does not match spec.version %q", manifest.Version, e.Spec.Version)
		}
	}
	return nil
}

func (a *Allocation) Validate() error {
	if err := ValidateObjectMeta(&a.ObjectMeta); err != nil {
		return err
	}
	if a.Spec.WorkloadName == "" {
		return fmt.Errorf("spec.workloadName is required")
	}
	if a.Spec.NodeName == "" {
		return fmt.Errorf("spec.nodeName is required")
	}
	if a.Spec.Runtime == "" {
		return fmt.Errorf("spec.runtime is required")
	}
	if a.Spec.Ordinal < 0 {
		return fmt.Errorf("spec.ordinal must be >= 0")
	}
	return nil
}
