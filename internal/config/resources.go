package config

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/gohcl"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/zclconf/go-cty/cty"
	"github.com/zclconf/go-cty/cty/function"
	"github.com/zclconf/go-cty/cty/function/stdlib"
	ctyjson "github.com/zclconf/go-cty/cty/json"

	"github.com/sodinq/territory/api/v1"
)

// Resource is one manifest block from an HCL file. Built-in manifests
// (workload, resourcedefinition) are decoded into their API objects; any
// other block is a kind the cluster defines, keyed by its block type, whose
// spec is the block's attributes.
type Resource struct {
	// BlockType is the HCL block type as written.
	BlockType string
	// APIVersion and Kind are the object's type; empty for a block whose
	// kind must be resolved against the cluster's discovery.
	APIVersion string
	Kind       string
	Name       string
	// Document is the complete JSON object when Kind is set.
	Document json.RawMessage
	// Spec is the JSON spec when Kind is empty.
	Spec json.RawMessage
}

func LoadResources(path string) ([]Resource, error) {
	src, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return DecodeResources(path, src)
}

// DecodeResources reads every block of an HCL manifest file. File-level
// `jsonencode` is available to expressions so a schema can be written as HCL
// or as a JSON string.
func DecodeResources(filename string, src []byte) ([]Resource, error) {
	body, err := parseHCL(filename, src)
	if err != nil {
		return nil, err
	}
	if len(body.Blocks) == 0 {
		return nil, fmt.Errorf("%s: no resource blocks found", filename)
	}
	eval := manifestEvalContext()
	out := make([]Resource, 0, len(body.Blocks))
	for _, block := range body.Blocks {
		resource, err := decodeResourceBlock(filename, block, eval)
		if err != nil {
			return nil, err
		}
		out = append(out, resource)
	}
	return out, nil
}

func manifestEvalContext() *hcl.EvalContext {
	return &hcl.EvalContext{Functions: map[string]function.Function{
		"jsonencode": stdlib.JSONEncodeFunc,
		"jsondecode": stdlib.JSONDecodeFunc,
	}}
}

func decodeResourceBlock(filename string, block *hclsyntax.Block, eval *hcl.EvalContext) (Resource, error) {
	switch block.Type {
	case "workload":
		workload, err := decodeWorkloadBlock(filename, block)
		if err != nil {
			return Resource{}, err
		}
		document, err := json.Marshal(workload)
		if err != nil {
			return Resource{}, err
		}
		return Resource{
			BlockType:  block.Type,
			APIVersion: v1.GroupVersion,
			Kind:       v1.KindWorkload,
			Name:       workload.ObjectMeta.Name,
			Document:   document,
		}, nil
	case "role":
		role, err := decodeRoleBlock(filename, block)
		if err != nil {
			return Resource{}, err
		}
		document, err := json.Marshal(role)
		if err != nil {
			return Resource{}, err
		}
		return Resource{
			BlockType:  block.Type,
			APIVersion: v1.GroupVersion,
			Kind:       v1.KindRole,
			Name:       role.ObjectMeta.Name,
			Document:   document,
		}, nil
	case "resourcedefinition":
		definition, err := decodeResourceDefinitionBlock(filename, block, eval)
		if err != nil {
			return Resource{}, err
		}
		document, err := json.Marshal(definition)
		if err != nil {
			return Resource{}, err
		}
		return Resource{
			BlockType:  block.Type,
			APIVersion: v1.GroupVersion,
			Kind:       v1.KindResourceDefinition,
			Name:       definition.ObjectMeta.Name,
			Document:   document,
		}, nil
	default:
		name, err := singleLabel(filename, block)
		if err != nil {
			return Resource{}, err
		}
		spec, err := objectFromBody(filename, block.Body, eval)
		if err != nil {
			return Resource{}, err
		}
		return Resource{
			BlockType: block.Type,
			Name:      name,
			Spec:      spec,
		}, nil
	}
}

func decodeResourceDefinitionBlock(filename string, block *hclsyntax.Block, eval *hcl.EvalContext) (*v1.ResourceDefinition, error) {
	name, err := singleLabel(filename, block)
	if err != nil {
		return nil, err
	}
	if len(block.Body.Blocks) > 0 {
		return nil, fmt.Errorf("%s: resourcedefinition %q: nested blocks are not supported", filename, name)
	}
	allowed := []string{"group", "version", "kind", "plural", "singular", "short_names", "scope", "status_subresource", "owner_extension", "schema"}
	var spec v1.ResourceDefinitionSpec
	for _, attrName := range slices.Sorted(maps.Keys(block.Body.Attributes)) {
		attr := block.Body.Attributes[attrName]
		if !slices.Contains(allowed, attrName) {
			return nil, fmt.Errorf("%s: resourcedefinition %q: unsupported argument %q; expected one of %s",
				filename, name, attrName, strings.Join(allowed, ", "))
		}
		value, diags := attr.Expr.Value(eval)
		if diags.HasErrors() {
			return nil, fmt.Errorf("%s: resourcedefinition %q: %s: %w", filename, name, attrName, diags)
		}
		var err error
		switch attrName {
		case "group":
			spec.Group, err = stringValue(value)
		case "version":
			spec.Version, err = stringValue(value)
		case "kind":
			spec.Kind, err = stringValue(value)
		case "plural":
			spec.Plural, err = stringValue(value)
		case "singular":
			spec.Singular, err = stringValue(value)
		case "scope":
			var scope string
			scope, err = stringValue(value)
			spec.Scope = v1.Scope(scope)
		case "owner_extension":
			spec.OwnerExtension, err = stringValue(value)
		case "short_names":
			spec.ShortNames, err = stringListValue(value)
		case "status_subresource":
			if value.IsNull() {
				break
			}
			if value.Type() != cty.Bool {
				err = fmt.Errorf("must be true or false, got %s", value.Type().FriendlyName())
				break
			}
			spec.StatusSubresource = value.True()
		case "schema":
			spec.Schema, err = schemaValue(value)
		}
		if err != nil {
			return nil, fmt.Errorf("%s: resourcedefinition %q: %s: %w", filename, name, attrName, err)
		}
	}
	definition := &v1.ResourceDefinition{
		TypeMeta: v1.TypeMeta{
			APIVersion: v1.GroupVersion,
			Kind:       v1.KindResourceDefinition,
		},
		Spec: spec,
	}
	definition.ObjectMeta.Name = name
	return definition, nil
}

func stringValue(value cty.Value) (string, error) {
	if value.IsNull() {
		return "", nil
	}
	if value.Type() != cty.String {
		return "", fmt.Errorf("must be a string, got %s", value.Type().FriendlyName())
	}
	return value.AsString(), nil
}

func stringListValue(value cty.Value) ([]string, error) {
	if value.IsNull() {
		return nil, nil
	}
	raw, err := ctyjson.Marshal(value, value.Type())
	if err != nil {
		return nil, fmt.Errorf("must be a list of strings: %w", err)
	}
	var out []string
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("must be a list of strings: %w", err)
	}
	return out, nil
}

// schemaValue accepts the schema as an HCL object or as a string holding
// JSON, whichever is easier to read for the schema at hand.
func schemaValue(value cty.Value) (json.RawMessage, error) {
	if value.IsNull() {
		return nil, nil
	}
	if value.Type() == cty.String {
		content := []byte(value.AsString())
		if !json.Valid(content) {
			return nil, fmt.Errorf("string is not valid JSON; write the schema as an HCL object or as valid JSON")
		}
		return json.RawMessage(content), nil
	}
	raw, err := ctyjson.Marshal(value, value.Type())
	if err != nil {
		return nil, err
	}
	return json.RawMessage(raw), nil
}

// objectFromBody turns a block body into a JSON object: attributes become
// fields, nested blocks become arrays of objects under the block's type.
func objectFromBody(filename string, body *hclsyntax.Body, eval *hcl.EvalContext) (json.RawMessage, error) {
	fields := map[string]json.RawMessage{}
	for _, attrName := range slices.Sorted(maps.Keys(body.Attributes)) {
		attr := body.Attributes[attrName]
		value, diags := attr.Expr.Value(eval)
		if diags.HasErrors() {
			return nil, fmt.Errorf("%s: %s: %w", filename, attrName, diags)
		}
		if value.IsNull() {
			fields[attrName] = json.RawMessage("null")
			continue
		}
		raw, err := ctyjson.Marshal(value, value.Type())
		if err != nil {
			return nil, fmt.Errorf("%s: %s: %w", filename, attrName, err)
		}
		fields[attrName] = raw
	}
	for _, block := range body.Blocks {
		if len(block.Labels) > 0 {
			return nil, fmt.Errorf("%s: nested block %q takes no labels", filename, block.Type)
		}
		nested, err := objectFromBody(filename, block.Body, eval)
		if err != nil {
			return nil, err
		}
		var items []json.RawMessage
		if existing, ok := fields[block.Type]; ok {
			if err := json.Unmarshal(existing, &items); err != nil {
				return nil, fmt.Errorf("%s: %q is both an attribute and a block", filename, block.Type)
			}
		}
		items = append(items, nested)
		encoded, err := json.Marshal(items)
		if err != nil {
			return nil, err
		}
		fields[block.Type] = encoded
	}
	encoded, err := json.Marshal(fields)
	if err != nil {
		return nil, err
	}
	return encoded, nil
}

func parseHCL(filename string, src []byte) (*hclsyntax.Body, error) {
	file, diags := hclsyntax.ParseConfig(src, filename, hcl.Pos{Line: 1, Column: 1})
	if diags.HasErrors() {
		return nil, fmt.Errorf("%s: %w", filename, diags)
	}
	body, ok := file.Body.(*hclsyntax.Body)
	if !ok {
		return nil, fmt.Errorf("%s: unexpected HCL body", filename)
	}
	if len(body.Attributes) > 0 {
		return nil, fmt.Errorf("%s: top-level arguments are not allowed (%s); put them inside a resource block",
			filename, strings.Join(slices.Sorted(maps.Keys(body.Attributes)), ", "))
	}
	return body, nil
}

func singleLabel(filename string, block *hclsyntax.Block) (string, error) {
	if len(block.Labels) != 1 || block.Labels[0] == "" {
		return "", fmt.Errorf("%s: %s block needs one name label, e.g. %s \"name\" { ... }", filename, block.Type, block.Type)
	}
	return block.Labels[0], nil
}

type roleBlock struct {
	Rules []roleRuleBlock `hcl:"rule,block"`
}

type roleRuleBlock struct {
	Verbs []string `hcl:"verbs"`
	Kinds []string `hcl:"kinds"`
	Names []string `hcl:"names,optional"`
}

func decodeRoleBlock(filename string, block *hclsyntax.Block) (*v1.Role, error) {
	name, err := singleLabel(filename, block)
	if err != nil {
		return nil, err
	}
	var decoded roleBlock
	if diags := gohcl.DecodeBody(block.Body, nil, &decoded); diags.HasErrors() {
		return nil, fmt.Errorf("%s: role %q: %w", filename, name, diags)
	}
	role := &v1.Role{
		TypeMeta: v1.TypeMeta{
			APIVersion: v1.GroupVersion,
			Kind:       v1.KindRole,
		},
	}
	role.ObjectMeta.Name = name
	for _, rule := range decoded.Rules {
		role.Spec.Rules = append(role.Spec.Rules, v1.RoleRule{
			Verbs: rule.Verbs,
			Kinds: rule.Kinds,
			Names: rule.Names,
		})
	}
	return role, nil
}
