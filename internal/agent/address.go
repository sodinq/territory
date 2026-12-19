package agent

import (
	"fmt"
	"net"
	"strings"

	"github.com/sodinq/territory/api/v1"
)

func ResolveAddress(explicit string) (string, error) {
	addresses, err := net.InterfaceAddrs()
	if err != nil {
		return "", fmt.Errorf("agent: list interface addresses: %w", err)
	}
	return resolveAddress(explicit, addresses)
}

func resolveAddress(explicit string, addresses []net.Addr) (string, error) {
	if strings.TrimSpace(explicit) != "" {
		address := strings.TrimSpace(explicit)
		if err := v1.ValidateHostAddress(address); err != nil {
			return "", fmt.Errorf("agent: --address %q is not a host address: %w", explicit, err)
		}
		return address, nil
	}
	var v4, v6 string
	for _, addr := range addresses {
		ip := ipOf(addr)
		if ip == nil || ip.IsLoopback() || ip.IsUnspecified() || ip.IsLinkLocalUnicast() || ip.IsMulticast() {
			continue
		}
		if !ip.IsGlobalUnicast() {
			continue
		}
		if ip4 := ip.To4(); ip4 != nil {
			if v4 == "" {
				v4 = ip4.String()
			}
			continue
		}
		if v6 == "" {
			v6 = ip.String()
		}
	}
	if v4 != "" {
		return v4, nil
	}
	if v6 != "" {
		return v6, nil
	}
	return "", fmt.Errorf("agent: no routable address found on this machine; pass --address <ip> (use 127.0.0.1 only for a single-host cluster)")
}

func ipOf(addr net.Addr) net.IP {
	switch typed := addr.(type) {
	case *net.IPNet:
		return typed.IP
	case *net.IPAddr:
		return typed.IP
	default:
		host, _, err := net.SplitHostPort(addr.String())
		if err != nil {
			host = addr.String()
		}
		return net.ParseIP(host)
	}
}
