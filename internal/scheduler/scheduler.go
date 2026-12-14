// Package scheduler decides which node runs each replica.
//
// Placement is a pure function of a Frame, with filters, scores and Plan
// separated from the write that creates allocations. That split is what makes
// scheduling testable without a cluster.
package scheduler

import (
	"context"
	"fmt"

	"github.com/sodinq/territory/api/v1alpha1"
	"github.com/sodinq/territory/internal/quantity"
	"github.com/sodinq/territory/internal/resource"
)

// Frame is everything the scheduler knows about one scheduling decision: a
// workload, the cluster's nodes, and the allocations already placed.
//
// A Frame is built once per reconcile pass and shared by every plugin, so
// plugins must treat it as read-only.
type Frame struct {
	Workload            *v1alpha1.Workload
	Nodes               []NodeInfo
	ExistingAllocations []*v1alpha1.Allocation
}

type NodeInfo struct {
	Node        *v1alpha1.Node
	Allocations []*v1alpha1.Allocation
}

// Filter rejects nodes that cannot host a replica. A filter must be cheap
// and free of side effects.
type Filter interface {
	Name() string
	Filter(frame *Frame, node *NodeInfo) bool
}

type Score interface {
	Name() string
	Score(frame *Frame, node *NodeInfo) int64
}

// maxNodeScore is the top of the score scale, matching the Kubernetes
// convention so that score weights are comparable.
const maxNodeScore = 100

type Decision struct {
	Ordinal int32
	Node    *v1alpha1.Node
	Score   int64
}

type Options struct {
	// Filters replaces the default filter set when non-empty.
	Filters []Filter
	// Scores replaces the default score set when non-empty.
	Scores    []Score
	Resources *resource.Client
}

type Scheduler struct {
	filters []Filter
	scores  []Score
	client  *resource.Client
}

func New(opts Options) *Scheduler {
	filters := opts.Filters
	if len(filters) == 0 {
		filters = []Filter{
			NodeReady{},
			NodeUnschedulable{},
			NodeSelector{},
			NodeCapacity{},
			RuntimeAvailable{},
		}
	}
	scores := opts.Scores
	if len(scores) == 0 {
		scores = []Score{
			LeastAllocated{},
			SpreadReplicas{},
		}
	}
	return &Scheduler{filters: filters, scores: scores, client: opts.Resources}
}

func (s *Scheduler) Filters() []string {
	names := make([]string, len(s.filters))
	for i, f := range s.filters {
		names[i] = f.Name()
	}
	return names
}

func (s *Scheduler) ScoreNames() []string {
	names := make([]string, len(s.scores))
	for i, sc := range s.scores {
		names[i] = sc.Name()
	}
	return names
}

// Plan returns one Decision per ordinal in [0, Workload.Spec.Replicas).
//
// It is a pure function of the frame: it never writes to storage, so a
// caller can compute a plan, log it, and only then commit it. Ordinals that
// already have an allocation on a healthy node are not re-planned; the
// workload controller passes those in ExistingAllocations.
func (s *Scheduler) Plan(frame *Frame) ([]Decision, error) {
	if frame.Workload == nil {
		return nil, fmt.Errorf("scheduler: frame has no workload")
	}
	replicas := frame.Workload.Spec.Replicas
	if replicas <= 0 || len(frame.Nodes) == 0 {
		return nil, nil
	}

	// Work on copies so that committing a decision for one ordinal is
	// visible when the next ordinal is filtered.
	working := make([]NodeInfo, len(frame.Nodes))
	for i := range frame.Nodes {
		working[i] = NodeInfo{
			Node:        frame.Nodes[i].Node.DeepCopy(),
			Allocations: frame.Nodes[i].Allocations,
		}
	}

	placed := make(map[int32]bool, len(frame.ExistingAllocations))
	for _, alloc := range frame.ExistingAllocations {
		placed[alloc.Spec.Ordinal] = true
	}

	decisions := make([]Decision, 0, replicas)
	for ordinal := int32(0); ordinal < replicas; ordinal++ {
		if placed[ordinal] {
			continue
		}
		index, score := s.pickBest(frame, working)
		if index < 0 {
			// No room for this ordinal. Stop rather than returning a
			// partial plan: the controller records an unschedulable
			// condition and retries after the next node event.
			break
		}
		decisions = append(decisions, Decision{Ordinal: ordinal, Node: working[index].Node, Score: score})
		reserve(&working[index], frame.Workload)
	}
	return decisions, nil
}

func (s *Scheduler) pickBest(frame *Frame, nodes []NodeInfo) (int, int64) {
	bestIndex, bestScore := -1, int64(-1)
	for i := range nodes {
		if !s.accepts(frame, &nodes[i]) {
			continue
		}
		var total int64
		for _, plugin := range s.scores {
			total += plugin.Score(frame, &nodes[i])
		}
		name := nodes[i].Node.GetObjectMeta().Name
		if total > bestScore || (total == bestScore && bestIndex >= 0 && name < nodes[bestIndex].Node.GetObjectMeta().Name) {
			bestIndex, bestScore = i, total
		}
	}
	return bestIndex, bestScore
}

func (s *Scheduler) accepts(frame *Frame, node *NodeInfo) bool {
	for _, f := range s.filters {
		if !f.Filter(frame, node) {
			return false
		}
	}
	return true
}

// Bind commits a plan: it creates one Allocation per decision.
//
// TODO(T06): create the allocations inside a single storage transaction so
// that two schedulers (or a scheduler and a controller) cannot over-commit
// the same node, and so that a partially created replica set is impossible.
// 0.1 creates them one at a time and relies on the single-writer election.
func (s *Scheduler) Bind(ctx context.Context, workload *v1alpha1.Workload, decisions []Decision) ([]*v1alpha1.Allocation, error) {
	if s.client == nil {
		return nil, fmt.Errorf("scheduler: Bind requires a resource client")
	}
	created := make([]*v1alpha1.Allocation, 0, len(decisions))
	for _, decision := range decisions {
		allocation := NewAllocation(workload, decision)
		if _, err := s.client.Create(ctx, allocation); err != nil {
			return created, fmt.Errorf("scheduler: bind %s/%d to %s: %w", workload.GetObjectMeta().Name, decision.Ordinal, decision.Node.GetObjectMeta().Name, err)
		}
		created = append(created, allocation)
	}
	return created, nil
}

// The allocation copies the parts of the workload spec the agent needs, so
// that starting a replica never depends on reading the workload.
func NewAllocation(workload *v1alpha1.Workload, decision Decision) *v1alpha1.Allocation {
	workloadName := workload.GetObjectMeta().Name
	allocation := &v1alpha1.Allocation{
		TypeMeta: v1alpha1.TypeMeta{
			APIVersion: v1alpha1.GroupVersion,
			Kind:       v1alpha1.KindAllocation,
		},
	}
	allocation.ObjectMeta.Name = fmt.Sprintf("%s-%d", workloadName, decision.Ordinal)
	allocation.ObjectMeta.Labels = map[string]string{
		"territory.io/workload": workloadName,
		"territory.io/node":     decision.Node.GetObjectMeta().Name,
	}
	allocation.ObjectMeta.OwnerReferences = []v1alpha1.OwnerReference{{
		APIVersion: v1alpha1.GroupVersion,
		Kind:       v1alpha1.KindWorkload,
		Name:       workloadName,
		UID:        workload.GetObjectMeta().UID,
		Controller: true,
	}}
	allocation.Spec = v1alpha1.AllocationSpec{
		WorkloadName:       workloadName,
		NodeName:           decision.Node.GetObjectMeta().Name,
		Ordinal:            decision.Ordinal,
		WorkloadGeneration: workload.GetObjectMeta().Generation,
		Runtime:            workload.Spec.Runtime,
		RuntimeVersion:     workload.Spec.RuntimeVersion,
		Java:               workload.Spec.Java,
		Server:             workload.Spec.Server,
		Resources:          workload.Spec.Resources,
		Network:            workload.Spec.Network,
		Extensions:         workload.Spec.Extensions,
	}
	allocation.Status.Phase = v1alpha1.AllocationPhasePending
	return allocation
}

func reserve(node *NodeInfo, workload *v1alpha1.Workload) {
	if _, _, err := footprint(workload.Spec.Resources); err != nil {
		return
	}
	planned := &v1alpha1.Allocation{}
	planned.Spec.WorkloadName = workload.GetObjectMeta().Name
	planned.Spec.Resources = workload.Spec.Resources
	node.Allocations = append(node.Allocations, planned)
}

func footprint(requests v1alpha1.ResourceRequirements) (cpuMillicores, memoryBytes int64, err error) {
	if requests.CPU != "" {
		cpuMillicores, err = quantity.ParseMilliCPU(string(requests.CPU))
		if err != nil {
			return 0, 0, fmt.Errorf("spec.resources.cpu: %w", err)
		}
	}
	if requests.Memory != "" {
		memoryBytes, err = quantity.ParseBytes(string(requests.Memory))
		if err != nil {
			return 0, 0, fmt.Errorf("spec.resources.memory: %w", err)
		}
	}
	return cpuMillicores, memoryBytes, nil
}
