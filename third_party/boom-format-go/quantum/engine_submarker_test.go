package quantum

import (
	"strings"
	"testing"

	"github.com/klauspost/compress/zstd"
)

// The DEFINED strategy-0x0d engine sub-markers (docs/plans/quantum-marker-registry.json
// strategies.0x0d.engineSubMarkers): 0x30/0x31 Re-Pair (+ interning), 0x40 RDCE, 0x50 HT02.
// This pure-Go port implements none of them. Returning the ZSTD output as identity - what it
// did before 260f6652 - silently corrupts every one, so each MUST be refused as unsupported
// and NAME the sub-marker. (md1_sub99 in the vector set covers an UNRECOGNISED sub-marker;
// this covers the DEFINED ones, the gap the audit found.)
func TestEngineSubMarkersRefusedAsUnsupported(t *testing.T) {
	// Single-segment so the frame carries Frame_Content_Size, as every fleet frame must.
	enc, err := zstd.NewWriter(nil, zstd.WithSingleSegment(true))
	if err != nil {
		t.Fatal(err)
	}
	// A real ZSTD frame so the decode reaches the engine sub-marker dispatch, not a zstd error.
	zframe := enc.EncodeAll([]byte(`{"ok":true}`), nil)
	enc.Close()

	for _, sub := range []byte{0x30, 0x31, 0x40, 0x50} {
		// combined 0xD1 = strategy ENGINE(0x0d) | compressor ZSTD(0x01); byte 1 = sub-marker.
		frame := append([]byte{0xD1, sub}, zframe...)
		out, derr := Decompress(frame)
		if derr == nil {
			t.Fatalf("engine sub-marker 0x%02x: decoded to %d bytes, must be refused as unsupported", sub, len(out))
		}
		if out != nil {
			t.Fatalf("engine sub-marker 0x%02x: refused but returned %d bytes", sub, len(out))
		}
		msg := derr.Error()
		if !strings.Contains(msg, "unsupported") && !strings.Contains(msg, "strategy 0x0d") {
			t.Fatalf("engine sub-marker 0x%02x: refusal does not name it as unsupported: %q", sub, msg)
		}
	}
}
