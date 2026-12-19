package v1

import "fmt"

type Event struct {
	TypeMeta       `json:",inline"`
	ObjectMeta     `json:"metadata"`
	InvolvedObject ObjectReference `json:"involvedObject"`
	Type           EventType       `json:"type"`
	Reason         string          `json:"reason"`
	Message        string          `json:"message"`
	Source         string          `json:"source,omitempty"`
	Count          int32           `json:"count,omitempty"`
	FirstTimestamp *Timestamp      `json:"firstTimestamp,omitempty"`
	LastTimestamp  *Timestamp      `json:"lastTimestamp,omitempty"`
}

type EventList struct {
	TypeMeta `json:",inline"`
	Items    []Event `json:"items"`
}

type EventType string

const (
	EventNormal  EventType = "Normal"
	EventWarning EventType = "Warning"
)

type ObjectReference struct {
	Kind string `json:"kind"`
	Name string `json:"name"`
}

func (e *Event) GetTypeMeta() *TypeMeta { return &e.TypeMeta }

func (e *Event) GetObjectMeta() *ObjectMeta { return &e.ObjectMeta }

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

func (e *Event) DeepCopyObject() Object { return e.DeepCopy() }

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

func (e *EventList) DeepCopyObject() ListObject { return e.DeepCopy() }

func (e *EventList) GetTypeMeta() *TypeMeta { return &e.TypeMeta }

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
