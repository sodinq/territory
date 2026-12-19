package api

import (
	"net/http"
	"strconv"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

// Labels are kept to the route pattern (never the resource name) so that
// cardinality stays bounded no matter how many workloads a cluster runs.
type metrics struct {
	registry *prometheus.Registry

	requests      *prometheus.CounterVec
	duration      *prometheus.HistogramVec
	activeWatches prometheus.Gauge
	auditDropped  prometheus.Counter
	rateLimited   *prometheus.CounterVec
}

func newMetrics(reg *prometheus.Registry) *metrics {
	m := &metrics{
		registry: reg,
		requests: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "territory_apiserver_requests_total",
			Help: "Total API server requests by method, route pattern and status code.",
		}, []string{"method", "pattern", "code"}),
		duration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "territory_apiserver_request_duration_seconds",
			Help:    "API server request latency by method and route pattern.",
			Buckets: prometheus.DefBuckets,
		}, []string{"method", "pattern"}),
		activeWatches: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "territory_apiserver_active_watches",
			Help: "Watch streams currently open.",
		}),
		auditDropped: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "territory_apiserver_audit_dropped_total",
			Help: "Audit records dropped because the queue was full or the write failed.",
		}),
		rateLimited: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "territory_apiserver_rate_limited_total",
			Help: "Requests rejected by the rate limiter by endpoint bucket.",
		}, []string{"endpoint"}),
	}
	reg.MustRegister(m.requests, m.duration, m.activeWatches, m.auditDropped, m.rateLimited)
	return m
}

func (m *metrics) handler() http.Handler {
	return promhttp.HandlerFor(m.registry, promhttp.HandlerOpts{})
}

func (m *metrics) watchStarted() { m.activeWatches.Inc() }

func (m *metrics) watchFinished() { m.activeWatches.Dec() }

func (m *metrics) instrument(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		started := time.Now()
		recorder := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(recorder, r)
		elapsed := time.Since(started).Seconds()

		// r.Pattern is only populated after the mux has routed the
		// request, which is why the labels are read here and not before.
		pattern := r.Pattern
		if pattern == "" {
			pattern = "unmatched"
		}
		m.requests.WithLabelValues(r.Method, pattern, strconv.Itoa(recorder.status)).Inc()
		m.duration.WithLabelValues(r.Method, pattern).Observe(elapsed)
	})
}

// statusRecorder captures the response status while keeping the
// ResponseWriter's optional interfaces (Flusher, Unwrap) available, so that
// watch streams still stream through the instrumentation wrapper.
type statusRecorder struct {
	http.ResponseWriter
	status      int
	wroteHeader bool
}

func (s *statusRecorder) WriteHeader(code int) {
	if !s.wroteHeader {
		s.status = code
		s.wroteHeader = true
	}
	s.ResponseWriter.WriteHeader(code)
}

func (s *statusRecorder) Write(p []byte) (int, error) {
	if !s.wroteHeader {
		s.wroteHeader = true
	}
	return s.ResponseWriter.Write(p)
}

func (s *statusRecorder) Flush() {
	if flusher, ok := s.ResponseWriter.(http.Flusher); ok {
		flusher.Flush()
	}
}

func (s *statusRecorder) Unwrap() http.ResponseWriter { return s.ResponseWriter }
