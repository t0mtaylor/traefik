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

// TestContentTypeClassification pins the json|html|css|js|xml|rss|txt|other buckets.
func TestContentTypeClassification(t *testing.T) {
	cases := map[string]int{
		"application/json":                kindJSON,
		"application/json; charset=utf-8": kindJSON,
		"text/html; charset=utf-8":        kindHTML,
		"application/xhtml+xml":           kindHTML,
		"text/css":                        kindCSS,
		"text/javascript":                 kindJS,
		"application/javascript":          kindJS,
		"application/ecmascript":          kindJS,
		"application/rss+xml":             kindRSS,
		"application/atom+xml":            kindRSS,
		"application/xml":                 kindXML,
		"text/xml; charset=utf-8":         kindXML,
		"image/svg+xml":                   kindXML,
		"text/plain; charset=utf-8":       kindText,
		"image/png":                       kindOther,
		"":                                kindOther,
	}
	for ct, want := range cases {
		if got := ClassifyContentType(ct); got != want {
			t.Fatalf("ClassifyContentType(%q) = %d, want %d", ct, got, want)
		}
	}
}

// TestAddHTTPSavingsForByType asserts the per-interface per-content-type buckets sum EXACTLY to the
// interface aggregate (no double-count), across multiple content types.
func TestAddHTTPSavingsForByType(t *testing.T) {
	const iface = "bytype.example"
	AddHTTPSavingsFor(iface, 10000, 2000, true, "text/html; charset=utf-8")
	AddHTTPSavingsFor(iface, 4000, 1000, true, "text/css")
	AddHTTPSavingsFor(iface, 6000, 1500, false, "application/javascript")
	AddHTTPSavingsFor(iface, 8000, 900, true, "application/json")

	s := InterfaceSavings()[iface]
	if s.JSONBytes != 28000 || s.BoomBytes != 5400 || s.Payloads != 4 {
		t.Fatalf("aggregate wrong: %#v", s)
	}
	var sj, sb, sp uint64
	for _, ts := range s.ByType {
		sj += ts.JSONBytes
		sb += ts.BoomBytes
		sp += ts.Payloads
	}
	if sj != s.JSONBytes || sb != s.BoomBytes || sp != s.Payloads {
		t.Fatalf("per-type sum (%d/%d/%d) != aggregate (%d/%d/%d)", sj, sb, sp, s.JSONBytes, s.BoomBytes, s.Payloads)
	}
	if s.ByType["html"].JSONBytes != 10000 || s.ByType["css"].JSONBytes != 4000 ||
		s.ByType["js"].JSONBytes != 6000 || s.ByType["json"].JSONBytes != 8000 {
		t.Fatalf("per-type buckets wrong: %#v", s.ByType)
	}
}
