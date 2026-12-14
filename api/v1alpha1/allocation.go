package v1alpha1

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

// AllocationSpec is immutable after creation, except Stop.
type AllocationSpec struct {
	WorkloadName string `json:"workloadName"`
	NodeName     string `json:"nodeName"`
	// Replica index; the allocation is named "<workload>-<ordinal>" so that
	// identity, and therefore the data directory, survives restarts.
	Ordinal            int32                           `json:"ordinal"`
	WorkloadGeneration int64                           `json:"workloadGeneration,omitempty"`
	Runtime            string                          `json:"runtime"`
	RuntimeVersion     string                          `json:"runtimeVersion,omitempty"`
	Java               JavaSpec                        `json:"java,omitempty"`
	Server             ServerSpec                      `json:"server,omitempty"`
	Resources          ResourceRequirements            `json:"resources,omitempty"`
	Network            NetworkSpec                     `json:"network,omitempty"`
	Extensions         map[string]ExtensionRequirement `json:"extensions,omitempty"`
	Stop               bool                            `json:"stop,omitempty"`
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
	ObservedGeneration int64           `json:"observedGeneration,omitempty"`
	PID                int32           `json:"pid,omitempty"`
	WorkDir            string          `json:"workDir,omitempty"`
	RestartCount       int32           `json:"restartCount,omitempty"`
	StartedAt          *Timestamp      `json:"startedAt,omitempty"`
	LastExitCode       int32           `json:"lastExitCode,omitempty"`
	LastExitReason     string          `json:"lastExitReason,omitempty"`
	Conditions         []Condition     `json:"conditions,omitempty"`
	AgentMessage       string          `json:"agentMessage,omitempty"`
}
