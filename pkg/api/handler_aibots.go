package api

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/rs/zerolog/log"
	"github.com/traefik/traefik/v3/pkg/boomcodec"
	"github.com/traefik/traefik/v3/pkg/instanceinfo"
	"github.com/traefik/traefik/v3/pkg/config/dynamic"
)

// This file implements the read-only /api/aibots endpoint for the "AI Bots monitor" middleware.
// It mirrors handler_waf.go / handler_boom.go: served under the same API router (inheriting the
// dashboard auth + host), strictly read-only against valkey (SCAN + GET only), and fail-soft — a
// valkey outage returns a 200 with {"degraded": true, ...}, never a 500.
//
// It aggregates swarm-wide, because the backing valkey is shared: per-node counters live under
// aibots:stats:<node>:<field> (written by the middleware stats flusher) and per-node health
// heartbeats under aibots:health:<node> (written BOOM-encoded by the middleware, decoded here
// with boomcodec.Unmarshal — which transparently falls back to JSON).

const (
	aibotsHealthPrefix = "aibots:health:"
	// aibotsHealthStaleAfterMs: a heartbeat older than this means the node's valkey link is down
	// (it could not publish). Mirrors the 30s health TTL with headroom.
	aibotsHealthStaleAfterMs = 45000
	// aibotsScanCap bounds how many stat/health keys we read, so the endpoint stays cheap.
	aibotsScanCap = 10000
)

// ---- JSON response shapes ----

// aibotsNode is one node's parsed counters (the maps carry the dynamic cat/referral fields).
type aibotsNode struct {
	Monitored   int64            `json:"monitored"`
	Matched     int64            `json:"matched"`
	Blocked     int64            `json:"blocked"`
	Scoped      int64            `json:"scoped"`
	ListSize    int64            `json:"listSize"`
	LastRefresh int64            `json:"lastRefresh,omitempty"`
	Cat         map[string]int64 `json:"-"`
	BlockCat    map[string]int64 `json:"-"`
	HP          map[string]int64 `json:"-"`
	Referral    map[string]int64 `json:"-"`
	// Bot is the per-bot-name counters for this node (name -> matched/blocked + static meta).
	Bot map[string]*aibotsBotCount `json:"-"`
	// BlockedByDay is the per-UTC-day total-blocked buckets (YYYYMMDD -> count) for this node.
	BlockedByDay map[string]int64 `json:"-"`
}

// aibotsBotCount is one node's counters for a single bot (plus its static category / priority,
// carried in the valkey field key so the read-only handler needs no matcher).
type aibotsBotCount struct {
	Category     string
	HighPriority bool
	Matched      int64
	Blocked      int64
}

// aibotsBot is a swarm-wide per-bot row in the /api/aibots response.
type aibotsBot struct {
	Name         string `json:"name"`
	Category     string `json:"category"`
	HighPriority bool   `json:"highPriority"` // bot ignores robots.txt (respect:no)
	Matched      int64  `json:"matched"`
	Blocked      int64  `json:"blocked"`
}

type aibotsCategory struct {
	Category     string `json:"category"`
	Matched      int64  `json:"matched"`
	Blocked      int64  `json:"blocked"`
	HighPriority bool   `json:"highPriority"` // category contains a respect:No (ignores robots.txt) bot that matched
}

type aibotsReferral struct {
	Host  string `json:"host"`
	Count int64  `json:"count"`
}

type aibotsListInfo struct {
	Size        int64 `json:"size"`
	LastRefresh int64 `json:"lastRefresh,omitempty"`
}

type aibotsConnHealth struct {
	State         string `json:"state"` // connected | degraded | down
	HeartbeatMs   int64  `json:"heartbeatMs,omitempty"`
	Stale         bool   `json:"stale"`
	Endpoint      string `json:"endpoint,omitempty"`
	RefreshSource string `json:"refreshSource,omitempty"`
	LastError     string `json:"lastError,omitempty"`
	LastErrorMs   int64  `json:"lastErrorMs,omitempty"`
	// Provenance of the container that published this node's heartbeat.
	NodeName  string `json:"nodeName,omitempty"`
	Container string `json:"container,omitempty"`
	Version   string `json:"version,omitempty"`
}

// aibotsMiddleware is one aibots middleware heartbeat: the monitor middleware and the block
// middleware run in the SAME traefik process but now publish to DISTINCT health keys
// (aibots:health:<node>:<middleware>), so each appears here with its OWN mode — fixing the old
// "stuck on monitor" bug where they clobbered one shared key.
type aibotsMiddleware struct {
	Middleware  string `json:"middleware"`
	Node        string `json:"node"`
	NodeName    string `json:"nodeName,omitempty"`
	Container   string `json:"container,omitempty"`
	Version     string `json:"version,omitempty"`
	Mode        string `json:"mode"` // monitor | block
	State       string `json:"state"`
	HeartbeatMs int64  `json:"heartbeatMs,omitempty"`
	Stale       bool   `json:"stale"`
}

type aibotsConfigInfo struct {
	Endpoint          string `json:"endpoint"`
	DB                int    `json:"db"`
	AuthConfigured    bool   `json:"authConfigured"`
	StatsPrefix       string `json:"statsPrefix"`
	ListURL           string `json:"listURL,omitempty"`
	RefreshIntervalMs int64  `json:"refreshIntervalMs"`
}

// AIBotsResponse is the /api/aibots payload.
type AIBotsResponse struct {
	Degraded   bool   `json:"degraded"`
	Reason     string `json:"reason,omitempty"`
	// Enabled is true when an AIBots middleware is configured on THIS traefik instance
	// (independent of valkey reachability). Gates the dashboard nav tab.
	Enabled       bool                         `json:"enabled"`
	Timestamp     int64                        `json:"timestamp"`
	Mode          string                       `json:"mode"` // monitor | block | unknown
	Middleware    string                       `json:"middleware,omitempty"`
	List          aibotsListInfo               `json:"list"`
	Totals        aibotsNode                   `json:"totals"`
	ByCategory    []aibotsCategory             `json:"byCategory"`
	// ByBot lists the actual bot NAMES seen (swarm-wide), sorted by blocked desc. The user wants
	// the real bot names that were blocked, not just the category rollup (ByCategory).
	ByBot []aibotsBot `json:"byBot"`
	// BlockedToday is the swarm-wide total blocked since UTC midnight (resets daily).
	BlockedToday int64            `json:"blockedToday"`
	Referrals    []aibotsReferral `json:"referrals"`
	Nodes         map[string]*aibotsNode       `json:"nodes"`
	Connection    map[string]*aibotsConnHealth `json:"connection"`
	ConnectionAgg aibotsConnHealth             `json:"connectionAgg"`
	Config        aibotsConfigInfo             `json:"config"`
	// Middlewares lists EVERY aibots middleware heartbeat (monitor AND block) with its own mode
	// and provenance. The top-level Mode is kept for back-compat but can only carry one value.
	Middlewares []aibotsMiddleware `json:"middlewares"`
	// ServedBy identifies the container/node/version that answered THIS request.
	ServedBy instanceinfo.ServedBy `json:"servedBy"`
	// Usage maps each aibots middleware name -> the routers that apply it (config-derived,
	// instance-wide). Includes an empty list for a configured middleware with no router.
	Usage map[string][]MiddlewareUsage `json:"usage"`
}

// aibotsReader is the minimal read-only valkey surface /api/aibots needs (an interface so the
// test can substitute a fake and assert read-only + fail-soft without a live valkey).
type aibotsReader interface {
	StatsByNode(ctx context.Context, prefix string) (map[string]*aibotsNode, error)
	// Health SCANs <prefix>* and returns the raw heartbeat blobs (BOOM or JSON) keyed by full key.
	Health(ctx context.Context, prefix string) (map[string][]byte, error)
	Close() error
}

// aibotsConn is the valkey + key config derived from the live AIBots middleware config (or the
// environment as a fallback).
type aibotsConn struct {
	addr            string
	sentinels       []string
	master          string
	password        string
	db              int
	statsPrefix     string
	listURL         string
	refreshInterval time.Duration
	mode            string
	middleware      string
	found           bool
}

// getAIBots serves GET /api/aibots. Read-only, auth-gated (inherits the API router middleware),
// fail-soft.
func (h *Handler) getAIBots(rw http.ResponseWriter, request *http.Request) {
	rw.Header().Set("Content-Type", "application/json")

	conn := h.aibotsConn()
	resp := AIBotsResponse{
		Timestamp:     time.Now().UnixMilli(),
		Enabled:       conn.found,
		Mode:          conn.mode,
		Middleware:    conn.middleware,
		Nodes:         map[string]*aibotsNode{},
		Connection:    map[string]*aibotsConnHealth{},
		ByCategory:    []aibotsCategory{},
		ByBot:         []aibotsBot{},
		Referrals:     []aibotsReferral{},
		Middlewares:   []aibotsMiddleware{},
		ConnectionAgg: aibotsConnHealth{State: "down"},
		ServedBy:      instanceinfo.Get(),
	}
	if resp.Mode == "" {
		resp.Mode = "unknown"
	}
	resp.Config = conn.configInfo()
	resp.Usage = selectUsage(h.middlewareUsage(), h.aibotsMiddlewareNames())

	reader := h.aibotsResolveReader(conn)
	if reader == nil {
		resp.Degraded = true
		resp.Reason = "no valkey connection configured for AI bots (no aiBots middleware and no AIBOTS_VALKEY_ADDR)"
		writeAIBots(rw, request, resp)
		return
	}

	ctx, cancel := context.WithTimeout(request.Context(), 3*time.Second)
	defer cancel()

	// Per-node counters are the canary read: on error, degrade but still 200.
	nodes, err := reader.StatsByNode(ctx, conn.statsPrefix)
	if err != nil {
		resp.Degraded = true
		resp.Reason = "valkey unreachable: " + err.Error()
		writeAIBots(rw, request, resp)
		return
	}
	if nodes != nil {
		resp.Nodes = nodes
	}

	// Aggregate totals + by-category + referrals swarm-wide.
	catMatched := map[string]int64{}
	catBlocked := map[string]int64{}
	catHP := map[string]int64{}
	referrals := map[string]int64{}
	for _, n := range resp.Nodes {
		resp.Totals.Monitored += n.Monitored
		resp.Totals.Matched += n.Matched
		resp.Totals.Blocked += n.Blocked
		resp.Totals.Scoped += n.Scoped
		if n.ListSize > resp.List.Size {
			resp.List.Size = n.ListSize
		}
		if n.LastRefresh > resp.List.LastRefresh {
			resp.List.LastRefresh = n.LastRefresh
		}
		for c, v := range n.Cat {
			catMatched[c] += v
		}
		for c, v := range n.BlockCat {
			catBlocked[c] += v
		}
		for c, v := range n.HP {
			catHP[c] += v
		}
		for host, v := range n.Referral {
			referrals[host] += v
		}
	}
	resp.Totals.ListSize = resp.List.Size
	resp.Totals.LastRefresh = resp.List.LastRefresh

	cats := map[string]bool{}
	for c := range catMatched {
		cats[c] = true
	}
	for c := range catBlocked {
		cats[c] = true
	}
	for c := range cats {
		resp.ByCategory = append(resp.ByCategory, aibotsCategory{
			Category:     c,
			Matched:      catMatched[c],
			Blocked:      catBlocked[c],
			HighPriority: catHP[c] > 0,
		})
	}
	sort.Slice(resp.ByCategory, func(i, j int) bool {
		if resp.ByCategory[i].Matched != resp.ByCategory[j].Matched {
			return resp.ByCategory[i].Matched > resp.ByCategory[j].Matched
		}
		return resp.ByCategory[i].Category < resp.ByCategory[j].Category
	})
	for host, v := range referrals {
		resp.Referrals = append(resp.Referrals, aibotsReferral{Host: host, Count: v})
	}
	sort.Slice(resp.Referrals, func(i, j int) bool {
		if resp.Referrals[i].Count != resp.Referrals[j].Count {
			return resp.Referrals[i].Count > resp.Referrals[j].Count
		}
		return resp.Referrals[i].Host < resp.Referrals[j].Host
	})

	// Per-bot aggregation (swarm-wide), sorted by blocked desc then matched desc then name.
	botAgg := map[string]*aibotsBot{}
	for _, n := range resp.Nodes {
		for name, bc := range n.Bot {
			if bc == nil {
				continue
			}
			b := botAgg[name]
			if b == nil {
				b = &aibotsBot{Name: name}
				botAgg[name] = b
			}
			if bc.Category != "" {
				b.Category = bc.Category
			}
			if bc.HighPriority {
				b.HighPriority = true
			}
			b.Matched += bc.Matched
			b.Blocked += bc.Blocked
		}
	}
	for _, b := range botAgg {
		resp.ByBot = append(resp.ByBot, *b)
	}
	sort.Slice(resp.ByBot, func(i, j int) bool {
		if resp.ByBot[i].Blocked != resp.ByBot[j].Blocked {
			return resp.ByBot[i].Blocked > resp.ByBot[j].Blocked
		}
		if resp.ByBot[i].Matched != resp.ByBot[j].Matched {
			return resp.ByBot[i].Matched > resp.ByBot[j].Matched
		}
		return resp.ByBot[i].Name < resp.ByBot[j].Name
	})

	// Blocked today (UTC), swarm-wide, from the per-day buckets.
	today := time.Now().UTC().Format("20060102")
	for _, n := range resp.Nodes {
		resp.BlockedToday += n.BlockedByDay[today]
	}

	// Connection health from the cached heartbeats (BOOM/JSON), decoded via boomcodec.Unmarshal.
	if health, err := reader.Health(ctx, aibotsHealthPrefix); err == nil {
		h.applyAIBotsHealth(&resp, health, resp.Timestamp)
	}

	writeAIBots(rw, request, resp)
}

// applyAIBotsHealth folds the raw heartbeat blobs into per-node connection health + an aggregate.
// Heartbeats are decoded with boomcodec.Unmarshal (BOOM-or-JSON). Stale/absent ⇒ down; a recent
// refresh error ⇒ degraded; otherwise connected.
func (h *Handler) applyAIBotsHealth(resp *AIBotsResponse, health map[string][]byte, nowMs int64) {
	for key, blob := range health {
		decoded, err := boomcodec.Unmarshal(blob)
		if err != nil {
			continue
		}
		m, ok := decoded.(map[string]any)
		if !ok {
			continue
		}
		// The key is aibots:health:<node>[:<middleware>]. Prefer the authoritative fields in the
		// blob, falling back to parsing the key for an old-format heartbeat (no middleware/name).
		keyRest := strings.TrimPrefix(key, aibotsHealthPrefix)
		node := asString(m["node"])
		mwName := asString(m["middleware"])
		if node == "" || mwName == "" {
			if i := strings.Index(keyRest, ":"); i >= 0 {
				if node == "" {
					node = keyRest[:i]
				}
				if mwName == "" {
					mwName = keyRest[i+1:]
				}
			} else if node == "" {
				node = keyRest
			}
		}
		ts := asInt64(m["ts"])
		stale := ts == 0 || nowMs-ts > aibotsHealthStaleAfterMs
		lastErr := asString(m["lastError"])
		lastErrMs := asInt64(m["lastErrorMs"])
		state := aibotsConnState(stale, lastErr, lastErrMs, nowMs)
		nodeName := asString(m["nodeName"])
		container := asString(m["container"])
		ver := asString(m["version"])
		mode := asString(m["mode"])

		// Per-middleware record: monitor AND block each listed with their OWN mode.
		resp.Middlewares = append(resp.Middlewares, aibotsMiddleware{
			Middleware:  mwName,
			Node:        node,
			NodeName:    nodeName,
			Container:   container,
			Version:     ver,
			Mode:        mode,
			State:       state,
			HeartbeatMs: ts,
			Stale:       stale,
		})

		// Per-node connection: several middlewares share one node, so merge to the WORST state and
		// carry the node's provenance + freshest heartbeat.
		ch := resp.Connection[node]
		if ch == nil {
			resp.Connection[node] = &aibotsConnHealth{
				State:         state,
				HeartbeatMs:   ts,
				Stale:         stale,
				Endpoint:      asString(m["endpoint"]),
				RefreshSource: asString(m["refreshSource"]),
				LastError:     lastErr,
				LastErrorMs:   lastErrMs,
				NodeName:      nodeName,
				Container:     container,
				Version:       ver,
			}
		} else {
			if aibotsStateRank(state) > aibotsStateRank(ch.State) {
				ch.State = state
				ch.LastError = lastErr
				ch.LastErrorMs = lastErrMs
			}
			if ts > ch.HeartbeatMs {
				ch.HeartbeatMs = ts
				ch.Stale = stale
			}
			if ch.Endpoint == "" {
				ch.Endpoint = asString(m["endpoint"])
			}
			if ch.RefreshSource == "" {
				ch.RefreshSource = asString(m["refreshSource"])
			}
			if ch.NodeName == "" {
				ch.NodeName = nodeName
			}
			if ch.Container == "" {
				ch.Container = container
			}
			if ch.Version == "" {
				ch.Version = ver
			}
		}

		// A heartbeat is authoritative for the live mode/list of the node that wrote it.
		if ls := asInt64(m["listSize"]); ls > resp.List.Size {
			resp.List.Size = ls
		}
		if lr := asInt64(m["lastRefreshMs"]); lr > resp.List.LastRefresh {
			resp.List.LastRefresh = lr
		}
	}
	sort.Slice(resp.Middlewares, func(i, j int) bool {
		if resp.Middlewares[i].Node != resp.Middlewares[j].Node {
			return resp.Middlewares[i].Node < resp.Middlewares[j].Node
		}
		return resp.Middlewares[i].Middleware < resp.Middlewares[j].Middleware
	})

	// Aggregate: worst state wins (down > degraded > connected).
	agg := aibotsConnHealth{State: "connected"}
	seen := false
	for _, ch := range resp.Connection {
		seen = true
		if ch.HeartbeatMs > agg.HeartbeatMs {
			agg.HeartbeatMs = ch.HeartbeatMs
		}
		if aibotsStateRank(ch.State) > aibotsStateRank(agg.State) {
			agg.State = ch.State
			agg.LastError = ch.LastError
			agg.LastErrorMs = ch.LastErrorMs
			agg.Endpoint = ch.Endpoint
		}
	}
	if seen {
		resp.ConnectionAgg = agg
	}
}

func aibotsConnState(stale bool, lastErr string, lastErrMs, nowMs int64) string {
	if stale {
		return "down"
	}
	if lastErr != "" && lastErrMs > 0 && nowMs-lastErrMs < aibotsHealthStaleAfterMs {
		return "degraded"
	}
	return "connected"
}

func aibotsStateRank(s string) int {
	switch s {
	case "down":
		return 2
	case "degraded":
		return 1
	default:
		return 0
	}
}

func (c aibotsConn) configInfo() aibotsConfigInfo {
	endpoint := c.addr
	if len(c.sentinels) > 0 {
		endpoint = "sentinel:" + c.master + "@" + strings.Join(c.sentinels, ",")
	}
	return aibotsConfigInfo{
		Endpoint:          endpoint,
		DB:                c.db,
		AuthConfigured:    c.password != "",
		StatsPrefix:       c.statsPrefix,
		ListURL:           c.listURL,
		RefreshIntervalMs: c.refreshInterval.Milliseconds(),
	}
}

func writeAIBots(rw http.ResponseWriter, request *http.Request, resp AIBotsResponse) {
	if err := json.NewEncoder(rw).Encode(resp); err != nil {
		log.Ctx(request.Context()).Error().Err(err).Msg("failed to encode /api/aibots response")
	}
}

// aibotsConn derives the valkey + key config from the live AIBots middleware config, falling back
// to the environment when no such middleware is present.
func (h *Handler) aibotsConn() aibotsConn {
	c := aibotsConn{
		statsPrefix:     dynamic.AIBotsDefaultStatsPrefix,
		listURL:         dynamic.AIBotsDefaultListURL,
		refreshInterval: 24 * time.Hour,
		mode:            "unknown",
	}

	if h.runtimeConfiguration != nil {
		for name, mi := range h.runtimeConfiguration.Middlewares {
			if mi == nil || mi.Middleware == nil || mi.Middleware.AIBots == nil {
				continue
			}
			a := mi.Middleware.AIBots
			c.found = true
			c.middleware = name
			c.addr = a.ValkeyAddr
			c.sentinels = a.ValkeySentinels
			c.master = a.ValkeyMaster
			c.password = a.ValkeyPassword
			c.db = a.ValkeyDB
			if a.StatsPrefix != "" {
				c.statsPrefix = a.StatsPrefix
			}
			if a.ListURL != "" {
				c.listURL = a.ListURL
			}
			if ri := time.Duration(a.RefreshInterval); ri > 0 {
				c.refreshInterval = ri
			}
			if a.IsMonitor() {
				c.mode = "monitor"
			} else {
				c.mode = "block"
			}
			break // first AIBots middleware wins
		}
	}

	if v := os.Getenv("AIBOTS_VALKEY_ADDR"); v != "" {
		c.addr = v
	}
	if v := os.Getenv("AIBOTS_VALKEY_SENTINELS"); v != "" {
		c.sentinels = splitCSVEnv(v)
	}
	if v := os.Getenv("AIBOTS_VALKEY_MASTER"); v != "" {
		c.master = v
	}
	if v := os.Getenv("AIBOTS_VALKEY_PASSWORD"); v != "" {
		c.password = v
	}
	return c
}

// aibotsResolveReader returns the test-injected reader if present, else a lazily-built, cached
// valkey reader. A connection with no address and no sentinels yields nil (degraded).
func (h *Handler) aibotsResolveReader(conn aibotsConn) aibotsReader {
	h.aibotsMu.Lock()
	defer h.aibotsMu.Unlock()
	if h.aibotsStore != nil {
		return h.aibotsStore
	}
	if conn.addr == "" && len(conn.sentinels) == 0 {
		return nil
	}
	h.aibotsStore = newValkeyAIBotsReader(conn)
	return h.aibotsStore
}

// ---- small type coercion helpers (BOOM decode may yield float64/int/uint for numbers) ----

func asString(v any) string {
	s, _ := v.(string)
	return s
}

func asInt64(v any) int64 {
	switch n := v.(type) {
	case int64:
		return n
	case int:
		return int64(n)
	case uint64:
		return int64(n)
	case float64:
		return int64(n)
	case json.Number:
		i, _ := n.Int64()
		return i
	default:
		return 0
	}
}

// ---- valkey-backed aibotsReader ----

type valkeyAIBotsReader struct {
	c redis.UniversalClient
}

func newValkeyAIBotsReader(conn aibotsConn) *valkeyAIBotsReader {
	opts := &redis.UniversalOptions{
		Password:              conn.password,
		DB:                    conn.db,
		DialTimeout:           100 * time.Millisecond,
		ReadTimeout:           100 * time.Millisecond,
		WriteTimeout:          100 * time.Millisecond,
		PoolTimeout:           150 * time.Millisecond,
		MaxRetries:            -1,
		ContextTimeoutEnabled: true,
	}
	if len(conn.sentinels) > 0 {
		opts.Addrs = conn.sentinels
		opts.MasterName = conn.master
	} else {
		opts.Addrs = []string{conn.addr}
	}
	return &valkeyAIBotsReader{c: redis.NewUniversalClient(opts)}
}

// StatsByNode SCANs <prefix>* and folds every aibots:stats:<node>:<field> key into a per-node
// record. The field may itself contain a colon (cat:<c>, blockcat:<c>, hp:<c>, referral:<host>),
// so the node is the FIRST segment of the suffix and the field is the remainder.
func (r *valkeyAIBotsReader) StatsByNode(ctx context.Context, prefix string) (map[string]*aibotsNode, error) {
	keys, err := scanKeys(ctx, r.c, prefix, aibotsScanCap)
	if err != nil {
		return nil, err
	}
	if len(keys) == 0 {
		return map[string]*aibotsNode{}, nil
	}
	pipe := r.c.Pipeline()
	cmds := make([]*redis.StringCmd, len(keys))
	for i, k := range keys {
		cmds[i] = pipe.Get(ctx, k)
	}
	_, _ = pipe.Exec(ctx)

	nodes := map[string]*aibotsNode{}
	for i, k := range keys {
		suffix := strings.TrimPrefix(k, prefix)
		idx := strings.Index(suffix, ":")
		if idx < 0 {
			continue
		}
		node, field := suffix[:idx], suffix[idx+1:]
		if node == "" || field == "" {
			continue
		}
		val, err := cmds[i].Result()
		if err != nil {
			continue
		}
		v, _ := strconv.ParseInt(val, 10, 64)
		n := nodes[node]
		if n == nil {
			n = &aibotsNode{Cat: map[string]int64{}, BlockCat: map[string]int64{}, HP: map[string]int64{}, Referral: map[string]int64{}, Bot: map[string]*aibotsBotCount{}, BlockedByDay: map[string]int64{}}
			nodes[node] = n
		}
		switch {
		case field == "monitored":
			n.Monitored = v
		case field == "matched":
			n.Matched = v
		case field == "blocked":
			n.Blocked = v
		case field == "scoped":
			n.Scoped = v
		case field == "listsize":
			n.ListSize = v
		case field == "refresh_ts":
			n.LastRefresh = v
		case strings.HasPrefix(field, "bot:"):
			// bot:<name>:<category>:<hp>:<metric>  (name+category sanitized, so exactly 5 parts)
			parts := strings.Split(field, ":")
			if len(parts) != 5 {
				continue
			}
			bname, bcat, bhp, metric := parts[1], parts[2], parts[3], parts[4]
			bc := n.Bot[bname]
			if bc == nil {
				bc = &aibotsBotCount{Category: bcat, HighPriority: bhp == "1"}
				n.Bot[bname] = bc
			}
			switch metric {
			case "matched":
				bc.Matched = v
			case "blocked":
				bc.Blocked = v
			}
		case strings.HasPrefix(field, "blocked:day:"):
			n.BlockedByDay[strings.TrimPrefix(field, "blocked:day:")] = v
		case strings.HasPrefix(field, "blockcat:"):
			n.BlockCat[strings.TrimPrefix(field, "blockcat:")] = v
		case strings.HasPrefix(field, "cat:"):
			n.Cat[strings.TrimPrefix(field, "cat:")] = v
		case strings.HasPrefix(field, "hp:"):
			n.HP[strings.TrimPrefix(field, "hp:")] = v
		case strings.HasPrefix(field, "referral:"):
			n.Referral[strings.TrimPrefix(field, "referral:")] = v
		}
	}
	return nodes, nil
}

func (r *valkeyAIBotsReader) Health(ctx context.Context, prefix string) (map[string][]byte, error) {
	keys, err := scanKeys(ctx, r.c, prefix, aibotsScanCap)
	if err != nil {
		return nil, err
	}
	out := make(map[string][]byte, len(keys))
	if len(keys) == 0 {
		return out, nil
	}
	pipe := r.c.Pipeline()
	cmds := make([]*redis.StringCmd, len(keys))
	for i, k := range keys {
		cmds[i] = pipe.Get(ctx, k)
	}
	_, _ = pipe.Exec(ctx)
	for i, k := range keys {
		if b, err := cmds[i].Bytes(); err == nil {
			out[k] = b
		}
	}
	return out, nil
}

func (r *valkeyAIBotsReader) Close() error { return r.c.Close() }

// scanKeys SCANs up to cap keys matching <prefix>*.
func scanKeys(ctx context.Context, c redis.UniversalClient, prefix string, maxKeys int) ([]string, error) {
	var keys []string
	var cursor uint64
	for len(keys) < maxKeys {
		batch, next, err := c.Scan(ctx, cursor, prefix+"*", 512).Result()
		if err != nil {
			return nil, err
		}
		keys = append(keys, batch...)
		cursor = next
		if cursor == 0 {
			break
		}
	}
	return keys, nil
}

// ensure the valkey reader satisfies the interface.
var _ aibotsReader = (*valkeyAIBotsReader)(nil)

// aibotsMiddlewareNames returns the fully-qualified names of every AIBots middleware configured on
// this instance (monitor AND block), for the usage map.
func (h *Handler) aibotsMiddlewareNames() []string {
	var names []string
	if h.runtimeConfiguration == nil {
		return names
	}
	for name, mi := range h.runtimeConfiguration.Middlewares {
		if mi != nil && mi.Middleware != nil && mi.Middleware.AIBots != nil {
			names = append(names, name)
		}
	}
	return names
}
