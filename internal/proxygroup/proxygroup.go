// Package proxygroup is the example controller extension's logic: a
// ProxyGroup becomes one Workload per member server plus a Velocity proxy
// Workload in front of them, and deleting the group removes all of them.
package proxygroup

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/sodinq/territory/api/v1alpha1"
	"github.com/sodinq/territory/internal/controllerhost"
)

const (
	// ServerVersion is the Paper version member servers run.
	ServerVersion = "1.21.11"
	// VelocityVersion is the Velocity version the proxy runs.
	VelocityVersion = "4.4.1"
	// DefaultProxyPort is where the proxy listens unless the group names a
	// port; member servers take the following ports in member order.
	DefaultProxyPort = 25565
	// VelocityExtension is both the proxy runtime id and the extension config
	// key the backend list travels in.
	VelocityExtension = "minecraft.velocity"
	// VelocityExtensionVersion matches the example extension manifest.
	VelocityExtensionVersion = "0.1.0"

	proxyPrefix = "proxy-"
)

// ProxyWorkloadName is the Workload that runs the Velocity proxy.
func ProxyWorkloadName(groupName string) string {
	return proxyPrefix + groupName
}

// MemberWorkloadName is the Workload that runs one member server.
func MemberWorkloadName(groupName, member string) string {
	return groupName + "-" + member
}

type groupSpec struct {
	Members []string `json:"members"`
	Port    int32    `json:"port"`
}

// Reconcile handles one ProxyGroup change: members become member server
// Workloads (ports base+1…), the proxy becomes a Velocity Workload listening
// on the base port with the members as its backends, and a deleted group
// removes all of them.
//
// Backend addresses use 127.0.0.1 because the proxy reaches its members on
// the same host in this example; cross-node addressing is not part of 0.3.
func Reconcile(_ context.Context, object controllerhost.Object) (controllerhost.Result, error) {
	if object.Kind != "ProxyGroup" {
		return controllerhost.Result{Message: "ignored " + object.Kind}, nil
	}
	if object.Name == "" {
		return controllerhost.Result{}, nil
	}
	if object.Deleted {
		return deleteGroup(object), nil
	}

	var group struct {
		Spec groupSpec `json:"spec"`
	}
	if err := json.Unmarshal(object.Raw, &group); err != nil {
		return controllerhost.Result{}, fmt.Errorf("decode ProxyGroup %s: %w", object.Name, err)
	}
	members := make([]string, 0, len(group.Spec.Members))
	seen := map[string]bool{}
	for _, raw := range group.Spec.Members {
		member := strings.TrimSpace(raw)
		if err := v1alpha1.ValidateName(member); err != nil {
			return controllerhost.Result{
				Message: fmt.Sprintf("ProxyGroup %s: member %q is not a valid workload name (%v); no Workloads created", object.Name, raw, err),
			}, nil
		}
		if seen[member] {
			return controllerhost.Result{
				Message: fmt.Sprintf("ProxyGroup %s: member %q is listed twice; no Workloads created", object.Name, member),
			}, nil
		}
		seen[member] = true
		members = append(members, member)
	}
	if len(members) == 0 {
		return controllerhost.Result{
			Message: fmt.Sprintf("ProxyGroup %s has no members; no Workloads created", object.Name),
		}, nil
	}
	port := group.Spec.Port
	if port == 0 {
		port = DefaultProxyPort
	}
	if int(port)+len(members) > 65535 {
		return controllerhost.Result{
			Message: fmt.Sprintf("ProxyGroup %s: port %d leaves no room for %d member ports", object.Name, port, len(members)),
		}, nil
	}

	writes := make([]controllerhost.Write, 0, len(members)+1)
	backends := make(map[string]any, len(members))
	try := make([]any, 0, len(members))
	for index, member := range members {
		memberPort := port + 1 + int32(index)
		memberWorkload := buildWorkload(MemberWorkloadName(object.Name, member), object.Name)
		memberWorkload.Spec.Runtime = "minecraft.paper"
		memberWorkload.Spec.Replicas = 1
		memberWorkload.Spec.Server = v1alpha1.ServerSpec{
			Version: ServerVersion,
			EULA:    true,
			Port:    memberPort,
			MOTD:    member,
		}
		memberWorkload.Spec.Network = v1alpha1.NetworkSpec{ProxyGroup: object.Name}
		encoded, err := json.Marshal(memberWorkload)
		if err != nil {
			return controllerhost.Result{}, err
		}
		writes = append(writes, controllerhost.Write{Operation: controllerhost.OperationApply, Object: encoded})
		backends[member] = fmt.Sprintf("127.0.0.1:%d", memberPort)
		try = append(try, member)
	}

	proxy := buildWorkload(ProxyWorkloadName(object.Name), object.Name)
	proxy.Spec.Runtime = VelocityExtension
	proxy.Spec.Replicas = 1
	proxy.Spec.Server = v1alpha1.ServerSpec{
		Version: VelocityVersion,
		EULA:    true,
		Port:    port,
		MOTD:    fmt.Sprintf("%d members", len(members)),
	}
	proxy.Spec.Network = v1alpha1.NetworkSpec{ProxyGroup: object.Name}
	proxy.Spec.Extensions = map[string]v1alpha1.ExtensionRequirement{
		VelocityExtension: {
			Version: VelocityExtensionVersion,
			Config:  map[string]any{"backends": backends, "try": try},
		},
	}
	encoded, err := json.Marshal(proxy)
	if err != nil {
		return controllerhost.Result{}, err
	}
	writes = append(writes, controllerhost.Write{Operation: controllerhost.OperationApply, Object: encoded})
	return controllerhost.Result{
		Writes:  writes,
		Message: fmt.Sprintf("reconciled %d member server(s) and the proxy", len(members)),
	}, nil
}

func buildWorkload(name, groupName string) *v1alpha1.Workload {
	workload := &v1alpha1.Workload{
		TypeMeta: v1alpha1.TypeMeta{APIVersion: v1alpha1.GroupVersion, Kind: v1alpha1.KindWorkload},
	}
	workload.ObjectMeta.Name = name
	workload.ObjectMeta.OwnerReferences = []v1alpha1.OwnerReference{{
		APIVersion: "networking.io.github.sodinq.territory/v1",
		Kind:       "ProxyGroup",
		Name:       groupName,
		Controller: true,
	}}
	return workload
}

func deleteGroup(object controllerhost.Object) controllerhost.Result {
	names := []string{ProxyWorkloadName(object.Name)}
	var group struct {
		Spec groupSpec `json:"spec"`
	}
	// Deletions carry the last observed object, so the member workloads can be
	// named. Without it only the proxy is removed.
	if len(object.Raw) > 0 && json.Unmarshal(object.Raw, &group) == nil {
		for _, raw := range group.Spec.Members {
			member := strings.TrimSpace(raw)
			if member == "" || v1alpha1.ValidateName(member) != nil {
				continue
			}
			names = append(names, MemberWorkloadName(object.Name, member))
		}
	}
	writes := make([]controllerhost.Write, 0, len(names))
	for _, name := range names {
		reference, err := json.Marshal(map[string]any{
			"apiVersion": v1alpha1.GroupVersion,
			"kind":       v1alpha1.KindWorkload,
			"metadata":   map[string]any{"name": name},
		})
		if err != nil {
			continue
		}
		writes = append(writes, controllerhost.Write{Operation: controllerhost.OperationDelete, Object: reference})
	}
	return controllerhost.Result{Writes: writes, Message: fmt.Sprintf("removing the proxy and %d member server(s)", len(names)-1)}
}
