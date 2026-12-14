package v1alpha1

import "encoding/json"

// 0.1 stores built-in definitions only; extension-registered kinds are served
// from 0.2.
type ResourceDefinition struct {
	TypeMeta   `json:",inline"`
	ObjectMeta `json:"metadata"`
	Spec       ResourceDefinitionSpec   `json:"spec"`
	Status     ResourceDefinitionStatus `json:"status,omitempty"`
}

type ResourceDefinitionList struct {
	TypeMeta `json:",inline"`
	Items    []ResourceDefinition `json:"items"`
}

type ResourceDefinitionSpec struct {
	Group             string          `json:"group"`
	Version           string          `json:"version"`
	Kind              string          `json:"kind"`
	Plural            string          `json:"plural"`
	Singular          string          `json:"singular,omitempty"`
	ShortNames        []string        `json:"shortNames,omitempty"`
	Scope             Scope           `json:"scope"`
	StatusSubresource bool            `json:"statusSubresource,omitempty"`
	Builtin           bool            `json:"builtin,omitempty"`
	OwnerExtension    string          `json:"ownerExtension,omitempty"`
	Schema            json.RawMessage `json:"schema,omitempty"`
}

type ResourceDefinitionPhase string

const (
	DefinitionPhaseEstablished ResourceDefinitionPhase = "Established"
	DefinitionPhaseTerminating ResourceDefinitionPhase = "Terminating"
)

type ResourceDefinitionStatus struct {
	Phase              ResourceDefinitionPhase `json:"phase,omitempty"`
	ObservedGeneration int64                   `json:"observedGeneration,omitempty"`
	InstanceCount      int32                   `json:"instanceCount,omitempty"`
	Conditions         []Condition             `json:"conditions,omitempty"`
}
