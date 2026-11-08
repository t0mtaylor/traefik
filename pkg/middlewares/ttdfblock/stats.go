package ttdfblock

import (
	"context"
	"os"
	"sync/atomic"
	"time"
)

// defaultStatsPrefix mirrors dynamic.TTDFBlockDefaultStatsPrefix; duplicated as a local const to
// keep this file free of a config dependency.
const defaultStatsPrefix = "ttdf:stats:"

// Stat field names. These are the suffixes of the per-node keys (ttdf:stats:<node>:<field>)
// that the read-only /api/ttdf endpoint reads back.
const (
	// statTotal counts submission CANDIDATES that passed the whitelist and were enqueued to the
	// background submit pipeline (the superset of the terminal outcomes below).
	statTotal = "total"
	// statMonitor counts monitor (non-destructive ban event) submissions that succeeded.
	statMonitor = "monitor"
	// statEnforce counts enforce (add_long_term_block) submissions that succeeded.
	statEnforce = "enforce"
	// statDeduped counts candidates suppressed by the cluster-wide single-flight dedupe (another
	// task, or an earlier hit this window, already submitted this IP).
	statDeduped = "deduped"
	// statRateLimited counts candidates suppressed by the global rate cap.
	statRateLimited = "rate_limited"
	// statSuppressedWhitelist counts candidates suppressed because the resolved real IP is in the
	// whitelist trie (trusted proxy / Wikimedia / configured). Never submitted.
	statSuppressedWhitelist = "suppressed_whitelist"
	// statDropped counts hot-path drops: the bounded submit channel was full, or the real IP
	// could not be resolved. The request still passed.
	statDropped = "dropped"
	// statApiError counts background submission failures (TTDF API error, breaker open, or
	// valkey error on the submit path). Fail-open: the request already passed.
	statApiError = "api_error"

	statWhitelistSize = "whitelist_size"
	statRefreshTS     = "refresh_ts"
)

var statCounterFields = []string{
	statTotal, statMonitor, statEnforce, statDeduped, statRateLimited, statSuppressedWhitelist, statDropped, statApiError,
}

var statGaugeFields = []string{statWhitelistSize, statRefreshTS}

// statsCollector mirrors the submission counters into valkey as per-node keys so the read-only
// dashboard has live, swarm-wide figures. The hot path only does a lock-free atomic add; a
// background flusher pipelines the accumulated deltas to valkey periodically. Fail-open: a flush
// error never touches the request path and the deltas are retried on the next tick.
type statsCollector struct {
	store  Store
	prefix string
	node   string

	counts map[string]*atomic.Int64
	gauges map[string]*atomic.Int64

	lastFlushOkMs atomic.Int64
}

func (s *statsCollector) lastFlushOk() int64 {
	if s == nil {
		return 0
	}
	return s.lastFlushOkMs.Load()
}

// newStatsCollector builds a collector. prefix falls back to the default; node falls back to
// TTDF_NODE then the hostname so each swarm node writes a distinct key namespace.
func newStatsCollector(store Store, prefix, node string) *statsCollector {
	if prefix == "" {
		prefix = defaultStatsPrefix
	}
	if node == "" {
		if n := os.Getenv("TTDF_NODE"); n != "" {
			node = n
		} else {
			node, _ = os.Hostname()
		}
	}
	if node == "" {
		node = "unknown"
	}
	s := &statsCollector{
		store:  store,
		prefix: prefix,
		node:   node,
		counts: make(map[string]*atomic.Int64, len(statCounterFields)),
		gauges: make(map[string]*atomic.Int64, len(statGaugeFields)),
	}
	for _, f := range statCounterFields {
		s.counts[f] = &atomic.Int64{}
	}
	for _, f := range statGaugeFields {
		s.gauges[f] = &atomic.Int64{}
	}
	return s
}

// incr bumps a counter. Lock-free and nil-safe; an unknown field is ignored.
func (s *statsCollector) incr(field string) {
	if s == nil {
		return
	}
	if c, ok := s.counts[field]; ok {
		c.Add(1)
	}
}

// setGauge records an absolute gauge value. Nil-safe.
func (s *statsCollector) setGauge(field string, v int64) {
	if s == nil {
		return
	}
	if g, ok := s.gauges[field]; ok {
		g.Store(v)
	}
}

func (s *statsCollector) key(field string) string {
	return s.prefix + s.node + ":" + field
}

// flush pipelines the accumulated counter deltas (INCRBY) and current gauges (SET) to valkey.
// On error the counter deltas are added back so the next flush retries them.
func (s *statsCollector) flush(ctx context.Context) {
	if s == nil || s.store == nil {
		return
	}
	incr := make(map[string]int64, len(s.counts))
	for field, c := range s.counts {
		if d := c.Swap(0); d != 0 {
			incr[s.key(field)] = d
		}
	}
	set := make(map[string]int64, len(s.gauges))
	for field, g := range s.gauges {
		set[s.key(field)] = g.Load()
	}
	if len(incr) == 0 && len(set) == 0 {
		return
	}
	cctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if err := s.store.FlushStats(cctx, incr, set); err != nil {
		for field, d := range incr {
			suffix := field[len(s.prefix)+len(s.node)+1:]
			if c, ok := s.counts[suffix]; ok {
				c.Add(d)
			}
		}
		return
	}
	s.lastFlushOkMs.Store(time.Now().UnixMilli())
}

func (s *statsCollector) flushLoop(ctx context.Context, interval time.Duration) {
	if s == nil || s.store == nil {
		return
	}
	if interval <= 0 {
		interval = 5 * time.Second
	}
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			s.flush(context.Background())
			return
		case <-t.C:
			s.flush(ctx)
		}
	}
}
