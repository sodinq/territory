// Package schema validates the spec of a kind defined at runtime against the
// JSON Schema carried by its ResourceDefinition (draft 2020-12).
package schema

import (
	"bytes"
	"errors"
	"fmt"
	"math/big"
	"strconv"
	"strings"

	jsonschema "github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/santhosh-tekuri/jsonschema/v6/kind"
)

const location = "territory://resource-definition/schema.json"

type Validator struct {
	compiled *jsonschema.Schema
}

// Compile turns a ResourceDefinition's schema document into a validator, or
// reports why the document is not a usable JSON Schema.
func Compile(document []byte) (*Validator, error) {
	decoded, err := jsonschema.UnmarshalJSON(bytes.NewReader(document))
	if err != nil {
		return nil, fmt.Errorf("schema is not valid JSON: %w", err)
	}
	compiler := jsonschema.NewCompiler()
	if err := compiler.AddResource(location, decoded); err != nil {
		return nil, fmt.Errorf("schema cannot be loaded: %w", err)
	}
	compiled, err := compiler.Compile(location)
	if err != nil {
		return nil, fmt.Errorf("schema does not compile: %w", err)
	}
	return &Validator{compiled: compiled}, nil
}

// Validate checks one object's spec, reporting failing fields as spec paths.
func (v *Validator) Validate(spec []byte) error {
	if len(bytes.TrimSpace(spec)) == 0 {
		spec = []byte("null")
	}
	instance, err := jsonschema.UnmarshalJSON(bytes.NewReader(spec))
	if err != nil {
		return fmt.Errorf("spec is not valid JSON: %w", err)
	}
	if err := v.compiled.Validate(instance); err != nil {
		return describe(err)
	}
	return nil
}

// describe flattens the validation tree into one line of "spec.x: what is
// wrong" messages: a user fixing a manifest needs the field, not the tree.
func describe(err error) error {
	var validation *jsonschema.ValidationError
	if !errors.As(err, &validation) {
		return err
	}
	messages := make([]string, 0, 4)
	collect(validation, &messages)
	if len(messages) == 0 {
		return err
	}
	return errors.New(strings.Join(messages, "; "))
}

func collect(e *jsonschema.ValidationError, out *[]string) {
	if len(e.Causes) > 0 {
		for _, cause := range e.Causes {
			collect(cause, out)
		}
		return
	}
	path := "spec"
	if len(e.InstanceLocation) > 0 {
		path += "." + strings.Join(e.InstanceLocation, ".")
	}
	*out = append(*out, path+": "+problem(e.ErrorKind))
}

func problem(errorKind jsonschema.ErrorKind) string {
	switch k := errorKind.(type) {
	case *kind.Type:
		return fmt.Sprintf("got %s, want %s", k.Got, strings.Join(k.Want, " or "))
	case *kind.Required:
		return "missing required field " + strings.Join(quoteAll(k.Missing), ", ")
	case *kind.Enum:
		return fmt.Sprintf("must be one of %s", strings.Join(quoteAny(k.Want), ", "))
	case *kind.Const:
		return fmt.Sprintf("must be %v", k.Want)
	case *kind.AdditionalProperties:
		return "unexpected field " + strings.Join(quoteAll(k.Properties), ", ")
	case *kind.Pattern:
		return fmt.Sprintf("does not match pattern %q", k.Want)
	case *kind.MinLength:
		return fmt.Sprintf("is %d characters, minimum %d", k.Got, k.Want)
	case *kind.MaxLength:
		return fmt.Sprintf("is %d characters, maximum %d", k.Got, k.Want)
	case *kind.Minimum:
		return fmt.Sprintf("is %s, minimum %s", rat(k.Got), rat(k.Want))
	case *kind.Maximum:
		return fmt.Sprintf("is %s, maximum %s", rat(k.Got), rat(k.Want))
	case *kind.MinItems:
		return fmt.Sprintf("has %d items, minimum %d", k.Got, k.Want)
	case *kind.MaxItems:
		return fmt.Sprintf("has %d items, maximum %d", k.Got, k.Want)
	case *kind.UniqueItems:
		return "has duplicate items"
	case *kind.Format:
		return fmt.Sprintf("is not a valid %s", k.Want)
	default:
		keyword := "schema"
		if path := errorKind.KeywordPath(); len(path) > 0 {
			keyword = strings.Join(path, ".")
		}
		return "violates " + keyword
	}
}

func rat(value *big.Rat) string {
	float, _ := value.Float64()
	return strconv.FormatFloat(float, 'g', -1, 64)
}

func quoteAll(values []string) []string {
	out := make([]string, len(values))
	for i, value := range values {
		out[i] = fmt.Sprintf("%q", value)
	}
	return out
}

func quoteAny(values []any) []string {
	out := make([]string, len(values))
	for i, value := range values {
		if text, ok := value.(string); ok {
			out[i] = fmt.Sprintf("%q", text)
			continue
		}
		out[i] = fmt.Sprintf("%v", value)
	}
	return out
}
