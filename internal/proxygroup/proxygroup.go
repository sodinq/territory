// Package proxygroup turns a ProxyGroup into member Workloads and a Velocity
// proxy whose backends follow member allocation endpoints and readiness.
package proxygroup

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/sodinq/territory/api/v1"
	"github.com/sodinq/territory/internal/controllerhost"
)

const (
	ServerVersion            = "1.21.11"
	VelocityVersion          = "4.4.1"
	DefaultProxyPort         = 25565
	VelocityExtension        = "minecraft.velocity"
	VelocityExtensionVersion = "0.1.0"
	proxyPrefix              = "proxy-"
)

func ProxyWorkloadName(groupName string) string { return proxyPrefix + groupName }

func MemberWorkloadName(groupName, member string) string { return groupName + "-" + member }

// Host is the subset of controllerhost.HostClient the reconciler reads.
type Host interface {
	Read(ctx context.Context, kind, name string) (json.RawMessage, int64, error)
	List(ctx context.Context, kind, selector string) ([]json.RawMessage, error)
}

type groupSpec struct {
	Members []string `json:"members"`
	Port    int32    `json:"port"`
}

func Reconcile(ctx context.Context, object controllerhost.Object) (controllerhost.Result, error) {
	return ReconcileWithHost(ctx, object, nil)
}

// ReconcileWithHost reconciles a ProxyGroup or reacts to an Allocation event
// by refreshing its owning group.
func ReconcileWithHost(ctx context.Context, object controllerhost.Object, host Host) (controllerhost.Result, error) {
	if object.Kind == v1.KindAllocation {
		return reconcileAllocation(ctx, object, host)
	}
	if object.Kind != "ProxyGroup" {
		return controllerhost.Result{Message: "ignored " + object.Kind}, nil
	}
	if object.Name == "" {
		return controllerhost.Result{}, nil
	}
	if object.Deleted {
		return deleteGroup(object), nil
	}
	return reconcileGroup(ctx, object.Name, object.Raw, host)
}

func reconcileAllocation(ctx context.Context, object controllerhost.Object, host Host) (controllerhost.Result, error) {
	if host == nil {
		return controllerhost.Result{Message: "ignored Allocation without host reads"}, nil
	}
	var allocation struct {
		Spec struct {
			WorkloadName string `json:"workloadName"`
		} `json:"spec"`
	}
	if err := json.Unmarshal(object.Raw, &allocation); err != nil {
		return controllerhost.Result{}, fmt.Errorf("decode Allocation %s: %w", object.Name, err)
	}
	if allocation.Spec.WorkloadName == "" {
		return controllerhost.Result{Message: "ignored Allocation without workloadName"}, nil
	}
	workloadRaw, _, err := host.Read(ctx, v1.KindWorkload, allocation.Spec.WorkloadName)
	if status.Code(err) == codes.NotFound {
		return controllerhost.Result{}, nil
	}
	if err != nil {
		return controllerhost.Result{}, fmt.Errorf("read Workload %s: %w", allocation.Spec.WorkloadName, err)
	}
	group := ownerGroup(workloadRaw)
	if group == "" {
		return controllerhost.Result{Message: "ignored Allocation for non-ProxyGroup workload"}, nil
	}
	return reconcileGroup(ctx, group, nil, host)
}

func ownerGroup(raw json.RawMessage) string {
	var object struct {
		Metadata struct {
			OwnerReferences []v1.OwnerReference `json:"ownerReferences"`
		} `json:"metadata"`
	}
	if err := json.Unmarshal(raw, &object); err != nil {
		return ""
	}
	for _, ref := range object.Metadata.OwnerReferences {
		if ref.Kind == "ProxyGroup" && ref.Name != "" {
			return ref.Name
		}
	}
	return ""
}

func reconcileGroup(ctx context.Context, groupName string, raw json.RawMessage, host Host) (controllerhost.Result, error) {
	if host != nil && len(raw) == 0 {
		groupRaw, _, err := host.Read(ctx, "ProxyGroup", groupName)
		if status.Code(err) == codes.NotFound {
			return controllerhost.Result{}, nil
		}
		if err != nil {
			return controllerhost.Result{}, fmt.Errorf("read ProxyGroup %s: %w", groupName, err)
		}
		raw = groupRaw
	}
	var group struct {
		Spec groupSpec `json:"spec"`
	}
	if err := json.Unmarshal(raw, &group); err != nil {
		return controllerhost.Result{}, fmt.Errorf("decode ProxyGroup %s: %w", groupName, err)
	}
	members := make([]string, 0, len(group.Spec.Members))
	seen := map[string]bool{}
	for _, item := range group.Spec.Members {
		member := strings.TrimSpace(item)
		if err := v1.ValidateName(member); err != nil {
			return controllerhost.Result{
				Message: fmt.Sprintf("ProxyGroup %s: member %q is not a valid workload name (%v); no Workloads created", groupName, item, err),
			}, nil
		}
		if seen[member] {
			return controllerhost.Result{
				Message: fmt.Sprintf("ProxyGroup %s: member %q is listed twice; no Workloads created", groupName, member),
			}, nil
		}
		seen[member] = true
		members = append(members, member)
	}
	if len(members) == 0 {
		return controllerhost.Result{
			Message: fmt.Sprintf("ProxyGroup %s has no members; no Workloads created", groupName),
		}, nil
	}
	port := group.Spec.Port
	if port == 0 {
		port = DefaultProxyPort
	}
	if int(port)+len(members) > 65535 {
		return controllerhost.Result{
			Message: fmt.Sprintf("ProxyGroup %s: port %d leaves no room for %d member ports", groupName, port, len(members)),
		}, nil
	}

	var existing map[string]*v1.Workload
	if host != nil {
		rawWorkloads, err := host.List(ctx, v1.KindWorkload, "")
		if err != nil {
			return controllerhost.Result{}, fmt.Errorf("list Workloads: %w", err)
		}
		existing = map[string]*v1.Workload{}
		for _, rawWorkload := range rawWorkloads {
			workload := &v1.Workload{}
			if err := json.Unmarshal(rawWorkload, workload); err != nil {
				continue
			}
			if ownedByGroup(workload.ObjectMeta.OwnerReferences, groupName) {
				existing[workload.ObjectMeta.Name] = workload
			}
		}
	}

	writes := make([]controllerhost.Write, 0, len(members)+1)
	backends := make(map[string]any, len(members))
	try := make([]any, 0, len(members))
	expected := map[string]bool{ProxyWorkloadName(groupName): true}
	for index, member := range members {
		memberPort := port + 1 + int32(index)
		memberWorkload := buildWorkload(MemberWorkloadName(groupName, member), groupName)
		memberWorkload.Spec.Runtime = "minecraft.paper"
		memberWorkload.Spec.Replicas = 1
		memberWorkload.Spec.Server = v1.ServerSpec{
			Version: ServerVersion,
			EULA:    true,
			Port:    memberPort,
			MOTD:    member,
		}
		memberWorkload.Spec.Network = v1.NetworkSpec{ProxyGroup: groupName}
		expected[memberWorkload.ObjectMeta.Name] = true
		if host == nil {
			backends[member] = fmt.Sprintf("127.0.0.1:%d", memberPort)
			try = append(try, member)
		} else if endpoint := readyEndpoint(ctx, host, memberWorkload.ObjectMeta.Name); endpoint != "" {
			backends[member] = endpoint
			try = append(try, member)
		}
		if host != nil && existingUnchanged(existing[memberWorkload.ObjectMeta.Name], memberWorkload) {
			continue
		}
		encoded, err := json.Marshal(memberWorkload)
		if err != nil {
			return controllerhost.Result{}, err
		}
		writes = append(writes, controllerhost.Write{Operation: controllerhost.OperationApply, Object: encoded})
	}

	proxy := buildWorkload(ProxyWorkloadName(groupName), groupName)
	proxy.Spec.Runtime = VelocityExtension
	proxy.Spec.Replicas = 1
	proxy.Spec.Server = v1.ServerSpec{
		Version: VelocityVersion,
		EULA:    true,
		Port:    port,
		MOTD:    fmt.Sprintf("%d members", len(members)),
	}
	proxy.Spec.Network = v1.NetworkSpec{ProxyGroup: groupName}
	proxy.Spec.Extensions = map[string]v1.ExtensionRequirement{
		VelocityExtension: {
			Version: VelocityExtensionVersion,
			Config:  map[string]any{"backends": backends, "try": try},
		},
	}
	if host == nil || !existingUnchanged(existing[proxy.ObjectMeta.Name], proxy) {
		encoded, err := json.Marshal(proxy)
		if err != nil {
			return controllerhost.Result{}, err
		}
		writes = append(writes, controllerhost.Write{Operation: controllerhost.OperationApply, Object: encoded})
	}

	if host != nil {
		names := make([]string, 0, len(existing))
		for name := range existing {
			names = append(names, name)
		}
		for _, name := range names {
			if expected[name] {
				continue
			}
			reference, err := json.Marshal(map[string]any{
				"apiVersion": v1.GroupVersion,
				"kind":       v1.KindWorkload,
				"metadata":   map[string]any{"name": name},
			})
			if err != nil {
				continue
			}
			writes = append(writes, controllerhost.Write{Operation: controllerhost.OperationDelete, Object: reference})
		}
	}

	message := fmt.Sprintf("reconciled %d member server(s) and the proxy", len(members))
	if host != nil {
		message = fmt.Sprintf("%s (%d backend(s) ready)", message, len(backends))
	}
	return controllerhost.Result{Writes: writes, Message: message}, nil
}

func readyEndpoint(ctx context.Context, host Host, memberWorkload string) string {
	raw, _, err := host.Read(ctx, v1.KindAllocation, memberWorkload+"-0")
	if err != nil {
		return ""
	}
	var allocation v1.Allocation
	if err := json.Unmarshal(raw, &allocation); err != nil {
		return ""
	}
	if allocation.Status.Phase != v1.AllocationPhaseRunning {
		return ""
	}
	if !v1.IsConditionTrue(allocation.Status.Conditions, v1.ConditionReady) {
		return ""
	}
	return allocation.Status.Endpoint
}

func existingUnchanged(existing *v1.Workload, desired *v1.Workload) bool {
	return existing != nil && reflect.DeepEqual(existing.Spec, desired.Spec)
}

func ownedByGroup(refs []v1.OwnerReference, groupName string) bool {
	for _, ref := range refs {
		if ref.Kind == "ProxyGroup" && ref.Name == groupName {
			return true
		}
	}
	return false
}

func buildWorkload(name, groupName string) *v1.Workload {
	workload := &v1.Workload{
		TypeMeta: v1.TypeMeta{APIVersion: v1.GroupVersion, Kind: v1.KindWorkload},
	}
	workload.ObjectMeta.Name = name
	workload.ObjectMeta.OwnerReferences = []v1.OwnerReference{{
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
	if len(object.Raw) > 0 && json.Unmarshal(object.Raw, &group) == nil {
		for _, raw := range group.Spec.Members {
			member := strings.TrimSpace(raw)
			if member == "" || v1.ValidateName(member) != nil {
				continue
			}
			names = append(names, MemberWorkloadName(object.Name, member))
		}
	}
	writes := make([]controllerhost.Write, 0, len(names))
	for _, name := range names {
		reference, err := json.Marshal(map[string]any{
			"apiVersion": v1.GroupVersion,
			"kind":       v1.KindWorkload,
			"metadata":   map[string]any{"name": name},
		})
		if err != nil {
			continue
		}
		writes = append(writes, controllerhost.Write{Operation: controllerhost.OperationDelete, Object: reference})
	}
	return controllerhost.Result{Writes: writes, Message: fmt.Sprintf("removing the proxy and %d member server(s)", len(names)-1)}
}
