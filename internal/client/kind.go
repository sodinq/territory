package client

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
)

var ErrUnknownKind = errors.New("unknown kind")

// Kind is one resource kind the server advertises, from built-in kinds to
// those a ResourceDefinition added at runtime.
type Kind struct {
	Group             string
	Version           string
	Plural            string
	Kind              string
	Singular          string
	ShortNames        []string
	Namespaced        bool
	StatusSubresource bool
}

func (k Kind) GroupVersion() string { return k.Group + "/" + k.Version }

func (k Kind) Path() string {
	return "/apis/" + k.GroupVersion() + "/" + k.Plural
}

type discoveryGroup struct {
	Name             string `json:"name"`
	PreferredVersion struct {
		Version string `json:"version"`
	} `json:"preferredVersion"`
	Versions []struct {
		Version string `json:"version"`
	} `json:"versions"`
}

type discoveryGroupList struct {
	Groups []discoveryGroup `json:"groups"`
}

type discoveryResourceList struct {
	GroupVersion string `json:"groupVersion"`
	Resources    []struct {
		Name              string   `json:"name"`
		SingularName      string   `json:"singularName"`
		Kind              string   `json:"kind"`
		Namespaced        bool     `json:"namespaced"`
		ShortNames        []string `json:"shortNames"`
		StatusSubresource bool     `json:"statusSubresource"`
	} `json:"resources"`
}

// ResolveKind finds a kind by kind name, plural, singular, short name or
// plural.group. The answer comes from the server's discovery documents, so a
// kind registered after this client started is found too: a miss reloads
// discovery once before giving up.
func (c *Client) ResolveKind(ctx context.Context, name string) (Kind, error) {
	c.discoveryMu.Lock()
	defer c.discoveryMu.Unlock()
	if c.kinds == nil {
		if err := c.loadDiscoveryLocked(ctx); err != nil {
			return Kind{}, err
		}
	}
	if kind, ok := c.kinds[name]; ok {
		return kind, nil
	}
	if err := c.loadDiscoveryLocked(ctx); err != nil {
		return Kind{}, err
	}
	if kind, ok := c.kinds[name]; ok {
		return kind, nil
	}
	return Kind{}, fmt.Errorf("%w %q", ErrUnknownKind, name)
}

// ListKinds returns every kind the server serves, in discovery order.
func (c *Client) ListKinds(ctx context.Context) ([]Kind, error) {
	c.discoveryMu.Lock()
	defer c.discoveryMu.Unlock()
	if c.kinds == nil {
		if err := c.loadDiscoveryLocked(ctx); err != nil {
			return nil, err
		}
	}
	return append([]Kind(nil), c.kindList...), nil
}

func (c *Client) loadDiscoveryLocked(ctx context.Context) error {
	body, err := c.do(ctx, http.MethodGet, "/apis", nil)
	if err != nil {
		return err
	}
	var groups discoveryGroupList
	if err := json.Unmarshal(body, &groups); err != nil {
		return fmt.Errorf("client: decode discovery: %w", err)
	}
	kinds := map[string]Kind{}
	var list []Kind
	seenGroupResources := map[string]bool{}
	for _, group := range groups.Groups {
		versions := append([]struct {
			Version string `json:"version"`
		}(nil), group.Versions...)
		if preferred := group.PreferredVersion.Version; preferred != "" {
			// The preferred version goes first so its aliases win and kinds
			// are listed once, even while a deprecated version is served.
			slices.SortStableFunc(versions, func(a, b struct {
				Version string `json:"version"`
			}) int {
				switch {
				case a.Version == preferred:
					return -1
				case b.Version == preferred:
					return 1
				default:
					return 0
				}
			})
		}
		for _, version := range versions {
			body, err := c.do(ctx, http.MethodGet, "/apis/"+group.Name+"/"+version.Version, nil)
			if err != nil {
				return err
			}
			var resources discoveryResourceList
			if err := json.Unmarshal(body, &resources); err != nil {
				return fmt.Errorf("client: decode discovery of %s/%s: %w", group.Name, version.Version, err)
			}
			for _, resource := range resources.Resources {
				// Subresources are listed as "plural/subresource".
				if strings.Contains(resource.Name, "/") {
					continue
				}
				kind := Kind{
					Group:             group.Name,
					Version:           version.Version,
					Plural:            resource.Name,
					Kind:              resource.Kind,
					Singular:          resource.SingularName,
					ShortNames:        resource.ShortNames,
					Namespaced:        resource.Namespaced,
					StatusSubresource: resource.StatusSubresource,
				}
				resourceKey := kind.Group + "/" + kind.Plural
				if !seenGroupResources[resourceKey] {
					seenGroupResources[resourceKey] = true
					list = append(list, kind)
				}
				for _, alias := range kindAliases(kind) {
					if _, exists := kinds[alias]; !exists {
						kinds[alias] = kind
					}
				}
			}
		}
	}
	c.kinds = kinds
	c.kindList = list
	return nil
}

func kindAliases(kind Kind) []string {
	aliases := []string{kind.Plural, kind.Plural + "." + kind.Group, kind.Singular, kind.Kind, strings.ToLower(kind.Kind)}
	return append(aliases, kind.ShortNames...)
}
