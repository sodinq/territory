package main

import "testing"

func TestAPIServerEndpoint(t *testing.T) {
	tests := []struct {
		name         string
		explicit     string
		controlPlane string
		insecure     bool
		want         string
	}{
		{"explicit wins", "https://api.example:9443", "cp.example:9444", false, "https://api.example:9443"},
		{"derived with TLS", "", "cp.example:9444", false, "https://cp.example:9443"},
		{"derived insecure", "", "cp.example:9444", true, "http://cp.example:9443"},
		{"control plane without a port", "", "127.0.0.1", true, "http://127.0.0.1:9443"},
		{"ipv6 control plane", "", "[::1]:9444", true, "http://[::1]:9443"},
		{"several control planes derive several APIs", "", "cp1:9444, cp2:9544", false, "https://cp1:9443,https://cp2:9443"},
		{"explicit API list wins", "https://api1:9443,https://api2:9443", "cp1:9444", false, "https://api1:9443,https://api2:9443"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := apiServerEndpoint(tc.explicit, tc.controlPlane, tc.insecure); got != tc.want {
				t.Errorf("apiServerEndpoint(%q, %q, %v) = %q, want %q", tc.explicit, tc.controlPlane, tc.insecure, got, tc.want)
			}
		})
	}
}
