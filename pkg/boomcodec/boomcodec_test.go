package boomcodec

import (
	"encoding/json"
	"testing"
)

func TestMarshalUnmarshalMapRoundTrip(t *testing.T) {
	in := map[string]any{
		"name":    "great-sankey",
		"kind":    "heartbeat",
		"nested":  map[string]any{"a": "x", "b": "y"},
		"enabled": "true",
	}
	data, err := Marshal(in)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	if len(data) == 0 {
		t.Fatal("Marshal returned no bytes")
	}
	out, err := Unmarshal(data)
	if err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	m, ok := out.(map[string]any)
	if !ok {
		t.Fatalf("Unmarshal returned %T, want map", out)
	}
	if m["name"] != "great-sankey" || m["kind"] != "heartbeat" {
		t.Fatalf("round-trip lost scalar fields: %#v", m)
	}
	nested, ok := m["nested"].(map[string]any)
	if !ok || nested["a"] != "x" || nested["b"] != "y" {
		t.Fatalf("round-trip lost nested map: %#v", m["nested"])
	}
}

func TestMarshalUnmarshalArrayRoundTrip(t *testing.T) {
	in := []any{"alpha", "bravo", "charlie"}
	data, err := Marshal(in)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	out, err := Unmarshal(data)
	if err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	arr, ok := out.([]any)
	if !ok {
		t.Fatalf("Unmarshal returned %T, want array", out)
	}
	if len(arr) != 3 || arr[0] != "alpha" || arr[2] != "charlie" {
		t.Fatalf("round-trip lost array: %#v", arr)
	}
}

// Unmarshal must transparently fall back to JSON for non-BOOM input.
func TestUnmarshalJSONFallback(t *testing.T) {
	raw, _ := json.Marshal(map[string]any{"from": "json", "n": "1"})
	out, err := Unmarshal(raw)
	if err != nil {
		t.Fatalf("Unmarshal(json): %v", err)
	}
	m, ok := out.(map[string]any)
	if !ok {
		t.Fatalf("got %T, want map", out)
	}
	if m["from"] != "json" {
		t.Fatalf("JSON fallback lost data: %#v", m)
	}
}

func TestSavingsIncrement(t *testing.T) {
	jb0, bb0, pp0 := Savings()

	if _, err := Marshal(map[string]any{"a": "aaaaaaaaaa", "b": "bbbbbbbbbb", "c": "cccccccccc"}); err != nil {
		t.Fatalf("Marshal: %v", err)
	}

	jb1, bb1, pp1 := Savings()
	if pp1 != pp0+1 {
		t.Fatalf("payloads did not increment by 1: %d -> %d", pp0, pp1)
	}
	if jb1 <= jb0 {
		t.Fatalf("jsonBytes did not increase: %d -> %d", jb0, jb1)
	}
	if bb1 <= bb0 {
		t.Fatalf("boomBytes did not increase: %d -> %d", bb0, bb1)
	}
}

func TestAddHTTPSavings(t *testing.T) {
	// HTTP savings land on the HTTP plane (HTTPSavings), NOT the wire plane (Savings), so the
	// dashboard headline can add the two planes without double-counting.
	wj0, wb0, wp0 := Savings()
	jb0, bb0, pp0 := HTTPSavings()
	AddHTTPSavings(1000, 400)
	jb1, bb1, pp1 := HTTPSavings()
	if pp1 != pp0+1 {
		t.Fatalf("http payloads did not increment: %d -> %d", pp0, pp1)
	}
	if jb1 != jb0+1000 || bb1 != bb0+400 {
		t.Fatalf("AddHTTPSavings miscounted: json %d->%d boom %d->%d", jb0, jb1, bb0, bb1)
	}

	// The wire/control plane must be untouched by an HTTP measurement.
	wj1, wb1, wp1 := Savings()
	if wj1 != wj0 || wb1 != wb0 || wp1 != wp0 {
		t.Fatalf("AddHTTPSavings leaked into the wire plane: json %d->%d boom %d->%d payloads %d->%d", wj0, wj1, wb0, wb1, wp0, wp1)
	}

	// Non-positive original is ignored.
	AddHTTPSavings(0, 0)
	jb2, _, pp2 := HTTPSavings()
	if pp2 != pp1 || jb2 != jb1 {
		t.Fatalf("AddHTTPSavings(0,0) should be a no-op")
	}
}
