// Package wafqueue implements the async WAF hot-path middleware for the traefik fork.
//
// The middleware resolves the real client IP, checks an in-memory whitelist and blocklist
// CIDR trie, enqueues a compact inspection job onto a valkey stream, and passes the request to
// the backend immediately. Inspection happens out-of-band in the waf-worker service, keeping
// modsec off the request critical path.
//
// Every step fails OPEN: on any error (valkey down, resolver ambiguity, matcher unavailable)
// the request is passed to the backend, never blocked. The middleware defaults to shadow
// (observe-only) mode, in which it classifies, enqueues and logs "would-block" but never
// actually blocks — so even if deployed before enforcement is intended, it cannot take traffic
// down. See DESIGN.md at the repo root for the full architecture.
package nightowl

import (
	"context"
	"net/http"
	"net/netip"
	"regexp"
	"strings"
	"time"

	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
	"github.com/traefik/traefik/v3/pkg/boomcodec"
	"github.com/traefik/traefik/v3/pkg/instanceinfo"
	"github.com/traefik/traefik/v3/pkg/config/dynamic"
	"github.com/traefik/traefik/v3/pkg/middlewares"
)

const typeName = "NightOwl"

// healthKeyPrefix + healthTTL control the connection-health heartbeat the background plane
// publishes so /api/waf can report link state without dialing valkey. The TTL is a few health
// intervals so a node whose valkey link is dead (can't publish) goes stale/absent and the
// dashboard shows it DOWN.
const (
	healthKeyPrefix = "nightowl:health:"
	healthTTL       = 30 * time.Second
	healthInterval  = 5 * time.Second
)

// DefaultScopeSkip are the built-in path patterns whose requests are passed without enqueue
// (but still subject to the blocklist). These mirror the fleet FP fixes: static assets,
// HLS/stream segments, health probes, well-known, and mail-autodiscovery.
var DefaultScopeSkip = []string{
	`\.(?:ts|aac|m3u8|mp3|ogg|js|css|png|jpe?g|gif|svg|ico|woff2?|map)(?:$|\?)`,
	`^/(?:health|healthz|ping|status|metrics)/?$`,
	`^/\.well-known/`,
	`(?i)^/(?:autodiscover|autoconfig)`,
}

// enqueueJob is the compact job pushed to the stream.
type enqueueJob struct {
	ip     string
	method string
	path   string
	host   string
	ua     string
	ts     int64
	rid    string
}

type nightOwl struct {
	next http.Handler
	name string

	shadow      bool
	blockStatus int

	// --- NightOwl verdict layer (on top of the async-WAF base copied from wafqueue) ---
	tier         int    // tierLite | tierPro
	licenseOK    bool   // PRO license validated at construction; fail-safe => LITE
	siteName     string
	cookieSecret []byte // HMAC-SHA256 key for the __nightowl cookie (day|uaHash)
	checkStatus  int    // 503 - suspected (JS challenge)
	queueStatus  int    // 429 - temporary waiting room
	cookieTTL    int

	uaBan     []*regexp.Regexp // BLOCK tier
	uaQueue   []*regexp.Regexp // QUEUE tier
	pathAllow []*regexp.Regexp // always-pass

	streamKey    string
	streamMaxLen int64
	bannedKey    string
	whitelistKey []string
	blocklistKey []string

	// Connection config, kept for the health heartbeat (never the password itself).
	valkeyEndpoint string
	valkeyDB       int
	valkeyPassword string // held only to redact it out of error strings; never published
	authConfigured bool

	resolver  *RealIPResolver
	whitelist *Matcher
	blocklist *Matcher
	scopeSkip []*regexp.Regexp
	inline    []*regexp.Regexp

	store   Store
	metrics *Metrics
	stats   *statsCollector
	breaker *breaker

	jobs  chan enqueueJob
	retry *retryRing
}

// New builds the async WAF middleware. It never returns an error for a recoverable
// misconfiguration (bad regex is skipped with a warning) — the middleware must be impossible
// to turn into an outage.
func New(ctx context.Context, next http.Handler, config dynamic.NightOwl, name string) (http.Handler, error) {
	logger := middlewares.GetLogger(ctx, name, typeName)

	blockStatus := config.BlockStatus
	if blockStatus == 0 {
		blockStatus = dynamic.NightOwlDefaultBlockStatus
	}
	streamKey := config.StreamKey
	if streamKey == "" {
		streamKey = dynamic.NightOwlDefaultStreamKey
	}
	bannedKey := config.BannedKey
	if bannedKey == "" {
		bannedKey = dynamic.NightOwlDefaultBannedKey
	}
	streamMaxLen := config.StreamMaxLen
	if streamMaxLen == 0 {
		streamMaxLen = dynamic.NightOwlDefaultStreamMaxLen
	}
	refresh := time.Duration(config.RefreshInterval)
	if refresh <= 0 {
		refresh = 60 * time.Second
	}

	scopeSrc := config.ScopeSkip
	if len(scopeSrc) == 0 {
		scopeSrc = DefaultScopeSkip
	}

	checkStatus := config.CheckStatus
	if checkStatus == 0 {
		checkStatus = dynamic.NightOwlDefaultCheckStatus
	}
	queueStatus := config.QueueStatus
	if queueStatus == 0 {
		queueStatus = dynamic.NightOwlDefaultQueueStatus
	}
	cookieTTL := config.CookieTTL
	if cookieTTL == 0 {
		cookieTTL = dynamic.NightOwlDefaultCookieTTL
	}

	tier := tierLite
	if strings.EqualFold(config.Tier, "pro") {
		tier = tierPro
	}
	// License gate fails SAFE: a PRO tier with an absent/invalid key degrades to LITE
	// (logged once) and the request is never affected.
	licenseOK := tier == tierPro && verifyLicense(config.LicenseKey)
	if tier == tierPro && !licenseOK {
		logger.Warn().Msg("NightOwl: PRO tier requested but license invalid/absent — degrading to LITE")
		tier = tierLite
	}

	m := &nightOwl{
		next:         next,
		name:         name,
		shadow:       config.IsShadow(),
		blockStatus:  blockStatus,
		tier:         tier,
		licenseOK:    licenseOK,
		siteName:     config.SiteName,
		cookieSecret: []byte(config.CookieSecret),
		checkStatus:  checkStatus,
		queueStatus:  queueStatus,
		cookieTTL:    cookieTTL,
		uaBan:        compileRegexes(config.UABanRegex, logger),
		uaQueue:      compileRegexes(config.UAQueueRegex, logger),
		pathAllow:    compileRegexes(config.PathAllowRegex, logger),
		streamKey:    streamKey,
		streamMaxLen: streamMaxLen,
		bannedKey:    bannedKey,
		whitelistKey: config.WhitelistKeys,
		blocklistKey: config.BlocklistKeys,
		resolver:     NewRealIPResolver(config.RealIPHeaders, config.TrustedProxies),
		whitelist:    NewMatcher(),
		blocklist:    NewMatcher(),
		scopeSkip:    compileRegexes(scopeSrc, logger),
		inline:       compileRegexes(config.InlineRoutes, logger),
		metrics:      NewMetrics(),
		breaker:      newBreaker(3, 2*time.Second),
		jobs:         make(chan enqueueJob, 8192),
		retry:        newRetryRing(retryRingCap),

		valkeyEndpoint: valkeyEndpoint(config),
		valkeyDB:       config.ValkeyDB,
		valkeyPassword: config.ValkeyPassword,
		authConfigured: config.ValkeyPassword != "",
	}

	// Seed the whitelist with the trusted proxies as a belt-and-suspenders guard: a CDN edge
	// or internal proxy must never be blocked, even if it somehow lands in the blocklist.
	if len(config.TrustedProxies) > 0 {
		m.whitelist.Swap(BuildTrie(config.TrustedProxies))
		m.metrics.WhitelistSize.Set(float64(m.whitelist.Len()))
	}

	// Build the valkey store. A construction that cannot reach valkey is fine — every read is
	// fail-open and the tries stay empty (empty ⇒ no match ⇒ pass).
	if config.ValkeyAddr != "" || len(config.ValkeySentinels) > 0 {
		m.store = NewValkeyStore(config.ValkeyAddr, config.ValkeySentinels, config.ValkeyMaster, config.ValkeyPassword, config.ValkeyDB)
	}

	// Per-node stats mirror for the read-only /api/waf dashboard. Lives off the request
	// path: the hot path only does an atomic add, a background flusher pipelines to valkey.
	m.stats = newStatsCollector(m.store, config.StatsPrefix, "")

	// Report the ACTUAL loaded trie sizes to the dashboard from the start, before the first
	// refresh tick. The whitelist is seeded above from TrustedProxies (the fleet CF/CloudFront/
	// owner/CGNAT whitelist), so its size is non-zero immediately even when no valkey whitelist
	// keys are configured — the dashboard used to show "0 CIDRs" here, which read as an empty
	// whitelist when the trie actually holds the full set. These gauges are the TRUE trie
	// lengths, never a hardcoded value.
	m.stats.setGauge(statWhitelistSize, int64(m.whitelist.Len()))
	m.stats.setGauge(statBlocklistSize, int64(m.blocklist.Len()))

	if m.shadow {
		logger.Info().Msg("NightOwl middleware in SHADOW mode (observe-only, will never block)")
	} else {
		logger.Warn().Int("blockStatus", blockStatus).Msg("NightOwl middleware in ENFORCE mode (blocking enabled)")
	}

	// Background workers: enqueue dispatchers + the trie refresher. They stop when ctx is
	// cancelled (traefik cancels the provider context on config reload).
	for i := 0; i < 4; i++ {
		go m.enqueueLoop(ctx)
	}
	go m.retryLoop(ctx)
	go m.refreshLoop(ctx, refresh)
	go m.stats.flushLoop(ctx, 5*time.Second)
	go m.healthLoop(ctx, healthInterval)

	return m, nil
}

// valkeyEndpoint renders a display string for the configured valkey endpoint (never a secret).
func valkeyEndpoint(config dynamic.NightOwl) string {
	if len(config.ValkeySentinels) > 0 {
		return "sentinel:" + config.ValkeyMaster + "@" + strings.Join(config.ValkeySentinels, ",")
	}
	return config.ValkeyAddr
}

func compileRegexes(src []string, logger *zerolog.Logger) []*regexp.Regexp {
	out := make([]*regexp.Regexp, 0, len(src))
	for _, s := range src {
		re, err := regexp.Compile(s)
		if err != nil {
			logger.Warn().Str("pattern", s).Err(err).Msg("NightOwl: skipping invalid regex")
			continue
		}
		out = append(out, re)
	}
	return out
}

func (m *nightOwl) ServeHTTP(rw http.ResponseWriter, req *http.Request) {
	start := time.Now()

	// 1. Resolve the real client IP (fail-open: on failure we get the peer or a zero addr).
	ip := m.resolver.Resolve(req)

	// 2. Whitelist — highest precedence, beats every blocklist. Never enqueue, never block.
	if ip.IsValid() && m.whitelist.Contains(ip) {
		m.metrics.action(ActionWhitelist)
		m.stats.incr(statWhitelist)
		m.metrics.observeHotPath(time.Since(start).Seconds())
		m.next.ServeHTTP(rw, req)
		return
	}

	// 3. pathAllow — assets / robots / .well-known / the PoW route always pass.
	if matchAny(m.pathAllow, req.URL.Path) {
		m.metrics.action(ActionSkip)
		m.stats.incr(statScoped)
		m.metrics.observeHotPath(time.Since(start).Seconds())
		m.next.ServeHTTP(rw, req)
		return
	}

	// 4. NightOwl verdict tree: ban (hard-block) > queue (temporary) > valid cookie
	//    (pass) > check (challenge). The IP blocklist trie — the shared PRO inspection
	//    state written by the worker — folds into the BLOCK tier.
	verdict, source := m.classify(req, ip)
	if verdict != vPass {
		status, label := m.statusFor(verdict)
		if m.shadow {
			m.metrics.action(ActionWouldBlock)
			// Count the shadow preview under its OWN verdict tier, not always would_block.
			// label is "block" | "queue" | "check" (from statusFor), so "would_"+label maps
			// 1:1 onto statWouldBlock / statWouldQueue / statWouldCheck. incr ignores an
			// unknown action, so this can never write a stray key.
			m.stats.incr("would_" + label)
			m.metrics.block(source)
			m.logVerdict(req, ip, "would_"+label, source)
			m.metrics.observeHotPath(time.Since(start).Seconds())
			m.next.ServeHTTP(rw, req) // SHADOW: observe-only, never serve a gate page
			return
		}
		m.metrics.action(ActionBlock)
		m.stats.incr(statBlock)
		m.metrics.block(source)
		m.logVerdict(req, ip, label, source)
		m.writeVerdict(rw, verdict, status)
		m.metrics.observeHotPath(time.Since(start).Seconds())
		return
	}

	// 5. Pass. Scope-gate the async enqueue (PRO inspection plane), then proceed.
	if m.scoped(req.URL.Path) {
		m.metrics.action(ActionSkip)
		m.stats.incr(statScoped)
		m.metrics.observeHotPath(time.Since(start).Seconds())
		m.next.ServeHTTP(rw, req)
		return
	}
	m.enqueue(req, ip)
	m.metrics.action(ActionPass)
	m.stats.incr(statPass)
	m.metrics.observeHotPath(time.Since(start).Seconds())
	m.next.ServeHTTP(rw, req)
}

func (m *nightOwl) scoped(path string) bool {
	for _, re := range m.scopeSkip {
		if re.MatchString(path) {
			return true
		}
	}
	return false
}

// IsInline reports whether a path matches an InlineRoutes pattern (Phase-5 sync-block path).
// Exposed for tests and the future enforcement phase; it does not change Phase-1 behaviour.
func (m *nightOwl) IsInline(path string) bool {
	for _, re := range m.inline {
		if re.MatchString(path) {
			return true
		}
	}
	return false
}

// buildJob builds the compact inspection job from a request.
func buildJob(req *http.Request, ip netip.Addr) enqueueJob {
	return enqueueJob{
		ip:     ip.String(),
		method: req.Method,
		path:   req.URL.Path,
		host:   requestHost(req),
		ua:     truncate(req.UserAgent(), 256),
		ts:     time.Now().UnixMilli(),
		rid:    req.Header.Get("X-Request-Id"),
	}
}

// jobFields renders the stream field map (compact keys) sent via XADD.
func jobFields(job enqueueJob) map[string]any {
	return map[string]any{
		"ip":  job.ip,
		"m":   job.method,
		"p":   job.path,
		"h":   job.host,
		"ua":  job.ua,
		"ts":  job.ts,
		"rid": job.rid,
	}
}

func (m *nightOwl) enqueue(req *http.Request, ip netip.Addr) {
	job := buildJob(req, ip)
	// Non-blocking hand-off to the background dispatchers: the request NEVER waits on valkey
	// I/O. If the bounded channel is full (valkey slow/down and the drain has backed up) we
	// DROP the inspection job and return immediately — the request still passes. This is the
	// only backpressure the hot path can feel, and it is a constant-time channel send.
	select {
	case m.jobs <- job:
		m.metrics.action(ActionEnqueue)
		m.stats.incr(statEnqueue)
	default:
		m.metrics.failOpen(ReasonDrop)
		m.stats.incr(statDropped)
	}
}

func (m *nightOwl) enqueueLoop(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case job := <-m.jobs:
			m.flush(ctx, job)
		}
	}
}

// retryLoop drains the bounded retry ring back into valkey once the breaker allows. It is the
// ONLY replay path and never touches the request hot path. Every Enqueue goes through the same
// breaker + 100ms fail-fast timeout, so a still-down valkey can never make it block or hot-spin:
// a failed/forbidden probe stops the pass and it waits for the next tick. A panic is recovered
// so a malformed job can never crash traefik.
func (m *nightOwl) retryLoop(ctx context.Context) {
	defer func() { _ = recover() }()
	ticker := time.NewTicker(retryReplayInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			m.replayOnce(ctx)
		}
	}
}

// replayOnce replays up to maxReplayPerTick buffered jobs while valkey is reachable, in FIFO
// order, stopping at the first breaker-open or Enqueue failure (re-buffering that job so it is
// never lost). Bounded work per tick keeps it ctx-responsive.
func (m *nightOwl) replayOnce(ctx context.Context) {
	if m.store == nil {
		return
	}
	for i := 0; i < maxReplayPerTick; i++ {
		select {
		case <-ctx.Done():
			return
		default:
		}
		if !m.breaker.allow() {
			return
		}
		job, ok := m.retry.pop()
		if !ok {
			return
		}
		cctx, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
		err := m.store.Enqueue(cctx, m.streamKey, m.streamMaxLen, jobFields(job))
		cancel()
		if err != nil {
			m.breaker.failure(m.redactErr(err))
			m.retry.push(job)
			return
		}
		m.breaker.success()
		m.retry.markReplayed()
	}
}

func (m *nightOwl) flush(ctx context.Context, job enqueueJob) {
	if m.store == nil {
		m.metrics.failOpen(ReasonValkey)
		m.stats.incr(statFailOpen)
		return
	}
	// Circuit breaker: when valkey is known-down, skip the dial entirely (near-zero cost) so a
	// background dispatcher never blocks on a stalled valkey and the job channel drains fast,
	// keeping the hot-path drop path (non-blocking send) cheap.
	if !m.breaker.allow() {
		m.retry.push(job)
		m.metrics.failOpen(ReasonValkey)
		m.stats.incr(statFailOpen)
		return
	}
	cctx, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancel()
	if err := m.store.Enqueue(cctx, m.streamKey, m.streamMaxLen, jobFields(job)); err != nil {
		m.breaker.failure(m.redactErr(err))
		m.retry.push(job)
		m.metrics.failOpen(ReasonValkey)
		m.stats.incr(statFailOpen)
		return
	}
	m.breaker.success()
}

// redactErr renders a valkey error for display, stripping the configured password if it ever
// appears (go-redis dial/auth errors do not normally echo it, but never risk leaking a secret
// into the dashboard).
func (m *nightOwl) redactErr(err error) string {
	if err == nil {
		return ""
	}
	s := err.Error()
	if m.valkeyPassword != "" {
		s = strings.ReplaceAll(s, m.valkeyPassword, "***")
	}
	return truncate(s, 200)
}

// healthLoop publishes the connection-health heartbeat every interval (off the request path),
// so /api/waf reports link state from this cached value rather than dialing valkey. A final
// heartbeat is not written on shutdown — a departing node SHOULD go stale.
func (m *nightOwl) healthLoop(ctx context.Context, interval time.Duration) {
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

// nodeHealth is the JSON contract written to waf:health:<node> by the middleware and read by
// /api/waf. It carries the CACHED circuit-breaker state + last-success timestamps so the
// dashboard never needs a synchronous valkey ping. No secret is ever included.
type nodeHealth struct {
	Node             string `json:"node"`
	// NodeName/Container/Version identify WHICH container on WHICH node published this heartbeat.
	NodeName         string `json:"nodeName"`
	Container        string `json:"container"`
	Version          string `json:"version"`
	TS               int64  `json:"ts"` // heartbeat publish time (ms); staleness is measured from this
	Endpoint         string `json:"endpoint"`
	BreakerState     string `json:"breakerState"` // closed|open|half-open
	BreakerOpenCount int64  `json:"breakerOpenCount"`
	LastEnqueueOkMs  int64  `json:"lastEnqueueOkMs"`
	LastFlushOkMs    int64  `json:"lastFlushOkMs"`
	LastErrorMs      int64  `json:"lastErrorMs"`
	LastError        string `json:"lastError"`
	StreamKey        string `json:"streamKey"`
	StreamMaxLen     int64  `json:"streamMaxLen"`
	DB               int    `json:"db"`
	AuthConfigured   bool   `json:"authConfigured"`
	DialTimeoutMs    int64  `json:"dialTimeoutMs"`
	ReadTimeoutMs    int64  `json:"readTimeoutMs"`
	WriteTimeoutMs   int64  `json:"writeTimeoutMs"`
}

// publishHealth writes one heartbeat. Best-effort: on a down valkey the SET fails (bounded by a
// tiny timeout) and the key goes stale, which the dashboard reads as DOWN.
func (m *nightOwl) publishHealth(ctx context.Context) {
	if m.store == nil || m.stats == nil {
		return
	}
	snap := m.breaker.snapshot()
	id := instanceinfo.Get()
	h := nodeHealth{
		Node:             m.stats.node,
		NodeName:         id.NodeName,
		Container:        id.Container,
		Version:          id.Version,
		TS:               time.Now().UnixMilli(),
		Endpoint:         m.valkeyEndpoint,
		BreakerState:     snap.State,
		BreakerOpenCount: snap.OpenCount,
		LastEnqueueOkMs:  snap.LastOkMs,
		LastFlushOkMs:    m.stats.lastFlushOk(),
		LastErrorMs:      snap.LastErrMs,
		LastError:        snap.LastErr,
		StreamKey:        m.streamKey,
		StreamMaxLen:     m.streamMaxLen,
		DB:               m.valkeyDB,
		AuthConfigured:   m.authConfigured,
		DialTimeoutMs:    valkeyDialTimeout.Milliseconds(),
		ReadTimeoutMs:    valkeyReadTimeout.Milliseconds(),
		WriteTimeoutMs:   valkeyWriteTimeout.Milliseconds(),
	}
	// Flag-gated wire encoding: BOOM when BOOM_WIRE is on (savings fold onto /api/boom),
	// otherwise plain JSON exactly as before. The reader (handler_waf.applyHealth) reads-both.
	b, err := boomcodec.MarshalWire(h)
	if err != nil {
		return
	}
	cctx, cancel := context.WithTimeout(ctx, valkeyDialTimeout+valkeyWriteTimeout)
	defer cancel()
	_ = m.store.SetHealth(cctx, healthKeyPrefix+m.stats.node, string(b), healthTTL)
}

// refreshLoop periodically rebuilds the whitelist and blocklist tries from valkey. On error it
// keeps the last-known tries (feed-stale) and never empties a populated trie on a transient
// failure.
func (m *nightOwl) refreshLoop(ctx context.Context, interval time.Duration) {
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

func (m *nightOwl) refreshOnce(ctx context.Context) {
	if m.store == nil {
		return
	}
	cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	// Whitelist: configured sets + always the trusted proxies.
	if wl, err := m.store.Members(cctx, m.whitelistKey); err == nil {
		if len(wl) > 0 {
			t := BuildTrie(wl)
			// Keep the trusted-proxy seed as well.
			m.whitelist.Swap(t)
			m.metrics.WhitelistSize.Set(float64(t.Len()))
			m.stats.setGauge(statWhitelistSize, int64(t.Len()))
		}
	} else {
		m.metrics.failOpen(ReasonRefresh)
	}

	// Blocklist: configured sets + the worker-detected ban set.
	blKeys := append(append([]string{}, m.blocklistKey...), m.bannedKey)
	if bl, err := m.store.Members(cctx, blKeys); err == nil {
		if len(bl) > 0 {
			t := BuildTrie(bl)
			m.blocklist.Swap(t)
			m.metrics.BlocklistSize.Set(float64(t.Len()))
			m.stats.setGauge(statBlocklistSize, int64(t.Len()))
		}
	} else {
		m.metrics.failOpen(ReasonRefresh)
	}

	if d, err := m.store.QueueDepth(cctx, m.streamKey); err == nil {
		m.metrics.QueueDepth.Set(float64(d))
	}

	// Always report the ACTUAL live trie sizes (len of the loaded CIDR tries), not the size of
	// the sets just fetched from valkey. The whitelist keeps its TrustedProxies seed even when
	// no valkey whitelist keys are configured, so this is the true count the dashboard shows
	// (~233 whitelist CIDRs; blocklist legitimately 0 in shadow until the worker ban-feed is
	// loaded). Keeping it unconditional means a transient refresh error never resets the gauge.
	m.stats.setGauge(statWhitelistSize, int64(m.whitelist.Len()))
	m.stats.setGauge(statBlocklistSize, int64(m.blocklist.Len()))
	m.metrics.WhitelistSize.Set(float64(m.whitelist.Len()))
	m.metrics.BlocklistSize.Set(float64(m.blocklist.Len()))

	m.stats.setGauge(statRefreshTS, time.Now().UnixMilli())
}

func (m *nightOwl) logWouldBlock(req *http.Request, ip netip.Addr) {
	log.Info().
		Str("middleware", m.name).
		Str("waf", "would-block").
		Str("ip", ip.String()).
		Str("method", req.Method).
		Str("path", req.URL.Path).
		Str("host", requestHost(req)).
		Msg("NightOwl shadow: would block (blocklist hit)")
}

// writeBlock emits the block response. 444 drops the connection without a response (matching
// the nginx/CRS convention for known-bad scanners); any other status is written normally.
func (m *nightOwl) writeBlock(rw http.ResponseWriter) {
	if m.blockStatus == 444 {
		if hj, ok := rw.(http.Hijacker); ok {
			if conn, _, err := hj.Hijack(); err == nil {
				_ = conn.Close()
				return
			}
		}
		// Can't hijack (HTTP/2) — fall back to a 403 so we still deny.
		rw.WriteHeader(http.StatusForbidden)
		return
	}
	rw.WriteHeader(m.blockStatus)
}

func requestHost(req *http.Request) string {
	if h := req.Header.Get("X-Forwarded-Host"); h != "" {
		return h
	}
	return req.Host
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}
