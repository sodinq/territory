// Package metrics holds the Prometheus instruments shared by the control
// plane's components. The API server serves them; controllers and the
// scheduler record into the same registry, so one /metrics scrape covers the
// whole process.
package metrics

import (
	"net/http"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

// Set is the shared registry and its control-loop instruments.
type Set struct {
	Registry *prometheus.Registry

	// ReconcileTotal counts reconcile results by reconciler and outcome
	// ("ok", "error").
	ReconcileTotal *prometheus.CounterVec
	// ReconcileDurationSeconds observes how long each reconcile takes.
	ReconcileDurationSeconds *prometheus.HistogramVec
	// PlanDurationSeconds observes scheduler planning time.
	PlanDurationSeconds prometheus.Histogram
}

// New builds a registry with the control-loop instruments registered.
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
	}
	registry.MustRegister(set.ReconcileTotal, set.ReconcileDurationSeconds, set.PlanDurationSeconds)
	return set
}

// Handler serves the registry in Prometheus text format.
func (s *Set) Handler() http.Handler {
	return promhttp.HandlerFor(s.Registry, promhttp.HandlerOpts{})
}
