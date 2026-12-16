package schema

import (
	"strings"
	"testing"
)

const proxyGroupSchema = `{
  "type": "object",
  "required": ["members"],
  "additionalProperties": false,
  "properties": {
    "members": {"type": "array", "items": {"type": "string"}, "minItems": 1},
    "maxPlayers": {"type": "integer", "minimum": 1},
    "region": {"type": "string", "enum": ["eu", "us", "ap"]}
  }
}`

func TestValidateAcceptsAValidSpec(t *testing.T) {
	validator, err := Compile([]byte(proxyGroupSchema))
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	if err := validator.Validate([]byte(`{"members":["alice","bob"],"maxPlayers":20,"region":"eu"}`)); err != nil {
		t.Errorf("valid spec rejected: %v", err)
	}
}

func TestValidateNamesTheFailingField(t *testing.T) {
	validator, err := Compile([]byte(proxyGroupSchema))
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	tests := []struct {
		name string
		spec string
		want string
	}{
		{"wrong type", `{"members":"alice"}`, "spec.members: got string, want array"},
		{"missing required", `{"maxPlayers":20}`, "spec: missing required field \"members\""},
		{"enum", `{"members":["a"],"region":"mars"}`, "spec.region: must be one of \"eu\", \"us\", \"ap\""},
		{"minimum", `{"members":["a"],"maxPlayers":0}`, "spec.maxPlayers: is 0, minimum 1"},
		{"empty list", `{"members":[]}`, "spec.members: has 0 items, minimum 1"},
		{"unknown field", `{"members":["a"],"bogus":true}`, `spec: unexpected field "bogus"`},
		{"not an object", `["members"]`, "spec: got array, want object"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := validator.Validate([]byte(tc.spec))
			if err == nil {
				t.Fatalf("invalid spec accepted: %s", tc.spec)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error = %q, want it to contain %q", err, tc.want)
			}
		})
	}
}

func TestValidateAbsentSpec(t *testing.T) {
	validator, err := Compile([]byte(proxyGroupSchema))
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	err = validator.Validate(nil)
	if err == nil {
		t.Fatal("an absent spec was accepted by a schema that requires members")
	}
	if !strings.Contains(err.Error(), "spec: got null, want object") {
		t.Errorf("error = %q", err)
	}
}

func TestCompileRejectsBrokenSchemas(t *testing.T) {
	tests := map[string]string{
		"not json":          `{"type":`,
		"invalid keywords":  `{"type": "object", "required": "members"}`,
		"unknown reference": `{"$ref": "territory://elsewhere"}`,
	}
	for name, document := range tests {
		t.Run(name, func(t *testing.T) {
			if _, err := Compile([]byte(document)); err == nil {
				t.Fatalf("Compile accepted %s", document)
			}
		})
	}
}
