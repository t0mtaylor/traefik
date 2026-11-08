package wafqueue

import (
	"testing"

	boomfmt "github.com/t0mtaylor/boom-format/plugins/go/boom"
	"github.com/traefik/traefik/v3/pkg/boomcodec"
)

// TestHealthHeartbeatWireRoundTrip proves the two-phase BOOM_WIRE migration contract for the
// waf:health:<node> heartbeat:
//   - BOOM_WIRE off  → the heartbeat is written as JSON (exactly as before BOOM) and reads back.
//   - BOOM_WIRE on   → the heartbeat is written as BOOM, folds bytes-saved onto the /api/boom
//     savings counters, and still reads back.
//
// In BOTH cases UnmarshalWire (the read-both decoder) reconstructs the heartbeat, which is the
// guarantee that a staggered swarm roll never hits a mixed-fleet decode failure.
func TestHealthHeartbeatWireRoundTrip(t *testing.T) {
	hb := nodeHealth{
		Node:             "mx01",
		TS:               1700000000000,
		Endpoint:         "ttdf-valkey-master:6379",
		BreakerState:     "closed",
		BreakerOpenCount: 2,
		LastEnqueueOkMs:  1700000000111,
		LastFlushOkMs:    1700000000222,
		StreamKey:        "waf:stream",
		StreamMaxLen:     1000000,
		DB:               0,
		AuthConfigured:   true,
		DialTimeoutMs:    50,
		ReadTimeoutMs:    50,
		WriteTimeoutMs:   50,
	}

	// ---- Phase 1: BOOM_WIRE off ⇒ JSON on the wire ----
	t.Setenv("BOOM_WIRE", "")
	jsonWire, err := boomcodec.MarshalWire(hb)
	if err != nil {
		t.Fatalf("MarshalWire (JSON phase): %v", err)
	}
	if boomfmt.IsValidBoom(jsonWire) {
		t.Fatal("BOOM_WIRE off must emit JSON, but bytes carry the BOOM magic")
	}
	var fromJSON nodeHealth
	if err := boomcodec.UnmarshalWire(jsonWire, &fromJSON); err != nil {
		t.Fatalf("UnmarshalWire (JSON heartbeat): %v", err)
	}
	if fromJSON != hb {
		t.Fatalf("JSON heartbeat did not round-trip:\n got %+v\nwant %+v", fromJSON, hb)
	}

	// ---- Phase 2: BOOM_WIRE on ⇒ BOOM on the wire + savings recorded ----
	j0, b0, p0 := boomcodec.Savings()
	t.Setenv("BOOM_WIRE", "1")
	boomWire, err := boomcodec.MarshalWire(hb)
	if err != nil {
		t.Fatalf("MarshalWire (BOOM phase): %v", err)
	}
	if !boomfmt.IsValidBoom(boomWire) {
		t.Fatal("BOOM_WIRE on must emit BOOM, but bytes lack the BOOM magic")
	}
	j1, b1, p1 := boomcodec.Savings()
	if p1 != p0+1 {
		t.Fatalf("BOOM-wire write must record exactly one payload on the savings counter: %d -> %d", p0, p1)
	}
	if j1 <= j0 {
		t.Fatalf("BOOM-wire write must record the counterfactual JSON bytes: %d -> %d", j0, j1)
	}
	if b1 <= b0 {
		t.Fatalf("BOOM-wire write must record the BOOM bytes: %d -> %d", b0, b1)
	}
	var fromBOOM nodeHealth
	if err := boomcodec.UnmarshalWire(boomWire, &fromBOOM); err != nil {
		t.Fatalf("UnmarshalWire (BOOM heartbeat): %v", err)
	}
	if fromBOOM != hb {
		t.Fatalf("BOOM heartbeat did not round-trip:\n got %+v\nwant %+v", fromBOOM, hb)
	}
}
