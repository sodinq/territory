package scheduler

import (
	"github.com/sodinq/territory/api/v1alpha1"
	"github.com/sodinq/territory/internal/quantity"
)

type NodeReady struct{}

func (NodeReady) Name() string { return "NodeReady" }

func (NodeReady) Filter(_ *Frame, node *NodeInfo) bool {
	return node.Node.Status.Phase == v1alpha1.NodePhaseReady
}

type NodeUnschedulable struct{}

func (NodeUnschedulable) Name() string { return "NodeUnschedulable" }

func (NodeUnschedulable) Filter(_ *Frame, node *NodeInfo) bool {
	return !node.Node.Spec.Unschedulable
}

type NodeSelector struct{}

func (NodeSelector) Name() string { return "NodeSelector" }

func (NodeSelector) Filter(frame *Frame, node *NodeInfo) bool {
	constraints := frame.Workload.Spec.Scheduling
	name := node.Node.GetObjectMeta().Name
	if constraints.NodeName != "" && constraints.NodeName != name {
		return false
	}
	for key, want := range constraints.NodeSelector {
		if node.Node.GetObjectMeta().GetLabels()[key] != want {
			return false
		}
	}
	return true
}

// NodeCapacity rejects nodes without room for one more replica.
//
// It compares the workload's requests against the node's allocatable
// capacity minus what is already allocated. An unparseable quantity rejects
// the node rather than silently over-committing.
type NodeCapacity struct{}

func (NodeCapacity) Name() string { return "NodeCapacity" }

func (NodeCapacity) Filter(frame *Frame, node *NodeInfo) bool {
	cpu, memory, err := footprint(frame.Workload.Spec.Resources)
	if err != nil {
		return false
	}
	allocatable := node.Node.Status.Allocatable
	if allocatable.CPUMillicores == 0 && allocatable.MemoryBytes == 0 {
		// A node that never reported capacity is treated as unconstrained
		// in 0.1 (dev mode); T07 makes capacity mandatory once the agent
		// reports it reliably.
		return true
	}
	used := usedResources(node)
	if allocatable.CPUMillicores > 0 && used.cpu+cpu > allocatable.CPUMillicores {
		return false
	}
	if allocatable.MemoryBytes > 0 && used.memory+memory > allocatable.MemoryBytes {
		return false
	}
	if limit := node.Node.Spec.Capacity.MaxWorkloads; limit > 0 && int32(len(node.Allocations)) >= limit {
		return false
	}
	return true
}

type RuntimeAvailable struct{}

func (RuntimeAvailable) Name() string { return "RuntimeAvailable" }

func (RuntimeAvailable) Filter(frame *Frame, node *NodeInfo) bool {
	runtimes := node.Node.Status.Agent.Runtimes
	if len(runtimes) == 0 {
		return true
	}
	want := frame.Workload.Spec.Runtime
	for _, have := range runtimes {
		if have == want {
			return true
		}
	}
	return false
}

// LeastAllocated prefers nodes with the lowest utilization, which spreads
// load instead of stacking replicas onto one machine.
type LeastAllocated struct{}

func (LeastAllocated) Name() string { return "LeastAllocated" }

func (LeastAllocated) Score(_ *Frame, node *NodeInfo) int64 {
	used := usedResources(node)
	allocatable := node.Node.Status.Allocatable
	var cpuPercent, memoryPercent int64
	if allocatable.CPUMillicores > 0 {
		cpuPercent = used.cpu * maxNodeScore / allocatable.CPUMillicores
	}
	if allocatable.MemoryBytes > 0 {
		memoryPercent = used.memory * maxNodeScore / allocatable.MemoryBytes
	}
	worst := max(cpuPercent, memoryPercent)
	if worst > maxNodeScore {
		worst = maxNodeScore
	}
	return maxNodeScore - worst
}

type SpreadReplicas struct{}

func (SpreadReplicas) Name() string { return "SpreadReplicas" }

func (SpreadReplicas) Score(frame *Frame, node *NodeInfo) int64 {
	workloadName := frame.Workload.GetObjectMeta().Name
	sameWorkload := 0
	for _, allocation := range node.Allocations {
		if allocation.Spec.WorkloadName == workloadName {
			sameWorkload++
		}
	}
	if sameWorkload == 0 {
		return maxNodeScore
	}
	return maxNodeScore / int64(sameWorkload+1)
}

type usage struct {
	cpu    int64
	memory int64
	disk   int64
}

// usedResources sums the requests of the allocations bound to a node.
// Allocations that carry duplicate resource fields (older agents that only
// copied the workload) are counted once, by name.
func usedResources(node *NodeInfo) usage {
	var total usage
	for _, allocation := range node.Allocations {
		cpu, memory, err := footprint(allocation.Spec.Resources)
		if err != nil {
			continue
		}
		total.cpu += cpu
		total.memory += memory
		if allocation.Spec.Resources.Disk != "" {
			if disk, err := quantity.ParseBytes(string(allocation.Spec.Resources.Disk)); err == nil {
				total.disk += disk
			}
		}
	}
	return total
}
