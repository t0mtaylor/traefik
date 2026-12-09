//go:build cgo && boom_native

// BOOM Columnar-E decode via libboom_lz (CGO).
//
// One entry point, boom_columnar_entropy_decode (ffi >= 13800), byte-identical
// to the JS reference on pact/columnar-entropy-vectors/vectors.json.
//
// ## FFI error surface
//
//	rc  0   decoded; *out_len bytes written
//	rc -1   DAMAGED frame, OR the output buffer was too small (then *out_len
//	        carries the size needed - told apart by comparing it with the capacity)
//	rc -2   byte 0 is not 0xC1/0xC9 (0xC0 reserved, 0xC2..0xCF future): not this format
//	rc -3   a declared LIMIT, an input-tied bound, or the work budget
//
// The library writes nothing on error, so nothing partial is ever returned.
//
// Build tag `cgo && boom_native`, exactly as micro_native.go; the complement is
// columnar_entropy_native_stub.go.
package boom

/*
#include "boom_lz_ffi.h"
*/
import "C"

import (
	"fmt"
	"unsafe"
)

// ColumnarEntropyAvailable reports whether the linked libboom_lz exports
// boom_columnar_entropy_decode (boom_ffi_version() >= 13800).
func ColumnarEntropyAvailable() bool { return NativeVersion() >= ColumnarEntropyMinFFIVersion }

// columnarEntropyMaxOutput is the decoder's own hard cap on a declared length
// (COLE_MAX_LENGTH, 64 MiB). The library refuses anything larger with -3, so a
// size request above it can only be a library defect, never a reason to allocate.
const columnarEntropyMaxOutput = 64 << 20

// ColumnarEntropyDecode decodes a BOOM Columnar-E frame to its minified JSON
// bytes, VERBATIM. Errors:
//
//	*ColumnarEntropyFormatError     not 0xC1/0xC9 (incl. reserved 0xC0, future 0xC2..0xCF)
//	*ColumnarEntropyLimitError      declared limit / input-tied bound / work budget (rc -3)
//	*ColumnarEntropyIntegrityError  damaged frame (rc -1)
//	error wrapping *NativeRequiredError  libboom_lz older than 13800
func ColumnarEntropyDecode(data []byte) ([]byte, error) {
	if err := columnarEntropyCheckHeader(data); err != nil {
		return nil, err
	}
	if v := NativeVersion(); v < ColumnarEntropyMinFFIVersion {
		return nil, columnarEntropyNativeRequired(v)
	}

	// The first buffer is sized from the bytes RECEIVED, never from the length
	// the frame declares. The decoder guarantees declared <= 256 x frame bytes,
	// so 256x always suffices, but allocating that up front for a large frame is
	// wasteful; 16x (floor 64 KiB) covers real columnar JSON, and a larger
	// legitimate document is retried once at exactly the size the library asks for.
	return columnarEntropyDecodeCap(data, columnarEntropyFirstCapacity(len(data)))
}

// columnarEntropyDecodeCap runs the FFI with a first buffer of capacity bytes
// and at most one retry at the size the library reports. Split out so the
// retry arm is testable (the 64 KiB floor means no real vector reaches it).
func columnarEntropyDecodeCap(data []byte, capacity int) ([]byte, error) {
	if capacity < 1 {
		capacity = 1
	}
	for attempt := 0; attempt < 2; attempt++ {
		out := make([]byte, capacity)
		var outLen C.int
		rc := C.boom_columnar_entropy_decode(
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
			return nil, &ColumnarEntropyFormatError{Byte: data[0], HasByte: true,
				Reason: "boom_columnar_entropy_decode reports these bytes are not a Columnar-E v1 frame (rc=-2)"}
		case -3:
			return nil, &ColumnarEntropyLimitError{Msg: fmt.Sprintf(
				"columnar-e: frame of %d bytes exceeded a decode limit (declared length, model arena "+
					"or work budget, each tied to the frame bytes); the decoder stopped early on purpose",
				len(data))}
		case -1:
			if n := int(outLen); n > capacity && n <= columnarEntropyMaxOutput {
				capacity = n
				continue
			}
			return nil, &ColumnarEntropyIntegrityError{Msg: fmt.Sprintf(
				"columnar-e: frame of %d bytes (%s) failed to decode (length, checksum or structure mismatch)",
				len(data), ColumnarEntropyHeaderName(data[0]))}
		default:
			return nil, fmt.Errorf("boom: boom_columnar_entropy_decode returned %d", int(rc))
		}
	}
	return nil, fmt.Errorf("boom: boom_columnar_entropy_decode could not size its output buffer")
}

// ColumnarEntropyDecodeText is ColumnarEntropyDecode returning the JSON as a string.
func ColumnarEntropyDecodeText(data []byte) (string, error) {
	out, err := ColumnarEntropyDecode(data)
	if err != nil {
		return "", err
	}
	return string(out), nil
}

func columnarEntropyFirstCapacity(frameLen int) int {
	capacity := 64 * 1024
	if frameLen < columnarEntropyMaxOutput/16 {
		if scaled := frameLen * 16; scaled > capacity {
			capacity = scaled
		}
	} else {
		capacity = columnarEntropyMaxOutput
	}
	// Never more than the decoder could ever produce for this frame.
	if frameLen < columnarEntropyMaxOutput/256 {
		if ceiling := frameLen * 256; ceiling < capacity {
			capacity = ceiling
		}
	}
	if capacity < 1 {
		capacity = 1 // the FFI rejects out_capacity <= 0 outright
	}
	return capacity
}
