package metrics

import (
	"net/http"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

type Set struct {
	Registry                 *prometheus.Registry
	ReconcileTotal           *prometheus.CounterVec
	ReconcileDurationSeconds *prometheus.HistogramVec
	PlanDurationSeconds      prometheus.Histogram
	Leader                   prometheus.Gauge
	StorageUp                prometheus.Gauge
	NodeReady                *prometheus.GaugeVec
}

func New() *Set {
	registry := prometheus.NewRegistry()
	set := &Set{
		Registry: registry,
		ReconcileTotal: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "territory_controller_reconcile_total",
			Help: "Reconcile runs by reconciler and outcome.",
		}, []string{"reconciler", "outcome"}),
		ReconcileDurationSeconds: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "territory_controller_reconcile_duration_seconds",
			Help:    "Reconcile duration by reconciler.",
			Buckets: prometheus.DefBuckets,
		}, []string{"reconciler"}),
		PlanDurationSeconds: prometheus.NewHistogram(prometheus.HistogramOpts{
			Name:    "territory_scheduler_plan_duration_seconds",
			Help:    "Time spent computing placement decisions.",
			Buckets: prometheus.DefBuckets,
		}),
		Leader: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "territory_control_plane_leader",
			Help: "1 on the replica holding the single-writer election, 0 on a follower.",
		}),
		StorageUp: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "territory_storage_up",
			Help: "1 while etcd is reachable, 0 when the storage probe fails.",
		}),
		NodeReady: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "territory_node_ready",
			Help: "1 while the node's phase is Ready, 0 otherwise.",
		}, []string{"node"}),
	}
	registry.MustRegister(set.ReconcileTotal, set.ReconcileDurationSeconds, set.PlanDurationSeconds, set.Leader, set.StorageUp, set.NodeReady)
	return set
}

func (s *Set) Handler() http.Handler {
	return promhttp.HandlerFor(s.Registry, promhttp.HandlerOpts{})
}
