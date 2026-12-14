package v1alpha1

// Only a hash is stored: the plaintext token is shown once, at creation.
type BootstrapToken struct {
	TypeMeta   `json:",inline"`
	ObjectMeta `json:"metadata"`
	Spec       BootstrapTokenSpec   `json:"spec"`
	Status     BootstrapTokenStatus `json:"status,omitempty"`
}

type BootstrapTokenList struct {
	TypeMeta `json:",inline"`
	Items    []BootstrapToken `json:"items"`
}

type BootstrapTokenUsage string

const (
	UsageJoinAgent        BootstrapTokenUsage = "join-agent"
	UsageJoinControlPlane BootstrapTokenUsage = "join-control-plane"
)

type BootstrapTokenSpec struct {
	TokenHash   string                `json:"tokenHash"`
	Description string                `json:"description,omitempty"`
	ExpiresAt   *Timestamp            `json:"expiresAt,omitempty"`
	Usages      []BootstrapTokenUsage `json:"usages,omitempty"`
	NodeName    string                `json:"nodeName,omitempty"`
	NodeLabels  map[string]string     `json:"nodeLabels,omitempty"`
	NodeRegion  string                `json:"nodeRegion,omitempty"`
	NodeZone    string                `json:"nodeZone,omitempty"`
	Revoked     bool                  `json:"revoked,omitempty"`
}

type BootstrapTokenStatus struct {
	UsedBy string     `json:"usedBy,omitempty"`
	UsedAt *Timestamp `json:"usedAt,omitempty"`
	Uses   int32      `json:"uses,omitempty"`
}
