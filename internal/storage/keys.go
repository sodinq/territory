// Package storage is the persistence boundary. etcd is the only durable store;
// this package fixes the key layout and the Store contract.
//
// Key layout:
package storage

import (
	"fmt"
	"strings"

	"github.com/sodinq/territory/api/v1alpha1"
)

const RootPrefix = "/territory"

type Section string

const (
	SectionObject Section = ""
	SectionStatus Section = "status"
	// SectionLease is the heartbeat document (nodes only).
	SectionLease Section = "lease"
)

func (s Section) String() string {
	if s == SectionObject {
		return "object"
	}
	return string(s)
}

const (
	SystemVersionKey = RootPrefix + "/system/version"
	// SystemConfigKey holds cluster-wide configuration needed before etcd
	// objects exist (join endpoints, default limits).
	SystemConfigKey = RootPrefix + "/system/config"
)

type Ref struct {
	Kind    string
	Name    string
	Section Section
}

func (r Ref) String() string {
	key, err := r.Key()
	if err != nil {
		return fmt.Sprintf("%s/%s(%s)", r.Kind, r.Name, r.Section)
	}
	return key
}

func (r Ref) Key() (string, error) {
	return KeyFor(r.Kind, r.Name, r.Section)
}

type ListRef struct {
	Kind    string
	Section Section
}

func (l ListRef) Prefix() (string, error) {
	return PrefixFor(l.Kind, l.Section)
}

func KeyFor(kind, name string, section Section) (string, error) {
	prefix, err := PrefixFor(kind, section)
	if err != nil {
		return "", err
	}
	if err := v1alpha1.ValidateName(name); err != nil {
		return "", fmt.Errorf("storage: %w", err)
	}
	switch section {
	case SectionObject:
		return prefix + name, nil
	case SectionStatus, SectionLease:
		return prefix + name + "/" + string(section), nil
	default:
		return "", fmt.Errorf("storage: unknown section %q", section)
	}
}

// PrefixFor builds the etcd prefix for a kind, ending in "/".
//
// All sections share the same prefix; the section is expressed by the
// suffix of the key, so callers that list or watch must filter with
// ParseKey.
func PrefixFor(kind string, section Section) (string, error) {
	switch section {
	case SectionObject, SectionStatus, SectionLease:
	default:
		return "", fmt.Errorf("storage: unknown section %q", section)
	}
	info, err := v1alpha1.LookupKind(kind)
	if err != nil {
		return "", fmt.Errorf("storage: %w", err)
	}
	return RootPrefix + "/" + info.Plural + "/", nil
}

func ParseKey(prefix, key string) (name string, section Section, ok bool) {
	rest, found := strings.CutPrefix(key, prefix)
	if !found || rest == "" || strings.HasPrefix(rest, "/") {
		return "", "", false
	}
	parts := strings.Split(rest, "/")
	switch len(parts) {
	case 1:
		return parts[0], SectionObject, true
	case 2:
		section := Section(parts[1])
		switch section {
		case SectionStatus, SectionLease:
			return parts[0], section, true
		}
	}
	return "", "", false
}

func DynamicPrefix(group, version, plural string) string {
	return fmt.Sprintf("%s/resources/%s/%s/%s/", RootPrefix, group, version, plural)
}
