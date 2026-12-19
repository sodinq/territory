package v1

import (
	"strings"
	"testing"
)

func TestValidateHostAddress(t *testing.T) {
	for _, ok := range []string{"10.0.0.5", "127.0.0.1", "::1", "2001:db8::1", "node-01.example.net"} {
		if err := ValidateHostAddress(ok); err != nil {
			t.Errorf("ValidateHostAddress(%q) = %v", ok, err)
		}
	}
	for _, bad := range []string{"10.0.0.5:9443", "http://10.0.0.5", "10.0.0.5/path", "bad space"} {
		if err := ValidateHostAddress(bad); err == nil {
			t.Errorf("ValidateHostAddress(%q) accepted", bad)
		}
	}
	node := &Node{TypeMeta: TypeMeta{APIVersion: GroupVersion, Kind: KindNode}}
	node.ObjectMeta.Name = "node-01"
	node.Spec.Address = "10.0.0.5:9443"
	if err := node.Validate(); err == nil || !strings.Contains(err.Error(), "spec.address") {
		t.Fatalf("Node with port address error = %v", err)
	}
	node.Spec.Address = "10.0.0.5"
	if err := node.Validate(); err != nil {
		t.Fatalf("valid node rejected: %v", err)
	}
}
