package config

import (
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/sodinq/territory/internal/schema"
)

func TestShippedProxyGroupExamples(t *testing.T) {
	definitionResources, err := LoadResources(filepath.Join("..", "..", "examples", "resourcedefinition-proxygroup.hcl"))
	if err != nil {
		t.Fatalf("load definition example: %v", err)
	}
	if len(definitionResources) != 1 || definitionResources[0].Kind != "ResourceDefinition" {
		t.Fatalf("definition example = %+v", definitionResources)
	}
	var definition struct {
		Spec struct {
			Group  string          `json:"group"`
			Kind   string          `json:"kind"`
			Plural string          `json:"plural"`
			Schema json.RawMessage `json:"schema"`
		} `json:"spec"`
	}
	if err := json.Unmarshal(definitionResources[0].Document, &definition); err != nil {
		t.Fatalf("decode definition: %v", err)
	}
	if definition.Spec.Group != "networking.io.github.sodinq.territory" || definition.Spec.Kind != "ProxyGroup" || definition.Spec.Plural != "proxygroups" {
		t.Errorf("definition identity = %+v", definition.Spec)
	}
	validator, err := schema.Compile(definition.Spec.Schema)
	if err != nil {
		t.Fatalf("shipped schema does not compile: %v", err)
	}

	instanceResources, err := LoadResources(filepath.Join("..", "..", "examples", "proxygroup-tennismatch.hcl"))
	if err != nil {
		t.Fatalf("load instance example: %v", err)
	}
	if len(instanceResources) != 1 || instanceResources[0].BlockType != "proxygroup" || instanceResources[0].Name != "tennismatch" {
		t.Fatalf("instance example = %+v", instanceResources)
	}
	if err := validator.Validate(instanceResources[0].Spec); err != nil {
		t.Errorf("shipped instance does not match the shipped schema: %v", err)
	}
}
