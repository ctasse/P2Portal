package server

import (
	"net/http"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

// Metrics owns one registry per server instance so tests can create isolated
// servers without duplicate-registration panics.
type Metrics struct {
	Registry *prometheus.Registry

	ActiveRooms             prometheus.Gauge
	ActiveConnections       *prometheus.GaugeVec
	BytesRelayed            *prometheus.CounterVec
	Messages                *prometheus.CounterVec
	JoinFailures            *prometheus.CounterVec
	RateLimited             prometheus.Counter
	SlowConsumerDisconnects prometheus.Counter
	TransferDuration        prometheus.Histogram
	TransferSize            prometheus.Histogram
	ResumeRequests          prometheus.Counter
}

func NewMetrics() *Metrics {
	reg := prometheus.NewRegistry()
	f := promauto.With(reg)

	m := &Metrics{
		Registry: reg,
		ActiveRooms: f.NewGauge(prometheus.GaugeOpts{
			Name: "relay_active_rooms",
			Help: "Number of rooms currently registered in the relay.",
		}),
		ActiveConnections: f.NewGaugeVec(prometheus.GaugeOpts{
			Name: "relay_active_connections",
			Help: "Number of active WebSocket connections by role.",
		}, []string{"role"}),
		BytesRelayed: f.NewCounterVec(prometheus.CounterOpts{
			Name: "relay_bytes_relayed_total",
			Help: "File payload bytes relayed, by direction.",
		}, []string{"direction"}),
		Messages: f.NewCounterVec(prometheus.CounterOpts{
			Name: "relay_messages_total",
			Help: "Relayed messages by protocol message type.",
		}, []string{"type"}),
		JoinFailures: f.NewCounterVec(prometheus.CounterOpts{
			Name: "relay_room_join_failures_total",
			Help: "Rejected room join attempts by reason.",
		}, []string{"reason"}),
		RateLimited: f.NewCounter(prometheus.CounterOpts{
			Name: "relay_rate_limited_total",
			Help: "Requests rejected by the per-IP rate limiter or failure backoff.",
		}),
		SlowConsumerDisconnects: f.NewCounter(prometheus.CounterOpts{
			Name: "relay_slow_consumer_disconnects_total",
			Help: "Connections closed because their bounded send queue was full.",
		}),
		TransferDuration: f.NewHistogram(prometheus.HistogramOpts{
			Name:    "relay_transfer_duration_seconds",
			Help:    "End-to-end transfer duration for completed relay transfers.",
			Buckets: prometheus.ExponentialBuckets(0.1, 2, 14),
		}),
		TransferSize: f.NewHistogram(prometheus.HistogramOpts{
			Name:    "relay_transfer_size_bytes",
			Help:    "Size of completed relay transfers in bytes.",
			Buckets: prometheus.ExponentialBuckets(1024, 4, 12),
		}),
		ResumeRequests: f.NewCounter(prometheus.CounterOpts{
			Name: "relay_resume_requests_total",
			Help: "Number of valid RESUME_REQUEST messages processed.",
		}),
	}
	// Expose zero-valued role gauges immediately so /metrics always shows the
	// full label set, even before the first connection.
	m.ActiveConnections.WithLabelValues("sender").Add(0)
	m.ActiveConnections.WithLabelValues("receiver").Add(0)
	return m
}

// Handler exposes the metrics registry for the dedicated metrics listener.
func (m *Metrics) Handler() http.Handler {
	return promhttp.HandlerFor(m.Registry, promhttp.HandlerOpts{})
}

// IncMessage is a small helper for message accounting.
func (m *Metrics) IncMessage(kind string) {
	if kind == "" {
		kind = "unknown"
	}
	m.Messages.WithLabelValues(kind).Inc()
}
