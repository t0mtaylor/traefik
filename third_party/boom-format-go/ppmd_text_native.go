//go:build cgo && boom_native

// Package boom - PPMd Text (flag 0x1B) DECODE via the C++ BOOM codec (libboom_lz).
//
// PPMd Text is a separate codec routed only for large JavaScript and HTML (opt-in,
// OFF BY DEFAULT) and measured against brotli - see
// docs/plans/BOOM-PPMD-TEXT-WIRE-2026-11-10.md. The FROZEN wire is:
//
//	"BOOM" 0x02 0x1B  method  params  <body>
//	  method 0x01 -> Ppmd8 var.I stream to its EndMarker (no stored length)
//	  method 0x02 -> LEB128 uncompressed length, then a Ppmd7 var.H stream
//	  params = (order << 2) | memCode  (6-bit order 2..63, 2-bit memCode -> 16/32/64/128 MiB)
//
// There is NO pure-Go PPMd decoder: this binding forwards the whole frame to
// boom_ppmd_text_decode_frame, which dispatches on the method byte and applies the
// decompression-amplification bound (min(256 MiB, streamBytes*256)) internally.
// The binding is therefore params-agnostic - it does not parse method/params at all.
//
// BUILD TAG: `cgo && boom_native` (opt-in), mirroring text_lz_native.go; the DEFAULT
// pure-Go build gets the stub in ppmd_text_native_stub.go.
package boom

/*
#include "boom_lz_ffi.h"
*/
import "C"

import (
	"errors"
	"fmt"
	"math"
	"unsafe"
)

// PpmdTextMinFFIVersion is the boom_ffi_version() at which
// boom_ppmd_text_decode_frame handles BOTH method bytes (0x01 var.I and 0x02
// var.H) and reports the amplification bound as the distinct code -3. Gate on it
// before NAMING a -3: an older library either lacks the export or folds the
// bound into -1, so one returning -3 while reporting an older version does not
// match itself.
const PpmdTextMinFFIVersion = 12000

// ppmdHardCapBytes and ppmdRatioK mirror the native decoder's output budget
// exactly (boom_lz_ffi.cpp: min(256 MiB, in_len*256)). The binding allocates no
// buffer larger than this bound - neither the initial guess nor any regrow - so a
// tiny crafted frame can never drive a large Go allocation before the native
// decoder's own -3 refusal fires. 256 MiB fits an int on every target Go builds
// for here (it is well under math.MaxInt32).
const (
	ppmdHardCapBytes = 256 * 1024 * 1024 // 256 MiB, the native hard cap
	ppmdRatioK       = 256               // per-input-byte output budget, native K
)

// ErrPpmdAmplification is the typed error for a PPMd Text frame refused by the
// decompression-amplification bound (native rc -3): a declared length, or the
// decoder's input-tied work budget, was exceeded on a WELL-FORMED frame. It is a
// bounds refusal, NOT corruption - errors.Is(err, ErrPpmdAmplification) separates
// the two, which a bare error message cannot.
var ErrPpmdAmplification = errors.New("boom: PPMd Text frame exceeded the decompression-amplification bound")

// ErrPpmdIntegrity is returned (wrapped) when a PPMd Text method 0x03 / 0x04 frame decodes but
// fails its CRC-32 (libboom_lz rc -5, ffi >= 12900): the frame is corrupt, not merely unusual.
var ErrPpmdIntegrity = errors.New("boom: PPMd Text integrity check failed (CRC-32)")

// PpmdTextDecodeNative decodes a BOOM PPMd Text frame (version 0x02, flag 0x1B)
// back to the original text bytes with libboom_lz.
//
// Returns an *UnsupportedFormatError (native rc -2) when the bytes are not a
// (v2, 0x1B) frame, ErrPpmdAmplification (rc -3) when the amplification bound
// refuses the frame, and a plain error when the stream is corrupt or truncated
// (rc -1 with no larger size requested). Never returns raw bytes for a frame it
// did not decode, and never a nil error with nil bytes.
func PpmdTextDecodeNative(data []byte) ([]byte, error) {
	if len(data) < 8 {
		return nil, ErrBufferTooShort
	}
	if !IsValidBoom(data) {
		return nil, ErrInvalidMagic
	}
	if SniffFormat(data) != FormatPpmdText {
		return nil, &UnsupportedFormatError{Format: SniffFormat(data), Reason: "not a PPMd Text (version 0x02, flag 0x1B) frame"}
	}
	if NativeVersion() < PpmdTextMinFFIVersion {
		return nil, fmt.Errorf("boom: PPMd Text decode needs libboom_lz boom_ffi_version() >= %d (found %d) - rebuild with: cd plugins/native && make",
			PpmdTextMinFFIVersion, NativeVersion())
	}
	// data_len crosses the FFI as a C.int; a frame larger than math.MaxInt32
	// would wrap negative and sail past the library's bounds checks.
	if len(data) > math.MaxInt32 {
		return nil, fmt.Errorf("boom: PPMd Text frame of %d bytes exceeds the %d-byte FFI limit", len(data), math.MaxInt32)
	}

	// var.I carries no output length, so the exact decoded size is unknown until
	// the library reports it. The initial guess is CLAMPED to the SAME input-tied
	// output budget the native decoder enforces - min(256 MiB, in_len*256) - so a
	// tiny crafted frame cannot force a large pre-allocation here before the
	// native -3 refusal fires. 32x the frame is well under the 256x bound and over
	// 10x the largest real PPMd text ratio, so honest frames never regrow.
	budget := ppmdOutputBudget(len(data))
	capacity := len(data)*32 + 64
	if capacity > budget {
		capacity = budget
	}
	if capacity < 64 {
		capacity = 64
	}
	for attempt := 0; attempt < 3; attempt++ {
		out := make([]byte, capacity)
		var outLen C.int
		rc := C.boom_ppmd_text_decode_frame(
			(*C.uchar)(unsafe.Pointer(&data[0])),
			C.int(len(data)),
			(*C.char)(unsafe.Pointer(&out[0])),
			C.int(capacity),
			&outLen,
		)
		switch rc {
		case 0:
			return out[:outLen], nil
		case -1:
			if int(outLen) > capacity {
				// Buffer too small: out_len carries the required size. That size
				// crosses the FFI from the frame, so it is CHECKED against the
				// 256 MiB hard cap BEFORE allocating - a regrow can never exceed
				// what the native decoder would itself refuse.
				if int(outLen) > ppmdHardCapBytes {
					return nil, fmt.Errorf("%w (library asked for %d bytes, over the %d-byte hard cap, on %d input bytes)",
						ErrPpmdAmplification, int(outLen), ppmdHardCapBytes, len(data))
				}
				capacity = int(outLen)
				continue
			}
			return nil, fmt.Errorf("boom: native boom_ppmd_text_decode failed (corrupt or truncated PPMd Text input)")
		case -2:
			return nil, &UnsupportedFormatError{Format: FormatPpmdText, Reason: "boom_ppmd_text_decode rejected the input as another format"}
		case -3:
			return nil, fmt.Errorf("%w (rc=-3, declared length or work budget, on %d input bytes)", ErrPpmdAmplification, len(data))
		case -5:
			return nil, fmt.Errorf("%w (rc=-5): the frame decoded, but not to the bytes that were encoded - a corrupted frame, refused", ErrPpmdIntegrity)
		default:
			return nil, fmt.Errorf("boom: native boom_ppmd_text_decode returned %d", int(rc))
		}
	}
	return nil, fmt.Errorf("boom: native boom_ppmd_text_decode could not size its output buffer in 3 attempts")
}

// ppmdOutputBudget is the native decoder's input-tied output ceiling,
// min(256 MiB, inLen*256), computed without overflowing int. inLen is already
// known to be <= math.MaxInt32 at the call site.
func ppmdOutputBudget(inLen int) int {
	if inLen >= ppmdHardCapBytes/ppmdRatioK {
		return ppmdHardCapBytes // inLen*256 would reach or exceed the hard cap
	}
	return inLen * ppmdRatioK
}

// PpmdTextDecodeNativeString is PpmdTextDecodeNative returning a UTF-8 string.
func PpmdTextDecodeNativeString(data []byte) (string, error) {
	out, err := PpmdTextDecodeNative(data)
	if err != nil {
		return "", err
	}
	return string(out), nil
}

// ─── ENCODE side (2026-11-17, the Go server/proxy family) ────────────────────────────────────

// PpmdTextServerOrder is the PPMd var.H order every server module encodes 0x1B with (nginx calls
// boom_ppmd_encode(..., 32, ...); src/text-ppmd.ts defaults var.H to 32).
const PpmdTextServerOrder = 32

// PpmdTextEncodeMinFFIVersion: boom_ppmd_text_encode_bounded, boom_ppmd_memcode_for and the
// boom_ppmd_gate_* fleet policy.
const PpmdTextEncodeMinFFIVersion = 12000

// ErrPpmdTextDeclined: no 0x1B frame smaller than maxStream (the store guard). Send a fallback.
var ErrPpmdTextDeclined = errors.New("boom: flag 0x1B encoder declined: no frame within the store guard")

// ErrPpmdTextBusy: the per-process PPMd gate (libboom_lz boom_ppmd_gate_try_acquire, default 2
// in flight) is full, so this encode was SHED rather than queued - concurrent model arenas would
// otherwise sum into an OOM. Send a fallback; counted as a busy fallback by the caller.
var ErrPpmdTextBusy = errors.New("boom: flag 0x1B encode shed: the per-process PPMd gate is full")

// PpmdTextEncodeBoundedNative encodes body as a PPMd Text frame (flag 0x1B, method var.H, order
// PpmdTextServerOrder) with the FLEET's shared inline-encode DoS policy, exactly as nginx does:
// the model arena scaled to the body (boom_ppmd_memcode_for), the per-process gate, and an
// ABORT-EARLY ceiling: the encoder stops as soon as the stream would reach maxStream (pass the
// store-guard length, i.e. the body length). The frame is byte-identical to
// boom_ppmd_text_encode whenever it completes.
func PpmdTextEncodeBoundedNative(body []byte, maxStream int) ([]byte, error) {
	if v := NativeVersion(); v < PpmdTextEncodeMinFFIVersion {
		return nil, fmt.Errorf("boom: flag 0x1B encode needs libboom_lz ffi >= %d (boom_ffi_version() = %d); "+
			"rebuild with: cd plugins/native && make", PpmdTextEncodeMinFFIVersion, v)
	}
	if len(body) == 0 || len(body) > 0x7FFFFFFF || maxStream <= 0 || maxStream > 0x7FFFFFFF {
		return nil, fmt.Errorf("boom: flag 0x1B encode: body %d B / maxStream %d out of range", len(body), maxStream)
	}
	memCode := C.boom_ppmd_memcode_for(C.int(len(body)))
	if C.boom_ppmd_gate_try_acquire() == 0 {
		return nil, ErrPpmdTextBusy
	}
	defer C.boom_ppmd_gate_release()
	out := make([]byte, maxStream)
	var got C.int
	rc := C.boom_ppmd_text_encode_bounded(0x02, C.int(PpmdTextServerOrder), memCode,
		(*C.uchar)(unsafe.Pointer(&body[0])), C.int(len(body)), C.int(maxStream),
		(*C.uchar)(unsafe.Pointer(&out[0])), C.int(len(out)), &got)
	switch {
	case rc == 0 && got > 0 && int(got) <= len(out):
		return out[:int(got)], nil
	case rc == -1:
		// the abort-early ceiling (out_len 0) or a frame larger than the buffer (out_len = needed):
		// either way no frame within the store guard
		return nil, ErrPpmdTextDeclined
	default:
		return nil, fmt.Errorf("boom: flag 0x1B encode failed (rc=%d)", int(rc))
	}
}

// ppmdMemCodeFor is the fleet policy's model-arena choice for a body of n bytes (tests compare
// against the JS reference encoded with the SAME memCode: the frame's params byte records it).
func ppmdMemCodeFor(n int) int { return int(C.boom_ppmd_memcode_for(C.int(n))) }
