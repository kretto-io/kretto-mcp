package metrics

import (
	"net/http"
	"strconv"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

// namespace prefixes every metric of the server: kretto_mcp_*
const namespace = "kretto_mcp"

// Options are the static labels of the build info metric
type Options struct {
	// Version is the release of the server
	Version string
	// Commit is the commit the server was built from
	Commit string
}

// Metrics owns the Prometheus registry and the instruments of one server instance
type Metrics struct {
	registry *prometheus.Registry

	toolCalls    *prometheus.CounterVec
	toolDuration *prometheus.HistogramVec

	krettoRequests *prometheus.CounterVec
	krettoDuration *prometheus.HistogramVec
}

// New builds the registry and registers the instruments of the server
func New(opts Options) *Metrics {
	registry := prometheus.NewRegistry()

	buildInfo := prometheus.NewGauge(prometheus.GaugeOpts{
		Namespace: namespace,
		Name:      "build_info",
		Help:      "Build information of the server; the value is always 1",
		ConstLabels: prometheus.Labels{
			"version": opts.Version,
			"commit":  opts.Commit,
		},
	})
	buildInfo.Set(1)

	m := &Metrics{
		registry: registry,
		toolCalls: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: namespace,
			Name:      "tool_calls_total",
			Help:      "MCP tool calls by tool and result (ok, error)",
		}, []string{"tool", "result"}),
		toolDuration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Namespace:                      namespace,
			Name:                           "tool_duration_seconds",
			Help:                           "Duration of the MCP tool calls by tool",
			NativeHistogramBucketFactor:    1.1,
			NativeHistogramMaxBucketNumber: 160,
		}, []string{"tool"}),
		krettoRequests: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: namespace,
			Name:      "kretto_requests_total",
			Help:      "Outgoing kretto HTTP API requests by method, route template and status code; code 0 means the request failed without a response",
		}, []string{"method", "route", "code"}),
		krettoDuration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Namespace:                      namespace,
			Name:                           "kretto_requests_duration_seconds",
			Help:                           "Duration of the outgoing kretto HTTP API requests by method and route template",
			NativeHistogramBucketFactor:    1.1,
			NativeHistogramMaxBucketNumber: 160,
		}, []string{"route", "method"}),
	}

	registry.MustRegister(buildInfo, m.toolCalls, m.toolDuration, m.krettoRequests, m.krettoDuration)

	metricsExtension.RegisterCollectors(registry)

	return m
}

// Handler serves the registry of the instance in the Prometheus exposition format
func (m *Metrics) Handler() http.Handler {
	if m == nil {
		return http.NotFoundHandler()
	}

	return promhttp.HandlerFor(m.registry, promhttp.HandlerOpts{})
}

// ObserveToolCall records one MCP tool call
func (m *Metrics) ObserveToolCall(tool, result string, duration time.Duration) {
	if m == nil {
		return
	}

	m.toolCalls.WithLabelValues(tool, result).Inc()
	m.toolDuration.WithLabelValues(tool).Observe(duration.Seconds())
}

// ObserveKrettoRequest records one outgoing kretto HTTP API request
func (m *Metrics) ObserveKrettoRequest(method, path string, status int, duration time.Duration) {
	if m == nil {
		return
	}

	route := routeTemplate(path)

	m.krettoRequests.WithLabelValues(method, route, strconv.Itoa(status)).Inc()
	m.krettoDuration.WithLabelValues(route, method).Observe(duration.Seconds())
}
