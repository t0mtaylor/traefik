package api

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/rs/zerolog/log"
	"github.com/traefik/traefik/v3/pkg/boomcodec"
	"github.com/traefik/traefik/v3/pkg/config/dynamic"
	"github.com/traefik/traefik/v3/pkg/instanceinfo"
)

// This file implements the read-only /api/boom endpoint for the BOOM foundation. It mirrors the
// WAF dashboard endpoint (handler_waf.go): served under the same API router (so it inherits the
// dashboard auth + host), strictly read-only against valkey (SCAN + GET only), and fail-soft —
// a valkey outage returns a 200 with {"degraded": true, ...}, never a 500.
//
// It reports cumulative BOOM-vs-JSON byte savings, aggregated SWARM-WIDE across TWO disjoint
// planes so the headline counts every payload that passed THROUGH traefik:
//   - WIRE / control plane: the per-node keys boom:savings:<node> (published from
//     boomcodec.Savings()), with THIS process's live counters overlaid for its own node so the
//     local figure is always fresh and never double-counted against its (possibly stale) key.
//   - HTTP termination/decode plane: the tier-scoped keys boom:iface:<tier>:<node> (published
//     from boomcodec.InterfaceSavings()), broken down per interface (request Host) — the bodies
//     BOOM-encoded for a client or backend-emitted BOOM accounted on the way through, incl.
//     html/css/js. Tier-scoped so ext/int never collide (unlike the hostname-keyed node key).
// The headline Live totals = sum(wire nodes) + sum(http interfaces); the two planes are disjoint
// counters in boomcodec, so the sum never double-counts.

// boomSavingsScanCap bounds how many per-node keys we read, so the endpoint stays cheap.
const boomSavingsScanCap = 10000

// boomSavingsWire mirrors the JSON the boomhttp middleware publishes to boom:savings:<node>.
type boomSavingsWire struct {
	JSONBytes uint64 `json:"jsonBytes"`
	BoomBytes uint64 `json:"boomBytes"`
	Payloads  uint64 `json:"payloads"`
	NodeName  string `json:"nodeName,omitempty"`
	Container string `json:"container,omitempty"`
	Version   string `json:"version,omitempty"`
}

// boomNode is one node's savings in the /api/boom response.
type boomNode struct {
	JSONBytes  uint64 `json:"jsonBytes"`
	BoomBytes  uint64 `json:"boomBytes"`
	SavedBytes int64  `json:"savedBytes"`
	Payloads   uint64 `json:"payloads"`
	// Provenance of the container that published this node's savings.
	NodeName  string `json:"nodeName,omitempty"`
	Container string `json:"container,omitempty"`
	Version   string `json:"version,omitempty"`
}

// boomTypeStat is one content-type bucket's (json|html|css|js|other) savings in the /api/boom
// response. The per-type entries of an interface (or of the headline) sum EXACTLY to its
// aggregate, so the dashboard can render per-type boxes/badges without double-counting.
type boomTypeStat struct {
	JSONBytes  uint64  `json:"jsonBytes"`
	BoomBytes  uint64  `json:"boomBytes"`
	SavedBytes int64   `json:"savedBytes"`
	SavedPct   float64 `json:"savedPct"`
	Payloads   uint64  `json:"payloads"`
}

// boomIface is one interface's (per request Host) savings in the /api/boom response, aggregated
// swarm-wide + all tiers.
type boomIface struct {
	JSONBytes   uint64  `json:"jsonBytes"`
	BoomBytes   uint64  `json:"boomBytes"`
	SavedBytes  int64   `json:"savedBytes"`
	SavedPct    float64 `json:"savedPct"`
	Payloads    uint64  `json:"payloads"`
	Intercepted uint64  `json:"intercepted"` // backend-emitted BOOM decoded/accounted here
	Encoded     uint64  `json:"encoded"`     // bodies this middleware BOOM-encoded
	// ByType splits this interface's savings per content-type (json|html|css|js|other).
	ByType map[string]*boomTypeStat `json:"byType,omitempty"`
}

// boomIfaceWire mirrors one interface entry in the boom:iface:<tier>:<node> map the middleware
// publishes.
type boomIfaceWire struct {
	JSONBytes   uint64                  `json:"jsonBytes"`
	BoomBytes   uint64                  `json:"boomBytes"`
	Payloads    uint64                  `json:"payloads"`
	Intercepted uint64                  `json:"intercepted"`
	Encoded     uint64                  `json:"encoded"`
	ByType      map[string]boomTypeWire `json:"byType,omitempty"`
}

// boomTypeWire mirrors one content-type bucket inside a published interface entry.
type boomTypeWire struct {
	JSONBytes uint64 `json:"jsonBytes"`
	BoomBytes uint64 `json:"boomBytes"`
	Payloads  uint64 `json:"payloads"`
}

// boomIfacePublishWire mirrors the full boom:iface:<tier>:<node> value.
type boomIfacePublishWire struct {
	Interfaces map[string]boomIfaceWire `json:"interfaces"`
}

// BOOMResponse is the /api/boom payload.
type BOOMResponse struct {
	Degraded bool   `json:"degraded"`
	Reason   string `json:"reason,omitempty"`
	// SnapshotSourced is true when valkey was unreachable and the cumulative view (nodes +
	// interfaces) was rebuilt from the durable per-node snapshot files on the shared mount (other
	// nodes) plus this instance's live counters, so the dashboard shows the last real cumulative
	// instead of a hard 0 B. The request hot path is unaffected.
	SnapshotSourced bool `json:"snapshotSourced,omitempty"`
	// Enabled is true when a BoomHTTP middleware is configured on this instance OR any savings
	// have been recorded (payloads > 0). Gates the dashboard BOOM tab — mirrors wafConn().found.
	Enabled    bool                 `json:"enabled"`
	Timestamp  int64                `json:"timestamp"` // unix millis
	JSONBytes  uint64               `json:"jsonBytes"`
	BoomBytes  uint64               `json:"boomBytes"`
	SavedBytes int64                `json:"savedBytes"`
	SavedPct   float64              `json:"savedPct"`
	Payloads   uint64               `json:"payloads"`
	Nodes      map[string]*boomNode `json:"nodes"`
	// Interfaces maps each request-Host interface (gamegearstation, ppr, betaradio, …) to its
	// cumulative BOOM accounting, aggregated swarm-wide across both tiers.
	Interfaces map[string]*boomIface `json:"interfaces"`
	// ByType is the HTTP termination/decode plane broken down per content-type (json|html|css|js|
	// other), summed across every interface. BOOM over HTTP compresses HTML/CSS/JS too, not only
	// JSON. These sum EXACTLY to the interface (HTTP) plane total — NOT to the full headline, which
	// also includes the typeless wire/control plane (the per-node Savings heartbeats).
	ByType map[string]*boomTypeStat `json:"byType,omitempty"`
	// TopInterface is the single interface with the highest saved-% (the strongest result), surfaced
	// so the best saving is visible in the headline rather than buried in the per-interface list.
	TopInterface *boomTopIface `json:"topInterface,omitempty"`
	// Windows are the ROLLING-window savings (10m/1h/1d/1w/1month) = cumulative now - cumulative at
	// (now - window), each broken down like the cumulative view (headline + byType + interfaces +
	// nodes). Distinct from the cumulative-since-restart totals above. Powered by the persisted
	// time series (valkey boom:hist + the shared per-node snapshot files); fail-soft (a window with
	// no spanning data has covered=false and the UI shows "—").
	Windows []*boomWindow `json:"windows,omitempty"`
	// ServedBy identifies the container/node/version that answered THIS request.
	ServedBy instanceinfo.ServedBy `json:"servedBy"`
	// Usage maps each boomHttp middleware name -> the routers that apply it (config-derived).
	Usage map[string][]MiddlewareUsage `json:"usage"`
}

// boomTopIface is the highest-saving interface, for the headline "largest saving" callout.
type boomTopIface struct {
	Name       string  `json:"name"`
	SavedBytes int64   `json:"savedBytes"`
	SavedPct   float64 `json:"savedPct"`
	JSONBytes  uint64  `json:"jsonBytes"`
	BoomBytes  uint64  `json:"boomBytes"`
	Payloads   uint64  `json:"payloads"`
}

// boomReader is the minimal read-only valkey surface /api/boom needs (an interface so the test
// can substitute a fake and assert read-only + fail-soft without a live valkey).
type boomReader interface {
	// Savings SCANs <prefix>* and returns each node's parsed savings, keyed by node id.
	Savings(ctx context.Context, prefix string) (map[string]*boomNode, error)
	// Interfaces SCANs <prefix>* (the boom:iface: space) and returns the per-interface savings
	// aggregated across every tier:node key, keyed by interface (request Host). excludeKey, when
	// non-empty, is skipped so the caller can overlay its own fresh local counters without
	// double-counting its (possibly stale) published key.
	Interfaces(ctx context.Context, prefix, excludeKey string) (map[string]*boomIface, error)
	// History SCANs <prefix>* (the boom:hist: space) and returns each node's persisted rolling-window
	// time series (the hot valkey copy), keyed by node id. Fail-soft.
	History(ctx context.Context, prefix string) (map[string][]boomHistPoint, error)
	Close() error
}

// boomConn is the valkey + key config /api/boom uses, derived from the live BoomHTTP middleware
// config (or the environment as a fallback).
type boomConn struct {
	addr          string
	sentinels     []string
	master        string
	password      string
	db            int
	savingsPrefix string
	node          string // this node's id, for the local-counter overlay
	historyDir    string // shared-fs dir holding the durable per-node window snapshots
	found         bool   // a BoomHTTP middleware was found in the runtime config
}

// getBOOM serves GET /api/boom. Read-only, auth-gated (inherits the API router middleware),
// fail-soft.
func (h *Handler) getBOOM(rw http.ResponseWriter, request *http.Request) {
	rw.Header().Set("Content-Type", "application/json")

	conn := h.boomConn()

	// Local process counters are always available (no valkey needed).
	localJSON, localBoom, localPayloads := boomcodec.Savings()

	id := instanceinfo.Get()
	resp := BOOMResponse{
		Timestamp: time.Now().UnixMilli(),
		Nodes:     map[string]*boomNode{},
		ServedBy:  id,
	}
	resp.Usage = selectUsage(h.middlewareUsage(), h.boomMiddlewareNames())

	// The node-totals key is TIER-SCOPED (boom:savings:<tier>:<node>) so the int dashboard reads
	// only int's per-node wire counters and never the ext tier's (the two used to collide on the
	// bare hostname key, flickering the "Per node" rows between tiers). Must match the publisher's
	// key (boomhttp New() uses the same dynamic.BoomSavingsTierPrefix + tier segment).
	savingsPrefix := dynamic.BoomSavingsTierPrefix(conn.savingsPrefix, boomTierSeg())

	reader := h.boomResolveReader(conn)
	if reader != nil {
		ctx, cancel := context.WithTimeout(request.Context(), 3*time.Second)
		defer cancel()
		if nodes, err := reader.Savings(ctx, savingsPrefix); err != nil {
			resp.Degraded = true
			resp.Reason = "valkey unreachable: " + err.Error()
		} else {
			resp.Nodes = nodes
		}
	} else {
		resp.Degraded = true
		resp.Reason = "no valkey connection configured for BOOM (no boomHttp middleware and no BOOM_VALKEY_ADDR); showing local node only"
	}

	// Overlay THIS node's live counters (authoritative and fresh) over any value SCANned from
	// valkey for the same node, so the local figure is never stale or double-counted. (resp.Nodes
	// is never nil for the live reader, but a reader returning a nil map must not panic the overlay.)
	if resp.Nodes == nil {
		resp.Nodes = map[string]*boomNode{}
	}

	// Degraded failback (valkey unreachable): the per-node WIRE cumulative that Savings would have
	// returned is gone, so rebuild it from the durable per-node snapshot files on the shared mount
	// (the recorder writes them every ~30s, independent of valkey). THIS node is left to the fresh
	// local overlay below; only OTHER nodes come from their last snapshot, so there is no double-
	// count. Net effect: the dashboard shows the last real cumulative, never a hard 0 B.
	var snapLatest map[string]boomHistPoint
	if resp.Degraded {
		snapLatest = latestBoomSnapshot(conn.historyDir, boomTierSeg())
		for node, pt := range snapLatest {
			if node == conn.node {
				continue
			}
			resp.Nodes[node] = &boomNode{
				JSONBytes:  pt.W.J,
				BoomBytes:  pt.W.B,
				SavedBytes: int64(pt.W.J) - int64(pt.W.B),
				Payloads:   pt.W.P,
				NodeName:   node,
			}
			resp.SnapshotSourced = true
		}
	}
	if localPayloads > 0 || resp.Nodes[conn.node] != nil {
		resp.Nodes[conn.node] = &boomNode{
			JSONBytes:  localJSON,
			BoomBytes:  localBoom,
			SavedBytes: int64(localJSON) - int64(localBoom),
			Payloads:   localPayloads,
			NodeName:   id.NodeName,
			Container:  id.Container,
			Version:    id.Version,
		}
	}

	// Headline totals = the WIRE/control plane (sum across nodes) PLUS the HTTP termination/decode
	// plane (sum across interfaces, folded in below). The two planes are disjoint counters in
	// boomcodec (node keys carry only Savings(); interface keys carry only the HTTP plane), so
	// adding them here counts every payload that passed THROUGH traefik — the bytes BOOM saved on
	// the upstream->traefik and traefik->client legs, incl. html/css/js — with no double-count. The
	// final SavedBytes/SavedPct are computed after the interface fold so the headline is complete.
	for _, n := range resp.Nodes {
		n.SavedBytes = int64(n.JSONBytes) - int64(n.BoomBytes)
		resp.JSONBytes += n.JSONBytes
		resp.BoomBytes += n.BoomBytes
		resp.Payloads += n.Payloads
	}

	// Per-interface (per request Host) savings — aggregated swarm-wide across BOTH tiers from the
	// boom:iface:<tier>:<node> keys, with THIS instance's own key excluded and its fresh local
	// counters overlaid, so there is no double-count and the serving instance is never stale.
	resp.Interfaces = map[string]*boomIface{}
	ifacePrefix := dynamic.BoomIfacePrefix(conn.savingsPrefix)
	ownIfaceKey := ifacePrefix + boomTierSeg() + ":" + conn.node
	if reader != nil {
		ictx, icancel := context.WithTimeout(request.Context(), 3*time.Second)
		defer icancel()
		if ifaces, err := reader.Interfaces(ictx, ifacePrefix, ownIfaceKey); err == nil {
			resp.Interfaces = ifaces
		}
	}
	// Degraded failback for the HTTP plane: same rule as the nodes above — fold each OTHER node's
	// last-snapshot per-interface cumulative in, so interfaces/byType are real not empty. conn.node
	// is covered by the live InterfaceSavings overlay immediately below (no double-count).
	if resp.Degraded {
		if snapLatest == nil {
			snapLatest = latestBoomSnapshot(conn.historyDir, boomTierSeg())
		}
		for node, pt := range snapLatest {
			if node == conn.node {
				continue
			}
			for name, hi := range pt.I {
				bi := resp.Interfaces[name]
				if bi == nil {
					bi = &boomIface{}
					resp.Interfaces[name] = bi
				}
				bi.JSONBytes += hi.J
				bi.BoomBytes += hi.B
				bi.Payloads += hi.P
				for k, c := range hi.T {
					addBoomType(&bi.ByType, k, c.J, c.B, c.P)
				}
				resp.SnapshotSourced = true
			}
		}
	}
	for name, s := range boomcodec.InterfaceSavings() {
		bi := resp.Interfaces[name]
		if bi == nil {
			bi = &boomIface{}
			resp.Interfaces[name] = bi
		}
		bi.JSONBytes += s.JSONBytes
		bi.BoomBytes += s.BoomBytes
		bi.Payloads += s.Payloads
		bi.Intercepted += s.Intercepted
		bi.Encoded += s.Encoded
		for k, ts := range s.ByType {
			addBoomType(&bi.ByType, k, ts.JSONBytes, ts.BoomBytes, ts.Payloads)
		}
	}

	// resp.ByType = the HTTP plane per content-type, summed across interfaces (sums to the interface
	// plane total, NOT the full headline, which also has the typeless wire plane).
	resp.ByType = map[string]*boomTypeStat{}
	var top *boomTopIface
	for name, bi := range resp.Interfaces {
		bi.SavedBytes = int64(bi.JSONBytes) - int64(bi.BoomBytes)
		if bi.JSONBytes > 0 {
			bi.SavedPct = float64(bi.SavedBytes) / float64(bi.JSONBytes) * 100
		}
		finalizeBoomTypes(bi.ByType)
		// Fold the HTTP termination/decode plane into the headline (see the totals comment above).
		resp.JSONBytes += bi.JSONBytes
		resp.BoomBytes += bi.BoomBytes
		resp.Payloads += bi.Payloads
		for k, ts := range bi.ByType {
			addBoomType(&resp.ByType, k, ts.JSONBytes, ts.BoomBytes, ts.Payloads)
		}
		// Track the strongest (highest saved-%) interface that actually saved bytes.
		if bi.Payloads > 0 && bi.SavedBytes > 0 && (top == nil || bi.SavedPct > top.SavedPct) {
			top = &boomTopIface{
				Name: name, SavedBytes: bi.SavedBytes, SavedPct: bi.SavedPct,
				JSONBytes: bi.JSONBytes, BoomBytes: bi.BoomBytes, Payloads: bi.Payloads,
			}
		}
	}
	finalizeBoomTypes(resp.ByType)
	resp.TopInterface = top

	// Finalise the headline now that BOTH planes are summed in.
	resp.SavedBytes = int64(resp.JSONBytes) - int64(resp.BoomBytes)
	if resp.JSONBytes > 0 {
		resp.SavedPct = float64(resp.SavedBytes) / float64(resp.JSONBytes) * 100
	}

	// Rolling windows (10m/1h/1d/1w/1month): difference the persisted cumulative time series,
	// merged swarm-wide from BOTH the valkey hot copy (boom:hist:<tier>:<node>) AND the durable
	// per-node snapshot files on the shared mount. Fully independent of and fail-soft to the
	// cumulative view above — if neither source is readable the windows are present but uncovered
	// (UI shows "—"); the cumulative totals and the request hot path are never affected.
	histSeries := map[string][]boomHistPoint{}
	if reader != nil {
		histPrefix := dynamic.BoomHistTierPrefix(conn.savingsPrefix, boomTierSeg())
		hctx, hcancel := context.WithTimeout(request.Context(), 3*time.Second)
		if vs, err := reader.History(hctx, histPrefix); err == nil {
			for node, pts := range vs {
				histSeries[node] = append(histSeries[node], pts...)
			}
		}
		hcancel()
	}
	for node, pts := range readBoomHistoryDir(conn.historyDir, boomTierSeg()) {
		histSeries[node] = append(histSeries[node], pts...)
	}
	merged := make(map[string][]boomHistPoint, len(histSeries))
	for node, pts := range histSeries {
		merged[node] = mergeBoomHistSeries(pts)
	}
	resp.Windows = computeBoomWindows(time.Now().Unix(), merged, boomWindowSpecs)

	resp.Enabled = conn.found || resp.Payloads > 0

	if err := json.NewEncoder(rw).Encode(resp); err != nil {
		log.Ctx(request.Context()).Error().Err(err).Msg("failed to encode /api/boom response")
	}
}

// addBoomType accumulates a per-content-type measurement into a lazily-initialised map (the raw
// json/boom/payloads; SavedBytes/SavedPct are filled by finalizeBoomTypes once summing is done).
func addBoomType(m *map[string]*boomTypeStat, kind string, jsonBytes, boomBytes, payloads uint64) {
	if *m == nil {
		*m = map[string]*boomTypeStat{}
	}
	ts := (*m)[kind]
	if ts == nil {
		ts = &boomTypeStat{}
		(*m)[kind] = ts
	}
	ts.JSONBytes += jsonBytes
	ts.BoomBytes += boomBytes
	ts.Payloads += payloads
}

// finalizeBoomTypes computes SavedBytes/SavedPct for every content-type bucket in m.
func finalizeBoomTypes(m map[string]*boomTypeStat) {
	for _, ts := range m {
		ts.SavedBytes = int64(ts.JSONBytes) - int64(ts.BoomBytes)
		if ts.JSONBytes > 0 {
			ts.SavedPct = float64(ts.SavedBytes) / float64(ts.JSONBytes) * 100
		}
	}
}

// boomConn derives the valkey + key config from the live BoomHTTP middleware config, falling
// back to the environment when no such middleware is present.
func (h *Handler) boomConn() boomConn {
	c := boomConn{
		savingsPrefix: dynamic.BoomHTTPDefaultSavingsPrefix,
	}

	if h.runtimeConfiguration != nil {
		for _, mi := range h.runtimeConfiguration.Middlewares {
			if mi == nil || mi.Middleware == nil || mi.Middleware.BoomHTTP == nil {
				continue
			}
			b := mi.Middleware.BoomHTTP
			c.found = true
			c.addr = b.ValkeyAddr
			c.sentinels = b.ValkeySentinels
			c.master = b.ValkeyMaster
			c.password = b.ValkeyPassword
			c.db = b.ValkeyDB
			if b.SavingsPrefix != "" {
				c.savingsPrefix = b.SavingsPrefix
			}
			c.node = b.Node
			c.historyDir = b.HistoryDir
			break // first BoomHTTP middleware wins
		}
	}

	// Environment fallback / override for the API's own valkey connection.
	if v := os.Getenv("BOOM_VALKEY_ADDR"); v != "" {
		c.addr = v
	}
	if v := os.Getenv("BOOM_VALKEY_SENTINELS"); v != "" {
		c.sentinels = splitBoomCSV(v)
	}
	if v := os.Getenv("BOOM_VALKEY_MASTER"); v != "" {
		c.master = v
	}
	if v := os.Getenv("BOOM_VALKEY_PASSWORD"); v != "" {
		c.password = v
	}
	if c.node == "" {
		// Match the publisher's node id (boomhttp resolveNode: instanceinfo.NodeName() first) so the
		// local-counter overlay lands on the SAME per-node row the middleware publishes under. Falling
		// straight to os.Hostname() would key the overlay by the container id (not the node hostname)
		// and the overlay would never line up with the published boom:savings:<tier>:<node> row.
		if n := instanceinfo.NodeName(); n != "" {
			c.node = n
		} else if v := os.Getenv("BOOM_NODE"); v != "" {
			c.node = v
		} else if hn, err := os.Hostname(); err == nil && hn != "" {
			c.node = hn
		} else {
			c.node = "unknown"
		}
	}
	// History dir: env override, else the config value, else the shared default — so the dashboard
	// reads the same per-node snapshot files the publisher writes.
	if v := os.Getenv("BOOM_HISTORY_DIR"); v != "" {
		c.historyDir = v
	}
	if c.historyDir == "" {
		c.historyDir = dynamic.BoomHTTPDefaultHistoryDir
	}
	return c
}

func splitBoomCSV(s string) []string {
	var out []string
	start := 0
	for i := 0; i <= len(s); i++ {
		if i == len(s) || s[i] == ',' {
			seg := s[start:i]
			// trim spaces
			for len(seg) > 0 && (seg[0] == ' ' || seg[0] == '\t') {
				seg = seg[1:]
			}
			for len(seg) > 0 && (seg[len(seg)-1] == ' ' || seg[len(seg)-1] == '\t') {
				seg = seg[:len(seg)-1]
			}
			if seg != "" {
				out = append(out, seg)
			}
			start = i + 1
		}
	}
	return out
}

// boomResolveReader returns the test-injected reader if present, else a lazily-built, cached
// valkey reader for conn. A connection with no address and no sentinels yields nil (degraded).
func (h *Handler) boomResolveReader(conn boomConn) boomReader {
	h.boomMu.Lock()
	defer h.boomMu.Unlock()
	if h.boomStore != nil {
		return h.boomStore
	}
	if conn.addr == "" && len(conn.sentinels) == 0 {
		return nil
	}
	h.boomStore = newValkeyBoomReader(conn)
	return h.boomStore
}

// ---- valkey-backed boomReader ----

type valkeyBoomReader struct {
	c redis.UniversalClient
}

func newValkeyBoomReader(conn boomConn) *valkeyBoomReader {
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
	return &valkeyBoomReader{c: redis.NewUniversalClient(opts)}
}

// Savings SCANs <prefix>* and GETs each per-node savings JSON in a pipeline. The node id is the
// key suffix after the prefix.
func (r *valkeyBoomReader) Savings(ctx context.Context, prefix string) (map[string]*boomNode, error) {
	var keys []string
	var cursor uint64
	for len(keys) < boomSavingsScanCap {
		batch, next, err := r.c.Scan(ctx, cursor, prefix+"*", 256).Result()
		if err != nil {
			return nil, err
		}
		keys = append(keys, batch...)
		cursor = next
		if cursor == 0 {
			break
		}
	}
	out := map[string]*boomNode{}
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
		val, err := cmds[i].Result()
		if err != nil {
			continue
		}
		var w boomSavingsWire
		if json.Unmarshal([]byte(val), &w) != nil {
			continue
		}
		node := k[len(prefix):]
		if node == "" {
			continue
		}
		out[node] = &boomNode{
			JSONBytes:  w.JSONBytes,
			BoomBytes:  w.BoomBytes,
			SavedBytes: int64(w.JSONBytes) - int64(w.BoomBytes),
			Payloads:   w.Payloads,
			NodeName:   w.NodeName,
			Container:  w.Container,
			Version:    w.Version,
		}
	}
	return out, nil
}

// Interfaces SCANs <prefix>* (the boom:iface: space) and GETs each per-tier:node interface map in
// a pipeline, then aggregates them by interface name (request Host). excludeKey is skipped so the
// caller can overlay its own fresh local counters without double-counting its published key.
func (r *valkeyBoomReader) Interfaces(ctx context.Context, prefix, excludeKey string) (map[string]*boomIface, error) {
	var keys []string
	var cursor uint64
	for len(keys) < boomSavingsScanCap {
		batch, next, err := r.c.Scan(ctx, cursor, prefix+"*", 256).Result()
		if err != nil {
			return nil, err
		}
		keys = append(keys, batch...)
		cursor = next
		if cursor == 0 {
			break
		}
	}
	out := map[string]*boomIface{}
	if len(keys) == 0 {
		return out, nil
	}

	pipe := r.c.Pipeline()
	cmds := make(map[string]*redis.StringCmd, len(keys))
	for _, k := range keys {
		if k == excludeKey {
			continue
		}
		cmds[k] = pipe.Get(ctx, k)
	}
	_, _ = pipe.Exec(ctx)

	for _, cmd := range cmds {
		val, err := cmd.Result()
		if err != nil {
			continue
		}
		var w boomIfacePublishWire
		if json.Unmarshal([]byte(val), &w) != nil {
			continue
		}
		for name, iw := range w.Interfaces {
			if name == "" {
				continue
			}
			bi := out[name]
			if bi == nil {
				bi = &boomIface{}
				out[name] = bi
			}
			bi.JSONBytes += iw.JSONBytes
			bi.BoomBytes += iw.BoomBytes
			bi.Payloads += iw.Payloads
			bi.Intercepted += iw.Intercepted
			bi.Encoded += iw.Encoded
			for k, tw := range iw.ByType {
				addBoomType(&bi.ByType, k, tw.JSONBytes, tw.BoomBytes, tw.Payloads)
			}
		}
	}
	return out, nil
}

// History SCANs <prefix>* (the boom:hist: space) and GETs each node's persisted series in a
// pipeline. The node id is the key suffix after the prefix; the value is a boomHistFile whose three
// tiers are flattened into the node's series (the caller merges with the durable files).
func (r *valkeyBoomReader) History(ctx context.Context, prefix string) (map[string][]boomHistPoint, error) {
	var keys []string
	var cursor uint64
	for len(keys) < boomSavingsScanCap {
		batch, next, err := r.c.Scan(ctx, cursor, prefix+"*", 256).Result()
		if err != nil {
			return nil, err
		}
		keys = append(keys, batch...)
		cursor = next
		if cursor == 0 {
			break
		}
	}
	out := map[string][]boomHistPoint{}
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
		val, err := cmds[i].Result()
		if err != nil {
			continue
		}
		var hf boomHistFile
		if json.Unmarshal([]byte(val), &hf) != nil {
			continue
		}
		node := hf.Node
		if node == "" {
			node = k[len(prefix):]
		}
		if node == "" {
			continue
		}
		addHistFileToSeries(out, node, hf)
	}
	return out, nil
}

func (r *valkeyBoomReader) Close() error { return r.c.Close() }

// boomTierSeg returns the tier segment used in this instance's own boom:iface key — the tier
// ("ext"/"int") or, when unknown, the container id — matching the middleware's key construction.
func boomTierSeg() string {
	if t := instanceinfo.Tier(); t != "" {
		return t
	}
	return instanceinfo.Container()
}

// ensure the valkey reader satisfies the interface.
var _ boomReader = (*valkeyBoomReader)(nil)

// boomMiddlewareNames returns the fully-qualified names of every BoomHTTP middleware configured on
// this instance, for the usage map.
func (h *Handler) boomMiddlewareNames() []string {
	var names []string
	if h.runtimeConfiguration == nil {
		return names
	}
	for name, mi := range h.runtimeConfiguration.Middlewares {
		if mi != nil && mi.Middleware != nil && mi.Middleware.BoomHTTP != nil {
			names = append(names, name)
		}
	}
	return names
}
