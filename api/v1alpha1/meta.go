// Package v1alpha1 holds the territory resource types. Pure data: no I/O and
// no dependencies outside the standard library.
//
// Spec and status are separate documents in etcd (see internal/storage), which
// is why each type implements StatusCarrier.
package v1alpha1

import (
	"encoding/json"
	"fmt"
	"time"
)

type TypeMeta struct {
	APIVersion string `json:"apiVersion,omitempty"`
	Kind       string `json:"kind,omitempty"`
}

type OwnerReference struct {
	APIVersion string `json:"apiVersion"`
	Kind       string `json:"kind"`
	Name       string `json:"name"`
	UID        string `json:"uid,omitempty"`
	Controller bool   `json:"controller,omitempty"`
}

type ObjectMeta struct {
	// Name is the resource's identity within its kind. It must be a
	// DNS-1123 subdomain and is immutable.
	Name string `json:"name"`
	// Namespace is reserved for a future namespaced mode; 0.1 is entirely
	// cluster-scoped and leaves this empty.
	Namespace string `json:"namespace,omitempty"`
	// UID is assigned by the API server on creation and never changes.
	UID               string            `json:"uid,omitempty"`
	ResourceVersion   int64             `json:"resourceVersion,omitempty"`
	Generation        int64             `json:"generation,omitempty"`
	Labels            map[string]string `json:"labels,omitempty"`
	Annotations       map[string]string `json:"annotations,omitempty"`
	CreationTimestamp *Timestamp        `json:"creationTimestamp,omitempty"`
	DeletionTimestamp *Timestamp        `json:"deletionTimestamp,omitempty"`
	Finalizers        []string          `json:"finalizers,omitempty"`
	OwnerReferences   []OwnerReference  `json:"ownerReferences,omitempty"`
}

func (m *ObjectMeta) GetName() string {
	if m == nil {
		return ""
	}
	return m.Name
}

func (m *ObjectMeta) GetLabels() map[string]string {
	if m == nil {
		return nil
	}
	return m.Labels
}

func (m *ObjectMeta) HasFinalizer(name string) bool {
	for _, f := range m.Finalizers {
		if f == name {
			return true
		}
	}
	return false
}

func (m *ObjectMeta) AddFinalizer(name string) {
	if !m.HasFinalizer(name) {
		m.Finalizers = append(m.Finalizers, name)
	}
}

func (m *ObjectMeta) RemoveFinalizer(name string) {
	out := m.Finalizers[:0]
	for _, f := range m.Finalizers {
		if f != name {
			out = append(out, f)
		}
	}
	m.Finalizers = out
}

func (m *ObjectMeta) DeletionRequested() bool {
	return m != nil && m.DeletionTimestamp != nil
}

type Timestamp struct {
	time.Time
}

func NewTimestamp(t time.Time) *Timestamp {
	return &Timestamp{Time: t.UTC()}
}

func Now() *Timestamp { return NewTimestamp(time.Now()) }

func (t Timestamp) MarshalJSON() ([]byte, error) {
	if t.Time.IsZero() {
		return []byte("null"), nil
	}
	return json.Marshal(t.UTC().Format(time.RFC3339Nano))
}

func (t *Timestamp) UnmarshalJSON(b []byte) error {
	if string(b) == "null" {
		t.Time = time.Time{}
		return nil
	}
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		return err
	}
	parsed, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return fmt.Errorf("parse timestamp %q: %w", s, err)
	}
	t.Time = parsed.UTC()
	return nil
}

func (t *Timestamp) DeepCopy() *Timestamp {
	if t == nil {
		return nil
	}
	return &Timestamp{Time: t.Time}
}

type LabelSelector struct {
	MatchLabels      map[string]string          `json:"matchLabels,omitempty"`
	MatchExpressions []LabelSelectorRequirement `json:"matchExpressions,omitempty"`
}

type LabelSelectorOperator string

const (
	SelectorOpIn           LabelSelectorOperator = "In"
	SelectorOpNotIn        LabelSelectorOperator = "NotIn"
	SelectorOpExists       LabelSelectorOperator = "Exists"
	SelectorOpDoesNotExist LabelSelectorOperator = "DoesNotExist"
)

type LabelSelectorRequirement struct {
	Key      string                `json:"key"`
	Operator LabelSelectorOperator `json:"operator"`
	Values   []string              `json:"values,omitempty"`
}

func (s *LabelSelector) IsEmpty() bool {
	return s == nil || (len(s.MatchLabels) == 0 && len(s.MatchExpressions) == 0)
}

func (s *LabelSelector) Matches(labels map[string]string) bool {
	if s == nil {
		return true
	}
	for key, want := range s.MatchLabels {
		if labels[key] != want {
			return false
		}
	}
	for _, req := range s.MatchExpressions {
		value, present := labels[req.Key]
		switch req.Operator {
		case SelectorOpIn:
			if !present || !contains(req.Values, value) {
				return false
			}
		case SelectorOpNotIn:
			if present && contains(req.Values, value) {
				return false
			}
		case SelectorOpExists:
			if !present {
				return false
			}
		case SelectorOpDoesNotExist:
			if present {
				return false
			}
		default:
			return false
		}
	}
	return true
}

func contains(values []string, v string) bool {
	for _, candidate := range values {
		if candidate == v {
			return true
		}
	}
	return false
}

type ConditionStatus string

const (
	ConditionTrue    ConditionStatus = "True"
	ConditionFalse   ConditionStatus = "False"
	ConditionUnknown ConditionStatus = "Unknown"
)

type Condition struct {
	Type               string          `json:"type"`
	Status             ConditionStatus `json:"status"`
	Reason             string          `json:"reason,omitempty"`
	Message            string          `json:"message,omitempty"`
	LastTransitionTime *Timestamp      `json:"lastTransitionTime,omitempty"`
	ObservedGeneration int64           `json:"observedGeneration,omitempty"`
}

const (
	ConditionReady          = "Ready"
	ConditionScheduled      = "Scheduled"
	ConditionAgentConnected = "AgentConnected"
)

func SetCondition(conditions []Condition, c Condition) []Condition {
	for i := range conditions {
		if conditions[i].Type != c.Type {
			continue
		}
		if conditions[i].Status == c.Status && c.LastTransitionTime == nil {
			c.LastTransitionTime = conditions[i].LastTransitionTime
		}
		conditions[i] = c
		return conditions
	}
	if c.LastTransitionTime == nil {
		c.LastTransitionTime = Now()
	}
	return append(conditions, c)
}

func GetCondition(conditions []Condition, condType string) (Condition, bool) {
	for _, c := range conditions {
		if c.Type == condType {
			return c, true
		}
	}
	return Condition{}, false
}

func IsConditionTrue(conditions []Condition, condType string) bool {
	c, ok := GetCondition(conditions, condType)
	return ok && c.Status == ConditionTrue
}
