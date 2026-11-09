//go:build cgo && boom_native

package boom

import (
	"strings"
	"testing"
)

func TestTextEncodeNativeRoundtrip(t *testing.T) {
	// Build input: "Hello World" repeated 100 times
	input := strings.Repeat("Hello World", 100)

	// Encode
	compressed, err := TextEncodeNative(input, 6)
	if err != nil {
		t.Fatalf("TextEncodeNative failed: %v", err)
	}

	// Check 1: BOOM magic
	if len(compressed) < 6 {
		t.Fatalf("compressed output too short: %d bytes", len(compressed))
	}
	if compressed[0] != 0x42 || compressed[1] != 0x4F ||
		compressed[2] != 0x4F || compressed[3] != 0x4D {
		t.Fatal("missing BOOM magic bytes")
	}

	// Check 2: Version 0x02
	if compressed[4] != 0x02 {
		t.Fatalf("expected version 0x02, got 0x%02x", compressed[4])
	}

	// Check 3: Flag 0x01 (NOT 0x03)
	if compressed[5] != 0x01 {
		t.Fatalf("expected flag 0x01 (rANS), got 0x%02x", compressed[5])
	}

	// Check 4: Compressed smaller than original
	if len(compressed) >= len(input) {
		t.Fatalf("compressed (%d) >= original (%d)", len(compressed), len(input))
	}
	t.Logf("compressed %d bytes -> %d bytes (%.1f%%)",
		len(input), len(compressed), 100.0*float64(len(compressed))/float64(len(input)))

	// Check 5: Roundtrip decode
	decoded, err := TextDecodeNative(compressed)
	if err != nil {
		t.Fatalf("TextDecodeNative failed: %v", err)
	}
	if decoded != input {
		t.Fatalf("roundtrip mismatch: decoded length %d != original %d",
			len(decoded), len(input))
	}
}
