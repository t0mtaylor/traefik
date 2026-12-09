//go:build cgo && boom_native

// BOOMStorage BC7 lossless codec via libboom_lz (CGO).
//
// boom_bc7_encode_lossless / boom_bc7_decode_lossless invert a Quantum-native
// standalone-DDS payload (NO 6-byte BOOM header: byte 0 = 0xD1 combined marker,
// byte 1 = 0x70 STANDALONE_DDS sub-engine, then the inner DDS container). The
// encoder runs the same tournament as the Rust reference
// (boom-quantum-compressor quantum::compress()) and the decoder handles
// sub-formats 0x06/0x07/0x0C/0x0D. Lossy BLER sub-formats (threshold>0) are
// refused by the library with -2 and NEVER decoded here.
//
// Build tag `cgo && boom_native`, exactly as text_lz_native.go / micro_native.go:
// the DEFAULT build of this package is pure Go with no cgo, so a bare
// `go get github.com/t0mtaylor/boom-format-go` works on a stock toolchain.
// See bc7_native_stub.go for the complement.
//
// ## FFI error surface (boom_bc7_decode_lossless)
//
//	rc  0   decoded; *out_len bytes written
//	rc -1   bad input / corrupt frame, OR the output buffer was too small (then
//	        *out_len carries the size needed) - the two are told apart by
//	        comparing *out_len against the capacity, exactly as every other
//	        decoder here
//	rc -2   the sub-format is unsupported by this decoder (e.g. a lossy BLER
//	        payload) - reported as "not this format", never mis-decoded
package boom

/*
#include "boom_lz_ffi.h"
*/
import "C"

import (
	"errors"
	"fmt"
	"unsafe"
)

// Bc7Available reports whether the BOOMStorage BC7 lossless codec is reachable:
// the native library is linked in (its boom_bc7_* exports resolve at cgo link
// time, so a build that links means the symbols are present).
func Bc7Available() bool { return NativeAvailable() }

// Bc7MaxSize returns the largest payload boom_bc7_encode_lossless can produce
// for an input of inputLen bytes.
func Bc7MaxSize(inputLen int) int {
	return int(C.boom_bc7_max_size(C.int(inputLen)))
}

// bc7MaxDecodeBytes is the hard ceiling for a single BC7 decode output. BC7
// .dds textures in the GACL corpus reach 16 MiB; 256 MiB leaves ample room for
// a larger legitimate asset while still refusing a hostile frame that claims an
// absurd size. The library bounds its own output against its input, so this is
// a defence-in-depth cap on top of that, never the normal path.
const bc7MaxDecodeBytes = 256 * 1024 * 1024

// Bc7DecodeLosslessNative decodes a standalone-DDS payload produced by
// boom_bc7_encode_lossless (or the Rust quantum::compress() standalone-DDS
// path) back to the original .dds bytes.
//
// The output buffer is sized from the INPUT (never from a length field inside
// the untrusted frame): the first attempt is a multiple of the received byte
// count, bounded by bc7MaxDecodeBytes, and it regrows exactly once to the size
// the library reports on a buffer-too-small -1 - still capped at the ceiling,
// so a crafted frame that over-declares its size cannot drive an unbounded
// allocation. A -2 (unsupported sub-format, including the rejected lossy
// modes) is surfaced as an error and NOTHING is returned.
func Bc7DecodeLosslessNative(data []byte) ([]byte, error) {
	if len(data) == 0 {
		return nil, ErrBufferTooShort
	}
	if !Bc7Available() {
		return nil, &NativeRequiredError{Format: FormatBC7Lossless}
	}

	// Input-tied bound: a BC7 payload decompresses to the .dds, so the output
	// is a small multiple of the compressed bytes. 16x covers xz-9e's ratio on
	// this corpus with headroom; the regrow below handles any legitimate frame
	// that needs more, and the ceiling refuses anything hostile.
	capacity := len(data)*16 + 64
	if capacity > bc7MaxDecodeBytes {
		capacity = bc7MaxDecodeBytes
	}

	for attempt := 0; attempt < 2; attempt++ {
		out := make([]byte, capacity)
		var outLen C.int
		rc := C.boom_bc7_decode_lossless(
			(*C.uchar)(unsafe.Pointer(&data[0])),
			C.int(len(data)),
			(*C.uchar)(unsafe.Pointer(&out[0])),
			C.int(capacity),
			&outLen,
		)
		switch rc {
		case 0:
			return out[:outLen], nil
		case -2:
			return nil, &UnsupportedFormatError{Format: FormatBC7Lossless,
				Reason: "boom_bc7_decode_lossless rejected the sub-format (unsupported, e.g. a lossy BLER payload)"}
		case -1:
			if int(outLen) > capacity {
				if int(outLen) > bc7MaxDecodeBytes {
					return nil, fmt.Errorf("boom: native boom_bc7_decode_lossless requested %d bytes, over the %d-byte decode ceiling (amplification refused)",
						int(outLen), bc7MaxDecodeBytes)
				}
				capacity = int(outLen)
				continue
			}
			return nil, errors.New("boom: native boom_bc7_decode_lossless failed (corrupt or truncated BC7 standalone-DDS input)")
		default:
			return nil, fmt.Errorf("boom: native boom_bc7_decode_lossless returned %d", int(rc))
		}
	}
	return nil, errors.New("boom: native boom_bc7_decode_lossless could not size its output buffer")
}

// Bc7EncodeLosslessNative encodes a standalone BC7 .dds (bytes must start with
// "DDS ") losslessly via the C++ tournament, byte-identical to the Rust
// reference. Present so a BC7 round-trip can be exercised entirely within this
// binding; the PACT harness encodes with the native-cpp reference instead.
func Bc7EncodeLosslessNative(dds []byte) ([]byte, error) {
	if len(dds) == 0 {
		return nil, ErrBufferTooShort
	}
	if !Bc7Available() {
		return nil, &NativeRequiredError{Format: FormatBC7Lossless}
	}
	capacity := Bc7MaxSize(len(dds))
	if capacity <= 0 {
		return nil, fmt.Errorf("boom: boom_bc7_max_size(%d) returned %d", len(dds), capacity)
	}
	out := make([]byte, capacity)
	var outLen C.int
	rc := C.boom_bc7_encode_lossless(
		(*C.uchar)(unsafe.Pointer(&dds[0])),
		C.int(len(dds)),
		(*C.uchar)(unsafe.Pointer(&out[0])),
		C.int(capacity),
		&outLen,
	)
	switch rc {
	case 0:
		return out[:outLen], nil
	case -1:
		if int(outLen) > capacity {
			return nil, fmt.Errorf("boom: boom_bc7_encode_lossless needs %d bytes (cap %d)", int(outLen), capacity)
		}
		return nil, errors.New("boom: boom_bc7_encode_lossless failed (not a BC7 DDS, or internal error)")
	default:
		return nil, fmt.Errorf("boom: boom_bc7_encode_lossless returned %d", int(rc))
	}
}
