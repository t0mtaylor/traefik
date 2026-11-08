package api

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/rs/zerolog/log"
	"github.com/traefik/traefik/v3/pkg/boomcodec"
	"github.com/traefik/traefik/v3/pkg/config/dynamic"
)

// This file implements the read-only GET /api/ttdf endpoint for the TTDF blocker middleware.
//
// It is served under the same API router as the rest of the dashboard API, so it inherits the
// dashboard's auth + host and is never a new public route. It is strictly read-only (SCAN / GET /
// LRANGE only, never a mutate, and NEVER a live probe of the TTDF API), and every failure path is
// fail-soft: valkey unreachable or no TTDFBlock middleware configured ⇒ a 200 with
// {"degraded": true, ...} rather than a 500, so a valkey outage can never take the dashboard down.
//
// Everything it exposes is read from cached per-node keys written by the background plane:
//   - per-node + aggregate submission counters (ttdf:stats:<node>:<field>)
//   - the shared recent-submission feed (ttdf:recent)
//   - the active dedupe window size (SCAN ttdf:submitted:*, bounded)
//   - per-node TTDF-API link health from the heartbeat + cached breaker state (ttdf:health:<node>)

const (
	ttdfRecentDefault = 20
	ttdfRecentMax     = 100
	// ttdfDedupeScanCap bounds how many ttdf:submitted:* keys we SCAN for the active-window count.
	ttdfDedupeScanCap = 5000
	// ttdfHealthStaleAfterMs: a heartbeat older than this means the node is down (mirrors the
	// middleware's 30s health TTL with headroom).
	ttdfHealthStaleAfterMs = 45000

	ttdfHealthPrefix = "ttdf:health:"
	ttdfRecentKey    = "ttdf:recent"
	ttdfKillKey      = "ttdf:killswitch"

	// Display-only client timeouts; mirror pkg/middlewares/ttdfblock/store.go.
	ttdfDialTimeoutMs  = 50
	ttdfReadTimeoutMs  = 50
	ttdfWriteTimeoutMs = 50
)

// ---- JSON response shapes ----

type ttdfSubmits struct {
	Total               int64 `json:"total"`
	Monitor             int64 `json:"monitor"`
	Enforce             int64 `json:"enforce"`
	Deduped             int64 `json:"deduped"`
	RateLimited         int64 `json:"rateLimited"`
	SuppressedWhitelist int64 `json:"suppressedWhitelist"`
	Dropped             int64 `json:"dropped"`
	APIError            int64 `json:"apiError"`
}

func (s *ttdfSubmits) add(o *ttdfSubmits) {
	s.Total += o.Total
	s.Monitor += o.Monitor
	s.Enforce += o.Enforce
	s.Deduped += o.Deduped
	s.RateLimited += o.RateLimited
	s.SuppressedWhitelist += o.SuppressedWhitelist
	s.Dropped += o.Dropped
	s.APIError += o.APIError
}

// ttdfNode is a per-node record: the submission counters + whitelist gauge + last refresh.
type ttdfNode struct {
	ttdfSubmits
	WhitelistSize int64 `json:"whitelistSize"`
	LastRefresh   int64 `json:"lastRefresh,omitempty"`
}

type ttdfRecent struct {
	IP     string `json:"ip"`
	Mode   string `json:"mode"`
	Reason string `json:"reason,omitempty"`
	Source string `json:"source,omitempty"`
	Node   string `json:"node,omitempty"`
	TS     int64  `json:"ts"`
}

type ttdfDedupeInfo struct {
	ActiveWindowKeys int64 `json:"activeWindowKeys"`
	WindowSeconds    int64 `json:"windowSeconds"`
}

// ttdfConfigInfo echoes what the middleware is pointed at (never a secret).
type ttdfConfigInfo struct {
	APIEndpoint      string `json:"apiEndpoint"`
	Endpoint         string `json:"endpoint"` // valkey endpoint
	DB               int    `json:"db"`
	AuthConfigured   bool   `json:"authConfigured"`
	APIKeyConfigured bool   `json:"apiKeyConfigured"`
	Jail             string `json:"jail"`
	BlockType        string `json:"blockType"`
	RateLimitPerMin  int    `json:"rateLimitPerMin"`
	DedupeTTLSec     int64  `json:"dedupeTtlSec"`
	KillSwitch       bool   `json:"killSwitch"`     // static config kill switch
	KillSwitchLive   bool   `json:"killSwitchLive"` // valkey ttdf:killswitch currently set
	DialTimeoutMs    int64  `json:"dialTimeoutMs"`
	ReadTimeoutMs    int64  `json:"readTimeoutMs"`
	WriteTimeoutMs   int64  `json:"writeTimeoutMs"`
}

// ttdfConnHealth is the per-node (and aggregate) TTDF-API link health, derived purely from the
// cached heartbeat + circuit-breaker state — never a live probe.
type ttdfConnHealth struct {
	State            string `json:"state"`        // "connected" | "degraded" | "down"
	BreakerState     string `json:"breakerState"` // "closed" | "open" | "half-open" | "unknown"
	BreakerOpenCount int64  `json:"breakerOpenCount"`
	LastSubmitOkMs   int64  `json:"lastSubmitOkMs,omitempty"`
	LastFlushOkMs    int64  `json:"lastFlushOkMs,omitempty"`
	LastErrorMs      int64  `json:"lastErrorMs,omitempty"`
	LastError        string `json:"lastError,omitempty"`
	HeartbeatMs      int64  `json:"heartbeatMs,omitempty"`
	Stale            bool   `json:"stale"`
	Endpoint         string `json:"endpoint,omitempty"`    // valkey endpoint
	APIEndpoint      string `json:"apiEndpoint,omitempty"` // TTDF endpoint
	Mode             string `json:"mode,omitempty"`
}

// TTDFResponse is the /api/ttdf payload.
type TTDFResponse struct {
	Degraded      bool                       `json:"degraded"`
	Reason        string                     `json:"reason,omitempty"`
	Enabled       bool                       `json:"enabled"`
	Timestamp     int64                      `json:"timestamp"`
	Mode          string                     `json:"mode"` // "monitor" | "enforce" | "unknown"
	Middleware    string                     `json:"middleware,omitempty"`
	Submits       ttdfSubmits                `json:"submits"`
	Recent        []ttdfRecent               `json:"recent"`
	Dedupe        ttdfDedupeInfo             `json:"dedupe"`
	Nodes         map[string]*ttdfNode       `json:"nodes"`
	Totals        ttdfNode                   `json:"totals"`
	Config        ttdfConfigInfo             `json:"config"`
	Connection    map[string]*ttdfConnHealth `json:"connection"`
	ConnectionAgg ttdfConnHealth             `json:"connectionAgg"`
}

// ttdfReader is the minimal read-only valkey surface /api/ttdf needs. An interface so the handler
// test can substitute a fake (and assert read-only + fail-soft) without a live valkey.
type ttdfReader interface {
	StatsByNode(ctx context.Context, prefix string) (map[string]*ttdfNode, error)
	Recent(ctx context.Context, key string, limit int) ([]ttdfRecent, error)
	DedupeWindow(ctx context.Context, prefix string) (int64, error)
	Health(ctx context.Context, prefix string) (map[string]string, error)
	KillSwitch(ctx context.Context, key string) (bool, error)
	Close() error
}

// ttdfConn is the valkey connection + key config /api/ttdf uses, derived from the live TTDFBlock
// middleware config (or the environment as a fallback).
type ttdfConn struct {
	addr            string
	sentinels       []string
	master          string
	password        string
	db              int
	statsPrefix     string
	dedupePrefix    string
	apiEndpoint     string
	apiKeySet       bool
	jail            string
	blockType       string
	rateLimitPerMin int
	dedupeTTLSec    int64
	killSwitch      bool
	mode            string
	middleware      string
	found           bool
}

// getTTDF serves GET /api/ttdf. Read-only, auth-gated (inherits the API router middleware),
// fail-soft.
func (h *Handler) getTTDF(rw http.ResponseWriter, request *http.Request) {
	rw.Header().Set("Content-Type", "application/json")

	limit := ttdfRecentDefault
	if v := request.URL.Query().Get("limit"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			limit = n
		}
	}
	if limit > ttdfRecentMax {
		limit = ttdfRecentMax
	}

	conn := h.ttdfConn()
	resp := TTDFResponse{
		Timestamp:  time.Now().UnixMilli(),
		Enabled:    conn.found,
		Mode:       conn.mode,
		Middleware: conn.middleware,
		Nodes:      map[string]*ttdfNode{},
		Recent:     []ttdfRecent{},
	}
	if resp.Mode == "" {
		resp.Mode = "unknown"
	}
	resp.Config = conn.configInfo()
	resp.Dedupe = ttdfDedupeInfo{WindowSeconds: conn.dedupeTTLSec}
	resp.Connection = map[string]*ttdfConnHealth{}
	resp.ConnectionAgg = ttdfConnHealth{State: "down", BreakerState: "unknown"}

	reader := h.ttdfResolveReader(conn)
	if reader == nil {
		resp.Degraded = true
		resp.Reason = "no valkey connection configured for TTDF (no ttdfBlock middleware and no TTDF_VALKEY_ADDR)"
		writeTTDF(rw, request, resp)
		return
	}

	ctx, cancel := context.WithTimeout(request.Context(), 3*time.Second)
	defer cancel()

	// Per-node stats is the canary read: if it errors, treat the store as down (degraded) but
	// still return 200 so the dashboard renders gracefully.
	nodes, err := reader.StatsByNode(ctx, conn.statsPrefix)
	if err != nil {
		resp.Degraded = true
		resp.Reason = "valkey unreachable: " + err.Error()
		writeTTDF(rw, request, resp)
		return
	}
	if nodes != nil {
		resp.Nodes = nodes
		for _, n := range nodes {
			resp.Totals.add(&n.ttdfSubmits)
			if n.WhitelistSize > resp.Totals.WhitelistSize {
				resp.Totals.WhitelistSize = n.WhitelistSize
			}
			if n.LastRefresh > resp.Totals.LastRefresh {
				resp.Totals.LastRefresh = n.LastRefresh
			}
		}
	}
	resp.Submits = resp.Totals.ttdfSubmits

	// Each remaining read is best-effort: a single failure degrades only its own field.
	if recent, err := reader.Recent(ctx, ttdfRecentKey, limit); err == nil && recent != nil {
		resp.Recent = recent
	}
	if n, err := reader.DedupeWindow(ctx, conn.dedupePrefix); err == nil {
		resp.Dedupe.ActiveWindowKeys = n
	}
	if on, err := reader.KillSwitch(ctx, ttdfKillKey); err == nil {
		resp.Config.KillSwitchLive = on
	}
	if health, err := reader.Health(ctx, ttdfHealthPrefix); err == nil {
		h.applyTTDFHealth(&resp, health, resp.Timestamp)
	}

	writeTTDF(rw, request, resp)
}

// applyTTDFHealth folds the cached heartbeats into per-node connection health + the aggregate.
// Stale or absent ⇒ down; breaker open ⇒ degraded; otherwise connected. Never a live probe.
func (h *Handler) applyTTDFHealth(resp *TTDFResponse, health map[string]string, nowMs int64) {
	for key, val := range health {
		m, ok := decodeBlobMap(val)
		if !ok {
			continue
		}
		node := asStr(m["node"])
		if node == "" {
			node = strings.TrimPrefix(key, ttdfHealthPrefix)
		}
		ts := asI64(m["ts"])
		stale := ts == 0 || nowMs-ts > ttdfHealthStaleAfterMs
		breaker := asStr(m["breakerState"])
		resp.Connection[node] = &ttdfConnHealth{
			State:            connState(stale, breaker),
			BreakerState:     breaker,
			BreakerOpenCount: asI64(m["breakerOpenCount"]),
			LastSubmitOkMs:   asI64(m["lastSubmitOkMs"]),
			LastFlushOkMs:    asI64(m["lastFlushOkMs"]),
			LastErrorMs:      asI64(m["lastErrorMs"]),
			LastError:        asStr(m["lastError"]),
			HeartbeatMs:      ts,
			Stale:            stale,
			Endpoint:         asStr(m["endpoint"]),
			APIEndpoint:      asStr(m["apiEndpoint"]),
			Mode:             asStr(m["mode"]),
		}
	}

	agg := ttdfConnHealth{State: "connected", BreakerState: "closed"}
	seen := false
	for _, ch := range resp.Connection {
		seen = true
		agg.BreakerOpenCount += ch.BreakerOpenCount
		if ch.HeartbeatMs > agg.HeartbeatMs {
			agg.HeartbeatMs = ch.HeartbeatMs
		}
		if ch.LastFlushOkMs > agg.LastFlushOkMs {
			agg.LastFlushOkMs = ch.LastFlushOkMs
		}
		if ch.LastSubmitOkMs > agg.LastSubmitOkMs {
			agg.LastSubmitOkMs = ch.LastSubmitOkMs
		}
		if ch.APIEndpoint != "" {
			agg.APIEndpoint = ch.APIEndpoint
		}
		if stateRank(ch.State) > stateRank(agg.State) {
			agg.State = ch.State
			agg.BreakerState = ch.BreakerState
			agg.LastError = ch.LastError
			agg.LastErrorMs = ch.LastErrorMs
		}
	}
	if seen {
		resp.ConnectionAgg = agg
	}
}

// configInfo builds the display config from the connection (never a secret).
func (c ttdfConn) configInfo() ttdfConfigInfo {
	endpoint := c.addr
	if len(c.sentinels) > 0 {
		endpoint = "sentinel:" + c.master + "@" + strings.Join(c.sentinels, ",")
	}
	return ttdfConfigInfo{
		APIEndpoint:      c.apiEndpoint,
		Endpoint:         endpoint,
		DB:               c.db,
		AuthConfigured:   c.password != "",
		APIKeyConfigured: c.apiKeySet,
		Jail:             c.jail,
		BlockType:        c.blockType,
		RateLimitPerMin:  c.rateLimitPerMin,
		DedupeTTLSec:     c.dedupeTTLSec,
		KillSwitch:       c.killSwitch,
		DialTimeoutMs:    ttdfDialTimeoutMs,
		ReadTimeoutMs:    ttdfReadTimeoutMs,
		WriteTimeoutMs:   ttdfWriteTimeoutMs,
	}
}

func writeTTDF(rw http.ResponseWriter, request *http.Request, resp TTDFResponse) {
	if err := json.NewEncoder(rw).Encode(resp); err != nil {
		log.Ctx(request.Context()).Error().Err(err).Msg("failed to encode /api/ttdf response")
	}
}

// ttdfResolveReader returns the test-injected reader if present, else a lazily-built, cached
// valkey reader for conn. No address and no sentinels ⇒ nil (degraded).
func (h *Handler) ttdfResolveReader(conn ttdfConn) ttdfReader {
	h.ttdfMu.Lock()
	defer h.ttdfMu.Unlock()
	if h.ttdfStore != nil {
		return h.ttdfStore
	}
	if conn.addr == "" && len(conn.sentinels) == 0 {
		return nil
	}
	h.ttdfStore = newValkeyTTDFReader(conn)
	return h.ttdfStore
}

// ttdfConn derives the valkey + key config from the live TTDFBlock middleware config, falling
// back to the environment when no such middleware is present.
func (h *Handler) ttdfConn() ttdfConn {
	c := ttdfConn{
		statsPrefix:     dynamic.TTDFBlockDefaultStatsPrefix,
		dedupePrefix:    dynamic.TTDFBlockDefaultDedupeKeyPrefix,
		apiEndpoint:     dynamic.TTDFBlockDefaultAPIEndpoint,
		jail:            dynamic.TTDFBlockDefaultJail,
		blockType:       dynamic.TTDFBlockDefaultBlockType,
		rateLimitPerMin: dynamic.TTDFBlockDefaultRateLimitPerMin,
		dedupeTTLSec:    3600,
		mode:            "unknown",
	}

	if h.runtimeConfiguration != nil {
		for name, mi := range h.runtimeConfiguration.Middlewares {
			if mi == nil || mi.Middleware == nil || mi.Middleware.TTDFBlock == nil {
				continue
			}
			t := mi.Middleware.TTDFBlock
			c.found = true
			c.middleware = name
			c.addr = t.ValkeyAddr
			c.sentinels = t.ValkeySentinels
			c.master = t.ValkeyMaster
			c.password = t.ValkeyPassword
			c.db = t.ValkeyDB
			c.apiKeySet = t.APIKey != ""
			if t.StatsPrefix != "" {
				c.statsPrefix = t.StatsPrefix
			}
			if t.DedupeKeyPrefix != "" {
				c.dedupePrefix = t.DedupeKeyPrefix
			}
			if t.APIEndpoint != "" {
				c.apiEndpoint = t.APIEndpoint
			}
			if t.Jail != "" {
				c.jail = t.Jail
			}
			if t.BlockType != "" {
				c.blockType = t.BlockType
			}
			if t.RateLimitPerMin != 0 {
				c.rateLimitPerMin = t.RateLimitPerMin
			}
			if t.DedupeTTL > 0 {
				c.dedupeTTLSec = int64(time.Duration(t.DedupeTTL) / time.Second)
			}
			c.killSwitch = t.KillSwitch
			if t.IsMonitor() {
				c.mode = "monitor"
			} else {
				c.mode = "enforce"
			}
			break // first TTDFBlock middleware wins
		}
	}

	if v := os.Getenv("TTDF_VALKEY_ADDR"); v != "" {
		c.addr = v
	}
	if v := os.Getenv("TTDF_VALKEY_SENTINELS"); v != "" {
		c.sentinels = splitCSVEnv(v)
	}
	if v := os.Getenv("TTDF_VALKEY_MASTER"); v != "" {
		c.master = v
	}
	if v := os.Getenv("TTDF_VALKEY_PASSWORD"); v != "" {
		c.password = v
	}
	return c
}

// ---- blob decoding helpers (boomcodec, with JSON fallback built into Unmarshal) ----

// decodeBlobMap boom/JSON-decodes a stored blob into a string-keyed map. ok=false on garbage.
func decodeBlobMap(blob string) (map[string]any, bool) {
	v, err := boomcodec.Unmarshal([]byte(blob))
	if err != nil {
		return nil, false
	}
	m, ok := v.(map[string]any)
	return m, ok
}

// asI64 coerces any boom/JSON-decoded numeric (int64/uint64/float64/int/string) to int64.
func asI64(v any) int64 {
	switch n := v.(type) {
	case int64:
		return n
	case int:
		return int64(n)
	case int32:
		return int64(n)
	case uint64:
		return int64(n)
	case uint:
		return int64(n)
	case float64:
		return int64(n)
	case float32:
		return int64(n)
	case string:
		i, _ := strconv.ParseInt(n, 10, 64)
		return i
	default:
		return 0
	}
}

func asStr(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}

// ---- valkey-backed ttdfReader ----

type valkeyTTDFReader struct {
	c redis.UniversalClient
}

func newValkeyTTDFReader(conn ttdfConn) *valkeyTTDFReader {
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
	return &valkeyTTDFReader{c: redis.NewUniversalClient(opts)}
}

// StatsByNode SCANs <prefix>* and folds every ttdf:stats:<node>:<field> key into a per-node
// record. Values are read in a pipeline.
func (r *valkeyTTDFReader) StatsByNode(ctx context.Context, prefix string) (map[string]*ttdfNode, error) {
	keys, err := scanAll(ctx, r.c, prefix+"*", 512)
	if err != nil {
		return nil, err
	}
	if len(keys) == 0 {
		return map[string]*ttdfNode{}, nil
	}
	pipe := r.c.Pipeline()
	cmds := make([]*redis.StringCmd, len(keys))
	for i, k := range keys {
		cmds[i] = pipe.Get(ctx, k)
	}
	_, _ = pipe.Exec(ctx)

	nodes := map[string]*ttdfNode{}
	for i, k := range keys {
		suffix := strings.TrimPrefix(k, prefix)
		idx := strings.LastIndex(suffix, ":")
		if idx < 0 {
			continue
		}
		node, field := suffix[:idx], suffix[idx+1:]
		if node == "" {
			continue
		}
		val, err := cmds[i].Result()
		if err != nil {
			continue
		}
		v, _ := strconv.ParseInt(val, 10, 64)
		n := nodes[node]
		if n == nil {
			n = &ttdfNode{}
			nodes[node] = n
		}
		switch field {
		case "total":
			n.Total = v
		case "monitor":
			n.Monitor = v
		case "enforce":
			n.Enforce = v
		case "deduped":
			n.Deduped = v
		case "rate_limited":
			n.RateLimited = v
		case "suppressed_whitelist":
			n.SuppressedWhitelist = v
		case "dropped":
			n.Dropped = v
		case "api_error":
			n.APIError = v
		case "whitelist_size":
			n.WhitelistSize = v
		case "refresh_ts":
			n.LastRefresh = v
		}
	}
	return nodes, nil
}

// Recent LRANGEs the shared feed and boom/JSON-decodes each blob (newest first).
func (r *valkeyTTDFReader) Recent(ctx context.Context, key string, limit int) ([]ttdfRecent, error) {
	if limit <= 0 {
		limit = ttdfRecentDefault
	}
	blobs, err := r.c.LRange(ctx, key, 0, int64(limit-1)).Result()
	if err != nil {
		if err == redis.Nil {
			return []ttdfRecent{}, nil
		}
		return nil, err
	}
	out := make([]ttdfRecent, 0, len(blobs))
	for _, b := range blobs {
		m, ok := decodeBlobMap(b)
		if !ok {
			continue
		}
		out = append(out, ttdfRecent{
			IP:     asStr(m["ip"]),
			Mode:   asStr(m["mode"]),
			Reason: asStr(m["reason"]),
			Source: asStr(m["source"]),
			Node:   asStr(m["node"]),
			TS:     asI64(m["ts"]),
		})
	}
	return out, nil
}

// DedupeWindow SCANs <prefix>* (bounded) and returns the count of active single-flight keys.
func (r *valkeyTTDFReader) DedupeWindow(ctx context.Context, prefix string) (int64, error) {
	var count int64
	var cursor uint64
	for count < ttdfDedupeScanCap {
		batch, next, err := r.c.Scan(ctx, cursor, prefix+"*", 512).Result()
		if err != nil {
			return count, err
		}
		count += int64(len(batch))
		cursor = next
		if cursor == 0 {
			break
		}
	}
	return count, nil
}

// Health SCANs <prefix>* and GETs each heartbeat blob. Cheap cached-state read, not a liveness
// probe.
func (r *valkeyTTDFReader) Health(ctx context.Context, prefix string) (map[string]string, error) {
	keys, err := scanAll(ctx, r.c, prefix+"*", 256)
	if err != nil {
		return nil, err
	}
	out := make(map[string]string, len(keys))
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
		if v, err := cmds[i].Result(); err == nil {
			out[k] = v
		}
	}
	return out, nil
}

func (r *valkeyTTDFReader) KillSwitch(ctx context.Context, key string) (bool, error) {
	v, err := r.c.Get(ctx, key).Result()
	if err == redis.Nil {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	v = strings.TrimSpace(strings.ToLower(v))
	return v == "1" || v == "true" || v == "on" || v == "yes", nil
}

func (r *valkeyTTDFReader) Close() error { return r.c.Close() }

// scanAll iterates a SCAN cursor to completion for pattern.
func scanAll(ctx context.Context, c redis.UniversalClient, pattern string, count int64) ([]string, error) {
	var keys []string
	var cursor uint64
	for {
		batch, next, err := c.Scan(ctx, cursor, pattern, count).Result()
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
var _ ttdfReader = (*valkeyTTDFReader)(nil)
