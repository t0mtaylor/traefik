//go:build cgo && boom_native

package boom

import (
	"errors"
	"os"
	"strings"
	"testing"
)

// A -3 is reported by the library's NAMED reason (ffi >= 13900): a memory-cap or rebuild-budget refusal is
// ErrPrimedTextMemoryCap and never reads like a hostile frame; an empty reason is a frame-declared limit.
func TestPrimedTextRefusalReasonIsSplit(t *testing.T) {
	cap := primedTextErrWhy(-3, "decode", []byte("flag 0x28 dictId 3: its primed model needs ~2 MiB, above this host's primed-model memory cap of 64 MiB; refusing by name\x00"))
	if !errors.Is(cap, ErrPrimedTextMemoryCap) || strings.Contains(cap.Error(), "bomb") {
		t.Fatalf("memory-cap refusal reported as %q", cap)
	}
	rb := primedTextErrWhy(-3, "decode", []byte("flag 0x28: primed-model rebuild budget exhausted\x00"))
	if !errors.Is(rb, ErrPrimedTextMemoryCap) {
		t.Fatalf("rebuild-budget refusal reported as %q", rb)
	}
	bomb := primedTextErrWhy(-3, "decode", []byte{0})
	if errors.Is(bomb, ErrPrimedTextMemoryCap) || !strings.Contains(bomb.Error(), "decompression bomb") {
		t.Fatalf("frame-declared limit reported as %q", bomb)
	}
	other := primedTextErrWhy(-1, "decode", []byte("primed-model memory cap\x00"))
	if errors.Is(other, ErrPrimedTextMemoryCap) {
		t.Fatalf("a non -3 code must never be a memory-cap refusal: %q", other)
	}
}

// The opt-in reaches the library (mutant-checked): on ffi >= 13900 (and no BOOM_PRIMED_ADMIT_WAIT_MS) the effective wait after a
// decode is PrimedTextAdmitWaitMs. Before 13900 there is nothing to set.
func TestPrimedTextAdmitWaitOptIn(t *testing.T) {
	requirePrimedText(t)
	if NativeVersion() < PrimedTextAdmitWaitMinFFIVersion {
		t.Skipf("libboom_lz ffi %d < %d: no admission wait in this library", NativeVersion(), PrimedTextAdmitWaitMinFFIVersion)
	}
	if _, set := os.LookupEnv("BOOM_PRIMED_ADMIT_WAIT_MS"); set {
		t.Skip("BOOM_PRIMED_ADMIT_WAIT_MS is set: the operator's value wins by design")
	}
	primedTextAdmitInit()
	// The MUTANT (-tags boom_mut_no_admit_wait) skips the opt-in and must FAIL here.
	got, want := primedTextAdmitWaitEffective(), PrimedTextAdmitWaitMs
	if got != want {
		t.Fatalf("effective admission wait %d ms, want %d", got, want)
	}
}
