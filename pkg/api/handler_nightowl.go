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

	"github.com/traefik/traefik/v3/pkg/config/dynamic"
	"github.com/traefik/traefik/v3/pkg/instanceinfo"
)

// This file implements the read-only /api/nightowl endpoint for the NightOwl native middleware.
// It mirrors the WAF/BOOM dashboard endpoints (handler_waf.go / handler_boom.go): served under
// the same API router (so it inherits the dashboard auth + host), strictly read-only against
// valkey (SCAN + GET + PING only), and fail-soft — a valkey outage returns a 200 with
// {"degraded": true, ...}, never a 500.
//
// NightOwl runs in SHADOW on the request path (observe-only; it never blocks). The per-node hot-
// path counters are mirrored into valkey as plain-integer keys <statsPrefix><node>:<field> by the
// middleware's background stats flusher; this endpoint SCANs them and sums swarm-wide.

// nightOwlStatsScanCap bounds how many per-node:field keys we read, so the endpoint stays cheap.
const nightOwlStatsScanCap = 20000

// nightOwlNode is one node's cumulative hot-path counters (mirrors the per-node :field keys).
type nightOwlNode struct {
	Pass          int64 `json:"pass"`
	Whitelist     int64 `json:"whitelist"`
	WouldBlock    int64 `json:"wouldBlock"`
	WouldQueue    int64 `json:"wouldQueue"`
	WouldCheck    int64 `json:"wouldCheck"`
	Block         int64 `json:"block"`
	Scoped        int64 `json:"scoped"`
	Enqueue       int64 `json:"enqueue"`
	FailOpen      int64 `json:"failOpen"`
	Dropped       int64 `json:"dropped"`
	BlocklistSize int64 `json:"blocklistSize"`
	WhitelistSize int64 `json:"whitelistSize"`
	LastRefresh   int64 `json:"lastRefresh,omitempty"`
}

// add folds another node's counters into n. Cumulative counters sum; gauges (sizes/refresh) take
// the max, which is the right aggregate for a display total.
func (n *nightOwlNode) add(o *nightOwlNode) {
	n.Pass += o.Pass
	n.Whitelist += o.Whitelist
	n.WouldBlock += o.WouldBlock
	n.WouldQueue += o.WouldQueue
	n.WouldCheck += o.WouldCheck
	n.Block += o.Block
	n.Scoped += o.Scoped
	n.Enqueue += o.Enqueue
	n.FailOpen += o.FailOpen
	n.Dropped += o.Dropped
	if o.BlocklistSize > n.BlocklistSize {
		n.BlocklistSize = o.BlocklistSize
	}
	if o.WhitelistSize > n.WhitelistSize {
		n.WhitelistSize = o.WhitelistSize
	}
	if o.LastRefresh > n.LastRefresh {
		n.LastRefresh = o.LastRefresh
	}
}

// nightOwlConnHealth is the per-request valkey link state (a light PING-based probe, fail-soft).
type nightOwlConnHealth struct {
	State     string `json:"state"` // connected | down
	Endpoint  string `json:"endpoint,omitempty"`
	LastError string `json:"lastError,omitempty"`
}

// NightOwlResponse is the /api/nightowl payload.
type NightOwlResponse struct {
	Degraded       bool                         `json:"degraded"`
	Reason         string                       `json:"reason,omitempty"`
	Timestamp      int64                        `json:"timestamp"` // unix millis
	Enabled        bool                         `json:"enabled"`   // a NightOwl middleware is configured here
	Mode           string                       `json:"mode"`      // shadow | enforce | unknown
	Tier           string                       `json:"tier,omitempty"`
	Middleware     string                       `json:"middleware,omitempty"`
	Endpoint       string                       `json:"endpoint,omitempty"`
	StatsAvailable bool                         `json:"statsAvailable"`
	Totals         nightOwlNode                 `json:"totals"`
	Nodes          map[string]*nightOwlNode     `json:"nodes"`
	Connection     nightOwlConnHealth           `json:"connection"`
	ServedBy       instanceinfo.ServedBy        `json:"servedBy"`
	Usage          map[string][]MiddlewareUsage `json:"usage"`
}

// nightOwlConn is the valkey + key config /api/nightowl uses, derived from the live NightOwl
// middleware config (or the environment as a fallback).
type nightOwlConn struct {
	addr        string
	sentinels   []string
	master      string
	password    string
	db          int
	statsPrefix string
	mwName      string
	shadow      bool
	tier        string
	found       bool
}

// getNightOwl serves GET /api/nightowl. Read-only, auth-gated (inherits the API router
// middleware), fail-soft.
func (h *Handler) getNightOwl(rw http.ResponseWriter, request *http.Request) {
	rw.Header().Set("Content-Type", "application/json")

	conn := h.nightOwlConn()
	id := instanceinfo.Get()
	resp := NightOwlResponse{
		Timestamp:  time.Now().UnixMilli(),
		Enabled:    conn.found,
		Mode:       "unknown",
		Tier:       conn.tier,
		Middleware: conn.mwName,
		Endpoint:   conn.addr,
		Nodes:      map[string]*nightOwlNode{},
		Connection: nightOwlConnHealth{State: "down", Endpoint: conn.addr},
		ServedBy:   id,
	}
	if conn.found {
		if conn.shadow {
			resp.Mode = "shadow"
		} else {
			resp.Mode = "enforce"
		}
	}
	resp.Usage = selectUsage(h.middlewareUsage(), h.nightOwlMiddlewareNames())

	if conn.addr == "" && len(conn.sentinels) == 0 {
		resp.Degraded = true
		resp.Reason = "no valkey connection configured for NightOwl (no nightOwl middleware valkeyAddr and no WAF_VALKEY_ADDR)"
		writeNightOwl(rw, request, resp)
		return
	}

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
	client := redis.NewUniversalClient(opts)
	defer client.Close()

	ctx, cancel := context.WithTimeout(request.Context(), 3*time.Second)
	defer cancel()

	if err := client.Ping(ctx).Err(); err != nil {
		resp.Degraded = true
		resp.Reason = "valkey unreachable: " + err.Error()
		resp.Connection.LastError = err.Error()
		writeNightOwl(rw, request, resp)
		return
	}
	resp.Connection.State = "connected"

	nodes, err := nightOwlStatsByNode(ctx, client, conn.statsPrefix)
	if err != nil {
		resp.Degraded = true
		resp.Reason = "stats read failed: " + err.Error()
		writeNightOwl(rw, request, resp)
		return
	}
	resp.Nodes = nodes
	resp.StatsAvailable = true
	for _, n := range nodes {
		resp.Totals.add(n)
	}

	writeNightOwl(rw, request, resp)
}

func writeNightOwl(rw http.ResponseWriter, request *http.Request, resp NightOwlResponse) {
	if err := json.NewEncoder(rw).Encode(resp); err != nil {
		log.Ctx(request.Context()).Error().Err(err).Msg("failed to encode /api/nightowl response")
	}
}

// nightOwlConn derives the valkey + key config from the live NightOwl middleware config, falling
// back to the environment when no such middleware is present.
func (h *Handler) nightOwlConn() nightOwlConn {
	c := nightOwlConn{
		statsPrefix: dynamic.NightOwlDefaultStatsPrefix,
		shadow:      true,
	}
	if h.runtimeConfiguration != nil {
		for name, mi := range h.runtimeConfiguration.Middlewares {
			if mi == nil || mi.Middleware == nil || mi.Middleware.NightOwl == nil {
				continue
			}
			n := mi.Middleware.NightOwl
			c.found = true
			c.mwName = name
			c.addr = n.ValkeyAddr
			c.sentinels = n.ValkeySentinels
			c.master = n.ValkeyMaster
			c.password = n.ValkeyPassword
			c.db = n.ValkeyDB
			if n.StatsPrefix != "" {
				c.statsPrefix = n.StatsPrefix
			}
			if n.Shadow != nil {
				c.shadow = *n.Shadow
			}
			c.tier = n.Tier
			break // first NightOwl middleware wins
		}
	}
	// Environment fallback for the API's own valkey connection (shared with the WAF endpoint's env).
	if v := os.Getenv("WAF_VALKEY_ADDR"); v != "" && c.addr == "" {
		c.addr = v
	}
	if v := os.Getenv("WAF_VALKEY_PASSWORD"); v != "" && c.password == "" {
		c.password = v
	}
	return c
}

// nightOwlStatsByNode SCANs <prefix>* and GETs each per-node :field integer key, grouping by node.
// The key shape is <prefix><node>:<field> (handler_waf.go StatsByNode reads the same shape).
func nightOwlStatsByNode(ctx context.Context, c redis.UniversalClient, prefix string) (map[string]*nightOwlNode, error) {
	var keys []string
	var cursor uint64
	for len(keys) < nightOwlStatsScanCap {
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
	out := map[string]*nightOwlNode{}
	if len(keys) == 0 {
		return out, nil
	}
	pipe := c.Pipeline()
	cmds := make([]*redis.StringCmd, len(keys))
	for i, k := range keys {
		cmds[i] = pipe.Get(ctx, k)
	}
	_, _ = pipe.Exec(ctx)
	for i, k := range keys {
		suffix := strings.TrimPrefix(k, prefix)
		idx := strings.LastIndex(suffix, ":")
		if idx < 0 {
			continue // a global key, not per-node:field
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
		n := out[node]
		if n == nil {
			n = &nightOwlNode{}
			out[node] = n
		}
		switch field {
		case "pass":
			n.Pass = v
		case "whitelist":
			n.Whitelist = v
		case "would_block":
			n.WouldBlock = v
		case "would_queue":
			n.WouldQueue = v
		case "would_check":
			n.WouldCheck = v
		case "block":
			n.Block = v
		case "scoped":
			n.Scoped = v
		case "enqueue":
			n.Enqueue = v
		case "failopen":
			n.FailOpen = v
		case "dropped":
			n.Dropped = v
		case "blocklist_size":
			n.BlocklistSize = v
		case "whitelist_size":
			n.WhitelistSize = v
		case "refresh_ts":
			n.LastRefresh = v
		}
	}
	return out, nil
}

// nightOwlMiddlewareNames returns the fully-qualified names of every NightOwl middleware
// configured on this instance, for the usage map.
func (h *Handler) nightOwlMiddlewareNames() []string {
	var names []string
	if h.runtimeConfiguration == nil {
		return names
	}
	for name, mi := range h.runtimeConfiguration.Middlewares {
		if mi != nil && mi.Middleware != nil && mi.Middleware.NightOwl != nil {
			names = append(names, name)
		}
	}
	return names
}
