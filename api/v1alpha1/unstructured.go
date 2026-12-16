package v1alpha1

import (
	"bytes"
	"encoding/json"
	"fmt"
)

// Unstructured is the object of a kind defined at runtime by a
// ResourceDefinition. The envelope is the API's; the spec is whatever the
// definition's schema allows, kept as the bytes the user sent so unknown
// fields survive a round trip.
type Unstructured struct {
	TypeMeta   `json:",inline"`
	ObjectMeta `json:"metadata"`
	Spec       json.RawMessage `json:"spec,omitempty"`
	Status     json.RawMessage `json:"status,omitempty"`
}

type UnstructuredList struct {
	TypeMeta `json:",inline"`
	Items    []Unstructured `json:"items"`
}

func NewUnstructured(apiVersion, kind string) *Unstructured {
	return &Unstructured{TypeMeta: TypeMeta{APIVersion: apiVersion, Kind: kind}}
}

func (u *Unstructured) GetTypeMeta() *TypeMeta { return &u.TypeMeta }

func (u *Unstructured) GetObjectMeta() *ObjectMeta { return &u.ObjectMeta }

func (u *Unstructured) Validate() error {
	if err := ValidateObjectMeta(&u.ObjectMeta); err != nil {
		return err
	}
	if len(bytes.TrimSpace(u.Spec)) > 0 && !json.Valid(u.Spec) {
		return fmt.Errorf("spec is not valid JSON")
	}
	return nil
}

func (u *Unstructured) StatusJSON() ([]byte, error) {
	if len(bytes.TrimSpace(u.Status)) == 0 {
		return []byte("null"), nil
	}
	return append([]byte(nil), u.Status...), nil
}

func (u *Unstructured) SetStatusJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		u.Status = nil
		return nil
	}
	if !json.Valid(trimmed) {
		return fmt.Errorf("status is not valid JSON")
	}
	u.Status = append(json.RawMessage(nil), trimmed...)
	return nil
}

func (u *Unstructured) DeepCopy() *Unstructured {
	if u == nil {
		return nil
	}
	out := new(Unstructured)
	out.TypeMeta = u.TypeMeta
	out.ObjectMeta = *u.ObjectMeta.DeepCopy()
	out.Spec = append(json.RawMessage(nil), u.Spec...)
	out.Status = append(json.RawMessage(nil), u.Status...)
	return out
}

func (u *Unstructured) DeepCopyObject() Object { return u.DeepCopy() }

func (l *UnstructuredList) GetTypeMeta() *TypeMeta { return &l.TypeMeta }

func (l *UnstructuredList) GetItems() []Object {
	out := make([]Object, len(l.Items))
	for i := range l.Items {
		out[i] = &l.Items[i]
	}
	return out
}

func (l *UnstructuredList) DeepCopy() *UnstructuredList {
	if l == nil {
		return nil
	}
	out := &UnstructuredList{TypeMeta: l.TypeMeta}
	out.Items = make([]Unstructured, len(l.Items))
	for i := range l.Items {
		out.Items[i] = *l.Items[i].DeepCopy()
	}
	return out
}

func (l *UnstructuredList) DeepCopyObject() ListObject { return l.DeepCopy() }
