//go:build cgo && boom_native

// Structural PPMd (flag 0x29) decode via libboom_lz (CGO).
//
// Protocol (the one binding protocol shared by every language):
//  1. version-qualified header check (2,0x29);
//  2. boom_ffi_version() >= 11200;
//  3. boom_json_struct_ppmd_dict_id -> UNSIGNED 32-bit dictId, range-checked
//     before narrowing;
//  4. dict resolved with the 0x27 registry resolver (ppmdResolveDict);
//  5. PROBE decode with a NULL buffer: the C side charges the amplification
//     bound min(256 MiB, 1024 * payload) BEFORE reporting the needed size, so
//     nothing sized from the frame is allocated before the bound has acted;
//  6. allocate exactly `need`, decode again.
//
// FFI error surface:
//
//	rc  0   decoded; *out_len bytes written
//	rc -1   data error / CRC mismatch, OR capacity too small (*out_len = needed)
//	rc -2   not a (2,0x29) layout-1 frame, unknown layout, reserved transform bits
//	rc -3   a declared length or back-reference expansion breached the bound, or (ffi >= 13900, named by
//	        boom_primed_text_last_refusal) the primed-model memory cap / rebuild budget refused the decode
package boom

/*
#cgo CFLAGS: -I${SRCDIR}/../../plugins/native
#cgo LDFLAGS: -L${SRCDIR}/../../plugins/native -Wl,-rpath,${SRCDIR}/../../plugins/native -lboom_lz -lstdc++
#cgo linux LDFLAGS: -ldl
#include <dlfcn.h>
#include "boom_lz_ffi.h"

// The decode and the THREAD-LOCAL named reason of its -3 (boom_primed_text_last_refusal, ffi >= 13900, resolved at
// runtime so an older library still links) in ONE C call: a goroutine may move to another OS thread between two
// cgo calls, and the reason is cleared by every entry point.
typedef int (*boom_go_jsp_why_fn)(char*, unsigned int);
static int boom_go_jsp_decode_why(const unsigned char* fp, int fl, const unsigned char* dp, int dl,
                                  char* out, int cap, int* got, char* why, unsigned int whycap) {
	int rc = boom_json_struct_ppmd_decode(fp, fl, dp, dl, out, cap, got);
	why[0] = 0;
	if (rc == -3) {
		boom_go_jsp_why_fn f = (boom_go_jsp_why_fn)dlsym(RTLD_DEFAULT, "boom_primed_text_last_refusal");
		if (f) (void)f(why, whycap);
	}
	return rc;
}
*/
import "C"

import (
	"fmt"
	"unsafe"
)

// jsonStructPpmdMaxOut mirrors the C hard cap (256 MiB). A `need` above it can
// only come from a library that broke its own contract; refuse it rather than
// allocate.
const jsonStructPpmdMaxOut = 256 * 1024 * 1024

// JSONStructPpmdAvailable reports whether flag 0x29 is decodable: the native
// library is linked in AND exports the 0x29 entry points.
func JSONStructPpmdAvailable() bool { return NativeVersion() >= JsonStructPpmdMinFFIVersion }

// JSONStructPpmdDecodeNative decodes a structural PPMd frame (flag 0x29) back to
// the ORIGINAL body bytes. Every error names "flag 0x29".
func JSONStructPpmdDecodeNative(frame []byte) ([]byte, error) {
	if !IsJSONStructPpmdFrame(frame) {
		return nil, fmt.Errorf("boom: flag 0x29: not a (version 0x02, flag 0x29) structural PPMd frame")
	}
	if v := NativeVersion(); v < JsonStructPpmdMinFFIVersion {
		return nil, fmt.Errorf(
			"boom: flag 0x29 (structural PPMd) needs libboom_lz >= 1.12.0 "+
				"(boom_ffi_version() = %d); rebuild with: cd plugins/native && make", v)
	}
	if len(frame) > 0x7FFFFFFF {
		return nil, fmt.Errorf("boom: flag 0x29 frame of %d bytes exceeds the FFI int range", len(frame))
	}
	framePtr := (*C.uchar)(unsafe.Pointer(&frame[0]))
	frameLen := C.int(len(frame))

	var dictID C.uint
	switch rc := C.boom_json_struct_ppmd_dict_id(framePtr, frameLen, &dictID); rc {
	case 0:
	case -2:
		return nil, fmt.Errorf("boom: flag 0x29: not a (2,0x29) layout-1 frame (rc=-2)")
	case -1:
		return nil, fmt.Errorf("boom: flag 0x29 frame has a malformed header (rc=-1)")
	default:
		return nil, fmt.Errorf("boom: flag 0x29 dictId read failed (rc=%d)", int(rc))
	}
	// dictId is UNSIGNED 32-bit; check the range before narrowing to int so a
	// value >= 2^31 can never wrap negative on a 32-bit int platform.
	id := uint64(dictID)
	if id > 0x7FFFFFFF {
		return nil, fmt.Errorf("boom: flag 0x29 dictId %d is out of range; refusing", id)
	}
	dict, err := ppmdResolveDict(int(id))
	if err != nil {
		return nil, jsonStructPpmdWrapDictErr(err)
	}
	var dictPtr *C.uchar
	if len(dict) > 0 {
		dictPtr = (*C.uchar)(unsafe.Pointer(&dict[0]))
	}

	primedTextAdmitInit() // the decoder admission wait is shared by 0x28 / 0x27 / 0x29 (ffi >= 13900)
	why := make([]byte, 256)
	wp, wc := (*C.char)(unsafe.Pointer(&why[0])), C.uint(len(why))

	// PROBE: NULL buffer, capacity 0. Expected rc -1 with need > 0.
	var need C.int
	rc := C.boom_go_jsp_decode_why(framePtr, frameLen, dictPtr, C.int(len(dict)), nil, 0, &need, wp, wc)
	switch {
	case rc == -3:
		return nil, jsonStructPpmdRefusal("probe", why)
	case rc == -2:
		return nil, fmt.Errorf("boom: flag 0x29: libboom_lz rejected the frame (unknown layout or reserved transform bits, rc=-2)")
	case rc == -1 && need > 0:
		// size known; fall through to the real decode
	case rc == 0:
		// Only possible for an empty original, which no encoder emits.
		return nil, fmt.Errorf("boom: flag 0x29 probe returned an empty document; malformed frame")
	default:
		return nil, fmt.Errorf("boom: flag 0x29 corrupt frame / data error (probe rc=%d, need=%d)", int(rc), int(need))
	}
	if int(need) > jsonStructPpmdMaxOut {
		return nil, jsonStructPpmdBombErr()
	}

	out := make([]byte, int(need))
	var n C.int
	rc = C.boom_go_jsp_decode_why(framePtr, frameLen, dictPtr, C.int(len(dict)),
		(*C.char)(unsafe.Pointer(&out[0])), need, &n, wp, wc)
	switch rc {
	case 0:
		if n < 0 || n > need {
			return nil, fmt.Errorf("boom: flag 0x29 decoder reported an impossible length %d (capacity %d)", int(n), int(need))
		}
		return out[:int(n)], nil
	case -2:
		return nil, fmt.Errorf("boom: flag 0x29: libboom_lz rejected the frame (rc=-2)")
	case -3:
		return nil, jsonStructPpmdRefusal("decode", why)
	default:
		return nil, fmt.Errorf("boom: flag 0x29 corrupt frame / CRC mismatch (rc=%d)", int(rc))
	}
}

// jsonStructPpmdRefusal reports a decoder -3 by the library's named reason (ffi >= 13900): the primed-model memory
// cap / rebuild budget as a *PrimedModelBudgetError, an empty reason (a frame-declared limit) as the bomb text.
func jsonStructPpmdRefusal(stage string, why []byte) error {
	if err := primedModelBudgetErr("flag 0x29", -3, stage, why); err != nil {
		return err
	}
	return jsonStructPpmdBombErr()
}

func jsonStructPpmdBombErr() error {
	return fmt.Errorf(
		"boom: flag 0x29 declared length or back-reference expansion exceeds the " +
			"decompression-amplification bound min(256 MiB, 1024 * payload bytes); " +
			"refusing a decompression bomb (rc=-3)")
}
