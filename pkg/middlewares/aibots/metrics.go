package aibots

import (
	"github.com/prometheus/client_golang/prometheus"
)

// Metrics holds the Prometheus collectors for the hot path, registered on a dedicated registry
// owned by the middleware (mirrors wafqueue.Metrics; wiring into traefik's own registry is a
// future step).
type Metrics struct {
	Registry *prometheus.Registry

	Requests  *prometheus.CounterVec // aibots_requests_total{action}
	Matched   *prometheus.CounterVec // aibots_matched_total{category}
	Blocked   *prometheus.CounterVec // aibots_blocked_total{category}
	Referrals *prometheus.CounterVec // aibots_referrals_total{host}
	ListSize  prometheus.Gauge       // aibots_list_size
	HotPath   prometheus.Histogram   // aibots_hotpath_latency_seconds
}

// Hot-path action labels.
const (
	ActionPass      = "pass"
	ActionMonitor   = "monitor"
	ActionBlock     = "block"
	ActionScope     = "scope"
	ActionReferral  = "referral"
)

// NewMetrics builds the collectors and registers them on a fresh registry.
func NewMetrics() *Metrics {
	reg := prometheus.NewRegistry()
	m := &Metrics{
		Registry: reg,
		Requests: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "aibots_requests_total",
			Help: "Total requests seen by the AI bots monitor, by hot-path action.",
		}, []string{"action"}),
		Matched: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "aibots_matched_total",
			Help: "Total AI-bot UA matches, by derived category.",
		}, []string{"category"}),
		Blocked: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "aibots_blocked_total",
			Help: "Total AI-bot requests blocked (block mode only), by derived category.",
		}, []string{"category"}),
		Referrals: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "aibots_referrals_total",
			Help: "Total AI-product referrals observed (Referer/Origin), by host.",
		}, []string{"host"}),
		ListSize: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "aibots_list_size",
			Help: "Number of active tokens in the live matcher.",
		}),
		HotPath: prometheus.NewHistogram(prometheus.HistogramOpts{
			Name:    "aibots_hotpath_latency_seconds",
			Help:    "Hot-path processing latency in seconds (target sub-millisecond).",
			Buckets: []float64{1e-6, 5e-6, 1e-5, 5e-5, 1e-4, 5e-4, 1e-3, 5e-3, 1e-2},
		}),
	}
	reg.MustRegister(m.Requests, m.Matched, m.Blocked, m.Referrals, m.ListSize, m.HotPath)
	return m
}

func (m *Metrics) action(a string) {
	if m != nil {
		m.Requests.WithLabelValues(a).Inc()
	}
}

func (m *Metrics) matched(category string) {
	if m != nil {
		m.Matched.WithLabelValues(category).Inc()
	}
}

func (m *Metrics) blocked(category string) {
	if m != nil {
		m.Blocked.WithLabelValues(category).Inc()
	}
}

func (m *Metrics) referral(host string) {
	if m != nil {
		m.Referrals.WithLabelValues(host).Inc()
	}
}

func (m *Metrics) observeHotPath(seconds float64) {
	if m != nil {
		m.HotPath.Observe(seconds)
	}
}
