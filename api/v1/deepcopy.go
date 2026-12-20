package v1

import (
	"maps"
	"slices"
)

func copyAnyMap(in map[string]any) map[string]any {
	if in == nil {
		return nil
	}
	out := make(map[string]any, len(in))
	for k, v := range in {
		out[k] = copyAnyValue(v)
	}
	return out
}

func copyAnyValue(v any) any {
	switch typed := v.(type) {
	case map[string]any:
		return copyAnyMap(typed)
	case []any:
		out := make([]any, len(typed))
		for i, item := range typed {
			out[i] = copyAnyValue(item)
		}
		return out
	case []string:
		return slices.Clone(typed)
	case map[string]string:
		return maps.Clone(typed)
	default:
		return v
	}
}

func (in *OwnerReference) DeepCopy() *OwnerReference {
	if in == nil {
		return nil
	}
	out := *in
	return &out
}

func (in *ObjectMeta) DeepCopy() *ObjectMeta {
	if in == nil {
		return nil
	}
	out := *in
	out.Labels = maps.Clone(in.Labels)
	out.Annotations = maps.Clone(in.Annotations)
	out.CreationTimestamp = in.CreationTimestamp.DeepCopy()
	out.DeletionTimestamp = in.DeletionTimestamp.DeepCopy()
	out.Finalizers = slices.Clone(in.Finalizers)
	if in.OwnerReferences != nil {
		out.OwnerReferences = make([]OwnerReference, len(in.OwnerReferences))
		for i := range in.OwnerReferences {
			out.OwnerReferences[i] = *in.OwnerReferences[i].DeepCopy()
		}
	}
	return &out
}

func (in *LabelSelector) DeepCopy() *LabelSelector {
	if in == nil {
		return nil
	}
	out := *in
	out.MatchLabels = maps.Clone(in.MatchLabels)
	out.MatchExpressions = slices.Clone(in.MatchExpressions)
	return &out
}

func (in *Condition) DeepCopy() *Condition {
	if in == nil {
		return nil
	}
	out := *in
	out.LastTransitionTime = in.LastTransitionTime.DeepCopy()
	return &out
}

func copyConditions(in []Condition) []Condition {
	if in == nil {
		return nil
	}
	out := make([]Condition, len(in))
	for i := range in {
		out[i] = *in[i].DeepCopy()
	}
	return out
}

func (in *Node) DeepCopy() *Node {
	if in == nil {
		return nil
	}
	out := *in
	out.TypeMeta = in.TypeMeta
	out.ObjectMeta = *in.ObjectMeta.DeepCopy()
	out.Spec = *in.Spec.DeepCopy()
	out.Status = *in.Status.DeepCopy()
	return &out
}

func (in *Node) DeepCopyObject() Object { return in.DeepCopy() }

func (in *NodeList) DeepCopy() *NodeList {
	if in == nil {
		return nil
	}
	out := &NodeList{TypeMeta: in.TypeMeta}
	if in.Items != nil {
		out.Items = make([]Node, len(in.Items))
		for i := range in.Items {
			out.Items[i] = *in.Items[i].DeepCopy()
		}
	}
	return out
}

func (in *NodeList) DeepCopyObject() ListObject { return in.DeepCopy() }

func (in *NodeSpec) DeepCopy() *NodeSpec {
	if in == nil {
		return nil
	}
	out := *in
	return &out
}

func (in *NodeStatus) DeepCopy() *NodeStatus {
	if in == nil {
		return nil
	}
	out := *in
	out.Conditions = copyConditions(in.Conditions)
	out.Agent = *in.Agent.DeepCopy()
	out.LastHeartbeatTime = in.LastHeartbeatTime.DeepCopy()
	return &out
}

func (in *AgentInfo) DeepCopy() *AgentInfo {
	if in == nil {
		return nil
	}
	out := *in
	out.JavaVersions = slices.Clone(in.JavaVersions)
	out.Runtimes = slices.Clone(in.Runtimes)
	out.StartedAt = in.StartedAt.DeepCopy()
	return &out
}

func (in *Lease) DeepCopy() *Lease {
	if in == nil {
		return nil
	}
	out := *in
	out.RenewTime = in.RenewTime.DeepCopy()
	return &out
}

func (in *Workload) DeepCopy() *Workload {
	if in == nil {
		return nil
	}
	out := *in
	out.ObjectMeta = *in.ObjectMeta.DeepCopy()
	out.Spec = *in.Spec.DeepCopy()
	out.Status = *in.Status.DeepCopy()
	return &out
}

func (in *Workload) DeepCopyObject() Object { return in.DeepCopy() }

func (in *WorkloadList) DeepCopy() *WorkloadList {
	if in == nil {
		return nil
	}
	out := &WorkloadList{TypeMeta: in.TypeMeta}
	if in.Items != nil {
		out.Items = make([]Workload, len(in.Items))
		for i := range in.Items {
			out.Items[i] = *in.Items[i].DeepCopy()
		}
	}
	return out
}

func (in *WorkloadList) DeepCopyObject() ListObject { return in.DeepCopy() }

func (in *WorkloadSpec) DeepCopy() *WorkloadSpec {
	if in == nil {
		return nil
	}
	out := *in
	out.Java = *in.Java.DeepCopy()
	out.Server = *in.Server.DeepCopy()
	out.Scheduling = *in.Scheduling.DeepCopy()
	out.Strategy = in.Strategy.DeepCopy()
	if in.Extensions != nil {
		out.Extensions = make(map[string]ExtensionRequirement, len(in.Extensions))
		for name, req := range in.Extensions {
			out.Extensions[name] = *req.DeepCopy()
		}
	}
	out.Files = slices.Clone(in.Files)
	out.Plugins = slices.Clone(in.Plugins)
	out.Content = slices.Clone(in.Content)
	return &out
}

func (in *JavaSpec) DeepCopy() *JavaSpec {
	if in == nil {
		return nil
	}
	out := *in
	out.Flags = slices.Clone(in.Flags)
	return &out
}

func (in *ServerSpec) DeepCopy() *ServerSpec {
	if in == nil {
		return nil
	}
	out := *in
	out.Properties = maps.Clone(in.Properties)
	return &out
}

func (in *SchedulingConstraints) DeepCopy() *SchedulingConstraints {
	if in == nil {
		return nil
	}
	out := *in
	out.NodeSelector = maps.Clone(in.NodeSelector)
	return &out
}

func (in *ExtensionRequirement) DeepCopy() *ExtensionRequirement {
	if in == nil {
		return nil
	}
	out := *in
	out.Config = copyAnyMap(in.Config)
	return &out
}

func (in *WorkloadStatus) DeepCopy() *WorkloadStatus {
	if in == nil {
		return nil
	}
	out := *in
	out.Allocations = slices.Clone(in.Allocations)
	out.Conditions = copyConditions(in.Conditions)
	return &out
}

func (in *Allocation) DeepCopy() *Allocation {
	if in == nil {
		return nil
	}
	out := *in
	out.ObjectMeta = *in.ObjectMeta.DeepCopy()
	out.Spec = *in.Spec.DeepCopy()
	out.Status = *in.Status.DeepCopy()
	return &out
}

func (in *Allocation) DeepCopyObject() Object { return in.DeepCopy() }

func (in *AllocationList) DeepCopy() *AllocationList {
	if in == nil {
		return nil
	}
	out := &AllocationList{TypeMeta: in.TypeMeta}
	if in.Items != nil {
		out.Items = make([]Allocation, len(in.Items))
		for i := range in.Items {
			out.Items[i] = *in.Items[i].DeepCopy()
		}
	}
	return out
}

func (in *AllocationList) DeepCopyObject() ListObject { return in.DeepCopy() }

func (in *AllocationSpec) DeepCopy() *AllocationSpec {
	if in == nil {
		return nil
	}
	out := *in
	out.Java = *in.Java.DeepCopy()
	out.Server = *in.Server.DeepCopy()
	if in.Extensions != nil {
		out.Extensions = make(map[string]ExtensionRequirement, len(in.Extensions))
		for name, req := range in.Extensions {
			out.Extensions[name] = *req.DeepCopy()
		}
	}
	out.Files = slices.Clone(in.Files)
	out.Plugins = slices.Clone(in.Plugins)
	return &out
}

func (in *AllocationStatus) DeepCopy() *AllocationStatus {
	if in == nil {
		return nil
	}
	out := *in
	out.StartedAt = in.StartedAt.DeepCopy()
	out.Conditions = copyConditions(in.Conditions)
	return &out
}

func (in *Extension) DeepCopy() *Extension {
	if in == nil {
		return nil
	}
	out := *in
	out.ObjectMeta = *in.ObjectMeta.DeepCopy()
	out.Spec = *in.Spec.DeepCopy()
	out.Status = *in.Status.DeepCopy()
	return &out
}

func (in *Extension) DeepCopyObject() Object { return in.DeepCopy() }

func (in *ExtensionList) DeepCopy() *ExtensionList {
	if in == nil {
		return nil
	}
	out := &ExtensionList{TypeMeta: in.TypeMeta}
	if in.Items != nil {
		out.Items = make([]Extension, len(in.Items))
		for i := range in.Items {
			out.Items[i] = *in.Items[i].DeepCopy()
		}
	}
	return out
}

func (in *ExtensionList) DeepCopyObject() ListObject { return in.DeepCopy() }

func (in *ExtensionSpec) DeepCopy() *ExtensionSpec {
	if in == nil {
		return nil
	}
	out := *in
	out.Capabilities = slices.Clone(in.Capabilities)
	out.Manifest = in.Manifest.DeepCopy()
	out.NodeNames = slices.Clone(in.NodeNames)
	return &out
}

func (in *ExtensionManifest) DeepCopy() *ExtensionManifest {
	if in == nil {
		return nil
	}
	out := *in
	out.Capabilities = slices.Clone(in.Capabilities)
	out.Requires = slices.Clone(in.Requires)
	out.Resources = slices.Clone(in.Resources)
	return &out
}

func (in *ExtensionStatus) DeepCopy() *ExtensionStatus {
	if in == nil {
		return nil
	}
	out := *in
	out.InstalledNodes = slices.Clone(in.InstalledNodes)
	out.Conditions = copyConditions(in.Conditions)
	return &out
}

func (in *BootstrapToken) DeepCopy() *BootstrapToken {
	if in == nil {
		return nil
	}
	out := *in
	out.ObjectMeta = *in.ObjectMeta.DeepCopy()
	out.Spec = *in.Spec.DeepCopy()
	out.Status = *in.Status.DeepCopy()
	return &out
}

func (in *BootstrapToken) DeepCopyObject() Object { return in.DeepCopy() }

func (in *BootstrapTokenList) DeepCopy() *BootstrapTokenList {
	if in == nil {
		return nil
	}
	out := &BootstrapTokenList{TypeMeta: in.TypeMeta}
	if in.Items != nil {
		out.Items = make([]BootstrapToken, len(in.Items))
		for i := range in.Items {
			out.Items[i] = *in.Items[i].DeepCopy()
		}
	}
	return out
}

func (in *BootstrapTokenList) DeepCopyObject() ListObject { return in.DeepCopy() }

func (in *BootstrapTokenSpec) DeepCopy() *BootstrapTokenSpec {
	if in == nil {
		return nil
	}
	out := *in
	out.ExpiresAt = in.ExpiresAt.DeepCopy()
	out.Usages = slices.Clone(in.Usages)
	out.NodeLabels = maps.Clone(in.NodeLabels)
	return &out
}

func (in *BootstrapTokenStatus) DeepCopy() *BootstrapTokenStatus {
	if in == nil {
		return nil
	}
	out := *in
	out.UsedAt = in.UsedAt.DeepCopy()
	return &out
}

func (in *ResourceDefinition) DeepCopy() *ResourceDefinition {
	if in == nil {
		return nil
	}
	out := *in
	out.ObjectMeta = *in.ObjectMeta.DeepCopy()
	out.Spec = *in.Spec.DeepCopy()
	out.Status = *in.Status.DeepCopy()
	return &out
}

func (in *ResourceDefinition) DeepCopyObject() Object { return in.DeepCopy() }

func (in *ResourceDefinitionList) DeepCopy() *ResourceDefinitionList {
	if in == nil {
		return nil
	}
	out := &ResourceDefinitionList{TypeMeta: in.TypeMeta}
	if in.Items != nil {
		out.Items = make([]ResourceDefinition, len(in.Items))
		for i := range in.Items {
			out.Items[i] = *in.Items[i].DeepCopy()
		}
	}
	return out
}

func (in *ResourceDefinitionList) DeepCopyObject() ListObject { return in.DeepCopy() }

func (in *ResourceDefinitionSpec) DeepCopy() *ResourceDefinitionSpec {
	if in == nil {
		return nil
	}
	out := *in
	out.ShortNames = slices.Clone(in.ShortNames)
	out.Schema = slices.Clone(in.Schema)
	return &out
}

func (in *ResourceDefinitionStatus) DeepCopy() *ResourceDefinitionStatus {
	if in == nil {
		return nil
	}
	out := *in
	out.Conditions = copyConditions(in.Conditions)
	return &out
}

func (in *RolloutStrategy) DeepCopy() *RolloutStrategy {
	if in == nil {
		return nil
	}
	out := *in
	if in.MaxUnavailable != nil {
		value := *in.MaxUnavailable
		out.MaxUnavailable = &value
	}
	if in.MaxSurge != nil {
		value := *in.MaxSurge
		out.MaxSurge = &value
	}
	return &out
}
