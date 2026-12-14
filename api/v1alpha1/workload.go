package v1alpha1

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
	Runtime        string                          `json:"runtime"`
	RuntimeVersion string                          `json:"runtimeVersion,omitempty"`
	Replicas       int32                           `json:"replicas"`
	Java           JavaSpec                        `json:"java,omitempty"`
	Server         ServerSpec                      `json:"server,omitempty"`
	Resources      ResourceRequirements            `json:"resources,omitempty"`
	Scheduling     SchedulingConstraints           `json:"scheduling,omitempty"`
	Restart        RestartPolicy                   `json:"restart,omitempty"`
	Network        NetworkSpec                     `json:"network,omitempty"`
	Extensions     map[string]ExtensionRequirement `json:"extensions,omitempty"`
	// Zero means the supervisor default (30s).
	ShutdownGraceSeconds int32 `json:"shutdownGraceSeconds,omitempty"`
}

type JavaSpec struct {
	Version string   `json:"version,omitempty"`
	Memory  Quantity `json:"memory,omitempty"`
	Flags   []string `json:"flags,omitempty"`
}

type ServerSpec struct {
	Version string `json:"version"`
	// Zero means the runtime default (25565).
	Port       int32             `json:"port,omitempty"`
	EULA       bool              `json:"eula,omitempty"`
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
	Spread       bool              `json:"spread,omitempty"`
	// Reserved; 0.1 schedules in creation order.
	Priority int32 `json:"priority,omitempty"`
}

type RestartPolicyType string

const (
	RestartAlways    RestartPolicyType = "Always"
	RestartOnFailure RestartPolicyType = "OnFailure"
	RestartNever     RestartPolicyType = "Never"
)

type RestartPolicy struct {
	Policy RestartPolicyType `json:"policy,omitempty"`
	// Zero means unlimited attempts.
	MaxAttempts       int32 `json:"maxAttempts,omitempty"`
	BackoffSeconds    int32 `json:"backoffSeconds,omitempty"`
	MaxBackoffSeconds int32 `json:"maxBackoffSeconds,omitempty"`
}

type NetworkSpec struct {
	// Zero means the runtime picks a port.
	Port       int32  `json:"port,omitempty"`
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
	ObservedGeneration int64         `json:"observedGeneration,omitempty"`
	Replicas           int32         `json:"replicas,omitempty"`
	ReadyReplicas      int32         `json:"readyReplicas,omitempty"`
	Allocations        []string      `json:"allocations,omitempty"`
	Conditions         []Condition   `json:"conditions,omitempty"`
}
