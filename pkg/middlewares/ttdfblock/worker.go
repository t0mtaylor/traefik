package ttdfblock

import (
	"context"
	"strconv"
	"strings"
	"time"

	"github.com/traefik/traefik/v3/pkg/boomcodec"
)

// submitLoop drains the bounded submit channel and processes one job at a time. It never touches
// the request hot path. A panic is recovered so a malformed job can never crash traefik.
func (m *ttdfBlock) submitLoop(ctx context.Context) {
	defer func() { _ = recover() }()
	for {
		select {
		case <-ctx.Done():
			return
		case job := <-m.jobs:
			m.submitOne(ctx, job)
		}
	}
}

// submitOne runs the full background pipeline for one candidate: breaker → global rate cap →
// cluster-wide single-flight dedupe → TTDF submission. Every stage fails open (drop the submit,
// count the outcome); the request it came from has already passed.
//
// SAFETY: a MONITOR middleware only ever calls SubmitMonitor (the non-destructive ban event).
// SubmitEnforce (add_long_term_block) is reached ONLY when the job was enqueued with enforce
// set, which happens only when the middleware is in ENFORCE mode (Monitor=false).
func (m *ttdfBlock) submitOne(ctx context.Context, job submitJob) {
	if m.store == nil {
		m.stats.incr(statApiError)
		return
	}
	// Circuit breaker: when TTDF/valkey is known-down, skip the work entirely.
	if !m.breaker.allow() {
		m.stats.incr(statApiError)
		return
	}

	// Global (swarm-wide) rate cap. A valkey error here fails open (allowed=true) so a rate-key
	// hiccup never silently drops every submission.
	rateKey := rateKeyPrefix + strconv.FormatInt(time.Now().Unix()/60, 10)
	rctx, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	allowed, _ := m.store.RateAllow(rctx, rateKey, m.rateLimitPerMin, rateWindow)
	cancel()
	if !allowed {
		m.stats.incr(statRateLimited)
		return
	}

	// Cluster-wide single-flight: only the winning task of the (up to 3) swarm submits actually
	// reports the IP; the others count deduped. A valkey error means we cannot guarantee
	// single-flight, so we do NOT submit (fail-safe against a submission storm).
	dedupeKey := m.dedupeKeyPrefix + job.ip
	dctx, cancel2 := context.WithTimeout(ctx, 100*time.Millisecond)
	won, derr := m.store.SubmitOnce(dctx, dedupeKey, m.dedupeTTL)
	cancel2()
	if derr != nil {
		m.breaker.failure(m.redactErr(derr))
		m.stats.incr(statApiError)
		return
	}
	if !won {
		m.stats.incr(statDeduped)
		return
	}

	// Submit to the TTDF intake (bounded; the client enforces the 5s connect / ~8s total).
	sctx, cancel3 := context.WithTimeout(ctx, ttdfTotalTimeout)
	var serr error
	if job.enforce {
		serr = m.client.SubmitEnforce(sctx, job.ip, job.reason)
	} else {
		serr = m.client.SubmitMonitor(sctx, job.ip)
	}
	cancel3()
	if serr != nil {
		m.breaker.failure(m.redactErr(serr))
		m.stats.incr(statApiError)
		// Release the dedupe key so a later hit can retry (still bounded by the rate cap + the
		// now-tripping breaker), rather than silently losing the report for the whole window.
		rc, c := context.WithTimeout(ctx, 100*time.Millisecond)
		_ = m.store.ReleaseSubmit(rc, dedupeKey)
		c()
		return
	}

	m.breaker.success()
	m.lastSubmitOkMs.Store(time.Now().UnixMilli())
	if job.enforce {
		m.stats.incr(statEnforce)
	} else {
		m.stats.incr(statMonitor)
	}
	m.pushRecent(ctx, job)
}

// pushRecent appends the submission to the shared, capped recent feed read by /api/ttdf. The
// blob is a BOOM-encoded map (boomcodec). Best-effort and bounded; a failure is ignored.
func (m *ttdfBlock) pushRecent(ctx context.Context, job submitJob) {
	mode := "monitor"
	if job.enforce {
		mode = "enforce"
	}
	blob, err := boomcodec.Marshal(map[string]any{
		"ip":     job.ip,
		"mode":   mode,
		"reason": job.reason,
		"source": job.source,
		"node":   m.stats.node,
		"ts":     job.ts,
	})
	if err != nil {
		return
	}
	cctx, cancel := context.WithTimeout(ctx, 150*time.Millisecond)
	defer cancel()
	_ = m.store.PushRecent(cctx, recentFeedKey, string(blob), recentFeedCap)
}

// redactErr renders an error for display, stripping the valkey password and the TTDF API key if
// either ever appears, and bounding the length.
func (m *ttdfBlock) redactErr(err error) string {
	if err == nil {
		return ""
	}
	s := err.Error()
	if m.valkeyPassword != "" {
		s = strings.ReplaceAll(s, m.valkeyPassword, "***")
	}
	if m.apiKey != "" {
		s = strings.ReplaceAll(s, m.apiKey, "***")
	}
	return truncate(s, 200)
}
