// Package v1alpha1 is the deprecated view of the built-in API group.
//
// The canonical types live in api/v1. The shapes of the two versions are
// identical in 1.0; this package aliases the v1 types so callers written
// against the alpha version keep compiling, and holds the explicit
// conversion functions that map documents between the versions.
package v1alpha1

import (
	"time"

	v1 "github.com/sodinq/territory/api/v1"
)

const (
	GroupName    = v1.GroupName
	Version      = v1alpha1Version
	GroupVersion = GroupName + "/" + Version
)

const v1alpha1Version = "v1alpha1"

const (
	ConditionReady             = v1.ConditionReady
	ConditionScheduled         = v1.ConditionScheduled
	ConditionAgentConnected    = v1.ConditionAgentConnected
	KindNode                   = v1.KindNode
	KindWorkload               = v1.KindWorkload
	KindAllocation             = v1.KindAllocation
	KindExtension              = v1.KindExtension
	KindBootstrapToken         = v1.KindBootstrapToken
	KindResourceDefinition     = v1.KindResourceDefinition
	KindEvent                  = v1.KindEvent
	AllocationPhasePending     = v1.AllocationPhasePending
	AllocationPhasePreparing   = v1.AllocationPhasePreparing
	AllocationPhaseRunning     = v1.AllocationPhaseRunning
	AllocationPhaseTerminating = v1.AllocationPhaseTerminating
	AllocationPhaseSucceeded   = v1.AllocationPhaseSucceeded
	AllocationPhaseFailed      = v1.AllocationPhaseFailed
	UsageJoinAgent             = v1.UsageJoinAgent
	UsageJoinControlPlane      = v1.UsageJoinControlPlane
	ConditionTrue              = v1.ConditionTrue
	ConditionFalse             = v1.ConditionFalse
	ConditionUnknown           = v1.ConditionUnknown
	EventNormal                = v1.EventNormal
	EventWarning               = v1.EventWarning
	ExtensionPhasePending      = v1.ExtensionPhasePending
	ExtensionPhaseInstalled    = v1.ExtensionPhaseInstalled
	ExtensionPhaseRunning      = v1.ExtensionPhaseRunning
	ExtensionPhaseDegraded     = v1.ExtensionPhaseDegraded
	ExtensionPhaseFailed       = v1.ExtensionPhaseFailed
	PlatformControlPlane       = v1.PlatformControlPlane
	PlatformAgent              = v1.PlatformAgent
	SelectorOpIn               = v1.SelectorOpIn
	SelectorOpNotIn            = v1.SelectorOpNotIn
	SelectorOpExists           = v1.SelectorOpExists
	SelectorOpDoesNotExist     = v1.SelectorOpDoesNotExist
	NodePhasePending           = v1.NodePhasePending
	NodePhaseReady             = v1.NodePhaseReady
	NodePhaseNotReady          = v1.NodePhaseNotReady
	DefinitionPhaseEstablished = v1.DefinitionPhaseEstablished
	DefinitionPhaseInvalid     = v1.DefinitionPhaseInvalid
	DefinitionPhaseTerminating = v1.DefinitionPhaseTerminating
	RestartAlways              = v1.RestartAlways
	RestartOnFailure           = v1.RestartOnFailure
	RestartNever               = v1.RestartNever
	ScopeCluster               = v1.ScopeCluster
	ScopeNamespaced            = v1.ScopeNamespaced
	WorkloadPhasePending       = v1.WorkloadPhasePending
	WorkloadPhaseScheduling    = v1.WorkloadPhaseScheduling
	WorkloadPhaseRunning       = v1.WorkloadPhaseRunning
	WorkloadPhaseDegraded      = v1.WorkloadPhaseDegraded
	WorkloadPhaseFailed        = v1.WorkloadPhaseFailed
	WorkloadPhaseStopped       = v1.WorkloadPhaseStopped
)

type (
	AgentInfo                = v1.AgentInfo
	Allocation               = v1.Allocation
	AllocationList           = v1.AllocationList
	AllocationPhase          = v1.AllocationPhase
	AllocationSpec           = v1.AllocationSpec
	AllocationStatus         = v1.AllocationStatus
	BootstrapToken           = v1.BootstrapToken
	BootstrapTokenList       = v1.BootstrapTokenList
	BootstrapTokenSpec       = v1.BootstrapTokenSpec
	BootstrapTokenStatus     = v1.BootstrapTokenStatus
	BootstrapTokenUsage      = v1.BootstrapTokenUsage
	Condition                = v1.Condition
	ConditionStatus          = v1.ConditionStatus
	Event                    = v1.Event
	EventList                = v1.EventList
	EventType                = v1.EventType
	Extension                = v1.Extension
	ExtensionList            = v1.ExtensionList
	ExtensionManifest        = v1.ExtensionManifest
	ExtensionPhase           = v1.ExtensionPhase
	ExtensionPlatform        = v1.ExtensionPlatform
	ExtensionRequirement     = v1.ExtensionRequirement
	ExtensionResource        = v1.ExtensionResource
	ExtensionSpec            = v1.ExtensionSpec
	ExtensionStatus          = v1.ExtensionStatus
	JavaSpec                 = v1.JavaSpec
	KindInfo                 = v1.KindInfo
	LabelSelector            = v1.LabelSelector
	LabelSelectorOperator    = v1.LabelSelectorOperator
	LabelSelectorRequirement = v1.LabelSelectorRequirement
	Lease                    = v1.Lease
	ListObject               = v1.ListObject
	NetworkSpec              = v1.NetworkSpec
	Node                     = v1.Node
	NodeCapacity             = v1.NodeCapacity
	NodeList                 = v1.NodeList
	NodePhase                = v1.NodePhase
	NodeSpec                 = v1.NodeSpec
	NodeStatus               = v1.NodeStatus
	Object                   = v1.Object
	ObjectMeta               = v1.ObjectMeta
	ObjectReference          = v1.ObjectReference
	OwnerReference           = v1.OwnerReference
	Quantity                 = v1.Quantity
	ResourceDefinition       = v1.ResourceDefinition
	ResourceDefinitionList   = v1.ResourceDefinitionList
	ResourceDefinitionPhase  = v1.ResourceDefinitionPhase
	ResourceDefinitionSpec   = v1.ResourceDefinitionSpec
	ResourceDefinitionStatus = v1.ResourceDefinitionStatus
	ResourceRequirements     = v1.ResourceRequirements
	RestartPolicy            = v1.RestartPolicy
	RestartPolicyType        = v1.RestartPolicyType
	SchedulingConstraints    = v1.SchedulingConstraints
	Scope                    = v1.Scope
	ServerSpec               = v1.ServerSpec
	StatusCarrier            = v1.StatusCarrier
	Timestamp                = v1.Timestamp
	TypeMeta                 = v1.TypeMeta
	Unstructured             = v1.Unstructured
	UnstructuredList         = v1.UnstructuredList
	Workload                 = v1.Workload
	WorkloadList             = v1.WorkloadList
	WorkloadPhase            = v1.WorkloadPhase
	WorkloadSpec             = v1.WorkloadSpec
	WorkloadStatus           = v1.WorkloadStatus
)

func IsConditionTrue(conditions []Condition, condType string) bool {
	return v1.IsConditionTrue(conditions, condType)
}

func ValidateName(name string) error { return v1.ValidateName(name) }

func ValidateObjectMeta(meta *ObjectMeta) error { return v1.ValidateObjectMeta(meta) }

func GetCondition(conditions []Condition, condType string) (Condition, bool) {
	return v1.GetCondition(conditions, condType)
}

func SetCondition(conditions []Condition, c Condition) []Condition {
	return v1.SetCondition(conditions, c)
}

func Kinds() []KindInfo { return v1.Kinds() }

func LookupKind(name string) (KindInfo, error) { return v1.LookupKind(name) }

func MustLookupKind(name string) KindInfo { return v1.MustLookupKind(name) }

func AsStatusCarrier(obj Object) (StatusCarrier, bool) { return v1.AsStatusCarrier(obj) }

func NewTimestamp(t time.Time) *Timestamp { return v1.NewTimestamp(t) }

func Now() *Timestamp { return v1.Now() }

func NewUnstructured(apiVersion, kind string) *Unstructured {
	return v1.NewUnstructured(apiVersion, kind)
}
