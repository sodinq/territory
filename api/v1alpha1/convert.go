package v1alpha1

import (
	"encoding/json"
	"fmt"

	v1 "github.com/sodinq/territory/api/v1"
)

// ConvertToV1 returns a v1 copy of a legacy built-in object. The schemas are
// identical in 1.0, so the conversion copies the object and stamps the v1
// apiVersion; when a field ever diverges this switch is the one place to
// translate it.
func ConvertToV1(obj v1.Object) (v1.Object, error) {
	if err := checkConvertible(obj); err != nil {
		return nil, err
	}
	out := obj.DeepCopyObject()
	out.GetTypeMeta().APIVersion = v1.GroupVersion
	return out, nil
}

// ConvertFromV1 returns the legacy v1alpha1 view of a v1 built-in object.
func ConvertFromV1(obj v1.Object) (v1.Object, error) {
	if err := checkConvertible(obj); err != nil {
		return nil, err
	}
	out := obj.DeepCopyObject()
	out.GetTypeMeta().APIVersion = GroupVersion
	return out, nil
}

func checkConvertible(obj v1.Object) error {
	switch obj.(type) {
	case *v1.Node,
		*v1.Workload,
		*v1.Allocation,
		*v1.Extension,
		*v1.BootstrapToken,
		*v1.ResourceDefinition,
		*v1.Event,
		*v1.Role,
		*v1.AuditRecord:
		return nil
	default:
		return fmt.Errorf("v1alpha1: %T has no conversion", obj)
	}
}

func decodeLegacyObject(kind string, data []byte) (v1.Object, error) {
	var obj v1.Object
	switch kind {
	case v1.KindNode:
		obj = &v1.Node{}
	case v1.KindWorkload:
		obj = &v1.Workload{}
	case v1.KindAllocation:
		obj = &v1.Allocation{}
	case v1.KindExtension:
		obj = &v1.Extension{}
	case v1.KindBootstrapToken:
		obj = &v1.BootstrapToken{}
	case v1.KindResourceDefinition:
		obj = &v1.ResourceDefinition{}
	case v1.KindEvent:
		obj = &v1.Event{}
	case v1.KindRole:
		obj = &v1.Role{}
	case v1.KindAuditRecord:
		obj = &v1.AuditRecord{}
	default:
		return nil, fmt.Errorf("v1alpha1: no stored conversion for kind %q", kind)
	}
	if err := json.Unmarshal(data, obj); err != nil {
		return nil, fmt.Errorf("v1alpha1: decode %s: %w", kind, err)
	}
	return obj, nil
}

// ConvertDocument rewrites one stored record from the alpha version to v1.
// It reports whether the record was a legacy record and changed.
//
// Status documents are not full objects (they carry metadata and status, no
// spec), so a typed round trip would inject empty spec fields; their schemas
// did not change either, and only the version marker is rewritten while every
// other field is preserved verbatim.
func ConvertDocument(data []byte) ([]byte, bool, error) {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, false, fmt.Errorf("v1alpha1: decode stored document: %w", err)
	}
	var apiVersion, kind string
	if value, ok := raw["apiVersion"]; ok {
		_ = json.Unmarshal(value, &apiVersion)
	}
	if apiVersion != GroupVersion {
		return data, false, nil
	}
	if value, ok := raw["kind"]; ok {
		_ = json.Unmarshal(value, &kind)
	}
	if _, hasSpec := raw["spec"]; hasSpec {
		obj, err := decodeLegacyObject(kind, data)
		if err != nil {
			return nil, false, err
		}
		converted, err := ConvertToV1(obj)
		if err != nil {
			return nil, false, err
		}
		out, err := json.Marshal(converted)
		if err != nil {
			return nil, false, fmt.Errorf("v1alpha1: encode %s: %w", kind, err)
		}
		return out, true, nil
	}
	if kind == "" {
		return nil, false, fmt.Errorf("v1alpha1: stored document has apiVersion %q but no kind", apiVersion)
	}
	encoded, err := json.Marshal(v1.GroupVersion)
	if err != nil {
		return nil, false, err
	}
	raw["apiVersion"] = encoded
	out, err := json.Marshal(raw)
	if err != nil {
		return nil, false, fmt.Errorf("v1alpha1: encode %s status document: %w", kind, err)
	}
	return out, true, nil
}
