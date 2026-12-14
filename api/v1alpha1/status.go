package v1alpha1

import (
	"bytes"
	"encoding/json"
)

type StatusCarrier interface {
	Object
	StatusJSON() ([]byte, error)
	SetStatusJSON(data []byte) error
}

func AsStatusCarrier(obj Object) (StatusCarrier, bool) {
	carrier, ok := obj.(StatusCarrier)
	return carrier, ok
}

func unmarshalStatus[T any](data []byte, dst *T) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		var zero T
		*dst = zero
		return nil
	}
	return json.Unmarshal(trimmed, dst)
}

func (in *Node) StatusJSON() ([]byte, error) { return json.Marshal(in.Status) }

func (in *Node) SetStatusJSON(data []byte) error { return unmarshalStatus(data, &in.Status) }

func (in *Workload) StatusJSON() ([]byte, error) { return json.Marshal(in.Status) }

func (in *Workload) SetStatusJSON(data []byte) error { return unmarshalStatus(data, &in.Status) }

func (in *Allocation) StatusJSON() ([]byte, error) { return json.Marshal(in.Status) }

func (in *Allocation) SetStatusJSON(data []byte) error { return unmarshalStatus(data, &in.Status) }

func (in *BootstrapToken) StatusJSON() ([]byte, error) { return json.Marshal(in.Status) }

func (in *BootstrapToken) SetStatusJSON(data []byte) error {
	return unmarshalStatus(data, &in.Status)
}

func (in *Extension) StatusJSON() ([]byte, error) { return json.Marshal(in.Status) }

func (in *Extension) SetStatusJSON(data []byte) error { return unmarshalStatus(data, &in.Status) }

func (in *ResourceDefinition) StatusJSON() ([]byte, error) { return json.Marshal(in.Status) }

func (in *ResourceDefinition) SetStatusJSON(data []byte) error {
	return unmarshalStatus(data, &in.Status)
}
