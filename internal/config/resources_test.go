package config

import (
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sodinq/territory/api/v1"
)

const manifestHCL = `
resourcedefinition "proxygroups.networking.io.github.sodinq.territory" {
  group             = "networking.io.github.sodinq.territory"
  version           = "v1"
  kind              = "ProxyGroup"
  plural            = "proxygroups"
  short_names       = ["pg"]
  status_subresource = true
  schema = {
    type     = "object"
    required = ["members"]
    properties = {
      members = { type = "array", items = { type = "string" } }
      region  = { type = "string" }
    }
  }
}

proxygroup "tennismatch" {
  region  = "eu"
  members = ["alice", "bob"]
  rule {
    role  = "player"
    count = 10
  }
  rule {
    role  = "spectator"
    count = 5
  }
}

workload "survival" {
  runtime = "minecraft.paper"
  server {
    version = "1.21.11"
    eula    = true
  }
}
`

func TestDecodeResourcesHandlesTypedAndDynamicBlocks(t *testing.T) {
	resources, err := DecodeResources("test.hcl", []byte(manifestHCL))
	if err != nil {
		t.Fatalf("DecodeResources: %v", err)
	}
	if len(resources) != 3 {
		t.Fatalf("got %d resources, want 3", len(resources))
	}

	definitionResource := resources[0]
	if definitionResource.Kind != "ResourceDefinition" || definitionResource.Name != "proxygroups.networking.io.github.sodinq.territory" {
		t.Errorf("definition resource = %+v", definitionResource)
	}
	var definition struct {
		Spec struct {
			Group             string          `json:"group"`
			Kind              string          `json:"kind"`
			Plural            string          `json:"plural"`
			ShortNames        []string        `json:"shortNames"`
			StatusSubresource bool            `json:"statusSubresource"`
			Schema            json.RawMessage `json:"schema"`
		} `json:"spec"`
	}
	if err := json.Unmarshal(definitionResource.Document, &definition); err != nil {
		t.Fatalf("decode definition document: %v", err)
	}
	if definition.Spec.Group != "networking.io.github.sodinq.territory" || definition.Spec.Kind != "ProxyGroup" || definition.Spec.Plural != "proxygroups" || !definition.Spec.StatusSubresource {
		t.Errorf("definition spec = %+v", definition.Spec)
	}
	if len(definition.Spec.ShortNames) != 1 || definition.Spec.ShortNames[0] != "pg" {
		t.Errorf("short names = %v", definition.Spec.ShortNames)
	}
	var schema map[string]any
	if err := json.Unmarshal(definition.Spec.Schema, &schema); err != nil {
		t.Fatalf("schema is not JSON: %v\n%s", err, definition.Spec.Schema)
	}
	if schema["type"] != "object" {
		t.Errorf("schema = %v", schema)
	}
	properties := schema["properties"].(map[string]any)
	if members := properties["members"].(map[string]any); members["type"] != "array" {
		t.Errorf("schema members = %v", members)
	}

	dynamic := resources[1]
	if dynamic.BlockType != "proxygroup" || dynamic.Kind != "" || dynamic.APIVersion != "" || dynamic.Name != "tennismatch" {
		t.Errorf("dynamic resource = %+v", dynamic)
	}
	var spec struct {
		Region  string   `json:"region"`
		Members []string `json:"members"`
		Rule    []struct {
			Role  string `json:"role"`
			Count int    `json:"count"`
		} `json:"rule"`
	}
	if err := json.Unmarshal(dynamic.Spec, &spec); err != nil {
		t.Fatalf("decode dynamic spec: %v\n%s", err, dynamic.Spec)
	}
	if spec.Region != "eu" || len(spec.Members) != 2 || spec.Members[1] != "bob" {
		t.Errorf("dynamic spec = %+v", spec)
	}
	if len(spec.Rule) != 2 || spec.Rule[0].Role != "player" || spec.Rule[0].Count != 10 || spec.Rule[1].Role != "spectator" {
		t.Errorf("nested blocks = %+v", spec.Rule)
	}

	workloadResource := resources[2]
	if workloadResource.Kind != "Workload" || workloadResource.Name != "survival" {
		t.Errorf("workload resource = %+v", workloadResource)
	}
	var workload map[string]any
	if err := json.Unmarshal(workloadResource.Document, &workload); err != nil {
		t.Fatalf("decode workload document: %v", err)
	}
	if workload["apiVersion"] != v1.GroupVersion {
		t.Errorf("workload apiVersion = %v", workload["apiVersion"])
	}
}

func TestDecodeResourcesAcceptsJSONSchemaString(t *testing.T) {
	resources, err := DecodeResources("test.hcl", []byte(`
resourcedefinition "proxygroups.networking.io.github.sodinq.territory" {
  group   = "networking.io.github.sodinq.territory"
  version = "v1"
  kind    = "ProxyGroup"
  plural  = "proxygroups"
  schema  = jsonencode({
    type     = "object"
    required = ["members"]
  })
}
`))
	if err != nil {
		t.Fatalf("DecodeResources: %v", err)
	}
	var document struct {
		Spec struct {
			Schema json.RawMessage `json:"schema"`
		} `json:"spec"`
	}
	if err := json.Unmarshal(resources[0].Document, &document); err != nil {
		t.Fatalf("decode: %v", err)
	}
	var schema map[string]any
	if err := json.Unmarshal(document.Spec.Schema, &schema); err != nil {
		t.Fatalf("schema = %s: %v", document.Spec.Schema, err)
	}
	if schema["type"] != "object" {
		t.Errorf("schema = %v", schema)
	}
}

func TestDecodeResourcesErrors(t *testing.T) {
	tests := []struct {
		name string
		src  string
		want string
	}{
		{
			name: "unknown definition argument",
			src:  "resourcedefinition \"x.io\" {\n  group = \"x.io\"\n  bogus = 1\n}",
			want: `unsupported argument "bogus"`,
		},
		{
			name: "schema string is not JSON",
			src: `
resourcedefinition "x.io" {
  schema = "{not json"
}`,
			want: "not valid JSON",
		},
		{
			name: "missing block label",
			src:  `proxygroup { region = "eu" }`,
			want: "needs one name label",
		},
		{
			name: "nested block with label",
			src: `
proxygroup "tennismatch" {
  rule "players" { count = 1 }
}`,
			want: "takes no labels",
		},
		{
			name: "top-level attribute",
			src:  `kind = "ProxyGroup"`,
			want: "top-level arguments are not allowed",
		},
		{
			name: "definition nested block",
			src:  "resourcedefinition \"x.io\" {\n  group {\n  }\n}",
			want: "nested blocks are not supported",
		},
		{
			name: "no blocks",
			src:  `# empty`,
			want: "no resource blocks",
		},
		{
			name: "boolean attribute is not bool",
			src: `
resourcedefinition "x.io" {
  status_subresource = "yes"
}`,
			want: "must be true or false",
		},
		{
			name: "short names not strings",
			src: `
resourcedefinition "x.io" {
  short_names = [1, 2]
}`,
			want: "must be a list of strings",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := DecodeResources("test.hcl", []byte(tc.src))
			if err == nil {
				t.Fatal("DecodeResources accepted invalid input")
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error = %q, want it to contain %q", err, tc.want)
			}
		})
	}
}

func TestDecodeExampleRoleManifest(t *testing.T) {
	resources, err := LoadResources(filepath.Join("..", "..", "examples", "role-release-manager.hcl"))
	if err != nil {
		t.Fatalf("LoadResources: %v", err)
	}
	if len(resources) != 1 || resources[0].Kind != v1.KindRole || resources[0].APIVersion != v1.GroupVersion || resources[0].Name != "release-manager" {
		t.Fatalf("resources = %+v", resources)
	}
	var role v1.Role
	if err := json.Unmarshal(resources[0].Document, &role); err != nil {
		t.Fatalf("decode role document: %v", err)
	}
	if role.ObjectMeta.Name != "release-manager" || len(role.Spec.Rules) != 2 {
		t.Fatalf("role = %+v", role)
	}
	first := role.Spec.Rules[0]
	if !slices.Contains(first.Verbs, "create") || !slices.Contains(first.Kinds, v1.KindWorkload) || !slices.Contains(first.Kinds, v1.KindAllocation) {
		t.Fatalf("first rule = %+v", first)
	}
	if err := role.Validate(); err != nil {
		t.Fatalf("example role does not validate: %v", err)
	}
}
