package v1

type Workload struct {
	TypeMeta   `json:",inline"`
	ObjectMeta `json:"metadata"`
	Spec       WorkloadSpec   `json:"spec"`
	Status     WorkloadStatus `json:"status,omitempty"`
}

type WorkloadList struct {
	TypeMeta `json:",inline"`
	Items    []Workload `json:"items"`
}

type WorkloadSpec struct {
	Runtime              string                          `json:"runtime"`
	RuntimeVersion       string                          `json:"runtimeVersion,omitempty"`
	Replicas             int32                           `json:"replicas"`
	Java                 JavaSpec                        `json:"java,omitempty"`
	Server               ServerSpec                      `json:"server,omitempty"`
	Resources            ResourceRequirements            `json:"resources,omitempty"`
	Scheduling           SchedulingConstraints           `json:"scheduling,omitempty"`
	Restart              RestartPolicy                   `json:"restart,omitempty"`
	Network              NetworkSpec                     `json:"network,omitempty"`
	Extensions           map[string]ExtensionRequirement `json:"extensions,omitempty"`
	Strategy             *RolloutStrategy                `json:"strategy,omitempty"`
	ShutdownGraceSeconds int32                           `json:"shutdownGraceSeconds,omitzero"`
	Files                []ContentFile                   `json:"files,omitempty"`
	Plugins              []ContentFile                   `json:"plugins,omitempty"`
	Content              []ContentRequirement            `json:"content,omitempty"`
}

type ContentFile struct {
	Path   string `json:"path"`
	URL    string `json:"url,omitempty"`
	Text   string `json:"text,omitempty"`
	SHA256 string `json:"sha256,omitempty"`
	SHA512 string `json:"sha512,omitempty"`
}

type ContentRequirement struct {
	Provider string `json:"provider"`
	Kind     string `json:"kind"`
	Name     string `json:"name"`
	Version  string `json:"version"`
}

type RolloutStrategy struct {
	MaxUnavailable  *int32 `json:"maxUnavailable,omitempty"`
	MaxSurge        *int32 `json:"maxSurge,omitempty"`
	MinReadySeconds int32  `json:"minReadySeconds,omitzero"`
}

// RolloutSettings returns the effective budgets: maxUnavailable defaults to
// one; maxSurge and minReadySeconds default to zero.
func (w *Workload) RolloutSettings() (maxUnavailable, maxSurge, minReadySeconds int32) {
	maxUnavailable = 1
	if strategy := w.Spec.Strategy; strategy != nil {
		if strategy.MaxUnavailable != nil {
			maxUnavailable = *strategy.MaxUnavailable
		}
		if strategy.MaxSurge != nil {
			maxSurge = *strategy.MaxSurge
		}
		minReadySeconds = strategy.MinReadySeconds
	}
	return maxUnavailable, maxSurge, minReadySeconds
}

type JavaSpec struct {
	Version string   `json:"version,omitempty"`
	Memory  Quantity `json:"memory,omitempty"`
	Flags   []string `json:"flags,omitempty"`
}

type ServerSpec struct {
	Version    string            `json:"version"`
	Port       int32             `json:"port,omitzero"`
	EULA       bool              `json:"eula,omitzero"`
	MOTD       string            `json:"motd,omitempty"`
	Properties map[string]string `json:"properties,omitempty"`
	WorldName  string            `json:"worldName,omitempty"`
}

type ResourceRequirements struct {
	CPU    Quantity `json:"cpu,omitempty"`
	Memory Quantity `json:"memory,omitempty"`
	Disk   Quantity `json:"disk,omitempty"`
}

type SchedulingConstraints struct {
	NodeSelector map[string]string `json:"nodeSelector,omitempty"`
	NodeName     string            `json:"nodeName,omitempty"`
	Spread       bool              `json:"spread,omitzero"`
	Priority     int32             `json:"priority,omitzero"`
}

type RestartPolicyType string

const (
	RestartAlways    RestartPolicyType = "Always"
	RestartOnFailure RestartPolicyType = "OnFailure"
	RestartNever     RestartPolicyType = "Never"
)

type RestartPolicy struct {
	Policy            RestartPolicyType `json:"policy,omitempty"`
	MaxAttempts       int32             `json:"maxAttempts,omitzero"`
	BackoffSeconds    int32             `json:"backoffSeconds,omitzero"`
	MaxBackoffSeconds int32             `json:"maxBackoffSeconds,omitzero"`
}

type NetworkSpec struct {
	Port       int32  `json:"port,omitzero"`
	Protocol   string `json:"protocol,omitempty"`
	ProxyGroup string `json:"proxyGroup,omitempty"`
}

type ExtensionRequirement struct {
	Version string         `json:"version,omitempty"`
	Config  map[string]any `json:"config,omitempty"`
}

type WorkloadPhase string

const (
	WorkloadPhasePending    WorkloadPhase = "Pending"
	WorkloadPhaseScheduling WorkloadPhase = "Scheduling"
	WorkloadPhaseRunning    WorkloadPhase = "Running"
	WorkloadPhaseDegraded   WorkloadPhase = "Degraded"
	WorkloadPhaseFailed     WorkloadPhase = "Failed"
	WorkloadPhaseStopped    WorkloadPhase = "Stopped"
)

type WorkloadStatus struct {
	Phase              WorkloadPhase `json:"phase,omitempty"`
	ObservedGeneration int64         `json:"observedGeneration,omitzero"`
	Replicas           int32         `json:"replicas,omitzero"`
	ReadyReplicas      int32         `json:"readyReplicas,omitzero"`
	Allocations        []string      `json:"allocations,omitempty"`
	Conditions         []Condition   `json:"conditions,omitempty"`
}
