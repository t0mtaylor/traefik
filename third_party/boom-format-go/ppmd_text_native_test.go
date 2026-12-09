//go:build cgo && boom_native

package boom

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// ppmdVectorDir walks up from the working directory to the canonical PPMd
// reference vectors (pact/ppmd-vectors), so the test runs from anywhere in a
// checkout. These tests build only under `cgo && boom_native`, so a green run
// means the native decoder actually executed - there is NO skip-when-absent
// path that could report a pass without the library (CLAUDE.md: assumeTrue /
// SKIP on a capability the row is meant to prove is a green-while-broken
// generator).
func ppmdVectorDir(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	for {
		cand := filepath.Join(dir, "pact", "ppmd-vectors")
		if _, err := os.Stat(filepath.Join(cand, "intact.boom1b")); err == nil {
			return cand
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatalf("could not locate pact/ppmd-vectors from the working directory")
		}
		dir = parent
	}
}

func ppmdRead(t *testing.T, dir, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	return b
}

// The native library MUST be present and new enough in this build. Asserted
// hard (not assumed) so a missing/old library FAILS loudly rather than skipping
// green - PPMd Text has no pure-Go decoder, so an absent library is a real gap.
func TestPpmdTextNativeAvailable(t *testing.T) {
	if !NativeAvailable() {
		t.Fatal("native libboom_lz not linked into a cgo+boom_native build - PPMd Text cannot decode")
	}
	if got := NativeVersion(); got < PpmdTextMinFFIVersion {
		t.Fatalf("boom_ffi_version()=%d, need >= %d for PPMd Text (both methods + rc -3)", got, PpmdTextMinFFIVersion)
	}
}

// Both wire methods decode byte-exact to the same expected plaintext:
// intact.boom1b is method 0x01 (Ppmd8 var.I, order 6 / 16 MiB), intactH.boom1b
// is method 0x02 (Ppmd7 var.H, order 32 / 64 MiB). One binding, params-agnostic.
func TestPpmdTextNativeDecodesBothMethods(t *testing.T) {
	dir := ppmdVectorDir(t)
	expected := ppmdRead(t, dir, "intact.expected")

	cases := []struct {
		file   string
		method string
	}{
		{"intact.boom1b", "0x01 Ppmd8 var.I"},
		{"intactH.boom1b", "0x02 Ppmd7 var.H"},
	}
	for _, c := range cases {
		frame := ppmdRead(t, dir, c.file)
		out, err := PpmdTextDecodeNative(frame)
		if err != nil {
			t.Fatalf("%s (%s) decode failed: %v", c.file, c.method, err)
		}
		if len(out) != len(expected) {
			t.Fatalf("%s (%s): decoded %d bytes, expected %d", c.file, c.method, len(out), len(expected))
		}
		for i := range expected {
			if out[i] != expected[i] {
				t.Fatalf("%s (%s): byte %d differs: got 0x%02x want 0x%02x", c.file, c.method, i, out[i], expected[i])
			}
		}
		t.Logf("%s (%s): %d B frame -> %d B byte-exact", c.file, c.method, len(frame), len(out))
	}
}

// A decompression bomb is REFUSED with a typed amplification error, never a
// crash, never partial output, never an empty success. bomb.boom1b (method
// 0x01) trips the running input-tied budget; bombH.boom1b (method 0x02) trips
// the pre-allocation check on its lying varint length. Both surface rc -3 as
// ErrPpmdAmplification. A round-trip suite cannot see this class - it needs an
// adversarial frame whose declared size dwarfs its byte count.
func TestPpmdTextNativeRefusesBombs(t *testing.T) {
	dir := ppmdVectorDir(t)
	for _, file := range []string{"bomb.boom1b", "bombH.boom1b"} {
		frame := ppmdRead(t, dir, file)
		out, err := PpmdTextDecodeNative(frame)
		if err == nil {
			t.Fatalf("%s: expected refusal, got %d bytes", file, len(out))
		}
		if out != nil {
			t.Fatalf("%s: refused frame returned %d bytes of output (must be nil)", file, len(out))
		}
		if !errors.Is(err, ErrPpmdAmplification) {
			t.Fatalf("%s: expected ErrPpmdAmplification, got %v", file, err)
		}
		t.Logf("%s: refused as expected (%v)", file, err)
	}
}

// The initial output buffer is CLAMPED to the native decoder's input-tied
// budget min(256 MiB, inLen*256), so a tiny frame can never force a large
// pre-allocation before the native -3 refusal fires. Verifies the amplification
// cap bypass flagged in security review is closed.
func TestPpmdTextOutputBudgetIsClamped(t *testing.T) {
	// Small input: budget is inLen*256, never the raw len*32 guess unbounded.
	if got := ppmdOutputBudget(1000); got != 1000*ppmdRatioK {
		t.Fatalf("ppmdOutputBudget(1000) = %d, want %d", got, 1000*ppmdRatioK)
	}
	// Large input: capped at the 256 MiB hard cap, never inLen*256 unbounded.
	huge := 100 * 1024 * 1024 // 100 MiB frame -> inLen*256 would be 25 GiB
	if got := ppmdOutputBudget(huge); got != ppmdHardCapBytes {
		t.Fatalf("ppmdOutputBudget(%d) = %d, want the %d-byte hard cap", huge, got, ppmdHardCapBytes)
	}
	// At the crossover the budget is still the hard cap, never over it.
	if got := ppmdOutputBudget(ppmdHardCapBytes / ppmdRatioK); got != ppmdHardCapBytes {
		t.Fatalf("ppmdOutputBudget(crossover) = %d, want %d", got, ppmdHardCapBytes)
	}
	if got := ppmdOutputBudget(0); got != 0 {
		t.Fatalf("ppmdOutputBudget(0) = %d, want 0", got)
	}
}

// A non-0x1B BOOM frame is rejected by name as another format (native rc -2),
// never decoded as PPMd - the mirror-image dispatch bug of reading byte 5 alone.
func TestPpmdTextNativeRejectsOtherFormats(t *testing.T) {
	// A (version 0x02, flag 0x01) Text LZ-shaped header: valid magic, wrong flag.
	notPpmd := []byte{0x42, 0x4F, 0x4F, 0x4D, 0x02, 0x01, 0x00, 0x00, 0x00}
	_, err := PpmdTextDecodeNative(notPpmd)
	if err == nil {
		t.Fatal("expected a rejection for a non-0x1B frame")
	}
	var unsupported *UnsupportedFormatError
	if !errors.As(err, &unsupported) {
		t.Fatalf("expected *UnsupportedFormatError, got %v", err)
	}
}
