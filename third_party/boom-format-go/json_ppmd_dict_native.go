//go:build cgo && boom_native

// Dict-primed PPMd (flag 0x27) decode via libboom_lz (CGO).
//
// Reaches the shared entry point boom_json_ppmd_dict_decode (ffi >= 11100) -
// the same engine the fleet ships for flag 0x1B, warmed with the preset
// dictionary resolved in json_ppmd_dict.go. The build tag mirrors
// text_lz_native.go / micro_native.go: the DEFAULT build is pure Go with no
// cgo, so 0x27 decode is opt-in with `-tags boom_native` (see the stub).
//
// FFI error surface:
//
//	rc  0   decoded; *out_len bytes written
//	rc -1   data error, OR the output buffer was too small (*out_len = needed)
//	rc -2   not a (version 0x02, flag 0x27) frame
//	rc -3   a declared LIMIT (the decompression-amplification bound) was breached, or (ffi >= 13900, named by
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
typedef int (*boom_go_jpd_why_fn)(char*, unsigned int);
static int boom_go_jpd_decode_why(const unsigned char* fp, int fl, const unsigned char* dp, int dl,
                                  char* out, int cap, int* got, char* why, unsigned int whycap) {
	int rc = boom_json_ppmd_dict_decode(fp, fl, dp, dl, out, cap, got);
	why[0] = 0;
	if (rc == -3) {
		boom_go_jpd_why_fn f = (boom_go_jpd_why_fn)dlsym(RTLD_DEFAULT, "boom_primed_text_last_refusal");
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

// JSONPpmdDictAvailable reports whether flag 0x27 is decodable: the native
// library is linked in AND boom_ffi_version() exports boom_json_ppmd_dict_decode.
func JSONPpmdDictAvailable() bool { return NativeVersion() >= JsonPpmdDictMinFFIVersion }

// JSONPpmdDictDecodeNative decodes a dict-primed PPMd frame (flag 0x27) back to
// the ORIGINAL JSON bytes. The dictId is resolved to preset bytes and the
// amplification bound is charged in json_ppmd_dict.go before this call; an
// unknown dictId never reaches the C decoder.
func JSONPpmdDictDecodeNative(frame []byte) ([]byte, error) {
	if v := NativeVersion(); v < JsonPpmdDictMinFFIVersion {
		return nil, fmt.Errorf(
			"boom: flag 0x27 (dict-primed PPMd) needs libboom_lz >= 1.11.0 for boom_json_ppmd_dict_decode "+
				"(boom_ffi_version() = %d); rebuild with: cd plugins/native && make", v)
	}
	dict, outLen, err := ppmdDictParse(frame)
	if err != nil {
		return nil, err
	}

	primedTextAdmitInit() // the decoder admission wait is shared by 0x28 / 0x27 / 0x29 (ffi >= 13900)
	out := make([]byte, outLen)
	var n C.int
	var dictPtr *C.uchar
	if len(dict) > 0 {
		dictPtr = (*C.uchar)(unsafe.Pointer(&dict[0]))
	}
	why := make([]byte, 256)
	rc := C.boom_go_jpd_decode_why(
		(*C.uchar)(unsafe.Pointer(&frame[0])),
		C.int(len(frame)),
		dictPtr,
		C.int(len(dict)),
		(*C.char)(unsafe.Pointer(&out[0])),
		C.int(outLen),
		&n,
		(*C.char)(unsafe.Pointer(&why[0])),
		C.uint(len(why)),
	)
	switch rc {
	case 0:
		return out[:int(n)], nil
	case -2:
		return nil, fmt.Errorf("boom: libboom_lz rejected the frame as not flag 0x27 (rc=-2)")
	case -3:
		if err := primedModelBudgetErr("flag 0x27", int(rc), "decode", why); err != nil {
			return nil, err
		}
		return nil, fmt.Errorf(
			"boom: flag 0x27 declared output exceeds the decompression-amplification bound " +
				"min(256 MiB, 1024 * payload bytes); refusing a decompression bomb (rc=-3)")
	default:
		return nil, fmt.Errorf("boom: flag 0x27 decode failed (rc=%d)", int(rc))
	}
}
