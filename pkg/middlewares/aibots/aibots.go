// Package aibots implements the "AI Bots monitor" hot-path middleware for the traefik fork.
//
// The middleware inspects the request User-Agent against a precompiled two-tier matcher built
// from the MIT ai.robots.txt list (a vendored copy is embedded as an always-present fallback).
// In the default MONITOR mode it only counts + logs matches and passes every request; in BLOCK
// mode a matched bot is answered with BlockStatus.
//
// It is deliberately a MONITOR by default because a User-Agent is trivially spoofable: the
// numbers are advisory, not a security control. The request hot path does only in-memory work
// (scope check + one matcher pass + atomic counter adds) and NEVER touches valkey — the stats
// mirror and health heartbeat run entirely on a background plane, mirroring the async WAF design.
// Every step fails OPEN: on any error the request is passed to the backend, never blocked.
package aibots

import (
	"context"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
	"github.com/traefik/traefik/v3/pkg/config/dynamic"
	"github.com/traefik/traefik/v3/pkg/middlewares"
)

const typeName = "AIBots"

// DefaultScopeSkip are the built-in path patterns whose requests are passed without inspection.
// These mirror the fleet FP fixes: static assets, HLS/stream segments, health probes,
// well-known, and mail-autodiscovery.
var DefaultScopeSkip = []string{
	`\.(?:ts|aac|m3u8|mp3|ogg|js|css|png|jpe?g|gif|svg|ico|woff2?|map)(?:$|\?)`,
	`^/(?:health|healthz|ping|status|metrics)/?$`,
	`^/\.well-known/`,
	`(?i)^/(?:autodiscover|autoconfig)`,
}

// uaMaxLen bounds how much of the User-Agent the matcher scans. A real bot token lives at the
// very front; capping the scan keeps the hot path O(constant) against an absurdly long UA.
const uaMaxLen = 256

type aiBots struct {
	next http.Handler
	name string

	monitor     bool
	blockStatus int
	matchReferer bool
	matchOrigin  bool

	scopeSkip []*regexp.Regexp
	resolver  *RealIPResolver
	matcher   *swappableMatcher
	selection selection

	listURL         string
	refreshInterval time.Duration

	store   Store
	stats   *statsCollector
	metrics *Metrics
	killed  bool

	valkeyEndpoint string
	valkeyDB       int
	valkeyPassword string
	authConfigured bool

	// refresh observability, guarded by refreshMu.
	refreshMu        sync.Mutex
	lastRefreshMs    int64
	lastRefreshErr   string
	lastRefreshErrMs int64
	refreshSource    string // embedded | remote
}

// New builds the AI bots monitor middleware. It never returns an error for a recoverable
// misconfiguration (a bad scope regex is skipped with a warning) — the middleware must be
// impossible to turn into an outage.
func New(ctx context.Context, next http.Handler, config dynamic.AIBots, name string) (http.Handler, error) {
	logger := middlewares.GetLogger(ctx, name, typeName)

	blockStatus := config.BlockStatus
	if blockStatus == 0 {
		blockStatus = dynamic.AIBotsDefaultBlockStatus
	}
	scopeSrc := config.ScopeSkip
	if len(scopeSrc) == 0 {
		scopeSrc = DefaultScopeSkip
	}
	listURL := config.ListURL
	if listURL == "" {
		listURL = dynamic.AIBotsDefaultListURL
	}
	refresh := time.Duration(config.RefreshInterval)
	if refresh <= 0 {
		refresh = 24 * time.Hour
	}

	a := &aiBots{
		next:            next,
		name:            name,
		monitor:         config.IsMonitor(),
		blockStatus:     blockStatus,
		matchReferer:    config.MatchReferer,
		matchOrigin:     config.MatchOrigin,
		scopeSkip:       compileRegexes(scopeSrc, logger),
		resolver:        NewRealIPResolver(nil, nil),
		matcher:         newSwappableMatcher(),
		selection:       newSelection(config.Categories, config.Tokens, config.AllowList),
		listURL:         listURL,
		refreshInterval: refresh,
		metrics:         NewMetrics(),
		killed:          os.Getenv("AIBOTS_KILL") == "1",
		valkeyEndpoint:  valkeyEndpoint(config),
		valkeyDB:        config.ValkeyDB,
		valkeyPassword:  config.ValkeyPassword,
		authConfigured:  config.ValkeyPassword != "",
		refreshSource:   "embedded",
	}

	// Build the matcher synchronously from the embedded list so it is populated BEFORE the first
	// request — the optional remote refresh only ever overlays a fresher copy.
	a.applyList(embeddedList(), "embedded")

	// Background store for the stats mirror + health heartbeat. A construction that cannot reach
	// valkey is fine: the hot path never touches it and counters simply stay local.
	if config.ValkeyAddr != "" || len(config.ValkeySentinels) > 0 {
		a.store = NewValkeyStore(config.ValkeyAddr, config.ValkeySentinels, config.ValkeyMaster, config.ValkeyPassword, config.ValkeyDB)
	}
	a.stats = newStatsCollector(a.store, config.StatsPrefix, "")
	a.stats.setGauge(statListSize, int64(a.matcher.len()))
	a.stats.setGauge(statRefreshTS, time.Now().UnixMilli())

	if a.monitor {
		logger.Info().Int("listSize", a.matcher.len()).Msg("AIBots middleware in MONITOR mode (observe-only, never blocks; UA is advisory/spoofable)")
	} else {
		logger.Warn().Int("blockStatus", blockStatus).Int("listSize", a.matcher.len()).Msg("AIBots middleware in BLOCK mode (blocking matched AI bots)")
	}

	// Background workers: the trie/list refresher + (when valkey is configured) the stats flusher
	// and health heartbeat. They stop when ctx is cancelled (traefik cancels the provider context
	// on config reload).
	go a.refreshLoop(ctx, a.refreshInterval)
	go a.stats.flushLoop(ctx, 5*time.Second)
	go a.healthLoop(ctx, healthInterval)

	return a, nil
}

func valkeyEndpoint(config dynamic.AIBots) string {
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
			logger.Warn().Str("pattern", s).Err(err).Msg("AIBots: skipping invalid scope regex")
			continue
		}
		out = append(out, re)
	}
	return out
}

func (a *aiBots) ServeHTTP(rw http.ResponseWriter, req *http.Request) {
	start := time.Now()

	// Kill switch: pass everything, do nothing. Lets an operator disable the middleware fleet-wide
	// (AIBOTS_KILL=1) without a config reload.
	if a.killed {
		a.next.ServeHTTP(rw, req)
		return
	}

	// Scope gate — skip inspection for benign high-volume paths.
	if a.scoped(req.URL.Path) {
		a.metrics.action(ActionScope)
		a.stats.incr(statScoped)
		a.metrics.observeHotPath(time.Since(start).Seconds())
		a.next.ServeHTTP(rw, req)
		return
	}

	// ONE precompiled-matcher pass over the (truncated) User-Agent.
	ua := truncate(req.UserAgent(), uaMaxLen)
	rec, matched := a.matcher.match(ua)

	if matched {
		a.stats.incr(statMatched)
		a.stats.incr(catField(rec.Category))
		a.stats.incrDyn(botField(rec.Token, rec.Category, rec.HighPriority, "matched"))
		a.metrics.matched(rec.Category)
		if rec.HighPriority {
			a.stats.incr(hpField(rec.Category))
		}

		if a.monitor {
			a.stats.incr(statMonitored)
			a.metrics.action(ActionMonitor)
			a.logMatch(req, rec, "monitor")
			a.metrics.observeHotPath(time.Since(start).Seconds())
			a.next.ServeHTTP(rw, req)
			return
		}
		// Block mode.
		a.stats.incr(statBlocked)
		a.stats.incr(blockCatField(rec.Category))
		a.stats.incrDyn(botField(rec.Token, rec.Category, rec.HighPriority, "blocked"))
		a.stats.incrDyn(dailyBlockedField(time.Now()))
		a.metrics.blocked(rec.Category)
		a.metrics.action(ActionBlock)
		a.logMatch(req, rec, "block")
		a.writeBlock(rw)
		a.metrics.observeHotPath(time.Since(start).Seconds())
		return
	}

	// Not a bot UA. Referer/Origin host accounting is advisory ONLY — it never blocks.
	a.accountReferral(req)
	a.metrics.action(ActionPass)
	a.metrics.observeHotPath(time.Since(start).Seconds())
	a.next.ServeHTTP(rw, req)
}

func (a *aiBots) scoped(path string) bool {
	for _, re := range a.scopeSkip {
		if re.MatchString(path) {
			return true
		}
	}
	return false
}

// accountReferral records an AI-product referral when Referer/Origin matching is enabled and the
// header host is a known AI host. It NEVER blocks.
func (a *aiBots) accountReferral(req *http.Request) {
	if !a.matchReferer && !a.matchOrigin {
		return
	}
	var host string
	if a.matchReferer {
		host = headerHost(req.Header.Get("Referer"))
	}
	if host == "" && a.matchOrigin {
		host = headerHost(req.Header.Get("Origin"))
	}
	if host == "" {
		return
	}
	if known := matchReferralHost(host); known != "" {
		a.stats.incr(referralField(known))
		a.metrics.referral(known)
		a.metrics.action(ActionReferral)
	}
}

// headerHost extracts the lowercased host (no port) from a Referer/Origin URL value.
func headerHost(v string) string {
	if v == "" {
		return ""
	}
	u, err := url.Parse(v)
	if err != nil {
		return ""
	}
	return strings.ToLower(u.Hostname())
}

func (a *aiBots) logMatch(req *http.Request, rec botRecord, action string) {
	ip := a.resolver.Resolve(req)
	log.Info().
		Str("middleware", a.name).
		Str("aibots", action).
		Str("bot", rec.Token).
		Str("category", rec.Category).
		Str("operator", rec.Operator).
		Bool("highPriority", rec.HighPriority).
		Str("ip", ipString(ip)).
		Str("method", req.Method).
		Str("path", req.URL.Path).
		Str("host", requestHost(req)).
		Str("ua", truncate(req.UserAgent(), uaMaxLen)).
		Msg("AIBots: AI bot matched")
}

// writeBlock emits the block response. 444 drops the connection without a response (matching the
// nginx/CRS convention); any other status is written normally.
func (a *aiBots) writeBlock(rw http.ResponseWriter) {
	if a.blockStatus == 444 {
		if hj, ok := rw.(http.Hijacker); ok {
			if conn, _, err := hj.Hijack(); err == nil {
				_ = conn.Close()
				return
			}
		}
		rw.WriteHeader(http.StatusForbidden)
		return
	}
	rw.WriteHeader(a.blockStatus)
}

func requestHost(req *http.Request) string {
	if h := req.Header.Get("X-Forwarded-Host"); h != "" {
		return h
	}
	return req.Host
}

func ipString(a netip.Addr) string {
	if !a.IsValid() {
		return ""
	}
	return a.String()
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}
