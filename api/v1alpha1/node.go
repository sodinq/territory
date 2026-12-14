package v1alpha1

type Node struct {
	TypeMeta   `json:",inline"`
	ObjectMeta `json:"metadata"`
	Spec       NodeSpec   `json:"spec"`
	Status     NodeStatus `json:"status,omitempty"`
}

type NodeList struct {
	TypeMeta `json:",inline"`
	Items    []Node `json:"items"`
}

type NodeSpec struct {
	Region        string       `json:"region,omitempty"`
	Zone          string       `json:"zone,omitempty"`
	Capacity      NodeCapacity `json:"capacity"`
	Unschedulable bool         `json:"unschedulable,omitzero"`
	// Informational: the control plane never dials a node.
	Address string `json:"address,omitempty"`
	// Silence tolerated before the node is marked NotReady; 0 means 40s.
	LeaseDurationSeconds int32 `json:"leaseDurationSeconds,omitzero"`
}

type NodeCapacity struct {
	CPUMillicores int64 `json:"cpuMillicores,omitzero"`
	MemoryBytes   int64 `json:"memoryBytes,omitzero"`
	DiskBytes     int64 `json:"diskBytes,omitzero"`
	MaxWorkloads  int32 `json:"maxWorkloads,omitzero"`
}

type NodePhase string

const (
	NodePhasePending  NodePhase = "Pending"
	NodePhaseReady    NodePhase = "Ready"
	NodePhaseNotReady NodePhase = "NotReady"
)

type NodeStatus struct {
	Phase              NodePhase    `json:"phase,omitempty"`
	Conditions         []Condition  `json:"conditions,omitempty"`
	Allocatable        NodeCapacity `json:"allocatable,omitempty"`
	Allocated          NodeCapacity `json:"allocated,omitempty"`
	RunningAllocations int32        `json:"runningAllocations,omitzero"`
	Agent              AgentInfo    `json:"agent,omitempty"`
	LastHeartbeatTime  *Timestamp   `json:"lastHeartbeatTime,omitempty"`
	ObservedGeneration int64        `json:"observedGeneration,omitzero"`
}

type AgentInfo struct {
	Version      string     `json:"version,omitempty"`
	OS           string     `json:"os,omitempty"`
	Arch         string     `json:"arch,omitempty"`
	JavaVersions []string   `json:"javaVersions,omitempty"`
	Runtimes     []string   `json:"runtimes,omitempty"`
	StartedAt    *Timestamp `json:"startedAt,omitempty"`
}

// Lease is stored separately so a frequent heartbeat never rewrites status.
type Lease struct {
	HolderIdentity  string     `json:"holderIdentity"`
	RenewTime       *Timestamp `json:"renewTime"`
	DurationSeconds int32      `json:"durationSeconds"`
}
