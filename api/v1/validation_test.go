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

func TestWorkloadRolloutStrategy(t *testing.T) {
	base := func(strategy *RolloutStrategy, replicas int32) *Workload {
		w := &Workload{TypeMeta: TypeMeta{APIVersion: GroupVersion, Kind: KindWorkload}}
		w.ObjectMeta.Name = "survival"
		w.Spec.Runtime = "minecraft.paper"
		w.Spec.Replicas = replicas
		w.Spec.Server.Version = "1.21.11"
		w.Spec.Strategy = strategy
		return w
	}
	one, zero := int32(1), int32(0)
	maxSurgeOne := int32(1)
	maxUnavailableZero := int32(0)
	valid := []*Workload{
		base(nil, 2),
		base(&RolloutStrategy{}, 2),
		base(&RolloutStrategy{MaxUnavailable: &zero, MaxSurge: &maxSurgeOne}, 2),
		base(&RolloutStrategy{MaxUnavailable: &one, MaxSurge: &zero, MinReadySeconds: 5}, 2),
		base(&RolloutStrategy{MaxUnavailable: &zero, MaxSurge: &zero}, 0),
	}
	for i, w := range valid {
		if err := w.Validate(); err != nil {
			t.Errorf("valid strategy %d rejected: %v", i, err)
		}
	}
	if err := base(&RolloutStrategy{MaxUnavailable: &zero, MaxSurge: &zero}, 1).Validate(); err == nil || !strings.Contains(err.Error(), "cannot both be 0") {
		t.Errorf("both-zero strategy error = %v", err)
	}
	negative := int32(-1)
	invalid := []*RolloutStrategy{
		{MaxUnavailable: &negative},
		{MaxSurge: &negative},
		{MinReadySeconds: -1},
	}
	for i, strategy := range invalid {
		if err := base(strategy, 1).Validate(); err == nil {
			t.Errorf("invalid strategy %d accepted", i)
		}
	}
	maxUnavailable, maxSurge, minReady := base(nil, 2).RolloutSettings()
	if maxUnavailable != 1 || maxSurge != 0 || minReady != 0 {
		t.Errorf("defaults = %d/%d/%d, want 1/0/0", maxUnavailable, maxSurge, minReady)
	}
	maxUnavailable, maxSurge, minReady = base(&RolloutStrategy{MaxUnavailable: &zero, MaxSurge: &maxUnavailableZero, MinReadySeconds: 7}, 2).RolloutSettings()
	if maxUnavailable != 0 || maxSurge != 0 || minReady != 7 {
		t.Errorf("explicit = %d/%d/%d, want 0/0/7", maxUnavailable, maxSurge, minReady)
	}
}
