// Package metrics holds the webhook's Prometheus metrics.
package metrics

import (
	"net/http"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

const namespace = "external_dns_sig0lease"

// Metrics are the webhook's metrics, on a registry of their own.
type Metrics struct {
	registry *prometheus.Registry
	// Names is how many names the webhook holds.
	Names prometheus.Gauge
	// Updates counts updates sent to the proxy, by operation and outcome.
	Updates *prometheus.CounterVec
	// UpdateSeconds is how long the proxy took to answer.
	UpdateSeconds prometheus.Histogram
	// Lost counts names whose lease ran out or that another key took.
	Lost prometheus.Counter
	// Resolutions counts lookups of CNAME targets published as addresses.
	Resolutions *prometheus.CounterVec
}

// New returns the metrics of this version of the webhook.
func New(version string) *Metrics {
	m := &Metrics{
		registry: prometheus.NewRegistry(),
		Names: prometheus.NewGauge(prometheus.GaugeOpts{
			Namespace: namespace, Name: "names", Help: "Names held by the webhook.",
		}),
		Updates: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: namespace, Name: "updates_total", Help: "Updates sent to the sig0lease proxy.",
		}, []string{"operation", "outcome"}),
		UpdateSeconds: prometheus.NewHistogram(prometheus.HistogramOpts{
			Namespace: namespace, Name: "update_duration_seconds", Help: "Time the sig0lease proxy took to answer an update.",
			Buckets: []float64{.01, .025, .05, .1, .25, .5, 1, 2.5, 5, 10, 20},
		}),
		Lost: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: namespace, Name: "names_lost_total", Help: "Names lost because their lease ran out or another key holds them.",
		}),
		Resolutions: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: namespace, Name: "cname_resolutions_total", Help: "Lookups of CNAME targets that are published as addresses.",
		}, []string{"result"}),
	}
	info := prometheus.NewGauge(prometheus.GaugeOpts{
		Namespace: namespace, Name: "build_info", Help: "The running version.", ConstLabels: prometheus.Labels{"version": version},
	})
	info.Set(1)
	m.registry.MustRegister(info, m.Names, m.Updates, m.UpdateSeconds, m.Lost, m.Resolutions,
		collectors.NewGoCollector(), collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))
	return m
}

// Handler serves the metrics.
func (m *Metrics) Handler() http.Handler {
	return promhttp.HandlerFor(m.registry, promhttp.HandlerOpts{})
}

// Update records an update's outcome and duration.
func (m *Metrics) Update(operation, outcome string, took time.Duration) {
	m.Updates.WithLabelValues(operation, outcome).Inc()
	m.UpdateSeconds.Observe(took.Seconds())
}
