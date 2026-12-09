//go:build cgo && boom_native

// The committed removed / unknown dictId vectors through the REAL decode entry
// points (0x27 JSONPpmdDictDecodeNative, 0x29 JSONStructPpmdDecodeNative): a
// named refusal, no output, the inner reason intact through the 0x29 re-wrap.
// Run: CGO_ENABLED=1 go test -tags boom_native -run 'PpmdDictRefuseNative|StructPpmdRefuseDict' .
package boom

import (
	"testing"
)

func TestPpmdDictRefuseNative0x27(t *testing.T) {
	// FAIL, never skip: this row is supposed to prove the codec.
	if !JSONPpmdDictAvailable() {
		t.Fatalf("libboom_lz ffi %d < %d: flag 0x27 entry point unavailable", NativeVersion(), JsonPpmdDictMinFFIVersion)
	}
	ppmdRefuseRequireRegistry(t)
	out, err := JSONPpmdDictDecodeNative(ppmdRefuseRead(t, "json_ppmd_dict_removed_id4.boom"))
	ppmdRefuseAssert(t, "0x27 removed_id4 decode", out, err, 4, "flag 0x27", "removed before release", "2026-11-23")
	out, err = JSONPpmdDictDecodeNative(ppmdRefuseRead(t, "json_ppmd_dict_unknown_id99.boom"))
	ppmdRefuseAssert(t, "0x27 unknown_id99 decode", out, err, 99, "flag 0x27", "unknown")
}

func TestStructPpmdRefuseDictNative0x29(t *testing.T) {
	requireStructPpmd(t)
	ppmdRefuseRequireRegistry(t)
	out, err := JSONStructPpmdDecodeNative(ppmdRefuseRead(t, "json_struct_ppmd_removed_id4.boom"))
	ppmdRefuseAssert(t, "0x29 removed_id4 decode", out, err, 4, "flag 0x29", "removed before release", "2026-11-23")
	out, err = JSONStructPpmdDecodeNative(ppmdRefuseRead(t, "json_struct_ppmd_unknown_id99.boom"))
	ppmdRefuseAssert(t, "0x29 unknown_id99 decode", out, err, 99, "flag 0x29", "unknown")
}
