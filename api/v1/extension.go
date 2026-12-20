package v1

type Extension struct {
	TypeMeta   `json:",inline"`
	ObjectMeta `json:"metadata"`
	Spec       ExtensionSpec   `json:"spec"`
	Status     ExtensionStatus `json:"status,omitempty"`
}

type ExtensionList struct {
	TypeMeta `json:",inline"`
	Items    []Extension `json:"items"`
}

type ExtensionPlatform string

const (
	PlatformControlPlane ExtensionPlatform = "ControlPlane"
	PlatformAgent        ExtensionPlatform = "Agent"
)

type ExtensionSpec struct {
	Version        string             `json:"version"`
	Platform       ExtensionPlatform  `json:"platform"`
	Capabilities   []string           `json:"capabilities,omitempty"`
	Manifest       *ExtensionManifest `json:"manifest,omitempty"`
	ExecutablePath string             `json:"executablePath,omitempty"`
	Checksum       string             `json:"checksum,omitempty"`
	Signed         bool               `json:"signed,omitempty"`
	SignerKey      string             `json:"signerKey,omitempty"`
	NodeNames      []string           `json:"nodeNames,omitempty"`
}

type ExtensionManifest struct {
	ID             string              `json:"id"`
	Version        string              `json:"version"`
	Platform       ExtensionPlatform   `json:"platform"`
	Entrypoint     string              `json:"entrypoint"`
	Capabilities   []string            `json:"capabilities,omitempty"`
	Requires       []string            `json:"requires,omitempty"`
	Resources      []ExtensionResource `json:"resources,omitempty"`
	Writes         []string            `json:"writes,omitempty"`
	HostAPIVersion string              `json:"hostApiVersion,omitempty"`
}

type ExtensionResource struct {
	Group   string `json:"group"`
	Version string `json:"version"`
	Kind    string `json:"kind"`
	Plural  string `json:"plural"`
	Scope   Scope  `json:"scope"`
}

type ExtensionPhase string

const (
	ExtensionPhasePending   ExtensionPhase = "Pending"
	ExtensionPhaseInstalled ExtensionPhase = "Installed"
	ExtensionPhaseRunning   ExtensionPhase = "Running"
	ExtensionPhaseDegraded  ExtensionPhase = "Degraded"
	ExtensionPhaseFailed    ExtensionPhase = "Failed"
)

type ExtensionStatus struct {
	Phase              ExtensionPhase `json:"phase,omitempty"`
	ObservedGeneration int64          `json:"observedGeneration,omitzero"`
	InstalledNodes     []string       `json:"installedNodes,omitempty"`
	Conditions         []Condition    `json:"conditions,omitempty"`
	Message            string         `json:"message,omitempty"`
}
