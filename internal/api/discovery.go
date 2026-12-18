package api

import (
	"cmp"
	"net/http"
	"slices"

	"github.com/sodinq/territory/api/v1"
	"github.com/sodinq/territory/internal/registry"
	"github.com/sodinq/territory/internal/version"
)

type apiGroup struct {
	Name             string         `json:"name"`
	Versions         []groupVersion `json:"versions"`
	PreferredVersion groupVersion   `json:"preferredVersion"`
}

type groupVersion struct {
	GroupVersion string `json:"groupVersion"`
	Version      string `json:"version"`
	Deprecated   bool   `json:"deprecated,omitempty"`
}

type apiGroupList struct {
	Kind       string     `json:"kind"`
	APIVersion string     `json:"apiVersion"`
	Groups     []apiGroup `json:"groups"`
}

type apiResource struct {
	Name              string   `json:"name"`
	SingularName      string   `json:"singularName"`
	Kind              string   `json:"kind"`
	Namespaced        bool     `json:"namespaced"`
	ShortNames        []string `json:"shortNames,omitempty"`
	Verbs             []string `json:"verbs"`
	StatusSubresource bool     `json:"statusSubresource,omitempty"`
}

type apiResourceList struct {
	Kind         string        `json:"kind"`
	APIVersion   string        `json:"apiVersion"`
	GroupVersion string        `json:"groupVersion"`
	Resources    []apiResource `json:"resources"`
}

// apiGroups groups the served versions by group, versions sorted: the last
// version of a group is its preferred one.
func (s *Server) apiGroups() []apiGroup {
	byGroup := map[string][]groupVersion{}
	reg := s.opts.Resources.Registry()
	for _, gv := range reg.GroupVersions() {
		byGroup[gv.Group] = append(byGroup[gv.Group], groupVersion{
			GroupVersion: gv.String(),
			Version:      gv.Version,
			Deprecated:   gv.Group == v1.GroupName && gv.Version == registry.LegacyVersion,
		})
	}
	names := make([]string, 0, len(byGroup))
	for name := range byGroup {
		names = append(names, name)
	}
	slices.Sort(names)
	groups := make([]apiGroup, 0, len(names))
	for _, name := range names {
		versions := byGroup[name]
		slices.SortFunc(versions, func(a, b groupVersion) int { return cmp.Compare(a.Version, b.Version) })
		preferred := groupVersion{GroupVersion: name + "/" + reg.PreferredVersion(name), Version: reg.PreferredVersion(name)}
		groups = append(groups, apiGroup{
			Name:             name,
			Versions:         versions,
			PreferredVersion: preferred,
		})
	}
	return groups
}

func (s *Server) handleAPIGroupList(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, apiGroupList{
		Kind:       "APIGroupList",
		APIVersion: "v1",
		Groups:     s.apiGroups(),
	})
}

func (s *Server) handleAPIGroup(w http.ResponseWriter, r *http.Request) {
	group := r.PathValue("group")
	for _, candidate := range s.apiGroups() {
		if candidate.Name == group {
			writeJSON(w, http.StatusOK, candidate)
			return
		}
	}
	writeError(w, newError(http.StatusNotFound, reasonNotFound, "unknown API group "+group, nil))
}

func (s *Server) handleAPIResourceList(w http.ResponseWriter, r *http.Request) {
	group, version := r.PathValue("group"), r.PathValue("version")
	kinds := s.opts.Resources.Registry().ForGroupVersion(group, version)
	if len(kinds) == 0 {
		writeError(w, newError(http.StatusNotFound, reasonNotFound, "unknown group/version "+group+"/"+version, nil))
		return
	}
	resources := make([]apiResource, 0, len(kinds))
	for _, kind := range kinds {
		resources = append(resources, discoveryResource(kind))
		if kind.StatusSubresource {
			resources = append(resources, apiResource{
				Name:         kind.Plural + "/status",
				SingularName: "",
				Kind:         kind.Kind,
				Namespaced:   kind.ScopeNamespaced(),
				Verbs:        []string{"get", "update"},
			})
		}
	}
	writeJSON(w, http.StatusOK, apiResourceList{
		Kind:         "APIResourceList",
		APIVersion:   "v1",
		GroupVersion: group + "/" + version,
		Resources:    resources,
	})
}

func discoveryResource(kind registry.Kind) apiResource {
	return apiResource{
		Name:              kind.Plural,
		SingularName:      kind.Singular,
		Kind:              kind.Kind,
		Namespaced:        kind.ScopeNamespaced(),
		ShortNames:        kind.ShortNames,
		Verbs:             []string{"get", "list", "watch", "create", "update", "delete"},
		StatusSubresource: kind.StatusSubresource,
	}
}

type serverVersion struct {
	Major      string `json:"major"`
	Minor      string `json:"minor"`
	GitVersion string `json:"gitVersion"`
	GitCommit  string `json:"gitCommit"`
	BuildDate  string `json:"buildDate"`
	GoVersion  string `json:"goVersion"`
	Platform   string `json:"platform"`
}

func buildServerVersion() serverVersion {
	info := version.Get()
	return serverVersion{
		Major:      "0",
		Minor:      "2",
		GitVersion: info.Version,
		GitCommit:  info.GitCommit,
		BuildDate:  info.BuildDate,
		GoVersion:  info.GoVersion,
		Platform:   info.Platform,
	}
}
