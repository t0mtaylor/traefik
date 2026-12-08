package api

// Rolling-window savings for /api/boom. A window value = cumulative now - cumulative at
// (now - window), broken down exactly like the cumulative view (headline = node wire + interface
// http; per content-type; per interface; per node). The time series it differences is sampled on
// the boomhttp background plane and persisted BOTH to valkey (hot, boom:hist:<tier>:<node>) and to
// per-node JSON snapshots on the shared filesystem (durable long history). This file reads/merges
// those sources and differences them; it does no accounting and never touches the request path.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/traefik/traefik/v3/pkg/config/dynamic"
)

// ---- persisted series shape (matches pkg/middlewares/boomhttp/boomhistory.go JSON tags) ----

type boomHistCounts struct {
	J uint64 `json:"j"`
	B uint64 `json:"b"`
	P uint64 `json:"p"`
}

type boomHistIface struct {
	J uint64                    `json:"j"`
	B uint64                    `json:"b"`
	P uint64                    `json:"p"`
	T map[string]boomHistCounts `json:"t,omitempty"`
}

type boomHistPoint struct {
	T int64                    `json:"t"`
	W boomHistCounts           `json:"w"`
	I map[string]boomHistIface `json:"i,omitempty"`
}

type boomHistFile struct {
	Node    string          `json:"node"`
	Tier    string          `json:"tier"`
	Updated int64           `json:"updated"`
	Min     []boomHistPoint `json:"min"`
	Hour    []boomHistPoint `json:"hour"`
	Day     []boomHistPoint `json:"day"`
}

// boomWindow is one rolling window's savings, shaped like the cumulative BOOMResponse so the UI
// renders it the same way. Covered=false => no data spans this window yet (UI shows "—").
// Partial=true => at least one node has less than a full window of history (value under-reports).
type boomWindow struct {
	Label         string                   `json:"label"`
	WindowSeconds int64                    `json:"windowSeconds"`
	JSONBytes     uint64                   `json:"jsonBytes"`
	BoomBytes     uint64                   `json:"boomBytes"`
	SavedBytes    int64                    `json:"savedBytes"`
	SavedPct      float64                  `json:"savedPct"`
	Payloads      uint64                   `json:"payloads"`
	ByType        map[string]*boomTypeStat `json:"byType,omitempty"`
	Interfaces    map[string]*boomIface    `json:"interfaces,omitempty"`
	Nodes         map[string]*boomNode     `json:"nodes,omitempty"`
	Covered       bool                     `json:"covered"`
	Partial       bool                     `json:"partial,omitempty"`
}

type boomWindowSpec struct {
	label   string
	seconds int64
}

// boomWindowSpecs are the windows the owner asked for: 10m is the shortest, through 1 month.
var boomWindowSpecs = []boomWindowSpec{
	{"10m", 600},
	{"1h", 3600},
	{"1d", 86400},
	{"1w", 604800},
	{"1month", 2592000},
}

// subU is a saturating a-b for the monotone series (never negative; a>=b in normal operation).
func subU(a, b uint64) uint64 {
	if a <= b {
		return 0
	}
	return a - b
}

// computeBoomWindows differences each node's series for every window and aggregates swarm-wide.
// series must be per node, sorted ascending by T and deduped by bucket (see mergeBoomHistSeries).
// Pure: no I/O, so it is unit-tested directly.
func computeBoomWindows(now int64, series map[string][]boomHistPoint, specs []boomWindowSpec) []*boomWindow {
	out := make([]*boomWindow, 0, len(specs))
	for _, spec := range specs {
		w := &boomWindow{
			Label:         spec.label,
			WindowSeconds: spec.seconds,
			ByType:        map[string]*boomTypeStat{},
			Interfaces:    map[string]*boomIface{},
			Nodes:         map[string]*boomNode{},
		}
		cutoff := now - spec.seconds
		anyData, anyPartial := false, false

		for node, pts := range series {
			// Need a baseline DISTINCT from the latest sample, or there is no window to compute (a
			// single fresh sample must NOT render as a real "0 B" — see the covered flag below).
			if len(pts) < 2 {
				continue
			}
			latest := pts[len(pts)-1]
			// Newest point at/older than the cutoff = the "then" cumulative. If none, the node has
			// less than a full window of history: fall back to its oldest point (partial).
			var past boomHistPoint
			covered := false
			for i := len(pts) - 1; i >= 0; i-- {
				if pts[i].T <= cutoff {
					past = pts[i]
					covered = true
					break
				}
			}
			if !covered {
				past = pts[0]
			}
			// If the chosen baseline is not strictly older than the latest sample, there is no usable
			// span for this node (e.g. the only sample at/before the cutoff IS the latest) — skip it,
			// so the window stays uncovered ("—") instead of reporting a meaningless 0.
			if past.T >= latest.T {
				continue
			}
			anyData = true
			if !covered {
				anyPartial = true
			}

			// Node wire delta.
			dwj, dwb, dwp := subU(latest.W.J, past.W.J), subU(latest.W.B, past.W.B), subU(latest.W.P, past.W.P)
			if dwj > 0 || dwp > 0 {
				n := w.Nodes[node]
				if n == nil {
					n = &boomNode{NodeName: node}
					w.Nodes[node] = n
				}
				n.JSONBytes += dwj
				n.BoomBytes += dwb
				n.Payloads += dwp
			}

			// Per-interface (and per-content-type) deltas.
			for host, li := range latest.I {
				pi := past.I[host] // zero value when the interface did not exist at `past`
				dj, db, dp := subU(li.J, pi.J), subU(li.B, pi.B), subU(li.P, pi.P)
				if dj == 0 && dp == 0 {
					continue
				}
				bi := w.Interfaces[host]
				if bi == nil {
					bi = &boomIface{}
					w.Interfaces[host] = bi
				}
				bi.JSONBytes += dj
				bi.BoomBytes += db
				bi.Payloads += dp
				for kind, lt := range li.T {
					pt := pi.T[kind]
					tj, tb, tp := subU(lt.J, pt.J), subU(lt.B, pt.B), subU(lt.P, pt.P)
					if tj == 0 && tp == 0 {
						continue
					}
					addBoomType(&bi.ByType, kind, tj, tb, tp)
					addBoomType(&w.ByType, kind, tj, tb, tp)
				}
			}
		}

		// Finalise node rows.
		for _, n := range w.Nodes {
			n.SavedBytes = int64(n.JSONBytes) - int64(n.BoomBytes)
			w.JSONBytes += n.JSONBytes
			w.BoomBytes += n.BoomBytes
			w.Payloads += n.Payloads
		}
		// Finalise interface rows (http plane) and fold into the headline — same identity as the
		// cumulative view: window headline == node wire + interface http.
		for _, bi := range w.Interfaces {
			bi.SavedBytes = int64(bi.JSONBytes) - int64(bi.BoomBytes)
			if bi.JSONBytes > 0 {
				bi.SavedPct = float64(bi.SavedBytes) / float64(bi.JSONBytes) * 100
			}
			finalizeBoomTypes(bi.ByType)
			w.JSONBytes += bi.JSONBytes
			w.BoomBytes += bi.BoomBytes
			w.Payloads += bi.Payloads
		}
		finalizeBoomTypes(w.ByType)
		w.SavedBytes = int64(w.JSONBytes) - int64(w.BoomBytes)
		if w.JSONBytes > 0 {
			w.SavedPct = float64(w.SavedBytes) / float64(w.JSONBytes) * 100
		}
		w.Covered = anyData
		w.Partial = anyPartial
		out = append(out, w)
	}
	return out
}

// mergeBoomHistSeries flattens a node's tiers (and any second source, e.g. valkey + file) into one
// series sorted ascending by T, deduped by bucket T keeping the richest (largest original-bytes)
// snapshot — valkey and file carry near-identical buckets, so this just avoids double entries.
func mergeBoomHistSeries(parts ...[]boomHistPoint) []boomHistPoint {
	var all []boomHistPoint
	for _, p := range parts {
		all = append(all, p...)
	}
	if len(all) == 0 {
		return nil
	}
	sort.SliceStable(all, func(i, j int) bool { return all[i].T < all[j].T })
	total := func(p boomHistPoint) uint64 {
		s := p.W.J
		for _, hi := range p.I {
			s += hi.J
		}
		return s
	}
	out := all[:0]
	for _, p := range all {
		if n := len(out); n > 0 && out[n-1].T == p.T {
			if total(p) >= total(out[n-1]) {
				out[n-1] = p
			}
			continue
		}
		out = append(out, p)
	}
	return normalizeBoomSeriesResets(out)
}

// normalizeBoomSeriesResets makes a single node's (already sorted-ascending, deduped) series monotone
// non-decreasing across process counter RESETS, so window differencing is correct across a redeploy.
//
// A traefik redeploy/restart zeroes the live boomcodec counters. The carry baseline in the recorder
// is meant to keep the persisted series monotone, but it can fail (e.g. a carry seeded from a bucket
// that under-counted during a degraded window): an OLDER bucket then holds a HIGHER cumulative than a
// newer post-restart bucket. Because window deltas saturate at 0 (subU), any window whose baseline
// lands on such a stale high-water bucket reads a misleading 0 — and keeps reading 0 until the counter
// climbs back above that peak (up to the day-tier cap, ~2 months). This heals the history on read.
//
// The fix is standard counter-reset handling: walk the series ascending; for each monotone field
// (wire J/B/P, each interface's J/B/P, each interface's per-content-type J/B/P) keep the previous raw
// value and a cumulative offset. When the raw value drops below the previous one, that is a reset, so
// fold the pre-reset total into the offset; the emitted value is virtual = raw + offset. The series
// then represents one continuous monotone counter, so computeBoomWindows' current-minus-past yields
// the true traffic over the window, resets included. subU is kept as a safety net (e.g. for the rare
// case where the chosen baseline is a point at which an interface had not yet reappeared post-reset).
func normalizeBoomSeriesResets(pts []boomHistPoint) []boomHistPoint {
	if len(pts) < 2 {
		return pts
	}
	type track struct{ prev, offset uint64 }
	st := map[string]*track{}
	norm := func(key string, raw uint64) uint64 {
		t := st[key]
		if t == nil {
			t = &track{}
			st[key] = t
		}
		if raw < t.prev { // counter went backwards => reset; carry the pre-reset total forward
			t.offset += t.prev
		}
		t.prev = raw
		return raw + t.offset
	}
	for i := range pts {
		p := &pts[i]
		p.W.J = norm("w|j", p.W.J)
		p.W.B = norm("w|b", p.W.B)
		p.W.P = norm("w|p", p.W.P)
		for host, hi := range p.I {
			hi.J = norm("i|"+host+"|j", hi.J)
			hi.B = norm("i|"+host+"|b", hi.B)
			hi.P = norm("i|"+host+"|p", hi.P)
			for kind, tc := range hi.T {
				tc.J = norm("t|"+host+"|"+kind+"|j", tc.J)
				tc.B = norm("t|"+host+"|"+kind+"|b", tc.B)
				tc.P = norm("t|"+host+"|"+kind+"|p", tc.P)
				hi.T[kind] = tc
			}
			p.I[host] = hi
		}
	}
	return pts
}

// addHistFileToSeries appends a parsed snapshot's three tiers to the per-node series accumulator.
func addHistFileToSeries(series map[string][]boomHistPoint, node string, hf boomHistFile) {
	series[node] = append(series[node], hf.Min...)
	series[node] = append(series[node], hf.Hour...)
	series[node] = append(series[node], hf.Day...)
}

// readBoomHistoryDir reads every node's durable snapshot (boom-savings-history.<node>.json) from
// the shared dir, keeping only this tier's files (so the int dashboard ignores ext's files, like
// the tier-scoped valkey keys). Fail-soft: an unreadable dir/file is skipped. Returns per-node
// (un-merged) series — the caller merges with the valkey series.
func readBoomHistoryDir(dir, tierSeg string) map[string][]boomHistPoint {
	series := map[string][]boomHistPoint{}
	if dir == "" {
		return series
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return series
	}
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasPrefix(name, dynamic.BoomHistoryFilePrefix) || !strings.HasSuffix(name, ".json") {
			continue
		}
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			continue
		}
		var hf boomHistFile
		if json.Unmarshal(b, &hf) != nil || hf.Node == "" {
			continue
		}
		if tierSeg != "" && hf.Tier != "" && hf.Tier != tierSeg {
			continue // another tier's file (ext vs int)
		}
		addHistFileToSeries(series, hf.Node, hf)
	}
	return series
}

// latestBoomSnapshot returns, per node, the most recent (highest-T) cumulative point from the
// durable per-node snapshot files on the shared mount for this tier. Used by the /api/boom
// degraded failback: when valkey is unreachable the cumulative view is rebuilt from these
// last-known points (other nodes) plus the serving instance's live counters, so the dashboard
// never shows a hard 0 B.
func latestBoomSnapshot(dir, tierSeg string) map[string]boomHistPoint {
	out := map[string]boomHistPoint{}
	for node, pts := range readBoomHistoryDir(dir, tierSeg) {
		var best boomHistPoint
		found := false
		for _, p := range pts {
			if !found || p.T > best.T {
				best = p
				found = true
			}
		}
		if found {
			out[node] = best
		}
	}
	return out
}
