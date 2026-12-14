package v1alpha1

import "fmt"

const (
	GroupName    = "territory.io"
	Version      = "v1alpha1"
	GroupVersion = GroupName + "/" + Version
)

const (
	KindNode               = "Node"
	KindWorkload           = "Workload"
	KindAllocation         = "Allocation"
	KindExtension          = "Extension"
	KindBootstrapToken     = "BootstrapToken"
	KindResourceDefinition = "ResourceDefinition"
)

type Scope string

// Scopes supported by the registry. 0.1 serves cluster-scoped kinds only.
const (
	ScopeCluster    Scope = "Cluster"
	ScopeNamespaced Scope = "Namespaced"
)

type KindInfo struct {
	Kind              string
	Plural            string
	Singular          string
	ShortNames        []string
	Scope             Scope
	StatusSubresource bool
	NewObject         func() Object
	NewList           func() ListObject
}

var kinds = map[string]KindInfo{
	KindNode: {
		Kind:              KindNode,
		Plural:            "nodes",
		Singular:          "node",
		ShortNames:        []string{"no"},
		Scope:             ScopeCluster,
		StatusSubresource: true,
		NewObject:         func() Object { return &Node{} },
		NewList:           func() ListObject { return &NodeList{} },
	},
	KindWorkload: {
		Kind:              KindWorkload,
		Plural:            "workloads",
		Singular:          "workload",
		ShortNames:        []string{"wl"},
		Scope:             ScopeCluster,
		StatusSubresource: true,
		NewObject:         func() Object { return &Workload{} },
		NewList:           func() ListObject { return &WorkloadList{} },
	},
	KindAllocation: {
		Kind:              KindAllocation,
		Plural:            "allocations",
		Singular:          "allocation",
		ShortNames:        []string{"alloc"},
		Scope:             ScopeCluster,
		StatusSubresource: true,
		NewObject:         func() Object { return &Allocation{} },
		NewList:           func() ListObject { return &AllocationList{} },
	},
	KindExtension: {
		Kind:              KindExtension,
		Plural:            "extensions",
		Singular:          "extension",
		ShortNames:        []string{"ext"},
		Scope:             ScopeCluster,
		StatusSubresource: true,
		NewObject:         func() Object { return &Extension{} },
		NewList:           func() ListObject { return &ExtensionList{} },
	},
	KindBootstrapToken: {
		Kind:              KindBootstrapToken,
		Plural:            "bootstraptokens",
		Singular:          "bootstraptoken",
		ShortNames:        []string{"bt"},
		Scope:             ScopeCluster,
		StatusSubresource: false,
		NewObject:         func() Object { return &BootstrapToken{} },
		NewList:           func() ListObject { return &BootstrapTokenList{} },
	},
	KindResourceDefinition: {
		Kind:              KindResourceDefinition,
		Plural:            "resourcedefinitions",
		Singular:          "resourcedefinition",
		ShortNames:        []string{"rd"},
		Scope:             ScopeCluster,
		StatusSubresource: true,
		NewObject:         func() Object { return &ResourceDefinition{} },
		NewList:           func() ListObject { return &ResourceDefinitionList{} },
	},
}

var kindOrder = []string{
	KindNode,
	KindWorkload,
	KindAllocation,
	KindExtension,
	KindBootstrapToken,
	KindResourceDefinition,
}

func Kinds() []KindInfo {
	out := make([]KindInfo, 0, len(kindOrder))
	for _, k := range kindOrder {
		out = append(out, kinds[k])
	}
	return out
}

func LookupKind(name string) (KindInfo, error) {
	if info, ok := kinds[name]; ok {
		return info, nil
	}
	for _, info := range kinds {
		if info.Plural == name || info.Singular == name {
			return info, nil
		}
		for _, short := range info.ShortNames {
			if short == name {
				return info, nil
			}
		}
	}
	return KindInfo{}, fmt.Errorf("unknown kind %q", name)
}

func MustLookupKind(name string) KindInfo {
	info, err := LookupKind(name)
	if err != nil {
		panic(err)
	}
	return info
}
