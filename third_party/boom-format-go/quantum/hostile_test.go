package quantum

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// Decompression-amplification vectors (pact/quantum-vectors/hostile, see make.sh there).
// The pure-Go decoder must REFUSE both, and must do so WITHOUT first allocating anything
// sized by the frame: a "grow until done" decode (no Frame_Content_Size) or an allocation of
// the DECLARED size both let a few bytes of input drive gigabytes of memory.
func TestHostileZstdFramesRefusedBeforeAllocating(t *testing.T) {
	dir := filepath.Join("..", "..", "..", "pact", "quantum-vectors", "hostile")
	// xform_jsonh.qbin passes the ZSTD stage (intermediate within the K x budget) but expands past
	// the budget in the POST-ZSTD JSONH transform - the bound the ZSTD-stage check cannot see.
	// window_256m.qbin declares a 256 MiB sliding window from 11 bytes: a decoder that honours
	// the declared window allocates a 256 MiB buffer even though the output is tiny.
	for _, name := range []string{"nofcs_512m.qbin", "fcs_512m.qbin", "xform_jsonh.qbin", "window_256m.qbin"} {
		payload, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		var before, after runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&before)
		out, derr := Decompress(payload)
		runtime.ReadMemStats(&after)
		allocated := after.TotalAlloc - before.TotalAlloc
		if derr == nil {
			t.Fatalf("%s: a %d-byte hostile payload decoded to %d bytes (allocated %d MiB); it must be refused",
				name, len(payload), len(out), allocated>>20)
		}
		if !strings.Contains(derr.Error(), "amplification") {
			t.Fatalf("%s: refused, but not by the amplification bound: %v", name, derr)
		}
		// TotalAlloc is CUMULATIVE and includes klauspost's internal window/history scratch
		// (a few MiB even for a tiny frame), so the ceiling is max(8 x budget, 64 MiB): tight
		// for the big bombs, with a floor that tolerates decoder scratch for a small frame.
		// This stays load-bearing - the real bombs allocated 512 MiB (fcs/xform output) to
		// 3,112 MiB (nofcs) on the pre-fix code, an order of magnitude past 64 MiB.
		limit := 8 * zstdBudget(len(payload))
		if limit < 64<<20 {
			limit = 64 << 20
		}
		if allocated > limit {
			t.Fatalf("%s: refused only after allocating %d MiB, past the %d MiB ceiling (bound not charged before allocation)",
				name, allocated>>20, limit>>20)
		}
		t.Logf("%s (%d B) refused after %d KiB allocated: %v", name, len(payload), allocated>>10, derr)
	}
}
