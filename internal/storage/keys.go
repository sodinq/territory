// Package storage is the persistence boundary. etcd is the only durable store;
// this package fixes the key layout and the Store contract.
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
	SectionLease  Section = "lease"
)

func (s Section) String() string {
	if s == SectionObject {
		return "object"
	}
	return string(s)
}

const (
	SystemVersionKey = RootPrefix + "/system/version"
	SystemConfigKey  = RootPrefix + "/system/config"
)

type Ref struct {
	Kind    string
	Name    string
	Section Section
	// Prefix puts the record under a path other than a built-in kind's, so
	// kinds defined at runtime can live under their own group. Empty falls
	// back to the built-in layout.
	Prefix string
}

func (r Ref) String() string {
	key, err := r.Key()
	if err != nil {
		return fmt.Sprintf("%s/%s(%s)", r.Kind, r.Name, r.Section)
	}
	return key
}

func (r Ref) Key() (string, error) {
	prefix := r.Prefix
	if prefix == "" {
		resolved, err := PrefixFor(r.Kind, r.Section)
		if err != nil {
			return "", err
		}
		prefix = resolved
	}
	return KeyIn(prefix, r.Name, r.Section)
}

type ListRef struct {
	Kind    string
	Section Section
	// Prefix is the same override as on Ref.
	Prefix string
}

func (l ListRef) Path() (string, error) {
	if _, err := checkSection(l.Section); err != nil {
		return "", err
	}
	if l.Prefix != "" {
		return l.Prefix, nil
	}
	return PrefixFor(l.Kind, l.Section)
}

func KeyIn(prefix, name string, section Section) (string, error) {
	if _, err := checkSection(section); err != nil {
		return "", err
	}
	if !strings.HasSuffix(prefix, "/") {
		return "", fmt.Errorf("storage: prefix %q must end with /", prefix)
	}
	if err := v1alpha1.ValidateName(name); err != nil {
		return "", fmt.Errorf("storage: %w", err)
	}
	if section == SectionObject {
		return prefix + name, nil
	}
	return prefix + name + "/" + string(section), nil
}

func KeyFor(kind, name string, section Section) (string, error) {
	prefix, err := PrefixFor(kind, section)
	if err != nil {
		return "", err
	}
	return KeyIn(prefix, name, section)
}

// All sections share the same prefix; the section is expressed by the
// suffix of the key, so callers that list or watch must filter with
// ParseKey.
func PrefixFor(kind string, section Section) (string, error) {
	if _, err := checkSection(section); err != nil {
		return "", err
	}
	info, err := v1alpha1.LookupKind(kind)
	if err != nil {
		return "", fmt.Errorf("storage: %w", err)
	}
	return RootPrefix + "/" + info.Plural + "/", nil
}

func checkSection(section Section) (Section, error) {
	switch section {
	case SectionObject, SectionStatus, SectionLease:
		return section, nil
	default:
		return "", fmt.Errorf("storage: unknown section %q", section)
	}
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
