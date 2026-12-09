package boomhttp

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	boom "github.com/t0mtaylor/boom-format-go"
	"github.com/traefik/traefik/v3/pkg/boomcodec"
	"github.com/traefik/traefik/v3/pkg/config/dynamic"
)

// TestHistoryUpsertBucket checks bucket replace (same bucket), append (new bucket) and cap trim.
func TestHistoryUpsertBucket(t *testing.T) {
	var tier []histPoint
	tier = upsertBucket(tier, histPoint{T: 1000, W: histCounts{J: 1}}, 60, 2) // minute 16
	tier = upsertBucket(tier, histPoint{T: 1010, W: histCounts{J: 2}}, 60, 2) // minute 16 -> replace, keeps real T
	if len(tier) != 1 || tier[0].T != 1010 || tier[0].W.J != 2 {
		t.Fatalf("same-bucket replace failed (real T kept): %#v", tier)
	}
	tier = upsertBucket(tier, histPoint{T: 1070, W: histCounts{J: 3}}, 60, 2) // minute 17 -> append
	tier = upsertBucket(tier, histPoint{T: 1130, W: histCounts{J: 4}}, 60, 2) // minute 18 -> append + trim to 2
	if len(tier) != 2 || tier[0].T != 1070 || tier[1].T != 1130 {
		t.Fatalf("append+trim failed (real T kept): %#v", tier)
	}
}

// TestHistoryFilePersistAndCarry writes a per-node snapshot atomically and verifies a fresh
// recorder reloads it and recovers the carry baseline (so the series continues across restart).
func TestHistoryFilePersistAndCarry(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, dynamic.BoomHistoryFilePrefix+"mx01.json")
	r := &historyRecorder{node: "mx01", tier: "int", dir: dir, file: file}
	r.min = []histPoint{{
		T: 960, W: histCounts{J: 100, B: 20, P: 1},
		I: map[string]histIface{"ggs.example": {J: 1000, B: 200, P: 2, T: map[string]histCounts{"html": {J: 1000, B: 200, P: 2}}}},
	}}
	hf := histFile{Node: "mx01", Tier: "int", Updated: 960, Min: r.min}
	b, err := json.Marshal(hf)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	r.writeFile(b)
	if _, err := os.Stat(file); err != nil {
		t.Fatalf("snapshot not written: %v", err)
	}

	r2 := &historyRecorder{node: "mx01", tier: "int", dir: dir, file: file}
	r2.load()
	if r2.carry.W.J != 100 {
		t.Fatalf("carry wire not recovered: %#v", r2.carry.W)
	}
	if r2.carry.I["ggs.example"].J != 1000 || r2.carry.I["ggs.example"].T["html"].J != 1000 {
		t.Fatalf("carry iface/byType not recovered: %#v", r2.carry.I)
	}
}

// TestHistoryCarryIsLatestByTimeNotHighWater proves load() seeds carry from the NEWEST-by-time point
// (the running cumulative at shutdown), NOT a per-field high-water. A high-water carry would RAISE the
// series at a restart; combined with the read-side normalizeBoomSeriesResets (which treats a downward
// dip as a reset and offsets it), that upward jump would be miscounted as real traffic -> inflated
// windows. latestPoint keeps the series continuous; a degraded/under-counted newest instead shows up
// as a dip that the reader heals (see TestComputeBoomWindowsCounterReset in pkg/api).
func TestHistoryCarryIsLatestByTimeNotHighWater(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, dynamic.BoomHistoryFilePrefix+"mx01.json")
	hf := histFile{Node: "mx01", Tier: "int", Updated: 2000, Min: []histPoint{
		// OLDER, HIGH cumulative (prior process peak).
		{T: 1000, W: histCounts{J: 500, B: 100, P: 5},
			I: map[string]histIface{"ggs.example": {J: 5000, B: 1000, P: 50, T: map[string]histCounts{"html": {J: 5000, B: 1000, P: 50}}}}},
		// NEWER, LOW cumulative (post-reset / degraded) — newest by T.
		{T: 2000, W: histCounts{J: 50, B: 10, P: 1},
			I: map[string]histIface{"ggs.example": {J: 500, B: 100, P: 5, T: map[string]histCounts{"html": {J: 500, B: 100, P: 5}}}}},
	}}
	b, err := json.Marshal(hf)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if err := os.WriteFile(file, b, 0o644); err != nil {
		t.Fatal(err)
	}
	r := &historyRecorder{node: "mx01", tier: "int", dir: dir, file: file}
	r.load()
	// Must be the NEWEST-by-time point (50/500/500), NOT the older high-water (500/5000/5000).
	if r.carry.W.J != 50 || r.carry.W.B != 10 || r.carry.W.P != 1 {
		t.Fatalf("carry wire not newest-by-time: %#v (want J=50, NOT high-water 500)", r.carry.W)
	}
	if r.carry.I["ggs.example"].J != 500 || r.carry.I["ggs.example"].T["html"].J != 500 {
		t.Fatalf("carry iface/byType not newest-by-time: %#v (want J=500, NOT high-water 5000)", r.carry.I["ggs.example"])
	}
}

// TestFoldLiveResets proves an IN-PROCESS live-counter reset is folded into carry so carry+live never
// regresses (a process RESTART is handled by latestPoint carry + the read-side reset heal; this is the
// mid-process guard).
func TestFoldLiveResets(t *testing.T) {
	r := &historyRecorder{}
	live1 := map[string]boomcodec.IfaceStat{"ggs": {JSONBytes: 1000, BoomBytes: 200, Payloads: 10,
		ByType: map[string]boomcodec.TypeStat{"html": {JSONBytes: 1000, BoomBytes: 200, Payloads: 10}}}}
	// First sample: no prior baseline, so nothing folded; carry stays zero.
	r.foldLiveResets(100, 20, 2, live1)
	if r.carry.W.J != 0 || r.carry.I["ggs"].J != 0 {
		t.Fatalf("first fold must not change carry: wire=%#v iface=%#v", r.carry.W, r.carry.I["ggs"])
	}
	// Second sample: live dropped (reset) -> the previous raw totals fold into carry.
	live2 := map[string]boomcodec.IfaceStat{"ggs": {JSONBytes: 30, BoomBytes: 6, Payloads: 1,
		ByType: map[string]boomcodec.TypeStat{"html": {JSONBytes: 30, BoomBytes: 6, Payloads: 1}}}}
	r.foldLiveResets(5, 1, 1, live2)
	if r.carry.W.J != 100 || r.carry.W.B != 20 || r.carry.W.P != 2 {
		t.Fatalf("wire reset not folded into carry: %#v (want 100/20/2)", r.carry.W)
	}
	if r.carry.I["ggs"].J != 1000 || r.carry.I["ggs"].B != 200 || r.carry.I["ggs"].P != 10 {
		t.Fatalf("iface reset not folded: %#v (want 1000/200/10)", r.carry.I["ggs"])
	}
	if r.carry.I["ggs"].T["html"].J != 1000 {
		t.Fatalf("byType reset not folded: %#v (want 1000)", r.carry.I["ggs"].T["html"])
	}
}

// eligibleJSONBody builds a repetitive JSON array that is well over MinLength and compresses
// substantially under BOOM (uniform object array → columnar encode).
func eligibleJSONBody(t *testing.T) []byte {
	t.Helper()
	rows := make([]any, 0, 120)
	for i := 0; i < 120; i++ {
		rows = append(rows, map[string]any{
			"id":       strconv.Itoa(i),
			"name":     "great-sankey-parish-council",
			"category": "meetings",
			"status":   "published",
		})
	}
	b, err := json.Marshal(rows)
	if err != nil {
		t.Fatalf("marshal fixture: %v", err)
	}
	if len(b) < dynamic.BoomHTTPDefaultMinLength {
		t.Fatalf("fixture too small (%d) for the test", len(b))
	}
	return b
}

func newTestMiddleware(t *testing.T, next http.Handler) http.Handler {
	t.Helper()
	// No valkey configured -> no background publisher started.
	cfg := dynamic.BoomHTTP{}
	cfg.SetDefaults()
	h, err := New(context.Background(), next, cfg, "test-boom")
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return h
}

func TestCompressesEligibleResponse(t *testing.T) {
	body := eligibleJSONBody(t)
	next := http.HandlerFunc(func(rw http.ResponseWriter, _ *http.Request) {
		rw.Header().Set("Content-Type", "application/json")
		rw.WriteHeader(http.StatusOK)
		_, _ = rw.Write(body)
	})
	h := newTestMiddleware(t, next)

	req := httptest.NewRequest(http.MethodGet, "/data", nil)
	req.Header.Set("Accept-Encoding", "boom")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	res := rec.Result()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", res.StatusCode)
	}
	if got := res.Header.Get("Content-Encoding"); got != "boom" {
		t.Fatalf("Content-Encoding = %q, want boom", got)
	}
	if got := res.Header.Get("Vary"); got != "Accept-Encoding" {
		t.Fatalf("Vary = %q, want Accept-Encoding", got)
	}
	if got := res.Header.Get("X-Boom-Original-Size"); got != strconv.Itoa(len(body)) {
		t.Fatalf("X-Boom-Original-Size = %q, want %d", got, len(body))
	}
	out := rec.Body.Bytes()
	if len(out) == 0 || len(out) >= len(body) {
		t.Fatalf("compressed size %d not smaller than original %d", len(out), len(body))
	}
	if !boom.IsValidBoom(out) {
		t.Fatal("compressed body is not valid BOOM")
	}
	// Round-trips to the ORIGINAL JSON regardless of which native format EncodeForHTTP chose for a
	// ~9.6 KB JSON body (Binary Object value tree, or a byte-yielding Micro/streaming/quantum frame):
	// assert the REAL invariant — the decoded JSON has 120 elements — not a specific wire format.
	// The chosen flag is logged for visibility (conformance confirms it empirically), never asserted.
	db, err := boom.DecodeBody(out)
	if err != nil {
		t.Fatalf("boom.DecodeBody: %v", err)
	}
	t.Logf("eligible JSON encoded as flag %v (%d B -> %d B)", db.Format, len(body), len(out))
	var arr []any
	if db.IsValue {
		a, ok := db.Value.([]any)
		if !ok {
			t.Fatalf("decoded value is not a JSON array: %T", db.Value)
		}
		arr = a
	} else if err := json.Unmarshal(db.Bytes, &arr); err != nil {
		t.Fatalf("decoded bytes are not JSON: %v", err)
	}
	if len(arr) != 120 {
		t.Fatalf("decoded JSON has %d elements, want 120", len(arr))
	}
}

// TestPerInterfaceAttribution: an eligible encode is attributed to the request Host, so the
// /api/boom dashboard can break savings down per site (gamegearstation, ppr, betaradio, …).
func TestPerInterfaceAttribution(t *testing.T) {
	body := eligibleJSONBody(t)
	next := http.HandlerFunc(func(rw http.ResponseWriter, _ *http.Request) {
		rw.Header().Set("Content-Type", "application/json")
		rw.WriteHeader(http.StatusOK)
		_, _ = rw.Write(body)
	})
	h := newTestMiddleware(t, next)

	req := httptest.NewRequest(http.MethodGet, "http://ggs.example/data", nil)
	req.Host = "ggs.example:8880" // port must be stripped -> interface "ggs.example"
	req.Header.Set("Accept-Encoding", "boom")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	stats := boomcodec.InterfaceSavings()
	s, ok := stats["ggs.example"]
	if !ok {
		t.Fatalf("no per-interface entry for ggs.example: %#v", stats)
	}
	if s.Encoded < 1 || s.Payloads < 1 {
		t.Fatalf("ggs.example not attributed (encoded=%d payloads=%d)", s.Encoded, s.Payloads)
	}
	if s.BoomBytes == 0 || s.JSONBytes <= s.BoomBytes {
		t.Fatalf("ggs.example byte accounting wrong: json=%d boom=%d", s.JSONBytes, s.BoomBytes)
	}
	// The eligible body is application/json, so the savings land in the json content-type bucket and
	// the per-type buckets sum to the interface aggregate.
	if s.ByType["json"].Payloads < 1 || s.ByType["json"].JSONBytes != s.JSONBytes {
		t.Fatalf("ggs.example json bucket not attributed: %#v", s.ByType)
	}
}

func TestBelowMinLengthPassthrough(t *testing.T) {
	body := []byte(`{"small":"json"}`) // well under MinLength
	next := http.HandlerFunc(func(rw http.ResponseWriter, _ *http.Request) {
		rw.Header().Set("Content-Type", "application/json")
		_, _ = rw.Write(body)
	})
	h := newTestMiddleware(t, next)

	req := httptest.NewRequest(http.MethodGet, "/small", nil)
	req.Header.Set("Accept-Encoding", "boom")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	res := rec.Result()
	if ce := res.Header.Get("Content-Encoding"); ce != "" {
		t.Fatalf("Content-Encoding set (%q) on a below-min-length body", ce)
	}
	if got := rec.Body.Bytes(); string(got) != string(body) {
		t.Fatalf("body altered: %q", got)
	}
}

func TestNonEligibleContentTypePassthrough(t *testing.T) {
	// Big enough to pass MinLength, but a non-eligible content type.
	body := make([]byte, 4096)
	for i := range body {
		body[i] = byte('a' + i%26)
	}
	next := http.HandlerFunc(func(rw http.ResponseWriter, _ *http.Request) {
		rw.Header().Set("Content-Type", "image/png")
		_, _ = rw.Write(body)
	})
	h := newTestMiddleware(t, next)

	req := httptest.NewRequest(http.MethodGet, "/img", nil)
	req.Header.Set("Accept-Encoding", "boom")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	res := rec.Result()
	if ce := res.Header.Get("Content-Encoding"); ce != "" {
		t.Fatalf("Content-Encoding set (%q) on a non-eligible type", ce)
	}
	if len(rec.Body.Bytes()) != len(body) {
		t.Fatalf("body altered: got %d want %d", len(rec.Body.Bytes()), len(body))
	}
}

func TestNoBoomHintPassthrough(t *testing.T) {
	body := eligibleJSONBody(t)
	next := http.HandlerFunc(func(rw http.ResponseWriter, _ *http.Request) {
		rw.Header().Set("Content-Type", "application/json")
		_, _ = rw.Write(body)
	})
	h := newTestMiddleware(t, next)

	req := httptest.NewRequest(http.MethodGet, "/data", nil)
	req.Header.Set("Accept-Encoding", "gzip") // no boom
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if ce := rec.Result().Header.Get("Content-Encoding"); ce == "boom" {
		t.Fatal("compressed despite no boom Accept-Encoding")
	}
	if len(rec.Body.Bytes()) != len(body) {
		t.Fatal("body altered without boom hint")
	}
}

// newTestMiddlewareCfg is like newTestMiddleware but lets a test tweak the config (e.g. set
// AccountBackendBoom) before New() builds the middleware.
func newTestMiddlewareCfg(t *testing.T, next http.Handler, mutate func(*dynamic.BoomHTTP)) http.Handler {
	t.Helper()
	cfg := dynamic.BoomHTTP{}
	cfg.SetDefaults()
	if mutate != nil {
		mutate(&cfg)
	}
	h, err := New(context.Background(), next, cfg, "test-boom")
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return h
}

// backendBoomBody builds a BOOM body as a backend service (e.g. betaradio) would emit it, and
// returns it alongside the JSON counterfactual (json.Marshal of boom.Decode) the middleware uses
// for accounting and non-boom-client delivery.
func backendBoomBody(t *testing.T) (boomBody, jsonCounter []byte, orig map[string]any) {
	t.Helper()
	orig = map[string]any{
		"id":       "42",
		"name":     "betaradio",
		"category": "streams",
		"status":   "live",
	}
	b, err := boom.Encode(orig)
	if err != nil {
		t.Fatalf("boom.Encode fixture: %v", err)
	}
	if !boom.IsValidBoom(b) {
		t.Fatal("fixture is not valid BOOM")
	}
	decoded, err := boom.Decode(b)
	if err != nil {
		t.Fatalf("boom.Decode fixture: %v", err)
	}
	jc, err := json.Marshal(decoded)
	if err != nil {
		t.Fatalf("marshal counterfactual: %v", err)
	}
	return b, jc, orig
}

// TestBackendBoomAccountedNonBoomClient: backend emits a BOOM body, the client did NOT ask for
// BOOM, and AccountBackendBoom=true. The savings must be counted exactly once and the non-boom
// client must receive the decoded JSON (no Content-Encoding: boom).
func TestBackendBoomAccountedNonBoomClient(t *testing.T) {
	boomBody, jsonCounter, orig := backendBoomBody(t)
	next := http.HandlerFunc(func(rw http.ResponseWriter, _ *http.Request) {
		rw.Header().Set("Content-Type", "application/boom")
		rw.Header().Set("Content-Encoding", "boom")
		// A real BOOM HTTP response carries its measured sizes; the middleware accounts from these
		// (no decode needed), and X-Boom-Original-Content-Type names the delivered type.
		rw.Header().Set("X-Boom-Original-Size", strconv.Itoa(len(jsonCounter)))
		rw.Header().Set("X-Boom-Compressed-Size", strconv.Itoa(len(boomBody)))
		rw.Header().Set("X-Boom-Original-Content-Type", "application/json")
		rw.WriteHeader(http.StatusOK)
		_, _ = rw.Write(boomBody)
	})
	h := newTestMiddlewareCfg(t, next, func(c *dynamic.BoomHTTP) { c.AccountBackendBoom = true })

	j0, b0, p0 := boomcodec.HTTPSavings()
	req := httptest.NewRequest(http.MethodGet, "/feed", nil) // no Accept-Encoding: boom
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	j1, b1, p1 := boomcodec.HTTPSavings()

	if p1-p0 != 1 {
		t.Fatalf("payloads delta = %d, want 1", p1-p0)
	}
	if b1-b0 != uint64(len(boomBody)) {
		t.Fatalf("boomBytes delta = %d, want %d (len boom body)", b1-b0, len(boomBody))
	}
	if j1-j0 != uint64(len(jsonCounter)) {
		t.Fatalf("jsonBytes delta = %d, want %d (len json counterfactual)", j1-j0, len(jsonCounter))
	}

	res := rec.Result()
	if ce := res.Header.Get("Content-Encoding"); ce == "boom" {
		t.Fatalf("Content-Encoding boom served to a non-boom client")
	}
	if ct := res.Header.Get("Content-Type"); ct != "application/json" {
		t.Fatalf("Content-Type = %q, want application/json", ct)
	}
	if got := rec.Body.Bytes(); string(got) != string(jsonCounter) {
		t.Fatalf("served body = %q, want JSON counterfactual %q", got, jsonCounter)
	}
	// Body is valid JSON decoding back to the original map.
	var gotMap map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &gotMap); err != nil {
		t.Fatalf("served body is not valid JSON: %v", err)
	}
	wantJSON, _ := json.Marshal(orig)
	gotJSON, _ := json.Marshal(gotMap)
	if string(wantJSON) != string(gotJSON) {
		t.Fatalf("decoded JSON = %s, want %s", gotJSON, wantJSON)
	}
}

// TestBackendBoomForwardedBoomClient: backend emits a BOOM body and the client DOES advertise
// Accept-Encoding: boom. The body is forwarded byte-identical with Content-Encoding: boom and is
// counted exactly once.
func TestBackendBoomForwardedBoomClient(t *testing.T) {
	boomBody, jsonCounter, _ := backendBoomBody(t)
	next := http.HandlerFunc(func(rw http.ResponseWriter, _ *http.Request) {
		rw.Header().Set("Content-Type", "application/boom")
		rw.Header().Set("Content-Encoding", "boom")
		rw.Header().Set("X-Boom-Original-Size", strconv.Itoa(len(jsonCounter)))
		rw.Header().Set("X-Boom-Compressed-Size", strconv.Itoa(len(boomBody)))
		rw.WriteHeader(http.StatusOK)
		_, _ = rw.Write(boomBody)
	})
	h := newTestMiddlewareCfg(t, next, func(c *dynamic.BoomHTTP) { c.AccountBackendBoom = true })

	j0, b0, p0 := boomcodec.HTTPSavings()
	req := httptest.NewRequest(http.MethodGet, "/feed", nil)
	req.Header.Set("Accept-Encoding", "boom")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	j1, b1, p1 := boomcodec.HTTPSavings()

	if p1-p0 != 1 {
		t.Fatalf("payloads delta = %d, want 1 (count exactly once)", p1-p0)
	}
	if b1-b0 != uint64(len(boomBody)) {
		t.Fatalf("boomBytes delta = %d, want %d", b1-b0, len(boomBody))
	}
	if j1-j0 != uint64(len(jsonCounter)) {
		t.Fatalf("jsonBytes delta = %d, want %d", j1-j0, len(jsonCounter))
	}

	res := rec.Result()
	if ce := res.Header.Get("Content-Encoding"); ce != "boom" {
		t.Fatalf("Content-Encoding = %q, want boom", ce)
	}
	if got := rec.Body.Bytes(); string(got) != string(boomBody) {
		t.Fatalf("forwarded body not byte-identical to backend BOOM body")
	}
}

// TestBackendBoomNotAccountedWhenDisabled: backend emits a BOOM body, client does NOT ask, and
// AccountBackendBoom is false (default). It is a pure pass-through and is NOT counted.
func TestBackendBoomNotAccountedWhenDisabled(t *testing.T) {
	boomBody, _, _ := backendBoomBody(t)
	next := http.HandlerFunc(func(rw http.ResponseWriter, _ *http.Request) {
		rw.Header().Set("Content-Type", "application/boom")
		rw.Header().Set("Content-Encoding", "boom")
		rw.WriteHeader(http.StatusOK)
		_, _ = rw.Write(boomBody)
	})
	h := newTestMiddleware(t, next) // AccountBackendBoom defaults false

	j0, b0, p0 := boomcodec.HTTPSavings()
	req := httptest.NewRequest(http.MethodGet, "/feed", nil) // no Accept-Encoding: boom
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	j1, b1, p1 := boomcodec.HTTPSavings()

	if p1-p0 != 0 || b1-b0 != 0 || j1-j0 != 0 {
		t.Fatalf("savings moved while disabled: dpayloads=%d dboom=%d djson=%d", p1-p0, b1-b0, j1-j0)
	}
	if got := rec.Body.Bytes(); string(got) != string(boomBody) {
		t.Fatalf("body altered on pure pass-through")
	}
}

// TestPlaintextJSONPassthroughWhenAccountingNotAsked: a plaintext JSON body with
// AccountBackendBoom=true but the client not asking for BOOM is passed through unchanged (never
// re-encoded to BOOM) and is not counted.
func TestPlaintextJSONPassthroughWhenAccountingNotAsked(t *testing.T) {
	body := eligibleJSONBody(t) // plaintext JSON, > MinLength
	next := http.HandlerFunc(func(rw http.ResponseWriter, _ *http.Request) {
		rw.Header().Set("Content-Type", "application/json")
		rw.WriteHeader(http.StatusOK)
		_, _ = rw.Write(body)
	})
	h := newTestMiddlewareCfg(t, next, func(c *dynamic.BoomHTTP) { c.AccountBackendBoom = true })

	j0, b0, p0 := boomcodec.HTTPSavings()
	req := httptest.NewRequest(http.MethodGet, "/data", nil) // no Accept-Encoding: boom
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	j1, b1, p1 := boomcodec.HTTPSavings()

	if p1-p0 != 0 || b1-b0 != 0 || j1-j0 != 0 {
		t.Fatalf("savings moved on a plaintext passthrough: dpayloads=%d dboom=%d djson=%d", p1-p0, b1-b0, j1-j0)
	}
	res := rec.Result()
	if ce := res.Header.Get("Content-Encoding"); ce == "boom" {
		t.Fatalf("plaintext JSON re-encoded to BOOM for a non-boom client")
	}
	if got := rec.Body.Bytes(); string(got) != string(body) {
		t.Fatalf("plaintext body altered on passthrough")
	}
}
