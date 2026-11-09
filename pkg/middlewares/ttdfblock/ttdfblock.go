// Package ttdfblock implements the "TTDF blocker" middleware for the traefik fork.
//
// The middleware lets traefik push an offending client's REAL IP to the fleet TTDF intake API
// (ttdf.thetomtaylor.co.uk) so it propagates to the firewall tier (the `blocklist` ipset on
// every node, via blocklist-consumer.sh). It mirrors the async WAF (wafqueue) two-plane design:
//
//	HOT PATH (in the request goroutine): kill-switch check → resolve the REAL client IP (trusted-
//	proxy-gated; NEVER RemoteAddr/CDN edge) → whitelist CIDR trie check (always wins) → trigger
//	gate → NON-BLOCKING channel send → next. Nothing else. The request never waits on valkey or
//	the TTDF API.
//
//	BACKGROUND PLANE (submit loop): per-IP cluster-wide dedupe (SET NX), global rate cap, then
//	the TTDF submission through a circuit breaker with bounded timeouts. Plus a whitelist
//	refresher, a kill-switch poller, a stats flusher and a health heartbeat.
//
// HARD SAFETY GUARDRAILS (fleet rules — a bug here must be impossible to turn into a mass
// self-ban):
//   - Operate on the RESOLVED REAL IP only. A CDN/CloudFront/Cloudflare/Wikimedia/shared IP is
//     NEVER submitted — a local precompiled whitelist trie (TrustedProxies ∪ built-in Wikimedia
//     ranges ∪ WhitelistKeys) is checked before any submit, and it always wins. "Never ban a CDN
//     edge IP" / "Never IP-block Wikimedia" (CLAUDE.md).
//   - DEFAULT MONITOR: monitor submits only the non-destructive ban event; the firewall-tier
//     add_long_term_block runs ONLY when Monitor=false. Monitor is a pointer defaulting to true.
//   - KILL SWITCH: config KillSwitch or the valkey ttdf:killswitch key disables all submission.
//   - GLOBAL RATE CAP: a swarm-wide INCR window bounds submissions per minute.
//   - FAIL-OPEN EVERYWHERE: resolver ambiguity, valkey error, breaker open, full queue or API
//     error ⇒ the request passes, the submit is dropped, and the outcome is counted. The
//     middleware can never block or delay a request.
package ttdfblock

import (
	"context"
	"net/http"
	"net/netip"
	"strings"
	"sync/atomic"
	"time"

	"github.com/traefik/traefik/v3/pkg/config/dynamic"
	"github.com/traefik/traefik/v3/pkg/middlewares"
)

const typeName = "TTDFBlock"

const (
	healthKeyPrefix = "ttdf:health:"
	healthTTL       = 30 * time.Second
	healthInterval  = 5 * time.Second

	// killSwitchKey is the out-of-band global kill key, polled off the request path.
	killSwitchKey = "ttdf:killswitch"
	killInterval  = 5 * time.Second

	// recentFeedKey + recentFeedCap bound the shared recent-submission feed read by /api/ttdf.
	recentFeedKey = "ttdf:recent"
	recentFeedCap = 200

	// rateKeyPrefix + rateWindow implement the global per-minute submission cap.
	rateKeyPrefix = "ttdf:rate:"
	rateWindow    = 2 * time.Minute

	// submitChanCap bounds the hot-path → submit-loop hand-off. A full channel is a hot-path
	// drop (counted), never backpressure on the request.
	submitChanCap = 8192
)

// WikimediaRanges are the Wikimedia Foundation CIDRs, always seeded into the whitelist trie so a
// Wikimedia address is NEVER submitted (2nite's pic.php proxies upload.wikimedia.org and the wa
// nodes are shared — CLAUDE.md "Never IP-block Wikimedia").
var WikimediaRanges = []string{
	"91.198.174.0/24",
	"103.102.166.0/24",
	"185.15.56.0/22",
	"198.35.26.0/23",
	"208.80.152.0/22",
	"2620:0:860::/46",
	"2a02:ec80::/32",
}

// submitJob is the compact unit handed from the hot path to the submit loop.
type submitJob struct {
	ip      string
	enforce bool
	reason  string
	source  string
	ts      int64
}

type ttdfBlock struct {
	next http.Handler
	name string

	monitor    bool
	killSwitch bool        // static config kill switch
	killCached atomic.Bool // valkey ttdf:killswitch, polled off the request path
	threshold  int

	// Submission parameters (for the health/config echo; apiKey held only to redact it).
	endpoint   string
	apiKey     string
	apiVersion string
	serverName string
	jail       string
	reason     string
	blockType  string
	sourceTag  string

	dedupeKeyPrefix string
	dedupeTTL       time.Duration
	rateLimitPerMin int

	// Connection config, kept for the health heartbeat (never the password itself).
	valkeyEndpoint string
	valkeyDB       int
	valkeyPassword string
	authConfigured bool

	resolver      *RealIPResolver
	whitelist     *Matcher
	whitelistKey  []string
	whitelistSeed []string // always-on seed: trusted proxies ∪ Wikimedia ∪ ResolveIPs

	client  submitter
	store   Store
	stats   *statsCollector
	breaker *breaker

	jobs chan submitJob

	lastSubmitOkMs atomic.Int64 // unix millis of the last successful TTDF submission
}

// New builds the TTDF blocker middleware. It never returns an error for a recoverable
// misconfiguration — the middleware must be impossible to turn into an outage.
func New(ctx context.Context, next http.Handler, config dynamic.TTDFBlock, name string) (http.Handler, error) {
	logger := middlewares.GetLogger(ctx, name, typeName)

	endpoint := config.APIEndpoint
	if endpoint == "" {
		endpoint = dynamic.TTDFBlockDefaultAPIEndpoint
	}
	apiVersion := config.APIVersion
	if apiVersion == "" {
		apiVersion = dynamic.TTDFBlockDefaultAPIVersion
	}
	jail := config.Jail
	if jail == "" {
		jail = dynamic.TTDFBlockDefaultJail
	}
	blockType := config.BlockType
	if blockType == "" {
		blockType = dynamic.TTDFBlockDefaultBlockType
	}
	reason := config.Reason
	if reason == "" {
		reason = dynamic.TTDFBlockDefaultReason
	}
	sourceTag := config.SourceTag
	if sourceTag == "" {
		sourceTag = dynamic.TTDFBlockDefaultSourceTag
	}
	statsPrefix := config.StatsPrefix
	if statsPrefix == "" {
		statsPrefix = dynamic.TTDFBlockDefaultStatsPrefix
	}
	dedupePrefix := config.DedupeKeyPrefix
	if dedupePrefix == "" {
		dedupePrefix = dynamic.TTDFBlockDefaultDedupeKeyPrefix
	}
	dedupeTTL := time.Duration(config.DedupeTTL)
	if dedupeTTL <= 0 {
		dedupeTTL = time.Hour
	}
	rateLimit := config.RateLimitPerMin
	if rateLimit == 0 {
		rateLimit = dynamic.TTDFBlockDefaultRateLimitPerMin
	}
	whitelistRefresh := time.Duration(config.WhitelistRefresh)
	if whitelistRefresh <= 0 {
		whitelistRefresh = 60 * time.Second
	}
	serverName := config.ServerName
	// Enforce ban lifetime → duration_days (0 ⇒ permanent).
	durationDays := 0
	if config.BanTTL > 0 {
		durationDays = int(time.Duration(config.BanTTL).Hours() / 24)
	}

	m := &ttdfBlock{
		next:            next,
		name:            name,
		monitor:         config.IsMonitor(),
		killSwitch:      config.KillSwitch,
		threshold:       config.Threshold,
		endpoint:        endpoint,
		apiKey:          config.APIKey,
		apiVersion:      apiVersion,
		serverName:      serverName,
		jail:            jail,
		reason:          reason,
		blockType:       blockType,
		sourceTag:       sourceTag,
		dedupeKeyPrefix: dedupePrefix,
		dedupeTTL:       dedupeTTL,
		rateLimitPerMin: rateLimit,
		resolver:        NewRealIPResolver(config.RealIPHeaders, config.TrustedProxies),
		whitelist:       NewMatcher(),
		whitelistKey:    config.WhitelistKeys,
		breaker:         newBreaker(3, 2*time.Second),
		jobs:            make(chan submitJob, submitChanCap),
		valkeyEndpoint:  valkeyEndpoint(config),
		valkeyDB:        config.ValkeyDB,
		valkeyPassword:  config.ValkeyPassword,
		authConfigured:  config.ValkeyPassword != "",
	}
	m.client = newTTDFClient(endpoint, config.APIKey, apiVersion, serverName, jail, blockType, sourceTag, durationDays)

	// Seed the whitelist: trusted proxies (CF/CloudFront/owner/CGNAT) ∪ built-in Wikimedia. A
	// shared/edge IP must never be submitted even before the first valkey refresh.
	seed := append(append([]string{}, config.TrustedProxies...), WikimediaRanges...)
	seed = append(seed, config.ResolveIPs...)
	m.whitelistSeed = seed
	m.whitelist.Swap(BuildTrie(seed))

	if config.ValkeyAddr != "" || len(config.ValkeySentinels) > 0 {
		m.store = NewValkeyStore(config.ValkeyAddr, config.ValkeySentinels, config.ValkeyMaster, config.ValkeyPassword, config.ValkeyDB)
	}

	m.stats = newStatsCollector(m.store, statsPrefix, "")
	m.stats.setGauge(statWhitelistSize, int64(m.whitelist.Len()))

	if m.monitor {
		logger.Info().Str("endpoint", endpoint).Msg("TTDFBlock in MONITOR mode (evidence-only ban events; never a firewall-tier block)")
	} else {
		logger.Warn().Str("endpoint", endpoint).Msg("TTDFBlock in ENFORCE mode (add_long_term_block — firewall-tier blocking enabled)")
	}
	if m.killSwitch {
		logger.Warn().Msg("TTDFBlock kill-switch is ON (no submissions)")
	}

	for i := 0; i < 4; i++ {
		go m.submitLoop(ctx)
	}
	go m.refreshLoop(ctx, whitelistRefresh)
	go m.killPollLoop(ctx, killInterval)
	go m.stats.flushLoop(ctx, 5*time.Second)
	go m.healthLoop(ctx, healthInterval)

	return m, nil
}

// valkeyEndpoint renders a display string for the configured valkey endpoint (never a secret).
func valkeyEndpoint(config dynamic.TTDFBlock) string {
	if len(config.ValkeySentinels) > 0 {
		return "sentinel:" + config.ValkeyMaster + "@" + strings.Join(config.ValkeySentinels, ",")
	}
	return config.ValkeyAddr
}

func (m *ttdfBlock) ServeHTTP(rw http.ResponseWriter, req *http.Request) {
	// 1. Kill-switch (config or cached valkey). No work at all — just pass.
	if m.killSwitch || m.killCached.Load() {
		m.next.ServeHTTP(rw, req)
		return
	}

	// 2. Resolve the REAL client IP (fail-open). Ambiguity ⇒ drop the submit, pass.
	ip := m.resolver.Resolve(req)
	if !ip.IsValid() {
		m.stats.incr(statDropped)
		m.next.ServeHTTP(rw, req)
		return
	}

	// 3. Whitelist — highest precedence, always wins. A trusted proxy / Wikimedia / configured
	// CIDR is NEVER submitted.
	if m.whitelist.Contains(ip) {
		m.stats.incr(statSuppressedWhitelist)
		m.next.ServeHTTP(rw, req)
		return
	}

	// 4. Trigger gate: reaching this middleware IS the offense (it is attached to trap/abuse
	// routers, like waf-test lists waf-queue@file). Per-IP dedupe + the threshold window on the
	// background plane ensure a repeat offender escalates at most once per window.
	// 5. Non-blocking hand-off + pass immediately.
	m.enqueue(ip, m.reason, m.sourceTag)
	m.next.ServeHTTP(rw, req)
}

// enqueue hands a submission candidate to the background submit loop. Non-blocking: a full
// channel is a counted hot-path drop, never backpressure on the request.
func (m *ttdfBlock) enqueue(ip netip.Addr, reason, source string) {
	job := submitJob{
		ip:      ip.String(),
		enforce: !m.monitor,
		reason:  reason,
		source:  source,
		ts:      time.Now().UnixMilli(),
	}
	select {
	case m.jobs <- job:
		m.stats.incr(statTotal)
	default:
		m.stats.incr(statDropped)
	}
}

// Escalate is the Escalator seam: another middleware (e.g. wafqueue on a would-block/block, or a
// future AI-bots detector) can call this to push a specific resolved IP to TTDF. It applies the
// SAME guardrails as the hot path — kill-switch and whitelist — then does the non-blocking
// hand-off. Safe to call from any goroutine; it never blocks.
func (m *ttdfBlock) Escalate(ip netip.Addr, reason string) {
	if m.killSwitch || m.killCached.Load() {
		return
	}
	if !ip.IsValid() {
		m.stats.incr(statDropped)
		return
	}
	if m.whitelist.Contains(ip) {
		m.stats.incr(statSuppressedWhitelist)
		return
	}
	if reason == "" {
		reason = m.reason
	}
	m.enqueue(ip, reason, "escalator")
}

// Ensure the middleware satisfies the Escalator seam.
var _ Escalator = (*ttdfBlock)(nil)
