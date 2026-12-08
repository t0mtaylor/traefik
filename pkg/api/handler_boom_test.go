package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/traefik/traefik/v3/pkg/config/dynamic"
	"github.com/traefik/traefik/v3/pkg/config/runtime"
)

type fakeBoomReader struct {
	nodes   map[string]*boomNode
	ifaces  map[string]*boomIface
	history map[string][]boomHistPoint
	err     error
}

func (f *fakeBoomReader) History(_ context.Context, _ string) (map[string][]boomHistPoint, error) {
	if f.err != nil {
		return nil, f.err
	}
	return f.history, nil
}

func (f *fakeBoomReader) Savings(_ context.Context, _ string) (map[string]*boomNode, error) {
	if f.err != nil {
		return nil, f.err
	}
	return f.nodes, nil
}
func (f *fakeBoomReader) Interfaces(_ context.Context, _, _ string) (map[string]*boomIface, error) {
	if f.err != nil {
		return nil, f.err
	}
	out := map[string]*boomIface{}
	for k, v := range f.ifaces {
		cp := *v
		if v.ByType != nil {
			cp.ByType = map[string]*boomTypeStat{}
			for tk, tv := range v.ByType {
				tcp := *tv
				cp.ByType[tk] = &tcp
			}
		}
		out[k] = &cp
	}
	return out, nil
}
func (f *fakeBoomReader) Close() error { return nil }

func boomHandlerWith(mw map[string]*runtime.MiddlewareInfo, reader boomReader) *Handler {
	return &Handler{
		runtimeConfiguration: &runtime.Configuration{Middlewares: mw},
		boomStore:            reader,
	}
}

func doBoom(t *testing.T, h *Handler) BOOMResponse {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/boom", nil)
	rec := httptest.NewRecorder()
	h.getBOOM(rec, req)
	res := rec.Result()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200 (must always be fail-soft)", res.StatusCode)
	}
	var out BOOMResponse
	if err := json.NewDecoder(res.Body).Decode(&out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	return out
}

func boomMiddleware() map[string]*runtime.MiddlewareInfo {
	return map[string]*runtime.MiddlewareInfo{
		"boom@docker": {Middleware: &dynamic.Middleware{BoomHTTP: &dynamic.BoomHTTP{ValkeyAddr: "127.0.0.1:6379", SavingsPrefix: "boom:savings:"}}},
	}
}

func TestBoomAggregatesNodesAndEnabled(t *testing.T) {
	reader := &fakeBoomReader{nodes: map[string]*boomNode{
		"mx01": {JSONBytes: 1000, BoomBytes: 400, Payloads: 10},
		"mx02": {JSONBytes: 2000, BoomBytes: 1000, Payloads: 20},
	}}
	h := boomHandlerWith(boomMiddleware(), reader)
	out := doBoom(t, h)

	if !out.Enabled {
		t.Fatal("enabled should be true when a BoomHTTP middleware is configured")
	}
	if out.Degraded {
		t.Fatalf("unexpected degraded: %s", out.Reason)
	}
	// Totals aggregate across nodes (the local-node overlay may also add this host's zero/live
	// counters, so assert the two fake nodes are present and counted, not an exact total).
	if out.Nodes["mx01"] == nil || out.Nodes["mx02"] == nil {
		t.Fatalf("missing nodes: %#v", out.Nodes)
	}
	if out.Nodes["mx01"].SavedBytes != 600 {
		t.Fatalf("mx01 savedBytes = %d, want 600", out.Nodes["mx01"].SavedBytes)
	}
	if out.JSONBytes < 3000 || out.BoomBytes < 1400 {
		t.Fatalf("totals not aggregated: json=%d boom=%d", out.JSONBytes, out.BoomBytes)
	}
	if out.SavedPct <= 0 {
		t.Fatalf("savedPct not computed: %f", out.SavedPct)
	}
}

func TestBoomAggregatesInterfaces(t *testing.T) {
	reader := &fakeBoomReader{
		nodes: map[string]*boomNode{"mx01": {JSONBytes: 1000, BoomBytes: 400, Payloads: 10}},
		ifaces: map[string]*boomIface{
			"ggs-int.thetomtaylor.co.uk": {JSONBytes: 326593, BoomBytes: 43719, Payloads: 3, Intercepted: 3, ByType: map[string]*boomTypeStat{
				"html": {JSONBytes: 300000, BoomBytes: 40000, Payloads: 2},
				"css":  {JSONBytes: 26593, BoomBytes: 3719, Payloads: 1},
			}},
			"ppr.br-int.betastream.net": {JSONBytes: 358389, BoomBytes: 85744, Payloads: 2, Intercepted: 2, ByType: map[string]*boomTypeStat{
				"html": {JSONBytes: 358389, BoomBytes: 85744, Payloads: 2},
			}},
		},
	}
	h := boomHandlerWith(boomMiddleware(), reader)
	out := doBoom(t, h)

	if out.Interfaces["ggs-int.thetomtaylor.co.uk"] == nil || out.Interfaces["ppr.br-int.betastream.net"] == nil {
		t.Fatalf("missing interfaces: %#v", out.Interfaces)
	}
	ggs := out.Interfaces["ggs-int.thetomtaylor.co.uk"]
	if ggs.SavedBytes != int64(326593-43719) {
		t.Fatalf("ggs savedBytes = %d, want %d", ggs.SavedBytes, 326593-43719)
	}
	if ggs.SavedPct < 80 || ggs.SavedPct > 95 {
		t.Fatalf("ggs savedPct = %f, want ~87", ggs.SavedPct)
	}
	if ggs.Intercepted != 3 {
		t.Fatalf("ggs intercepted = %d, want 3", ggs.Intercepted)
	}

	// Regression (the fix): the headline Live totals MUST equal the WIRE/node plane PLUS the HTTP
	// termination/decode (per-interface) plane — not just the per-node counters, which under-count
	// so badly that the per-interface section alone can exceed the headline. Verify against the
	// response's OWN per-plane breakdown so the assertion is immune to shared-global-counter
	// contamination from sibling api tests (which can add a local-node overlay).
	var nodeSaved, ifaceSaved int64
	var sumJSON, sumBoom, sumPayloads uint64
	for _, n := range out.Nodes {
		nodeSaved += n.SavedBytes
		sumJSON += n.JSONBytes
		sumBoom += n.BoomBytes
		sumPayloads += n.Payloads
	}
	for _, bi := range out.Interfaces {
		ifaceSaved += bi.SavedBytes
		sumJSON += bi.JSONBytes
		sumBoom += bi.BoomBytes
		sumPayloads += bi.Payloads
	}
	if out.JSONBytes != sumJSON || out.BoomBytes != sumBoom || out.Payloads != sumPayloads {
		t.Fatalf("headline != sum(nodes)+sum(interfaces): headline json=%d boom=%d pay=%d; summed json=%d boom=%d pay=%d",
			out.JSONBytes, out.BoomBytes, out.Payloads, sumJSON, sumBoom, sumPayloads)
	}
	if out.SavedBytes != nodeSaved+ifaceSaved {
		t.Fatalf("headline savedBytes = %d, want node %d + interface %d = %d", out.SavedBytes, nodeSaved, ifaceSaved, nodeSaved+ifaceSaved)
	}
	// The interface (HTTP termination/decode) plane must actually contribute, and the headline must
	// never be less than that plane alone — the exact bug this guards against.
	if ifaceSaved <= 0 {
		t.Fatalf("interface plane contributed nothing (%d); headline would miss the pass-through savings", ifaceSaved)
	}
	if out.SavedBytes < ifaceSaved {
		t.Fatalf("headline savedBytes %d < interface-plane saved %d (headline must include all planes)", out.SavedBytes, ifaceSaved)
	}

	// Per-content-type split: the headline ByType buckets MUST sum EXACTLY to the interface (HTTP)
	// plane total — every HTTP measurement lands in exactly one bucket, so no double-count.
	var tj, tb, tp uint64
	for _, ts := range out.ByType {
		tj += ts.JSONBytes
		tb += ts.BoomBytes
		tp += ts.Payloads
		if ts.SavedBytes != int64(ts.JSONBytes)-int64(ts.BoomBytes) {
			t.Fatalf("type savedBytes not finalised: %#v", ts)
		}
	}
	var ij, ib, ip uint64
	for _, bi := range out.Interfaces {
		ij += bi.JSONBytes
		ib += bi.BoomBytes
		ip += bi.Payloads
	}
	if tj != ij || tb != ib || tp != ip {
		t.Fatalf("headline ByType sum (json=%d boom=%d pay=%d) != interface-plane total (json=%d boom=%d pay=%d)", tj, tb, tp, ij, ib, ip)
	}
	// html (658389/125744) + css (26593/3719) across both interfaces.
	if out.ByType["html"] == nil || out.ByType["css"] == nil {
		t.Fatalf("missing content-type buckets: %#v", out.ByType)
	}
	if out.ByType["html"].JSONBytes != 658389 || out.ByType["css"].JSONBytes != 26593 {
		t.Fatalf("per-type aggregation wrong: html=%#v css=%#v", out.ByType["html"], out.ByType["css"])
	}
	// Top-interface callout = the highest saved-% interface (ggs ~86.6% beats ppr ~76.1%).
	if out.TopInterface == nil {
		t.Fatal("TopInterface not set")
	}
	if out.TopInterface.Name != "ggs-int.thetomtaylor.co.uk" {
		t.Fatalf("TopInterface = %q, want ggs (highest saved-%%)", out.TopInterface.Name)
	}
	if out.TopInterface.SavedPct < 80 {
		t.Fatalf("TopInterface savedPct = %f, want ~86.6", out.TopInterface.SavedPct)
	}
}

func TestBoomFailSoftOnValkeyError(t *testing.T) {
	reader := &fakeBoomReader{err: errors.New("dial timeout")}
	h := boomHandlerWith(boomMiddleware(), reader)
	out := doBoom(t, h) // must still be 200

	if !out.Degraded {
		t.Fatal("expected degraded on valkey error")
	}
	if !out.Enabled {
		t.Fatal("enabled should still be true (middleware configured) even when degraded")
	}
}

// histPt builds a cumulative snapshot with a wire plane and one interface (ggs.example) whose
// savings are all html, for the window tests.
func histPt(t int64, wj, wb, wp, ij, ib, ip uint64) boomHistPoint {
	return boomHistPoint{
		T: t,
		W: boomHistCounts{J: wj, B: wb, P: wp},
		I: map[string]boomHistIface{
			"ggs.example": {J: ij, B: ib, P: ip, T: map[string]boomHistCounts{"html": {J: ij, B: ib, P: ip}}},
		},
	}
}

func windowByLabel(ws []*boomWindow, label string) *boomWindow {
	for _, w := range ws {
		if w.Label == label {
			return w
		}
	}
	return nil
}

// TestComputeBoomWindows differences a persisted series and checks the window math, the headline
// identity per window (headline == node wire + interface http), the per-type sum, and the
// covered/partial flags.
func TestComputeBoomWindows(t *testing.T) {
	const now = int64(10000)
	series := map[string][]boomHistPoint{
		"mx01": {
			histPt(now-3600, 100, 20, 1, 1000, 200, 2), // 1h ago
			histPt(now-600, 300, 60, 3, 3000, 600, 6),  // 10m ago
			histPt(now, 500, 100, 5, 5000, 1000, 10),   // now
		},
	}
	ws := computeBoomWindows(now, series, boomWindowSpecs)
	if len(ws) != 5 {
		t.Fatalf("want 5 windows, got %d", len(ws))
	}
	if ws[0].Label != "10m" || ws[4].Label != "1month" {
		t.Fatalf("window order wrong: %s..%s", ws[0].Label, ws[4].Label)
	}

	checkIdentity := func(w *boomWindow) {
		t.Helper()
		var nj, nb uint64
		for _, n := range w.Nodes {
			nj += n.JSONBytes
			nb += n.BoomBytes
		}
		var ij, ib, tj uint64
		for _, bi := range w.Interfaces {
			ij += bi.JSONBytes
			ib += bi.BoomBytes
		}
		for _, ts := range w.ByType {
			tj += ts.JSONBytes
		}
		if w.JSONBytes != nj+ij || w.BoomBytes != nb+ib {
			t.Fatalf("%s headline != nodes+ifaces: head %d/%d vs %d/%d", w.Label, w.JSONBytes, w.BoomBytes, nj+ij, nb+ib)
		}
		if tj != ij {
			t.Fatalf("%s byType sum %d != interface plane %d", w.Label, tj, ij)
		}
	}

	w10 := windowByLabel(ws, "10m")
	// 10m past = the 10m-ago point: wire delta {200,40,2}, ggs delta {2000,400,4}.
	if w10.JSONBytes != 2200 || w10.SavedBytes != 1760 || w10.Payloads != 6 {
		t.Fatalf("10m wrong: json=%d saved=%d pay=%d", w10.JSONBytes, w10.SavedBytes, w10.Payloads)
	}
	if !w10.Covered || w10.Partial {
		t.Fatalf("10m should be covered & not partial: covered=%v partial=%v", w10.Covered, w10.Partial)
	}
	if w10.ByType["html"] == nil || w10.ByType["html"].SavedBytes != 1600 {
		t.Fatalf("10m html bucket wrong: %#v", w10.ByType["html"])
	}
	if w10.Nodes["mx01"] == nil || w10.Nodes["mx01"].JSONBytes != 200 {
		t.Fatalf("10m node wire wrong: %#v", w10.Nodes["mx01"])
	}
	if w10.Interfaces["ggs.example"] == nil || w10.Interfaces["ggs.example"].JSONBytes != 2000 {
		t.Fatalf("10m iface wrong: %#v", w10.Interfaces["ggs.example"])
	}
	checkIdentity(w10)

	w1h := windowByLabel(ws, "1h")
	// 1h past = the 1h-ago point: wire {400,80,4}, ggs {4000,800,8}.
	if w1h.JSONBytes != 4400 || w1h.SavedBytes != 3520 || w1h.Payloads != 12 || !w1h.Covered || w1h.Partial {
		t.Fatalf("1h wrong: json=%d saved=%d pay=%d covered=%v partial=%v", w1h.JSONBytes, w1h.SavedBytes, w1h.Payloads, w1h.Covered, w1h.Partial)
	}
	checkIdentity(w1h)

	// 1d/1w/1month: the series only reaches ~1h back, so these are PARTIAL (oldest point used) and
	// equal the since-oldest delta, but still covered=true (there IS data to show).
	for _, lbl := range []string{"1d", "1w", "1month"} {
		w := windowByLabel(ws, lbl)
		if !w.Covered || !w.Partial {
			t.Fatalf("%s should be covered+partial: covered=%v partial=%v", lbl, w.Covered, w.Partial)
		}
		if w.SavedBytes != 3520 {
			t.Fatalf("%s saved = %d, want 3520 (since-oldest)", lbl, w.SavedBytes)
		}
		checkIdentity(w)
	}
}

// TestComputeBoomWindowsInsufficientHistory: a single sample has no baseline, so every window must
// be UNCOVERED (the UI renders "—", never a misleading "0 B").
func TestComputeBoomWindowsInsufficientHistory(t *testing.T) {
	const now = int64(10000)
	series := map[string][]boomHistPoint{"mx01": {histPt(now, 0, 0, 0, 5000, 1000, 10)}}
	for _, w := range computeBoomWindows(now, series, boomWindowSpecs) {
		if w.Covered || w.SavedBytes != 0 || len(w.ByType) != 0 {
			t.Fatalf("%s must be uncovered+empty with a single sample (-> UI shows —): %#v", w.Label, w)
		}
	}
}

// TestMergeBoomHistSeries dedupes identical buckets (valkey + file carry the same bucket).
func TestMergeBoomHistSeries(t *testing.T) {
	a := []boomHistPoint{histPt(100, 0, 0, 0, 10, 2, 1), histPt(200, 0, 0, 0, 20, 4, 2)}
	b := []boomHistPoint{histPt(200, 0, 0, 0, 20, 4, 2), histPt(300, 0, 0, 0, 30, 6, 3)}
	m := mergeBoomHistSeries(a, b)
	if len(m) != 3 {
		t.Fatalf("want 3 deduped points, got %d: %#v", len(m), m)
	}
	for i := 1; i < len(m); i++ {
		if m[i].T <= m[i-1].T {
			t.Fatalf("not sorted ascending by T: %#v", m)
		}
	}
}

// TestBoomWindowsFromReader wires the fake reader's History through getBOOM and asserts the windows
// land in the response.
func TestBoomWindowsFromReader(t *testing.T) {
	t.Setenv("BOOM_HISTORY_DIR", t.TempDir()) // empty dir: windows come only from the (fake) valkey series
	now := time.Now().Unix()
	reader := &fakeBoomReader{
		history: map[string][]boomHistPoint{
			// An older point (2h ago) and a fresh point (now): every window's "then" cumulative is the
			// 2h-ago point, so each window delta = latest-older = {4000,800,8}.
			"mx01": {
				histPt(now-7200, 0, 0, 0, 1000, 200, 2),
				histPt(now, 0, 0, 0, 5000, 1000, 10),
			},
		},
	}
	h := boomHandlerWith(boomMiddleware(), reader)
	out := doBoom(t, h)
	if len(out.Windows) != 5 {
		t.Fatalf("want 5 windows, got %d", len(out.Windows))
	}
	w := windowByLabel(out.Windows, "1h")
	if w == nil || w.SavedBytes != 3200 || w.JSONBytes != 4000 || w.Payloads != 8 {
		t.Fatalf("windowed 1h via reader wrong: %#v", w)
	}
	if w.ByType["html"] == nil || w.ByType["html"].SavedBytes != 3200 {
		t.Fatalf("windowed 1h html wrong: %#v", w.ByType["html"])
	}
}

func TestBoomDisabledWhenNoMiddlewareAndNoPayloads(t *testing.T) {
	// No BoomHTTP middleware, no injected reader -> degraded, and enabled only if payloads>0.
	h := &Handler{runtimeConfiguration: &runtime.Configuration{Middlewares: map[string]*runtime.MiddlewareInfo{}}}
	out := doBoom(t, h)
	if out.Enabled && out.Payloads == 0 {
		t.Fatal("enabled must be false with no middleware and no payloads")
	}
}

// TestLatestBoomSnapshot verifies the degraded-failback helper returns the highest-T cumulative
// point per node across the min/hour/day tiers in the durable snapshot files.
func TestLatestBoomSnapshot(t *testing.T) {
	dir := t.TempDir()
	hf := boomHistFile{
		Node: "snapnode-a",
		Min:  []boomHistPoint{histPt(100, 10, 4, 1, 10, 4, 1), histPt(300, 30, 12, 3, 30, 12, 3)},
		Hour: []boomHistPoint{histPt(200, 20, 8, 2, 20, 8, 2)},
	}
	b, _ := json.Marshal(hf)
	if err := os.WriteFile(filepath.Join(dir, dynamic.BoomHistoryFilePrefix+"snapnode-a.json"), b, 0o644); err != nil {
		t.Fatal(err)
	}
	got := latestBoomSnapshot(dir, "")
	pt, ok := got["snapnode-a"]
	if !ok {
		t.Fatal("expected snapnode-a in snapshot")
	}
	if pt.T != 300 || pt.W.J != 30 {
		t.Fatalf("expected latest T=300 J=30, got T=%d J=%d", pt.T, pt.W.J)
	}
}

// TestBoomDegradedSnapshotFailback proves that when valkey is unreachable the cumulative view is
// rebuilt from the durable per-node snapshot files (never a hard 0 B) and flagged snapshotSourced.
func TestBoomDegradedSnapshotFailback(t *testing.T) {
	dir := t.TempDir()
	for _, n := range []string{"snapnode-a", "snapnode-b"} {
		hf := boomHistFile{
			Node: n,
			Min:  []boomHistPoint{histPt(500, 1000, 400, 5, 800, 300, 4)},
		}
		b, _ := json.Marshal(hf)
		if err := os.WriteFile(filepath.Join(dir, dynamic.BoomHistoryFilePrefix+n+".json"), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("BOOM_HISTORY_DIR", dir)

	reader := &fakeBoomReader{err: errors.New("dial tcp: lookup ttdf-valkey-proxy: no such host")}
	h := boomHandlerWith(boomMiddleware(), reader)
	out := doBoom(t, h)

	if !out.Degraded {
		t.Fatal("expected degraded on valkey error")
	}
	if !out.SnapshotSourced {
		t.Fatal("expected snapshotSourced=true (cumulative rebuilt from snapshot files)")
	}
	if out.Nodes["snapnode-a"] == nil || out.Nodes["snapnode-b"] == nil {
		t.Fatalf("expected both snapshot nodes, got %v", out.Nodes)
	}
	if out.Nodes["snapnode-a"].JSONBytes != 1000 {
		t.Fatalf("snapnode-a JSONBytes = %d, want 1000", out.Nodes["snapnode-a"].JSONBytes)
	}
	if out.Interfaces["ggs.example"] == nil {
		t.Fatalf("expected ggs.example interface from snapshot, got %v", out.Interfaces)
	}
	if out.SavedBytes <= 0 {
		t.Fatalf("degraded headline savedBytes=%d, want >0 (snapshot failback, never hard 0)", out.SavedBytes)
	}
}

// TestComputeBoomWindowsCounterReset proves the reader-side reset healing: when the persisted series
// is NON-MONOTONE (an older bucket holds a HIGHER cumulative than newer post-restart buckets — the
// live-seen 2026-12-08 bug), mergeBoomHistSeries normalizes it so every window recovers to a correct
// POSITIVE delta instead of saturating to 0. Without the fix, subU(latest<past) => every long window
// reads a misleading 0 until the counter climbs back above the stale peak (up to ~2 months).
func TestComputeBoomWindowsCounterReset(t *testing.T) {
	const now = int64(100000)
	// p1: prior process peak (high). p2: after a redeploy reset (counters dropped), 10m ago. p3: now.
	raw := []boomHistPoint{
		histPt(now-5000, 100, 20, 2, 8000, 2000, 24), // pre-reset high-water
		histPt(now-600, 10, 2, 1, 1000, 200, 5),      // post-reset, 10m ago
		histPt(now, 30, 6, 3, 3000, 600, 10),         // now
	}
	// Sanity: the raw series really does dip (older cumulative > newer) — otherwise the test is moot.
	if raw[0].I["ggs.example"].J <= raw[2].I["ggs.example"].J {
		t.Fatal("test fixture must be non-monotone (older > newer) to exercise the reset path")
	}

	// Full pipeline: merge (which normalizes) then difference.
	merged := map[string][]boomHistPoint{"mx01": mergeBoomHistSeries(raw)}
	ws := computeBoomWindows(now, merged, boomWindowSpecs)

	w10 := windowByLabel(ws, "10m")
	// 10m past = p2: wire delta 30-10=20, ggs delta 3000-1000=2000 (virtual 11000-9000).
	if !w10.Covered || w10.Partial {
		t.Fatalf("10m should be covered & not partial: %#v", w10)
	}
	if w10.JSONBytes != 2020 || w10.Payloads != 7 || w10.SavedBytes != 1616 {
		t.Fatalf("10m wrong: json=%d pay=%d saved=%d (want 2020/7/1616)", w10.JSONBytes, w10.Payloads, w10.SavedBytes)
	}
	if w10.Interfaces["ggs.example"] == nil || w10.Interfaces["ggs.example"].JSONBytes != 2000 {
		t.Fatalf("10m iface recovered wrong (want 2000, not 0): %#v", w10.Interfaces["ggs.example"])
	}

	w1h := windowByLabel(ws, "1h")
	// 1h past = p1 (the pre-reset peak): the OLD code did subU(3000,8000)=0; normalized it is
	// 11000-8000=3000 for ggs + 130-100=30 wire => positive, the post-reset traffic.
	if !w1h.Covered {
		t.Fatalf("1h should be covered: %#v", w1h)
	}
	if w1h.SavedBytes <= 0 {
		t.Fatalf("1h saved=%d — reset healing failed, window saturated to 0", w1h.SavedBytes)
	}
	if w1h.JSONBytes != 3030 || w1h.Payloads != 13 || w1h.SavedBytes != 2424 {
		t.Fatalf("1h wrong: json=%d pay=%d saved=%d (want 3030/13/2424)", w1h.JSONBytes, w1h.Payloads, w1h.SavedBytes)
	}
	if w1h.ByType["html"] == nil || w1h.ByType["html"].JSONBytes != 3000 {
		t.Fatalf("1h html bucket recovered wrong (want 3000): %#v", w1h.ByType["html"])
	}

	// 1d/1w/1month reach only to p1 (partial) but must still be positive, never the saturated 0.
	for _, lbl := range []string{"1d", "1w", "1month"} {
		w := windowByLabel(ws, lbl)
		if !w.Covered || !w.Partial || w.SavedBytes != 2424 {
			t.Fatalf("%s should be covered+partial+positive (2424), got covered=%v partial=%v saved=%d", lbl, w.Covered, w.Partial, w.SavedBytes)
		}
	}
}
