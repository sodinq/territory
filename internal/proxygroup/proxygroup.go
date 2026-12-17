// Package proxygroup is the example controller extension's logic: a
// ProxyGroup becomes one Workload fronted through the group, and deleting the
// group removes that Workload.
package proxygroup

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/sodinq/territory/api/v1alpha1"
	"github.com/sodinq/territory/internal/controllerhost"
)

const (
	// ServerVersion is the Paper version instances of the generated Workload
	// run; 0.2 keeps it fixed rather than reading it from the ProxyGroup.
	ServerVersion = "1.21.11"

	workloadPrefix = "proxy-"
)

// WorkloadName is the Workload a ProxyGroup owns.
func WorkloadName(groupName string) string {
	return workloadPrefix + groupName
}

type groupSpec struct {
	Members []string `json:"members"`
}

// Reconcile handles one ProxyGroup change: a group with members gets its
// Workload, a group without members reports why it gets none, and a deleted
// group removes the Workload it owned.
func Reconcile(_ context.Context, object controllerhost.Object) (controllerhost.Result, error) {
	if object.Kind != "ProxyGroup" {
		return controllerhost.Result{Message: "ignored " + object.Kind}, nil
	}
	if object.Name == "" {
		return controllerhost.Result{}, nil
	}
	workloadName := WorkloadName(object.Name)
	if object.Deleted {
		reference, err := json.Marshal(map[string]any{
			"apiVersion": v1alpha1.GroupVersion,
			"kind":       v1alpha1.KindWorkload,
			"metadata":   map[string]any{"name": workloadName},
		})
		if err != nil {
			return controllerhost.Result{}, err
		}
		return controllerhost.Result{Writes: []controllerhost.Write{{
			Operation: controllerhost.OperationDelete,
			Object:    reference,
		}}}, nil
	}

	var group struct {
		Spec groupSpec `json:"spec"`
	}
	if err := json.Unmarshal(object.Raw, &group); err != nil {
		return controllerhost.Result{}, fmt.Errorf("decode ProxyGroup %s: %w", object.Name, err)
	}
	if len(group.Spec.Members) == 0 {
		return controllerhost.Result{
			Message: fmt.Sprintf("ProxyGroup %s has no members; no Workload created", object.Name),
		}, nil
	}
	workload, err := json.Marshal(map[string]any{
		"apiVersion": v1alpha1.GroupVersion,
		"kind":       v1alpha1.KindWorkload,
		"metadata": map[string]any{
			"name": workloadName,
			"ownerReferences": []map[string]any{{
				"apiVersion": "networking.io/v1",
				"kind":       "ProxyGroup",
				"name":       object.Name,
				"controller": true,
			}},
		},
		"spec": map[string]any{
			"runtime":  "minecraft.paper",
			"replicas": 1,
			"server": map[string]any{
				"version": ServerVersion,
				"eula":    true,
				"motd":    fmt.Sprintf("%d members", len(group.Spec.Members)),
			},
			"network": map[string]any{
				"proxyGroup": object.Name,
			},
		},
	})
	if err != nil {
		return controllerhost.Result{}, err
	}
	return controllerhost.Result{Writes: []controllerhost.Write{{
		Operation: controllerhost.OperationApply,
		Object:    workload,
	}}}, nil
}
