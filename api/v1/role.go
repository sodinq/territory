package v1

import "slices"

type Role struct {
	TypeMeta   `json:",inline"`
	ObjectMeta `json:"metadata"`
	Spec       RoleSpec `json:"spec"`
}

type RoleList struct {
	TypeMeta `json:",inline"`
	Items    []Role `json:"items"`
}

type RoleSpec struct {
	Rules []RoleRule `json:"rules"`
}

type RoleRule struct {
	Verbs []string `json:"verbs"`
	Kinds []string `json:"kinds"`
	Names []string `json:"names,omitempty"`
}

const RoleGroupPrefix = "territory:role:"

func RoleGroup(name string) string { return RoleGroupPrefix + name }

func (r *Role) GetTypeMeta() *TypeMeta { return &r.TypeMeta }

func (r *Role) GetObjectMeta() *ObjectMeta { return &r.ObjectMeta }

func (r *Role) DeepCopy() *Role {
	if r == nil {
		return nil
	}
	out := *r
	out.ObjectMeta = *r.ObjectMeta.DeepCopy()
	out.Spec = *r.Spec.DeepCopy()
	return &out
}

func (r *Role) DeepCopyObject() Object { return r.DeepCopy() }

func (r *RoleList) DeepCopy() *RoleList {
	if r == nil {
		return nil
	}
	out := &RoleList{TypeMeta: r.TypeMeta}
	if r.Items != nil {
		out.Items = make([]Role, len(r.Items))
		for i := range r.Items {
			out.Items[i] = *r.Items[i].DeepCopy()
		}
	}
	return out
}

func (r *RoleList) DeepCopyObject() ListObject { return r.DeepCopy() }

func (r *RoleList) GetTypeMeta() *TypeMeta { return &r.TypeMeta }

func (r *RoleList) GetItems() []Object {
	out := make([]Object, len(r.Items))
	for i := range r.Items {
		out[i] = &r.Items[i]
	}
	return out
}

func (r *RoleSpec) DeepCopy() *RoleSpec {
	if r == nil {
		return nil
	}
	out := *r
	if r.Rules != nil {
		out.Rules = make([]RoleRule, len(r.Rules))
		for i := range r.Rules {
			out.Rules[i] = *r.Rules[i].DeepCopy()
		}
	}
	return &out
}

func (r *RoleRule) DeepCopy() *RoleRule {
	if r == nil {
		return nil
	}
	out := *r
	out.Verbs = slices.Clone(r.Verbs)
	out.Kinds = slices.Clone(r.Kinds)
	out.Names = slices.Clone(r.Names)
	return &out
}
