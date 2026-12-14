package apiserver

import (
	"net/http"

	"github.com/sodinq/territory/api/v1alpha1"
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

func (s *Server) handleAPIGroupList(w http.ResponseWriter, _ *http.Request) {
	version := groupVersion{GroupVersion: v1alpha1.GroupVersion, Version: v1alpha1.Version}
	writeJSON(w, http.StatusOK, apiGroupList{
		Kind:       "APIGroupList",
		APIVersion: "v1",
		Groups: []apiGroup{{
			Name:             v1alpha1.GroupName,
			Versions:         []groupVersion{version},
			PreferredVersion: version,
		}},
	})
}

func (s *Server) handleAPIGroup(w http.ResponseWriter, _ *http.Request) {
	version := groupVersion{GroupVersion: v1alpha1.GroupVersion, Version: v1alpha1.Version}
	writeJSON(w, http.StatusOK, apiGroup{
		Name:             v1alpha1.GroupName,
		Versions:         []groupVersion{version},
		PreferredVersion: version,
	})
}

func (s *Server) handleAPIResourceList(w http.ResponseWriter, _ *http.Request) {
	resources := make([]apiResource, 0, len(v1alpha1.Kinds()))
	for _, kind := range v1alpha1.Kinds() {
		resource := apiResource{
			Name:              kind.Plural,
			SingularName:      kind.Singular,
			Kind:              kind.Kind,
			Namespaced:        kind.Scope == v1alpha1.ScopeNamespaced,
			ShortNames:        kind.ShortNames,
			Verbs:             []string{"get", "list", "watch", "create", "update", "delete"},
			StatusSubresource: kind.StatusSubresource,
		}
		resources = append(resources, resource)
		if kind.StatusSubresource {
			resources = append(resources, apiResource{
				Name:         kind.Plural + "/status",
				SingularName: "",
				Kind:         kind.Kind,
				Namespaced:   kind.Scope == v1alpha1.ScopeNamespaced,
				Verbs:        []string{"get", "update"},
			})
		}
	}
	writeJSON(w, http.StatusOK, apiResourceList{
		Kind:         "APIResourceList",
		APIVersion:   "v1",
		GroupVersion: v1alpha1.GroupVersion,
		Resources:    resources,
	})
}

// serverVersion is the response of GET /version, matching the fields the
// Kubernetes /version endpoint exposes so that generic tooling can parse
// it while territory-specific build data rides along.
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
		Minor:      "1",
		GitVersion: info.Version,
		GitCommit:  info.GitCommit,
		BuildDate:  info.BuildDate,
		GoVersion:  info.GoVersion,
		Platform:   info.Platform,
	}
}
