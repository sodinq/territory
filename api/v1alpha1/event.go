package v1alpha1

import "fmt"

// Event is one thing a controller or the control plane noticed about an
// object: scheduled, unschedulable, node lost, failed. Events are best-effort
// history, not state: nothing reconciles from them, and `trctl get events`
// reads them the way `kubectl get events` does.
type Event struct {
	TypeMeta   `json:",inline"`
	ObjectMeta `json:"metadata"`
	// InvolvedObject is what the event is about.
	InvolvedObject ObjectReference `json:"involvedObject"`
	// Type is Normal or Warning.
	Type EventType `json:"type"`
	// Reason is a short machine-readable cause, e.g. "Scheduled".
	Reason string `json:"reason"`
	// Message is the human-readable detail.
	Message string `json:"message"`
	// Source names the component that reported it, e.g. "workload-controller".
	Source string `json:"source,omitempty"`
	// Count is how many times the same thing happened; repeats are coalesced
	// into one event rather than flooding the store.
	Count int32 `json:"count,omitempty"`
	// FirstTimestamp and LastTimestamp bound the run of occurrences.
	FirstTimestamp *Timestamp `json:"firstTimestamp,omitempty"`
	LastTimestamp  *Timestamp `json:"lastTimestamp,omitempty"`
}

type EventList struct {
	TypeMeta `json:",inline"`
	Items    []Event `json:"items"`
}

// EventType separates routine observations from things worth looking at.
type EventType string

const (
	// EventNormal is a routine lifecycle step.
	EventNormal EventType = "Normal"
	// EventWarning is something that needs attention.
	EventWarning EventType = "Warning"
)

// ObjectReference points at the object an event is about.
type ObjectReference struct {
	// Kind is the resource kind, e.g. "Workload".
	Kind string `json:"kind"`
	// Name is the resource name.
	Name string `json:"name"`
}

// GetTypeMeta returns the object's TypeMeta.
func (e *Event) GetTypeMeta() *TypeMeta { return &e.TypeMeta }

// GetObjectMeta returns the object's ObjectMeta.
func (e *Event) GetObjectMeta() *ObjectMeta { return &e.ObjectMeta }

// DeepCopy returns an independent copy of the event.
func (e *Event) DeepCopy() *Event {
	if e == nil {
		return nil
	}
	out := *e
	out.ObjectMeta = *e.ObjectMeta.DeepCopy()
	out.FirstTimestamp = e.FirstTimestamp.DeepCopy()
	out.LastTimestamp = e.LastTimestamp.DeepCopy()
	return &out
}

// DeepCopyObject implements Object.
func (e *Event) DeepCopyObject() Object { return e.DeepCopy() }

// DeepCopy returns an independent copy of the event list.
func (e *EventList) DeepCopy() *EventList {
	if e == nil {
		return nil
	}
	out := &EventList{TypeMeta: e.TypeMeta}
	if e.Items != nil {
		out.Items = make([]Event, len(e.Items))
		for i := range e.Items {
			out.Items[i] = *e.Items[i].DeepCopy()
		}
	}
	return out
}

// DeepCopyObject implements ListObject.
func (e *EventList) DeepCopyObject() ListObject { return e.DeepCopy() }

// GetTypeMeta returns the list's TypeMeta.
func (e *EventList) GetTypeMeta() *TypeMeta { return &e.TypeMeta }

// GetItems returns the list's members as Objects.
func (e *EventList) GetItems() []Object {
	out := make([]Object, len(e.Items))
	for i := range e.Items {
		out[i] = &e.Items[i]
	}
	return out
}

// Validate checks the fields an event cannot do without.
func (e *Event) Validate() error {
	if err := ValidateObjectMeta(&e.ObjectMeta); err != nil {
		return err
	}
	if e.InvolvedObject.Kind == "" || e.InvolvedObject.Name == "" {
		return fmt.Errorf("involvedObject.kind and involvedObject.name are required")
	}
	if e.Reason == "" {
		return fmt.Errorf("reason is required")
	}
	if e.Type != EventNormal && e.Type != EventWarning {
		return fmt.Errorf("type %q must be Normal or Warning", e.Type)
	}
	return nil
}
