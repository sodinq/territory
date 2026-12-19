package agent

import (
	"net"
	"strings"
	"testing"
	"time"

	agentruntime "github.com/sodinq/territory/internal/agent/runtime"
)

func TestResolveAddressExplicit(t *testing.T) {
	for _, address := range []string{"10.0.0.5", "127.0.0.1", "::1", "node-01.example.net"} {
		got, err := resolveAddress(address, nil)
		if err != nil || got != address {
			t.Errorf("resolveAddress(%q) = %q, %v", address, got, err)
		}
	}
	for _, bad := range []string{"10.0.0.5:9443", "http://10.0.0.5", "10.0.0.5/path", "bad address"} {
		if _, err := resolveAddress(bad, nil); err == nil || !strings.Contains(err.Error(), "--address") {
			t.Errorf("resolveAddress(%q) error = %v, want actionable --address error", bad, err)
		}
	}
}

func TestResolveAddressDetectsNonLoopback(t *testing.T) {
	addresses := []net.Addr{
		&net.IPNet{IP: net.ParseIP("127.0.0.1"), Mask: net.CIDRMask(8, 32)},
		&net.IPNet{IP: net.ParseIP("169.254.1.2"), Mask: net.CIDRMask(16, 32)},
		&net.IPNet{IP: net.ParseIP("fe80::1"), Mask: net.CIDRMask(64, 128)},
		&net.IPNet{IP: net.ParseIP("192.168.1.20"), Mask: net.CIDRMask(24, 32)},
		&net.IPNet{IP: net.ParseIP("10.0.0.9"), Mask: net.CIDRMask(8, 32)},
	}
	got, err := resolveAddress("", addresses)
	if err != nil || got != "192.168.1.20" {
		t.Fatalf("resolveAddress = %q, %v; want first non-loopback IPv4", got, err)
	}
	// IPv6 global unicast is the fallback when there is no IPv4.
	got, err = resolveAddress("", []net.Addr{
		&net.IPNet{IP: net.ParseIP("127.0.0.1"), Mask: net.CIDRMask(8, 32)},
		&net.IPNet{IP: net.ParseIP("2001:db8::5"), Mask: net.CIDRMask(64, 128)},
	})
	if err != nil || got != "2001:db8::5" {
		t.Fatalf("IPv6 fallback = %q, %v", got, err)
	}

	_, err = resolveAddress("", []net.Addr{
		&net.IPNet{IP: net.ParseIP("127.0.0.1"), Mask: net.CIDRMask(8, 32)},
		&net.IPNet{IP: net.ParseIP("::1"), Mask: net.CIDRMask(128, 128)},
	})
	if err == nil || !strings.Contains(err.Error(), "--address") {
		t.Fatalf("loopback-only error = %v, want actionable --address guidance", err)
	}
}

func TestAgentNodeAndRequestCarryResolvedAddress(t *testing.T) {
	agent := &Agent{cfg: Config{NodeName: "node-01"}, address: "10.0.0.7", started: time.Now(), runtimes: agentruntime.NewRegistry()}
	node := agent.Node()
	if node.Spec.Address != "10.0.0.7" {
		t.Fatalf("Node.Spec.Address = %q", node.Spec.Address)
	}
	if request := agent.registerRequest(); request.GetAddress() != "10.0.0.7" {
		t.Fatalf("RegisterRequest.address = %q", request.GetAddress())
	}
}
