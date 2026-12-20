package v1

type Allocation struct {
	TypeMeta   `json:",inline"`
	ObjectMeta `json:"metadata"`
	Spec       AllocationSpec   `json:"spec"`
	Status     AllocationStatus `json:"status,omitempty"`
}

type AllocationList struct {
	TypeMeta `json:",inline"`
	Items    []Allocation `json:"items"`
}

type AllocationSpec struct {
	WorkloadName       string                          `json:"workloadName"`
	NodeName           string                          `json:"nodeName"`
	Ordinal            int32                           `json:"ordinal"`
	WorkloadGeneration int64                           `json:"workloadGeneration,omitzero"`
	Runtime            string                          `json:"runtime"`
	RuntimeVersion     string                          `json:"runtimeVersion,omitempty"`
	Java               JavaSpec                        `json:"java,omitempty"`
	Server             ServerSpec                      `json:"server,omitempty"`
	Resources          ResourceRequirements            `json:"resources,omitempty"`
	Network            NetworkSpec                     `json:"network,omitempty"`
	Restart            RestartPolicy                   `json:"restart,omitempty"`
	Extensions         map[string]ExtensionRequirement `json:"extensions,omitempty"`
	Files              []ContentFile                   `json:"files,omitempty"`
	Plugins            []ContentFile                   `json:"plugins,omitempty"`
	Stop               bool                            `json:"stop,omitzero"`
}

const DefaultServerPort int32 = 25565

func (s AllocationSpec) EffectivePort() int32 {
	if s.Server.Port != 0 {
		return s.Server.Port
	}
	if s.Network.Port != 0 {
		return s.Network.Port
	}
	return DefaultServerPort
}

type AllocationPhase string

const (
	AllocationPhasePending     AllocationPhase = "Pending"
	AllocationPhasePreparing   AllocationPhase = "Preparing"
	AllocationPhaseRunning     AllocationPhase = "Running"
	AllocationPhaseTerminating AllocationPhase = "Terminating"
	AllocationPhaseSucceeded   AllocationPhase = "Succeeded"
	AllocationPhaseFailed      AllocationPhase = "Failed"
)

func (p AllocationPhase) Terminal() bool {
	return p == AllocationPhaseSucceeded || p == AllocationPhaseFailed
}

type AllocationStatus struct {
	Phase              AllocationPhase `json:"phase,omitempty"`
	ObservedGeneration int64           `json:"observedGeneration,omitzero"`
	PID                int32           `json:"pid,omitzero"`
	WorkDir            string          `json:"workDir,omitempty"`
	RestartCount       int32           `json:"restartCount,omitzero"`
	StartedAt          *Timestamp      `json:"startedAt,omitempty"`
	LastExitCode       int32           `json:"lastExitCode,omitzero"`
	LastExitReason     string          `json:"lastExitReason,omitempty"`
	Conditions         []Condition     `json:"conditions,omitempty"`
	AgentMessage       string          `json:"agentMessage,omitempty"`
	// Empty until the node address and port are known.
	Endpoint               string `json:"endpoint,omitempty"`
	RestoredSnapshot       string `json:"restoredSnapshot,omitempty"`
	RestoredSnapshotSource string `json:"restoredSnapshotSource,omitempty"`
	FreshWorld             bool   `json:"freshWorld,omitempty"`
}
