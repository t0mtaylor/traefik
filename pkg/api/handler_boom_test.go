package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/traefik/traefik/v3/pkg/config/dynamic"
	"github.com/traefik/traefik/v3/pkg/config/runtime"
)

type fakeBoomReader struct {
	nodes  map[string]*boomNode
	ifaces map[string]*boomIface
	err    error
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
			"ggs-int.thetomtaylor.co.uk": {JSONBytes: 326593, BoomBytes: 43719, Payloads: 3, Intercepted: 3},
			"ppr.br-int.betastream.net":  {JSONBytes: 358389, BoomBytes: 85744, Payloads: 2, Intercepted: 2},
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

func TestBoomDisabledWhenNoMiddlewareAndNoPayloads(t *testing.T) {
	// No BoomHTTP middleware, no injected reader -> degraded, and enabled only if payloads>0.
	h := &Handler{runtimeConfiguration: &runtime.Configuration{Middlewares: map[string]*runtime.MiddlewareInfo{}}}
	out := doBoom(t, h)
	if out.Enabled && out.Payloads == 0 {
		t.Fatal("enabled must be false with no middleware and no payloads")
	}
}
