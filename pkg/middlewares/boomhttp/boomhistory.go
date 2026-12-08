package boomhttp

// Rolling-window savings history (persisted time series).
//
// The /api/boom dashboard shows not only cumulative-since-restart savings but ROLLING WINDOWS
// (10m / 1h / 1d / 1w / 1month), where a window value = cumulative now - cumulative at (now -
// window). To power that, each node periodically SAMPLES its own cumulative counters (wire plane +
// per-interface map incl. per-content-type) into a bounded, tiered time series and persists it two
// ways, exactly like the per-node savings keys:
//
//  1. valkey  boom:hist:<tier>:<node>  — the HOT recent copy, short TTL.
//  2. a durable JSON snapshot on the SHARED filesystem, boom-savings-history.<node>.json — so the
//     long (day/week/month) history survives a valkey flush/restart and is shared across all three
//     traefik instances.
//
// MULTI-WRITER SAFETY: every instance writes ONLY its own per-node file, atomically (temp + rename
// on the same mount). The dashboard MERGES all nodes' files + valkey keys on read (the same
// swarm-wide aggregation used for the cumulative view). There is never a read-modify-write race on
// a single shared file.
//
// CONTINUITY ACROSS RESTART: process counters reset to zero on restart, so a naive current-minus-
// past over a restart boundary would go negative and the long windows would collapse. On startup
// the recorder LOADS its own last snapshot and seeds a CARRY baseline from the per-field HIGH-WATER
// across the loaded buckets (see highWaterPoint — not the newest-by-time point, which can under-count
// and make the series dip); every sample records carry + live counters, and any in-process live
// regression is folded into carry (see foldLiveResets). The persisted series is therefore monotone
// non-decreasing across restarts, so current-minus-past is always a valid (>=0) window delta. As a
// read-side safety net the dashboard also heals a dipped series via normalizeBoomSeriesResets.
//
// EVERYTHING here runs on a background ticker — never the request hot path. All valkey and file
// I/O is bounded (tiny timeouts, capped buckets) and fail-soft: if valkey is down or the file is
// unwritable the hot path and the cumulative view are unaffected; the windows just stop advancing.

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/rs/zerolog/log"
	"github.com/traefik/traefik/v3/pkg/boomcodec"
	"github.com/traefik/traefik/v3/pkg/config/dynamic"
	"github.com/traefik/traefik/v3/pkg/instanceinfo"
)

const (
	// historySampleInterval is how often the cumulative counters are snapshotted into the series.
	historySampleInterval = 30 * time.Second
	// historyValkeyTTL covers well over the longest valkey-served window plus restart headroom; the
	// long windows fall back to the durable file, so this TTL only bounds the hot copy.
	historyValkeyTTL = 2 * time.Hour
	// Tier caps (bounded storage). A bucket holds the cumulative snapshot as of the end of that
	// minute / hour / day; the newest bucket <= (now - window) powers each window:
	//   minute buckets -> 10m, 1h ;  hour buckets -> 1d ;  day buckets -> 1w, 1month.
	historyMinBuckets  = 70 // ~70 min
	historyHourBuckets = 50 // ~2 days
	historyDayBuckets  = 65 // ~2 months
)

// histCounts is one plane's cumulative {original, boom, payloads}. Short JSON keys keep the
// persisted series small.
type histCounts struct {
	J uint64 `json:"j"`
	B uint64 `json:"b"`
	P uint64 `json:"p"`
}

// histIface is one interface's cumulative counts plus its per-content-type split.
type histIface struct {
	J uint64                `json:"j"`
	B uint64                `json:"b"`
	P uint64                `json:"p"`
	T map[string]histCounts `json:"t,omitempty"`
}

// histPoint is one time-bucketed cumulative snapshot: the wire plane and the per-interface map.
type histPoint struct {
	T int64                `json:"t"` // bucket time (unix seconds)
	W histCounts           `json:"w"`
	I map[string]histIface `json:"i,omitempty"`
}

// histFile is the persisted per-node series (also the valkey value), three downsampled tiers.
type histFile struct {
	Node    string      `json:"node"`
	Tier    string      `json:"tier"`
	Updated int64       `json:"updated"`
	Min     []histPoint `json:"min"`
	Hour    []histPoint `json:"hour"`
	Day     []histPoint `json:"day"`
}

// historyRecorder owns the in-memory tiers and the carry baseline, and writes to valkey + file.
type historyRecorder struct {
	node   string
	tier   string
	dir    string
	file   string
	valkey string
	st     store
	carry  histPoint // cumulative baseline carried over from the last persisted snapshot
	min    []histPoint
	hour   []histPoint
	day    []histPoint
	// lastWire / lastIface hold the previous sample's RAW live counters (not carry+live), used to
	// detect an in-process counter reset: the live boomcodec counters only ever grow in normal
	// operation, so a drop means they were zeroed mid-process; the drop is folded into carry so the
	// recorded cumulative never regresses. (A process RESTART is handled by the high-water carry
	// seeded in load().)
	lastWire  histCounts
	lastIface map[string]histIface
}

// histOnce ensures exactly ONE recorder per process even when several boomHttp middleware
// instances are built (one per router that uses the middleware), so the shared per-node file and
// valkey key are written by a single goroutine, not fought over.
var histOnce sync.Once

// startHistory starts the (single) background recorder. It is deliberately decoupled from any
// middleware instance's lifecycle:
//   - It builds its OWN valkey store from the connection params (not the instance's store, which
//     the instance's savingsLoop closes on config reload).
//   - It runs on context.Background(), NOT the New() ctx. Traefik calls New() several times (config
//     validation + the live router chain), sometimes with a short-lived ctx; binding the single
//     recorder to whichever New() won the sync.Once could tie it to a ctx that is cancelled right
//     after the first sample (the symptom: the series freezes at one stale point and every window
//     reads 0). Background keeps the one recorder alive for the whole process.
//
// historyDir may be empty to disable the durable file (valkey-only). Safe to call from every New().
func startHistory(valkeyAddr string, sentinels []string, master, password string, db int, savingsPrefix, node, tier, historyDir string) {
	histOnce.Do(func() {
		var st store
		if valkeyAddr != "" || len(sentinels) > 0 {
			st = newValkeyStore(valkeyAddr, sentinels, master, password, db)
		}
		r := &historyRecorder{
			node:   node,
			tier:   tier,
			dir:    historyDir,
			valkey: dynamic.BoomHistTierPrefix(savingsPrefix, tier) + node,
			st:     st,
		}
		if historyDir != "" {
			r.file = filepath.Join(historyDir, dynamic.BoomHistoryFilePrefix+node+".json")
		}
		r.load()
		go r.loop(context.Background())
	})
}

// load seeds the carry baseline and tiers from this node's own durable snapshot (if present), so
// the series continues monotonically across a restart.
func (r *historyRecorder) load() {
	if r.file == "" {
		return
	}
	b, err := os.ReadFile(r.file)
	if err != nil {
		return // first run / unreadable -> empty series, carry stays zero (fail-soft)
	}
	var hf histFile
	if json.Unmarshal(b, &hf) != nil {
		return
	}
	r.min, r.hour, r.day = hf.Min, hf.Hour, hf.Day
	// Seed carry from the per-field HIGH-WATER across all loaded points, NOT the newest-by-time
	// point. A restart zeroes the live counters; if the newest persisted bucket held a LOWER
	// cumulative than an older bucket (e.g. it was written during a degraded/valkey-down window, or
	// the tiers disagree), a newest-by-time carry would make post-restart samples dip below the older
	// high -> a non-monotone series -> windows saturate to 0 until the counter climbs back (up to the
	// ~2-month day-tier cap). High-water carry keeps the series monotone across the restart boundary.
	r.carry = highWaterPoint(r.min, r.hour, r.day)
}

// highWaterPoint returns the per-field maximum cumulative across every bucket in the given tiers —
// the high-water baseline used as carry on startup. Because window values are DELTAS, this uniform
// offset does not affect any window result (and it is not surfaced as a cumulative total — the Live
// totals come from the live boomcodec counters, not this series); it only guarantees the post-restart
// series never dips below a prior process's peak, so differencing stays monotone across restarts.
func highWaterPoint(tiers ...[]histPoint) histPoint {
	maxU := func(a, b uint64) uint64 {
		if b > a {
			return b
		}
		return a
	}
	hw := histPoint{I: map[string]histIface{}}
	for _, t := range tiers {
		for _, p := range t {
			hw.W.J = maxU(hw.W.J, p.W.J)
			hw.W.B = maxU(hw.W.B, p.W.B)
			hw.W.P = maxU(hw.W.P, p.W.P)
			for host, hi := range p.I {
				base := hw.I[host]
				base.J = maxU(base.J, hi.J)
				base.B = maxU(base.B, hi.B)
				base.P = maxU(base.P, hi.P)
				if len(hi.T) > 0 {
					if base.T == nil {
						base.T = map[string]histCounts{}
					}
					for kind, tc := range hi.T {
						bc := base.T[kind]
						bc.J = maxU(bc.J, tc.J)
						bc.B = maxU(bc.B, tc.B)
						bc.P = maxU(bc.P, tc.P)
						base.T[kind] = bc
					}
				}
				hw.I[host] = base
			}
		}
	}
	return hw
}

func (r *historyRecorder) loop(ctx context.Context) {
	ticker := time.NewTicker(historySampleInterval)
	defer ticker.Stop()
	r.sample(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			r.sample(ctx)
		}
	}
}

// sample snapshots carry + the current live counters into the tiers and persists them.
func (r *historyRecorder) sample(ctx context.Context) {
	wj, wb, wp := boomcodec.Savings()
	live := boomcodec.InterfaceSavings()
	// Fold any in-process counter regression into carry FIRST, so carry+live below is monotone.
	r.foldLiveResets(wj, wb, wp, live)

	cur := histPoint{
		T: time.Now().Unix(),
		W: histCounts{J: r.carry.W.J + wj, B: r.carry.W.B + wb, P: r.carry.W.P + wp},
		I: map[string]histIface{},
	}
	for host, s := range live {
		base := r.carry.I[host]
		hi := histIface{J: base.J + s.JSONBytes, B: base.B + s.BoomBytes, P: base.P + s.Payloads}
		if len(s.ByType) > 0 || len(base.T) > 0 {
			hi.T = map[string]histCounts{}
			for k, bc := range base.T {
				hi.T[k] = bc
			}
			for k, ts := range s.ByType {
				bc := hi.T[k]
				hi.T[k] = histCounts{J: bc.J + ts.JSONBytes, B: bc.B + ts.BoomBytes, P: bc.P + ts.Payloads}
			}
		}
		cur.I[host] = hi
	}

	r.min = upsertBucket(r.min, cur, 60, historyMinBuckets)
	r.hour = upsertBucket(r.hour, cur, 3600, historyHourBuckets)
	r.day = upsertBucket(r.day, cur, 86400, historyDayBuckets)

	id := instanceinfo.Get()
	hf := histFile{Node: r.node, Tier: id.Tier, Updated: cur.T, Min: r.min, Hour: r.hour, Day: r.day}
	if hf.Tier == "" {
		hf.Tier = r.tier
	}
	b, err := json.Marshal(hf)
	if err != nil {
		return
	}
	r.writeValkey(ctx, string(b))
	r.writeFile(b)
}

// foldLiveResets detects an IN-PROCESS reset of the live boomcodec counters (they only grow in
// normal operation, so a value that jumped DOWN since the last sample means they were zeroed) and
// adds the pre-reset live total into carry, so the recorded carry+live never regresses. It then
// records the current live totals as the new per-field baseline. A process RESTART is handled
// separately by the high-water carry seed in load(); this covers the rarer mid-process case.
func (r *historyRecorder) foldLiveResets(wj, wb, wp uint64, live map[string]boomcodec.IfaceStat) {
	if wj < r.lastWire.J {
		r.carry.W.J += r.lastWire.J
	}
	if wb < r.lastWire.B {
		r.carry.W.B += r.lastWire.B
	}
	if wp < r.lastWire.P {
		r.carry.W.P += r.lastWire.P
	}
	r.lastWire = histCounts{J: wj, B: wb, P: wp}

	if r.carry.I == nil {
		r.carry.I = map[string]histIface{}
	}
	if r.lastIface == nil {
		r.lastIface = map[string]histIface{}
	}
	for host, s := range live {
		last := r.lastIface[host]
		cb := r.carry.I[host]
		if s.JSONBytes < last.J {
			cb.J += last.J
		}
		if s.BoomBytes < last.B {
			cb.B += last.B
		}
		if s.Payloads < last.P {
			cb.P += last.P
		}
		newLast := histIface{J: s.JSONBytes, B: s.BoomBytes, P: s.Payloads}
		if len(s.ByType) > 0 || len(last.T) > 0 {
			if cb.T == nil {
				cb.T = map[string]histCounts{}
			}
			newLast.T = map[string]histCounts{}
			for k, ts := range s.ByType {
				lc := last.T[k]
				bc := cb.T[k]
				if ts.JSONBytes < lc.J {
					bc.J += lc.J
				}
				if ts.BoomBytes < lc.B {
					bc.B += lc.B
				}
				if ts.Payloads < lc.P {
					bc.P += lc.P
				}
				cb.T[k] = bc
				newLast.T[k] = histCounts{J: ts.JSONBytes, B: ts.BoomBytes, P: ts.Payloads}
			}
		}
		r.carry.I[host] = cb
		r.lastIface[host] = newLast
	}
}

// upsertBucket places cur into the tier at the bucket of width `width` seconds: if the newest entry
// is in the SAME bucket (same width-window) it is replaced (latest cumulative wins), else cur is
// appended. The point keeps its REAL sample time as T (NOT snapped to the bucket start) so that
// each stored point means "cumulative as of ~this real time": the current hour/day bucket then
// carries T≈now, so it can never be mis-selected as the "then" sample for a short window (which
// would zero the delta). Past buckets end up timestamped ≈ the last sample of their period, which
// is the right reference for differencing. The tier is trimmed to the newest `cap` buckets.
func upsertBucket(tier []histPoint, cur histPoint, width int64, capN int) []histPoint {
	if n := len(tier); n > 0 && tier[n-1].T/width == cur.T/width {
		tier[n-1] = cur
	} else {
		tier = append(tier, cur)
	}
	if len(tier) > capN {
		tier = tier[len(tier)-capN:]
	}
	return tier
}

func (r *historyRecorder) writeValkey(ctx context.Context, val string) {
	if r.st == nil {
		return
	}
	cctx, cancel := context.WithTimeout(ctx, valkeyWriteTimeout)
	defer cancel()
	if err := r.st.SetSavings(cctx, r.valkey, val, historyValkeyTTL); err != nil {
		log.Ctx(ctx).Debug().Err(err).Str("key", r.valkey).Msg("boomhttp: history valkey publish failed (fail-soft)")
	}
}

// writeFile writes the snapshot atomically: a temp file in the same directory, then rename. Only
// this node ever writes this path, so there is no cross-writer race; the rename makes a reader
// always see a whole file.
func (r *historyRecorder) writeFile(b []byte) {
	if r.file == "" {
		return
	}
	tmp, err := os.CreateTemp(r.dir, dynamic.BoomHistoryFilePrefix+r.node+".*.tmp")
	if err != nil {
		log.Debug().Err(err).Str("dir", r.dir).Msg("boomhttp: history temp create failed (fail-soft)")
		return
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(b); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return
	}
	if err := os.Rename(tmpName, r.file); err != nil {
		_ = os.Remove(tmpName)
		log.Debug().Err(err).Str("file", r.file).Msg("boomhttp: history rename failed (fail-soft)")
	}
}
