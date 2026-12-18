package main

import (
	"strings"
	"testing"
)

func TestRuntimeFor(t *testing.T) {
	tests := []struct {
		id           string
		wantName     string
		capabilities []string
	}{
		{"minecraft.paper", "minecraft.paper", []string{"runtime.minecraft.paper"}},
		{"minecraft.vanilla", "minecraft.vanilla", []string{"runtime.minecraft.vanilla"}},
		{"minecraft.velocity", "minecraft.velocity", []string{"runtime.minecraft.velocity"}},
	}
	for _, tc := range tests {
		t.Run(tc.id, func(t *testing.T) {
			rt, capabilities, err := runtimeFor(tc.id)
			if err != nil {
				t.Fatalf("runtimeFor(%q): %v", tc.id, err)
			}
			if rt.Name() != tc.wantName {
				t.Errorf("Name() = %q, want %q", rt.Name(), tc.wantName)
			}
			if len(capabilities) != 1 || capabilities[0] != tc.capabilities[0] {
				t.Errorf("capabilities = %v, want %v", capabilities, tc.capabilities)
			}
		})
	}
	if _, _, err := runtimeFor("minecraft.forge"); err == nil || !strings.Contains(err.Error(), "unknown extension id") {
		t.Errorf("unknown id error = %v", err)
	}
}
