package v1

import "slices"

// Role is a cluster-defined set of permissions. Certificates carry
// `territory:role:<name>` in their organization list; the RBAC authorizer
// consults the Role object named there plus the built-in roles. Rules are
// additive: an identity is allowed when any rule of any of its roles matches.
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

// RoleRule grants verbs on kinds. `*` is a wildcard for verbs and kinds, and
// Names holds glob patterns matched against metadata.name; an empty Names
// list matches every name (including collection verbs like list and watch).
type RoleRule struct {
	Verbs []string `json:"verbs"`
	Kinds []string `json:"kinds"`
	Names []string `json:"names,omitempty"`
}

// RoleGroupPrefix is prepended to a role name to form the certificate
// organization that presents the role to the authorizer.
const RoleGroupPrefix = "territory:role:"

// RoleGroup returns the certificate organization that binds a role name.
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
