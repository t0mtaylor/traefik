//go:build cgo && boom_native

// BOOM Micro via libboom_lz (CGO) - the sub-2 KB JSON codec.
//
// The C++ port behind these three entry points is BYTE-IDENTICAL to the
// JavaScript reference (src/micro) and the Python port over all 156 files of
// benchmarks/micro-json/corpus. That identity - not round-trip success - is the
// conformance gate, and it is what makes this an FFI binding worth having:
// unlike boom_css_micro_encode, whose exhaustive LZ search deliberately
// diverges from the JS encoder, boom_micro_encode produces the same bytes as
// every other implementation, so Go can both PRODUCE and CONSUME Micro.
//
// Build tag `cgo && boom_native`, exactly as text_lz_native.go: the DEFAULT
// build of this package is pure Go with no cgo, so a bare
// `go get github.com/t0mtaylor/boom-format-go` works on a stock toolchain.
// See micro_native_stub.go for the complement.
//
// ## FFI error surface
//
//	rc  0   decoded; *out_len bytes written
//	rc -1   DAMAGED frame (length or checksum mismatch), OR the output buffer
//	        was too small (then *out_len carries the size needed) - the two are
//	        told apart by comparing *out_len against the capacity, exactly as
//	        every other decoder here
//	rc -2   byte 0 is not a BOOM Micro v1 header. INCLUDES 0xB2, a future
//	        version: the library compares the WHOLE header byte, so a frame
//	        this build cannot read is reported as "not this format" rather than
//	        mis-decoded as v1
//	rc -3   a declared LIMIT: the declared length, the varint length, or the
//	        decode work budget. The decoder stopped early ON PURPOSE
//
// -3 arrived in libboom_lz 1.7.0 (boom_ffi_version() == 10700). Before it the
// library folded every C++ exception into -1, so MicroLimitError - which
// pact/micro-vectors/MANIFEST.json requires to surface by error NAME - was
// indistinguishable at the ABI from a checksum mismatch, and the work-budget
// vectors could only be reported as the *MicroIntegrityError superclass.
//
// That is fixed, and this binding names all three limit conditions. It still
// runs correctly against 10600: -3 simply never arrives there, and the -1 arm
// keeps its old, weaker wording (see MicroNamesLimits). A binding compiled
// against 10700 must NOT assume it is talking to 10700.
//
// The header pre-validation in micro.go is NOT made redundant by -3 and must
// not be removed. It is what lets the first decode buffer be sized from the
// bytes actually RECEIVED: work_budget_lying_length declares 2^31-1 from a
// 17-byte frame, and a decoder that sized on the declared length would perform
// a 2 GB allocation before the work budget ever got to act.
package boom

/*
#include "boom_lz_ffi.h"
*/
import "C"

import (
	"fmt"
	"unsafe"
)

// MicroAvailable reports whether BOOM Micro is reachable: the native library is
// linked in AND its boom_ffi_version() is at least 1.6.0, where the three
// boom_micro_* exports were added.
func MicroAvailable() bool { return NativeVersion() >= MicroMinFFIVersion }

// MicroNamesLimits reports whether the linked libboom_lz distinguishes a
// declared limit (rc -3) from a damaged frame (rc -1), i.e. whether
// *MicroLimitError can be raised for the work budget as well as for the two
// conditions micro.go validates from the frame header.
//
// False against libboom_lz 1.6.0, where a spent work budget arrives as -1 and
// is reported as the *MicroIntegrityError superclass: weaker, never wrong.
func MicroNamesLimits() bool { return NativeVersion() >= MicroLimitNamingFFIVersion }

// MicroMaxSize returns the largest BOOM Micro frame boom_micro_encode can
// produce for an input of inputLen bytes. The STORED form is the ceiling
// (header + up to 5 LEB128 groups + 3-byte checksum + the payload verbatim),
// so the encoder never expands an input by more than 9 bytes.
func MicroMaxSize(inputLen int) int {
	return int(C.boom_micro_max_size(C.int(inputLen)))
}

// MicroEncodeNative encodes JSON text as a BOOM Micro frame - byte-identical to
// the JavaScript reference microEncode() and to the Python and C++ ports.
//
// The encoder never fails on well-formed arguments: input it cannot code (not
// JSON, nesting over 64, whitespace no layout reproduces) falls back to the
// stored form, so the result is at most len(json)+9 bytes and always a valid
// frame.
func MicroEncodeNative(json []byte) ([]byte, error) {
	if len(json) == 0 {
		return nil, &MicroIntegrityError{Msg: "micro_encode: empty input"}
	}
	if err := microRequire("micro_encode"); err != nil {
		return nil, err
	}
	capacity := MicroMaxSize(len(json))
	if capacity <= 0 {
		return nil, fmt.Errorf("boom: boom_micro_max_size(%d) returned %d", len(json), capacity)
	}
	out := make([]byte, capacity)
	var outLen C.int
	rc := C.boom_micro_encode(
		(*C.char)(unsafe.Pointer(&json[0])),
		C.int(len(json)),
		(*C.uchar)(unsafe.Pointer(&out[0])),
		C.int(capacity),
		&outLen,
	)
	switch rc {
	case 0:
		return out[:outLen], nil
	case -2:
		return nil, &MicroLimitError{Msg: fmt.Sprintf(
			"micro: input of %d bytes is longer than a frame can declare (%d, MICRO_MAX_LENGTH)",
			len(json), MicroMaxLength)}
	default:
		return nil, fmt.Errorf("boom: boom_micro_encode failed (rc=%d) on %d bytes", int(rc), len(json))
	}
}

// MicroEncodeNativeText is MicroEncodeNative on a string.
func MicroEncodeNativeText(json string) ([]byte, error) {
	return MicroEncodeNative([]byte(json))
}

// MicroDecodeNative decodes a BOOM Micro frame back to the original JSON bytes.
//
// The frame header is validated here first (see microDeclaredLength), which
// both sizes the output buffer EXACTLY - no growth retry on a well-formed
// frame - and raises *MicroLimitError by name for the two limit classes the
// FFI cannot distinguish. A damaged frame yields *MicroIntegrityError and
// NOTHING is returned: never partially decoded data.
func MicroDecodeNative(data []byte) ([]byte, error) {
	declared, err := microDeclaredLength(data)
	if err != nil {
		return nil, err
	}
	if err := microRequire("micro_decode"); err != nil {
		return nil, err
	}

	// Buffer sizing MUST NOT trust the declared length on its own. A 17-byte
	// hostile frame may declare 2^31-1, and allocating that up front would hand
	// an attacker a 2 GB allocation BEFORE the decoder's work budget - the very
	// thing the budget exists to prevent - can stop them. So the first attempt
	// is bounded by the bytes actually transmitted, in the same spirit as the
	// budget's payload term; if a legitimate frame needs more, rc=-1 carries
	// the exact size and the second attempt allocates precisely that.
	//
	// 64x the frame is ~1.3x the most compressible real payload in the corpus
	// (48x, httplive_css_large.headers.json), so honest frames never retry.
	capacity := declared
	if bound := microDecodeCapacityBound(len(data)); capacity > bound {
		capacity = bound
	}
	if capacity < 1 {
		capacity = 1 // the FFI rejects out_capacity <= 0 outright
	}
	for attempt := 0; attempt < 2; attempt++ {
		out := make([]byte, capacity)
		var outLen C.int
		rc := C.boom_micro_decode(
			(*C.uchar)(unsafe.Pointer(&data[0])),
			C.int(len(data)),
			(*C.char)(unsafe.Pointer(&out[0])),
			C.int(capacity),
			&outLen,
		)
		switch rc {
		case 0:
			return out[:outLen], nil
		case -2:
			return nil, &MicroFormatError{Byte: data[0], HasByte: true,
				Reason: "boom_micro_decode reports these bytes are not a BOOM Micro v1 frame (rc=-2)"}
		case -3:
			// A declared limit. The decoder stopped early ON PURPOSE, which is
			// a different diagnosis from "damaged in transit" - so it gets the
			// name MANIFEST.json asks for rather than the superclass.
			return nil, &MicroLimitError{Msg: fmt.Sprintf(
				"micro: frame of %d bytes declaring %d original bytes exceeded a decode limit "+
					"(the work budget implied by the declared length and the coded body); "+
					"the decoder stopped early on purpose",
				len(data), declared)}
		case -1:
			if int(outLen) > capacity {
				capacity = int(outLen)
				continue
			}
			// rc=-1 with no size request: the frame is DAMAGED. Against
			// libboom_lz >= 1.7.0 a limit would have come back as -3, so the
			// work budget is ruled out; against 10600 it is not, and the
			// wording stays honest about that rather than claiming a
			// certainty the ABI did not give us.
			cause := "length/checksum mismatch, or the decode work budget was spent"
			if MicroNamesLimits() {
				cause = "length or checksum mismatch"
			}
			return nil, &MicroIntegrityError{Msg: fmt.Sprintf(
				"micro: frame of %d bytes declaring %d original bytes failed to decode (%s)",
				len(data), declared, cause)}
		default:
			return nil, fmt.Errorf("boom: boom_micro_decode returned %d", int(rc))
		}
	}
	return nil, fmt.Errorf("boom: boom_micro_decode could not size its output buffer")
}

// MicroDecodeNativeText is MicroDecodeNative returning the JSON as a string.
func MicroDecodeNativeText(data []byte) (string, error) {
	out, err := MicroDecodeNative(data)
	if err != nil {
		return "", err
	}
	return string(out), nil
}

// microRequire reports an actionable error when the linked libboom_lz predates
// the boom_micro_* exports, rather than letting the loader fail at call time.
func microRequire(op string) error {
	if v := NativeVersion(); v < MicroMinFFIVersion {
		return fmt.Errorf(
			"boom: %s needs libboom_lz >= 1.6.0 for the boom_micro_* exports "+
				"(boom_ffi_version() = %d); rebuild with: cd plugins/native && make", op, v)
	}
	return nil
}

// microDecodeCapacityBound caps the FIRST decode buffer at a multiple of the
// bytes actually received, so a lying declared length cannot force a large
// allocation. Not a limit on what can be decoded: the library reports the size
// it needs and the caller allocates exactly that on the retry.
func microDecodeCapacityBound(frameLen int) int {
	const perFrameByte = 64
	bound := 64 * 1024
	if frameLen > 0 && frameLen < (1<<31-1)/perFrameByte {
		if scaled := frameLen * perFrameByte; scaled > bound {
			bound = scaled
		}
	}
	return bound
}
