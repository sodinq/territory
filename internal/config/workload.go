// Workload manifests are HCL, like every file a user writes:
//
//	workload "survival" {
//	  runtime  = "paper"
//	  replicas = 1
//
//	  java      { version = "21", memory = "4Gi" }
//	  server    { version = "1.21.11", port = 25565, eula = true }
//	  resources { cpu = "4", memory = "8Gi", disk = "20Gi" }
//	}
//
// One file may hold several workload blocks.
package config

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsimple"
	ctyjson "github.com/zclconf/go-cty/cty/json"

	"github.com/sodinq/territory/api/v1alpha1"
)

// Workload manifests are HCL, like every other file a user writes:
//
//	workload "survival" {
//	  runtime  = "paper"
//	  replicas = 1
//
//	  java      { version = "21", memory = "4Gi" }
//	  server    { version = "1.21.11", port = 25565, eula = true }
//	  resources { cpu = "4", memory = "8Gi", disk = "20Gi" }
//
//	  scheduling { selector = { region = "cn" } }
//	  restart    { policy = "Always" }
//	}
//
// A file may contain several workload blocks. Names must be unique within a
// cluster; the API server rejects duplicates, not this decoder.

func LoadWorkloads(path string) ([]*v1alpha1.Workload, error) {
	src, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	workloads, err := DecodeWorkloads(path, src)
	if err != nil {
		return nil, err
	}
	return workloads, nil
}

// DecodeWorkloads parses workload blocks from src. filename is used in
// diagnostics only.
func DecodeWorkloads(filename string, src []byte) ([]*v1alpha1.Workload, error) {
	var file workloadFile
	if err := hclsimple.Decode(filename, src, nil, &file); err != nil {
		return nil, fmt.Errorf("workload manifest: %w", err)
	}
	if len(file.Workloads) == 0 {
		return nil, fmt.Errorf("%s: no workload blocks found", filename)
	}
	workloads := make([]*v1alpha1.Workload, 0, len(file.Workloads))
	for i := range file.Workloads {
		workload, err := file.Workloads[i].toObject()
		if err != nil {
			return nil, fmt.Errorf("workload manifest: %w", err)
		}
		workloads = append(workloads, workload)
	}
	return workloads, nil
}

type workloadFile struct {
	Workloads []workloadBlock `hcl:"workload,block"`
}

type workloadBlock struct {
	Name                 string            `hcl:"name,label"`
	Runtime              string            `hcl:"runtime,optional"`
	RuntimeVersion       string            `hcl:"runtime_version,optional"`
	Replicas             *int64            `hcl:"replicas,optional"`
	Labels               map[string]string `hcl:"labels,optional"`
	ShutdownGraceSeconds *int64            `hcl:"shutdown_grace_seconds,optional"`

	Java       *javaBlock       `hcl:"java,block"`
	Server     *serverBlock     `hcl:"server,block"`
	Resources  *resourcesBlock  `hcl:"resources,block"`
	Scheduling *schedulingBlock `hcl:"scheduling,block"`
	Restart    *restartBlock    `hcl:"restart,block"`
	Network    *networkBlock    `hcl:"network,block"`
	Extensions *extensionsBlock `hcl:"extensions,block"`
}

type javaBlock struct {
	Version string   `hcl:"version,optional"`
	Memory  string   `hcl:"memory,optional"`
	Flags   []string `hcl:"flags,optional"`
}

type serverBlock struct {
	Version    string            `hcl:"version,optional"`
	Port       *int64            `hcl:"port,optional"`
	EULA       *bool             `hcl:"eula,optional"`
	MOTD       string            `hcl:"motd,optional"`
	Properties map[string]string `hcl:"properties,optional"`
	WorldName  string            `hcl:"world_name,optional"`
}

type resourcesBlock struct {
	CPU    string `hcl:"cpu,optional"`
	Memory string `hcl:"memory,optional"`
	Disk   string `hcl:"disk,optional"`
}

type schedulingBlock struct {
	Selector map[string]string `hcl:"selector,optional"`
	NodeName string            `hcl:"node_name,optional"`
	Spread   *bool             `hcl:"spread,optional"`
	Priority *int64            `hcl:"priority,optional"`
}

type restartBlock struct {
	Policy            string `hcl:"policy,optional"`
	MaxAttempts       *int64 `hcl:"max_attempts,optional"`
	BackoffSeconds    *int64 `hcl:"backoff_seconds,optional"`
	MaxBackoffSeconds *int64 `hcl:"max_backoff_seconds,optional"`
}

type networkBlock struct {
	Port       *int64 `hcl:"port,optional"`
	Protocol   string `hcl:"protocol,optional"`
	ProxyGroup string `hcl:"proxy_group,optional"`
}

type extensionsBlock struct {
	Remain hcl.Body `hcl:",remain"`
}

func (b *workloadBlock) toObject() (*v1alpha1.Workload, error) {
	if err := v1alpha1.ValidateName(b.Name); err != nil {
		return nil, fmt.Errorf("workload %q: %w", b.Name, err)
	}
	workload := &v1alpha1.Workload{
		TypeMeta: v1alpha1.TypeMeta{
			APIVersion: v1alpha1.GroupVersion,
			Kind:       v1alpha1.KindWorkload,
		},
	}
	workload.ObjectMeta.Name = b.Name
	workload.ObjectMeta.Labels = b.Labels
	spec := &workload.Spec

	spec.Runtime = normalizeRuntime(b.Runtime)
	spec.RuntimeVersion = b.RuntimeVersion
	spec.Replicas = int32Value(b.Replicas, 1)
	spec.ShutdownGraceSeconds = int32Value(b.ShutdownGraceSeconds, 0)

	if b.Java != nil {
		spec.Java = v1alpha1.JavaSpec{
			Version: b.Java.Version,
			Memory:  v1alpha1.Quantity(b.Java.Memory),
			Flags:   b.Java.Flags,
		}
	}
	if b.Server != nil {
		spec.Server = v1alpha1.ServerSpec{
			Version:    b.Server.Version,
			Port:       int32Value(b.Server.Port, 0),
			EULA:       boolValue(b.Server.EULA, false),
			MOTD:       b.Server.MOTD,
			Properties: b.Server.Properties,
			WorldName:  b.Server.WorldName,
		}
	}
	if b.Resources != nil {
		spec.Resources = v1alpha1.ResourceRequirements{
			CPU:    v1alpha1.Quantity(b.Resources.CPU),
			Memory: v1alpha1.Quantity(b.Resources.Memory),
			Disk:   v1alpha1.Quantity(b.Resources.Disk),
		}
	}
	if b.Scheduling != nil {
		spec.Scheduling = v1alpha1.SchedulingConstraints{
			NodeSelector: b.Scheduling.Selector,
			NodeName:     b.Scheduling.NodeName,
			Spread:       boolValue(b.Scheduling.Spread, false),
			Priority:     int32Value(b.Scheduling.Priority, 0),
		}
	}
	if b.Restart != nil {
		spec.Restart = v1alpha1.RestartPolicy{
			Policy:            v1alpha1.RestartPolicyType(b.Restart.Policy),
			MaxAttempts:       int32Value(b.Restart.MaxAttempts, 0),
			BackoffSeconds:    int32Value(b.Restart.BackoffSeconds, 0),
			MaxBackoffSeconds: int32Value(b.Restart.MaxBackoffSeconds, 0),
		}
	}
	if b.Network != nil {
		spec.Network = v1alpha1.NetworkSpec{
			Port:       int32Value(b.Network.Port, 0),
			Protocol:   b.Network.Protocol,
			ProxyGroup: b.Network.ProxyGroup,
		}
	}
	extensions, err := decodeExtensions(b.Name, b.Extensions)
	if err != nil {
		return nil, err
	}
	spec.Extensions = extensions
	return workload, nil
}

func decodeExtensions(workloadName string, block *extensionsBlock) (map[string]v1alpha1.ExtensionRequirement, error) {
	if block == nil || block.Remain == nil {
		return nil, nil
	}
	attrs, diags := block.Remain.JustAttributes()
	if diags.HasErrors() {
		return nil, fmt.Errorf("workload %q: extensions: %w", workloadName, diags)
	}
	out := make(map[string]v1alpha1.ExtensionRequirement, len(attrs))
	for name, attr := range attrs {
		value, diags := attr.Expr.Value(nil)
		if diags.HasErrors() {
			return nil, fmt.Errorf("workload %q: extensions.%s: %w", workloadName, name, diags)
		}
		if !value.Type().IsObjectType() && !value.Type().IsMapType() {
			return nil, fmt.Errorf("workload %q: extensions.%s must be an object, for example { version = \"latest\" }", workloadName, name)
		}
		raw, err := ctyjson.Marshal(value, value.Type())
		if err != nil {
			return nil, fmt.Errorf("workload %q: extensions.%s: %w", workloadName, name, err)
		}
		var requirement struct {
			Version string         `json:"version"`
			Config  map[string]any `json:"config"`
		}
		if err := json.Unmarshal(raw, &requirement); err != nil {
			return nil, fmt.Errorf("workload %q: extensions.%s: %w", workloadName, name, err)
		}
		out[name] = v1alpha1.ExtensionRequirement{Version: requirement.Version, Config: requirement.Config}
	}
	return out, nil
}

func normalizeRuntime(runtime string) string {
	runtime = strings.TrimSpace(runtime)
	if runtime == "" || strings.Contains(runtime, ".") {
		return runtime
	}
	return "minecraft." + runtime
}

func int32Value(value *int64, fallback int32) int32 {
	if value == nil {
		return fallback
	}
	return int32(*value)
}

func boolValue(value *bool, fallback bool) bool {
	if value == nil {
		return fallback
	}
	return *value
}
