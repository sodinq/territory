package v1

import (
	"fmt"
	"net"
	"net/url"
	"path"
	"regexp"
	"slices"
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
	if strategy := w.Spec.Strategy; strategy != nil {
		if strategy.MaxUnavailable != nil && *strategy.MaxUnavailable < 0 {
			return fmt.Errorf("spec.strategy.maxUnavailable must be >= 0")
		}
		if strategy.MaxSurge != nil && *strategy.MaxSurge < 0 {
			return fmt.Errorf("spec.strategy.maxSurge must be >= 0")
		}
		if strategy.MaxUnavailable != nil && *strategy.MaxUnavailable > 10000 {
			return fmt.Errorf("spec.strategy.maxUnavailable must be <= 10000")
		}
		if strategy.MaxSurge != nil && *strategy.MaxSurge > 10000 {
			return fmt.Errorf("spec.strategy.maxSurge must be <= 10000")
		}
		if strategy.MinReadySeconds < 0 {
			return fmt.Errorf("spec.strategy.minReadySeconds must be >= 0")
		}
	}
	maxUnavailable, maxSurge, _ := w.RolloutSettings()
	if w.Spec.Replicas > 0 && maxUnavailable == 0 && maxSurge == 0 {
		return fmt.Errorf("spec.strategy: maxUnavailable and maxSurge cannot both be 0 when replicas > 0")
	}
	if err := ValidateContentRequirements(w.Spec.Content); err != nil {
		return err
	}
	return ValidateContent(w.Spec.Files, w.Spec.Plugins)
}

const (
	MaxContentEntries     = 128
	MaxInlineContentBytes = 256 << 10
	MaxInlineTotalBytes   = 1 << 20
	MaxRemoteContentBytes = 128 << 20
	MaxContentPathLength  = 512
	MaxContentURLLength   = 2048
)

// ValidateContent checks both content lists and rejects unsafe or conflicting destinations.
func ValidateContent(files, plugins []ContentFile) error {
	if len(files)+len(plugins) > MaxContentEntries {
		return fmt.Errorf("spec.files and spec.plugins allow at most %d entries combined", MaxContentEntries)
	}
	type destination struct {
		label string
		path  string
	}
	seen := make([]destination, 0, len(files)+len(plugins))
	inlineTotal := 0
	check := func(prefix string, entries []ContentFile, plugin bool) error {
		for i, entry := range entries {
			label := fmt.Sprintf("%s[%d]", prefix, i)
			if err := validateContentEntry(entry); err != nil {
				return fmt.Errorf("%s: %w", label, err)
			}
			if entry.Text != "" {
				inlineTotal += len(entry.Text)
				if inlineTotal > MaxInlineTotalBytes {
					return fmt.Errorf("%s: inline content exceeds %d bytes total", label, MaxInlineTotalBytes)
				}
			}
			target := entry.Path
			if plugin {
				target = "plugins/" + target
			}
			for _, previous := range seen {
				if previous.path == target {
					return fmt.Errorf("%s.path %q duplicates %s.path", label, entry.Path, previous.label)
				}
				if strings.HasPrefix(target, previous.path+"/") || strings.HasPrefix(previous.path, target+"/") {
					return fmt.Errorf("%s.path %q collides with file or directory %s.path %q", label, entry.Path, previous.label, previous.path)
				}
			}
			seen = append(seen, destination{label: label, path: target})
		}
		return nil
	}
	if err := check("spec.files", files, false); err != nil {
		return err
	}
	return check("spec.plugins", plugins, true)
}

func validateContentEntry(entry ContentFile) error {
	if err := ValidateContentPath(entry.Path); err != nil {
		return fmt.Errorf("path %q: %w", entry.Path, err)
	}
	if len(entry.Path) > MaxContentPathLength {
		return fmt.Errorf("path is longer than %d characters", MaxContentPathLength)
	}
	hasURL := entry.URL != ""
	hasText := entry.Text != ""
	switch {
	case hasURL && hasText:
		return fmt.Errorf("specify either url or text, not both")
	case !hasURL && !hasText:
		return fmt.Errorf("url or text is required")
	}
	if hasText {
		if len(entry.Text) > MaxInlineContentBytes {
			return fmt.Errorf("text is larger than %d bytes", MaxInlineContentBytes)
		}
	} else {
		if len(entry.URL) > MaxContentURLLength {
			return fmt.Errorf("url is longer than %d characters", MaxContentURLLength)
		}
		parsed, err := url.Parse(entry.URL)
		if err != nil || parsed.Scheme == "" || parsed.Host == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.User != nil {
			return fmt.Errorf("url %q must be an absolute http or https URL without credentials", entry.URL)
		}
		if entry.SHA256 == "" && entry.SHA512 == "" {
			return fmt.Errorf("sha256 is required for url entries (or sha512 for provider-resolved content)")
		}
	}
	if entry.SHA256 != "" && !hexDigest.MatchString(entry.SHA256) {
		return fmt.Errorf("sha256 must be 64 lowercase hexadecimal characters")
	}
	if entry.SHA512 != "" && !hexDigest512.MatchString(entry.SHA512) {
		return fmt.Errorf("sha512 must be 128 lowercase hexadecimal characters")
	}
	return nil
}

func ValidateContentPath(name string) error {
	if name == "" {
		return fmt.Errorf("must not be empty")
	}
	if strings.ContainsAny(name, "\\:\x00") {
		return fmt.Errorf("must be a slash-separated relative path without backslashes, colons or NUL")
	}
	if strings.HasPrefix(name, "/") {
		return fmt.Errorf("must be relative")
	}
	for segment := range strings.SplitSeq(name, "/") {
		if segment == "" || segment == "." || segment == ".." {
			return fmt.Errorf("must not contain empty, . or .. path segments")
		}
	}
	if path.Clean(name) != name {
		return fmt.Errorf("must be a clean relative path")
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
	if n.Spec.Address != "" {
		if err := ValidateHostAddress(n.Spec.Address); err != nil {
			return fmt.Errorf("spec.address: %w", err)
		}
	}
	return nil
}

func ValidateHostAddress(address string) error {
	if net.ParseIP(address) != nil {
		return nil
	}
	if err := ValidateName(address); err != nil {
		return fmt.Errorf("address %q must be an IP address or DNS name without a port or scheme", address)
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
	return ValidateContent(a.Spec.Files, a.Spec.Plugins)
}

var roleVerbs = []string{"get", "list", "watch", "create", "update", "delete", "*"}

var roleMutatingVerbs = []string{"create", "update", "delete", "*"}

func ValidateRoleName(name string) error {
	if err := ValidateName(name); err != nil {
		return err
	}
	if name == "system:masters" || strings.HasPrefix(name, "system:") {
		return fmt.Errorf("role name %q is reserved for built-in identities", name)
	}
	return nil
}

func (r *Role) Validate() error {
	if err := ValidateObjectMeta(&r.ObjectMeta); err != nil {
		return err
	}
	if err := ValidateRoleName(r.ObjectMeta.Name); err != nil {
		return err
	}
	if len(r.Spec.Rules) == 0 {
		return fmt.Errorf("spec.rules must declare at least one rule")
	}
	for i, rule := range r.Spec.Rules {
		if len(rule.Verbs) == 0 {
			return fmt.Errorf("spec.rules[%d].verbs must not be empty", i)
		}
		if len(rule.Kinds) == 0 {
			return fmt.Errorf("spec.rules[%d].kinds must not be empty", i)
		}
		for _, verb := range rule.Verbs {
			if !slices.Contains(roleVerbs, verb) {
				return fmt.Errorf("spec.rules[%d].verbs: %q is not one of get, list, watch, create, update, delete, *", i, verb)
			}
		}
		if ruleGrantsWrite(rule) {
			for _, kind := range rule.Kinds {
				switch kind {
				case "*":
					return fmt.Errorf("spec.rules[%d]: wildcard kind with write verbs is not allowed; list kinds explicitly", i)
				case KindRole:
					return fmt.Errorf("spec.rules[%d]: roles may not grant write access to Role objects", i)
				case KindBootstrapToken:
					return fmt.Errorf("spec.rules[%d]: roles may not grant write access to BootstrapToken objects; only cluster-admin certificates may issue credentials", i)
				case KindAuditRecord:
					return fmt.Errorf("spec.rules[%d]: audit records are append-only and cannot be written by a role", i)
				}
			}
		}
		if slices.Contains(rule.Kinds, "") {
			return fmt.Errorf("spec.rules[%d].kinds must not contain an empty kind", i)
		}
		for _, pattern := range rule.Names {
			if pattern == "" {
				return fmt.Errorf("spec.rules[%d].names must not contain an empty pattern", i)
			}
			if _, err := path.Match(pattern, ""); err != nil {
				return fmt.Errorf("spec.rules[%d].names: invalid pattern %q: %v", i, pattern, err)
			}
		}
	}
	return nil
}

func ruleGrantsWrite(rule RoleRule) bool {
	for _, verb := range rule.Verbs {
		if slices.Contains(roleMutatingVerbs, verb) {
			return true
		}
	}
	return false
}

var (
	hexDigest    = regexp.MustCompile(`^[0-9a-f]{64}$`)
	hexDigest512 = regexp.MustCompile(`^[0-9a-f]{128}$`)
)

func (s *WorldSnapshot) Validate() error {
	if err := ValidateObjectMeta(&s.ObjectMeta); err != nil {
		return err
	}
	if err := ValidateName(s.Spec.WorkloadName); err != nil {
		return fmt.Errorf("spec.workloadName: %w", err)
	}
	if s.Spec.Ordinal < 0 {
		return fmt.Errorf("spec.ordinal must be >= 0")
	}
	if !hexDigest.MatchString(s.Spec.SHA256) {
		return fmt.Errorf("spec.sha256 must be 64 lowercase hex characters")
	}
	if s.Spec.SizeBytes <= 0 {
		return fmt.Errorf("spec.sizeBytes must be > 0")
	}
	if len(s.Spec.Format) > 32 || strings.ContainsAny(s.Spec.Format, "/\\") {
		return fmt.Errorf("spec.format %q is not a simple format name", s.Spec.Format)
	}
	if len(s.Spec.Reason) > 64 {
		return fmt.Errorf("spec.reason is longer than 64 characters")
	}
	return nil
}
