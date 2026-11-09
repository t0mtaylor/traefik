package aibots

import (
	"context"
	"sync/atomic"

	"github.com/traefik/traefik/v3/pkg/instanceinfo"
	"time"
)

// defaultStatsPrefix mirrors dynamic.AIBotsDefaultStatsPrefix; duplicated as a local const to
// keep this file free of a config dependency.
const defaultStatsPrefix = "aibots:stats:"

// Fixed counter field names. These are the suffixes of the per-node keys
// (aibots:stats:<node>:<field>) that the read-only /api/aibots endpoint reads back.
const (
	statMonitored = "monitored" // matched while in monitor mode (advisory, passed)
	statMatched   = "matched"   // total UA matches (either mode)
	statBlocked   = "blocked"   // matched and blocked (block mode only)
	statScoped    = "scoped"    // scope-skipped (not inspected)
)

// Gauge field names (absolute values).
const (
	statListSize  = "listsize"
	statRefreshTS = "refresh_ts"
)

// catField / blockCatField / hpField / referralField build the dynamic per-category and
// per-referral-host counter suffixes. All possible keys are pre-created at construction (the
// category set and the referral-host set are both finite and known), so the hot path only does a
// lock-free map read + atomic add — never a map write.
func catField(c string) string      { return "cat:" + c }
func blockCatField(c string) string { return "blockcat:" + c }
func hpField(c string) string       { return "hp:" + c } // high-priority (respect:no) matches
func referralField(h string) string { return "referral:" + h }

// statsCollector mirrors the hot-path counters into valkey as per-node keys for the read-only
// dashboard. The hot path only does a lock-free atomic add on a pre-created counter; a background
// flusher pipelines the accumulated deltas to valkey. Fail-open: a flush error never touches the
// request path and the deltas are retried on the next tick.
type statsCollector struct {
	store  Store
	prefix string
	node   string

	counts map[string]*atomic.Int64 // cumulative deltas, swapped to 0 on flush
	gauges map[string]*atomic.Int64 // absolute values, read on flush

	lastFlushOkMs atomic.Int64
}

func (s *statsCollector) lastFlushOk() int64 {
	if s == nil {
		return 0
	}
	return s.lastFlushOkMs.Load()
}

// newStatsCollector builds a collector with every counter pre-created. prefix falls back to the
// default; node falls back to AIBOTS_NODE then the hostname.
func newStatsCollector(store Store, prefix, node string) *statsCollector {
	if prefix == "" {
		prefix = defaultStatsPrefix
	}
	if node == "" {
		// TRAEFIK_NODE_NAME -> WAF_NODE -> AIBOTS_NODE -> BOOM_NODE -> hostname. This makes the
		// per-node key namespace line up with mx01/mx02/mx03 when the node env is wired, and keeps
		// honouring AIBOTS_NODE for back-compat.
		node = instanceinfo.NodeName()
	}
	if node == "" {
		node = "unknown"
	}
	s := &statsCollector{
		store:  store,
		prefix: prefix,
		node:   node,
		counts: map[string]*atomic.Int64{},
		gauges: map[string]*atomic.Int64{},
	}
	// Fixed counters.
	for _, f := range []string{statMonitored, statMatched, statBlocked, statScoped} {
		s.counts[f] = &atomic.Int64{}
	}
	// Per-category counters (match / block / high-priority), for every derived category.
	for _, c := range categories {
		s.counts[catField(c)] = &atomic.Int64{}
		s.counts[blockCatField(c)] = &atomic.Int64{}
		s.counts[hpField(c)] = &atomic.Int64{}
	}
	// Per-referral-host counters, for every known AI-referral host.
	for _, h := range aiReferralHosts {
		s.counts[referralField(h)] = &atomic.Int64{}
	}
	// Gauges.
	for _, g := range []string{statListSize, statRefreshTS} {
		s.gauges[g] = &atomic.Int64{}
	}
	return s
}

// incr bumps a counter. Lock-free (map is read-only after construction) and nil-safe; an unknown
// field is ignored.
func (s *statsCollector) incr(field string) {
	if s == nil {
		return
	}
	if c, ok := s.counts[field]; ok {
		c.Add(1)
	}
}

func (s *statsCollector) setGauge(field string, v int64) {
	if s == nil {
		return
	}
	if g, ok := s.gauges[field]; ok {
		g.Store(v)
	}
}

func (s *statsCollector) key(field string) string { return s.prefix + s.node + ":" + field }

// flush pipelines accumulated counter deltas (INCRBY) and current gauges (SET) to valkey. On
// error the deltas are added back so the next flush retries them.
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
		for fullKey, d := range incr {
			suffix := fullKey[len(s.prefix)+len(s.node)+1:]
			if c, ok := s.counts[suffix]; ok {
				c.Add(d)
			}
		}
		return
	}
	s.lastFlushOkMs.Store(time.Now().UnixMilli())
}

// flushLoop flushes on an interval until ctx is cancelled, with a final best-effort flush.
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
