package controller

import (
	"context"
	"testing"
	"time"

	"go.uber.org/zap"

	"github.com/sodinq/territory/api/v1alpha1"
	"github.com/sodinq/territory/internal/metrics"
	"github.com/sodinq/territory/internal/resource"
	"github.com/sodinq/territory/internal/storage"
)

// onceReconciler succeeds once and then records nothing more.
type onceReconciler struct {
	done  chan struct{}
	calls chan string
}

func (o *onceReconciler) Name() string { return "test" }
func (o *onceReconciler) Watches() []Watch {
	return []Watch{{Kind: v1alpha1.KindWorkload, Section: storage.SectionObject}}
}
func (o *onceReconciler) Reconcile(_ context.Context, req Request) (Result, error) {
	o.calls <- req.Name
	return Result{}, nil
}

// The manager records every reconcile: count by outcome and its duration.
func TestManagerRecordsReconcileMetrics(t *testing.T) {
	store := storage.NewMemStore()
	t.Cleanup(func() { _ = store.Close() })
	client := resource.NewClient(store)
	instruments := metrics.New()

	manager, err := NewManager(Options{Resources: client, Logger: zap.NewNop(), Metrics: instruments})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	reconciler := &onceReconciler{calls: make(chan string, 4)}
	if err := manager.Register(reconciler); err != nil {
		t.Fatalf("Register: %v", err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() { _ = manager.Run(ctx) }()
	// Let the manager open its watch before the event it should see.
	time.Sleep(200 * time.Millisecond)
	if _, err := client.Create(ctx, testWorkloadForMetrics()); err != nil {
		t.Fatalf("create workload: %v", err)
	}

	select {
	case <-reconciler.calls:
		cancel()
	case <-time.After(5 * time.Second):
		t.Fatal("reconciler was never called")
	}

	families, err := instruments.Registry.Gather()
	if err != nil {
		t.Fatalf("gather: %v", err)
	}
	found := false
	for _, family := range families {
		if family.GetName() != "territory_controller_reconcile_total" {
			continue
		}
		for _, metric := range family.GetMetric() {
			if metric.GetCounter().GetValue() >= 1 {
				found = true
			}
			labels := map[string]string{}
			for _, pair := range metric.GetLabel() {
				labels[pair.GetName()] = pair.GetValue()
			}
			if labels["reconciler"] != "test" || labels["outcome"] != "ok" {
				t.Errorf("unexpected labels %v", labels)
			}
		}
	}
	if !found {
		t.Error("no reconcile was counted")
	}
}

func testWorkloadForMetrics() *v1alpha1.Workload {
	workload := &v1alpha1.Workload{}
	workload.TypeMeta = v1alpha1.TypeMeta{APIVersion: v1alpha1.GroupVersion, Kind: v1alpha1.KindWorkload}
	workload.ObjectMeta.Name = "metrics-demo"
	workload.Spec.Runtime = "minecraft.paper"
	workload.Spec.Server = v1alpha1.ServerSpec{Version: "1.21.11", EULA: true}
	return workload
}
