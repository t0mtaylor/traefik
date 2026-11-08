package ttdfblock

import (
	"context"
	"time"

	"github.com/traefik/traefik/v3/pkg/boomcodec"
)

// healthLoop publishes the connection-health heartbeat every interval (off the request path), so
// /api/ttdf reports link state from this cached value rather than probing the TTDF API itself. A
// departing node SHOULD go stale, so no final heartbeat is written on shutdown.
func (m *ttdfBlock) healthLoop(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		interval = healthInterval
	}
	m.publishHealth(ctx)
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			m.publishHealth(ctx)
		}
	}
}

// publishHealth writes one heartbeat (BOOM blob). Best-effort: on a down valkey the SET fails and
// the key goes stale, which the dashboard reads as DOWN. No secret is ever included.
func (m *ttdfBlock) publishHealth(ctx context.Context) {
	if m.store == nil || m.stats == nil {
		return
	}
	snap := m.breaker.snapshot()
	mode := "monitor"
	if !m.monitor {
		mode = "enforce"
	}
	blob, err := boomcodec.Marshal(map[string]any{
		"node":             m.stats.node,
		"ts":               time.Now().UnixMilli(),
		"endpoint":         m.valkeyEndpoint,
		"apiEndpoint":      m.endpoint,
		"mode":             mode,
		"breakerState":     snap.State,
		"breakerOpenCount": snap.OpenCount,
		"lastSubmitOkMs":   m.lastSubmitOkMs.Load(),
		"lastFlushOkMs":    m.stats.lastFlushOk(),
		"lastErrorMs":      snap.LastErrMs,
		"lastError":        snap.LastErr,
		"db":               int64(m.valkeyDB),
		"authConfigured":   m.authConfigured,
		"rateLimitPerMin":  int64(m.rateLimitPerMin),
		"dedupeTTLSec":     int64(m.dedupeTTL / time.Second),
		"killSwitch":       m.killSwitch || m.killCached.Load(),
	})
	if err != nil {
		return
	}
	cctx, cancel := context.WithTimeout(ctx, valkeyDialTimeout+valkeyWriteTimeout)
	defer cancel()
	_ = m.store.SetHealth(cctx, healthKeyPrefix+m.stats.node, string(blob), healthTTL)
}

// killPollLoop polls the out-of-band valkey kill key into the cached atomic, off the request
// path, so the hot path never issues a valkey GET. On error it keeps the last-known value
// (fail-open: a valkey hiccup never silently flips the kill switch on).
func (m *ttdfBlock) killPollLoop(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		interval = killInterval
	}
	m.pollKill(ctx)
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			m.pollKill(ctx)
		}
	}
}

func (m *ttdfBlock) pollKill(ctx context.Context) {
	if m.store == nil {
		return
	}
	cctx, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
	defer cancel()
	on, err := m.store.KillSwitch(cctx, killSwitchKey)
	if err != nil {
		return
	}
	m.killCached.Store(on)
}

// refreshLoop periodically rebuilds the whitelist trie from the always-on seed (trusted proxies
// ∪ Wikimedia ∪ ResolveIPs) unioned with the configured valkey WhitelistKeys. On error it keeps
// the last-known trie (the seed is always present), never emptying a populated whitelist.
func (m *ttdfBlock) refreshLoop(ctx context.Context, interval time.Duration) {
	m.refreshOnce(ctx)
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			m.refreshOnce(ctx)
		}
	}
}

func (m *ttdfBlock) refreshOnce(ctx context.Context) {
	if m.store == nil {
		return
	}
	entries := append([]string{}, m.whitelistSeed...)
	if len(m.whitelistKey) > 0 {
		cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		wl, err := m.store.Members(cctx, m.whitelistKey)
		cancel()
		if err == nil {
			entries = append(entries, wl...)
		}
	}
	m.whitelist.Swap(BuildTrie(entries))
	m.stats.setGauge(statWhitelistSize, int64(m.whitelist.Len()))
	m.stats.setGauge(statRefreshTS, time.Now().UnixMilli())
}
