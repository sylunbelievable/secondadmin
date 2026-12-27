package metrics

import (
	"net/http"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

// Registry owns the process Prometheus registry and core metric families.
type Registry struct {
	Prom *prometheus.Registry

	HTTPRequestsTotal   *prometheus.CounterVec
	HTTPRequestDuration *prometheus.HistogramVec

	DBReplicaHealthy        *prometheus.GaugeVec
	DBReplicaLagBytes       *prometheus.GaugeVec
	DBReplicaFallbackTotal  *prometheus.CounterVec
	DBPoolWaitCountTotal    *prometheus.GaugeVec
	DBPoolWaitDurationSec   *prometheus.GaugeVec
	DBPoolOpenConnections   *prometheus.GaugeVec
	DBPoolInUseConnections  *prometheus.GaugeVec
	OutboxPendingEvents     prometheus.Gauge
}

// NewRegistry creates an isolated Prometheus registry with Go, process, HTTP, and DB metrics.
func NewRegistry() *Registry {
	reg := prometheus.NewRegistry()
	reg.MustRegister(
		collectors.NewGoCollector(),
		collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}),
	)

	r := &Registry{
		Prom: reg,
		HTTPRequestsTotal: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: "secondadmin",
			Subsystem: "http",
			Name:      "requests_total",
			Help:      "Total HTTP requests processed.",
		}, []string{"engine", "method", "route", "status"}),
		HTTPRequestDuration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Namespace: "secondadmin",
			Subsystem: "http",
			Name:      "request_duration_seconds",
			Help:      "HTTP request latency distribution in seconds.",
			Buckets:   prometheus.DefBuckets,
		}, []string{"engine", "method", "route"}),
		DBReplicaHealthy: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Namespace: "secondadmin",
			Subsystem: "db",
			Name:      "replica_healthy",
			Help:      "Whether a PostgreSQL read replica is currently healthy (1) or evicted (0).",
		}, []string{"replica"}),
		DBReplicaLagBytes: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Namespace: "secondadmin",
			Subsystem: "db",
			Name:      "replica_lag_bytes",
			Help:      "Observed PostgreSQL replica replay lag in bytes.",
		}, []string{"replica"}),
		DBReplicaFallbackTotal: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: "secondadmin",
			Subsystem: "db",
			Name:      "replica_fallback_total",
			Help:      "Count of read operations routed or retried back to primary.",
		}, []string{"reason"}),
		DBPoolWaitCountTotal: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Namespace: "secondadmin",
			Subsystem: "db",
			Name:      "pool_wait_count",
			Help:      "Cumulative number of connections waited for.",
		}, []string{"pool"}),
		DBPoolWaitDurationSec: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Namespace: "secondadmin",
			Subsystem: "db",
			Name:      "pool_wait_duration_seconds",
			Help:      "Cumulative time blocked waiting for a DB connection.",
		}, []string{"pool"}),
		DBPoolOpenConnections: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Namespace: "secondadmin",
			Subsystem: "db",
			Name:      "pool_open_connections",
			Help:      "Current open connections in the DB pool.",
		}, []string{"pool"}),
		DBPoolInUseConnections: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Namespace: "secondadmin",
			Subsystem: "db",
			Name:      "pool_in_use_connections",
			Help:      "Current in-use connections in the DB pool.",
		}, []string{"pool"}),
		OutboxPendingEvents: prometheus.NewGauge(prometheus.GaugeOpts{
			Namespace: "secondadmin",
			Subsystem: "queue",
			Name:      "outbox_pending_events",
			Help:      "Current number of unpublished transactional outbox events waiting for NATS relay.",
		}),
	}

	reg.MustRegister(
		r.HTTPRequestsTotal,
		r.HTTPRequestDuration,
		r.DBReplicaHealthy,
		r.DBReplicaLagBytes,
		r.DBReplicaFallbackTotal,
		r.DBPoolWaitCountTotal,
		r.DBPoolWaitDurationSec,
		r.DBPoolOpenConnections,
		r.DBPoolInUseConnections,
		r.OutboxPendingEvents,
	)

	return r
}

// Handler returns the Prometheus scrape HTTP handler for this registry.
func (r *Registry) Handler() http.Handler {
	return promhttp.HandlerFor(r.Prom, promhttp.HandlerOpts{})
}
