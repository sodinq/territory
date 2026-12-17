package agent

import (
	"slices"
	"testing"
)

func TestControlPlaneEndpoints(t *testing.T) {
	tests := []struct {
		raw  string
		want []string
	}{
		{"cp1:9444", []string{"cp1:9444"}},
		{" a:1 , b:2 ", []string{"a:1", "b:2"}},
		{"a:1,,b:2,", []string{"a:1", "b:2"}},
	}
	for _, tc := range tests {
		if got := controlPlaneEndpoints(tc.raw); !slices.Equal(got, tc.want) {
			t.Errorf("controlPlaneEndpoints(%q) = %v, want %v", tc.raw, got, tc.want)
		}
	}
}

func TestControlPlaneAddressPrefersTheActiveEndpoint(t *testing.T) {
	a := &Agent{cfg: Config{ControlPlane: "a:9444,b:9544"}}
	if got := a.controlPlaneAddress(); got != "a:9444" {
		t.Errorf("before a session address = %q, want the first endpoint", got)
	}
	a.activeEndpoint = "b:9544"
	if got := a.controlPlaneAddress(); got != "b:9544" {
		t.Errorf("during a session address = %q, want the active endpoint", got)
	}
}

func TestSplitAPIEndpoints(t *testing.T) {
	tests := []struct {
		raw  string
		want []string
	}{
		{"", nil},
		{"  ", nil},
		{"https://cp1:9443", []string{"https://cp1:9443"}},
		{"https://cp1:9443, https://cp2:9543", []string{"https://cp1:9443", "https://cp2:9543"}},
	}
	for _, tc := range tests {
		if got := splitAPIEndpoints(tc.raw); !slices.Equal(got, tc.want) {
			t.Errorf("splitAPIEndpoints(%q) = %v, want %v", tc.raw, got, tc.want)
		}
	}
}
