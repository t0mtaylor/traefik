//go:build cgo && boom_native

// Package boom - Native Text LZ compression using the C++ BOOM encoder via CGO.
//
// This replaces the Zlib-based text_lz.go with the real rANS-based Text LZ
// encoder (flag 0x01) from plugins/native/libboom_lz.
//
// The output format is:
//   Bytes 0-3: "BOOM" magic  (0x42 0x4F 0x4F 0x4D)
//   Byte  4:   Version       (0x02)
//   Byte  5:   Flag          (0x01 = Text LZ rANS)
//   Bytes 6+:  Varint of original size + rANS-compressed data
//
// Decoders bound here (all return the FFI codes 0 ok, -1 error with
// *out_len = required size when the buffer was too small, -2 "not this
// format"):
//   boom_text_decode            flag 0x01 / 0x06   TextDecodeNativeBytes
//   boom_text_decode_streaming  flag 0x81          TextDecodeStreamingNative
//   boom_css_micro_decode       CM / CL            CSSMicroDecodeNative
//
// BUILD TAG: `cgo && boom_native` (opt-in, mirrors quantum_enabled.go).
//
// The #cgo directives below hardcode ${SRCDIR}/../../plugins/native, a path that
// only exists inside this private repo, and link -lboom_lz, a library no public
// consumer has. Before the tag existed this file was `//go:build cgo`, so a bare
// `go get github.com/t0mtaylor/boom-format-go` on a default toolchain
// (CGO_ENABLED=1) failed with:
//
//	./text_lz_native.go:30:10: fatal error: 'boom_lz_ffi.h' file not found
//
// Vendoring the header would only have moved that to a link error
// (`cannot find -lboom_lz`), so the native path is gated instead: the DEFAULT
// build is pure Go with no cgo at all (see text_lz_native_stub.go), and callers
// that actually have libboom_lz opt in with `-tags boom_native`.
//
// The rpath points at plugins/native inside this checkout so `go build` /
// `go test` find libboom_lz without LD_LIBRARY_PATH; installed deployments
// put the library on the loader path instead.

package boom

/*
#cgo CFLAGS: -I${SRCDIR}/../../plugins/native
#cgo LDFLAGS: -L${SRCDIR}/../../plugins/native -Wl,-rpath,${SRCDIR}/../../plugins/native -lboom_lz -lstdc++
#include "boom_lz_ffi.h"
*/
import "C"

import (
	"errors"
	"fmt"
	"unsafe"
)

// NativeAvailable reports whether the native libboom_lz library is linked in
// (true in CGO builds).
func NativeAvailable() bool { return true }

// NativeVersion returns boom_ffi_version() (major*10000 + minor*100 + patch).
func NativeVersion() int { return int(C.boom_ffi_version()) }

// TextEncodeNative compresses text using the C++ BOOM Text LZ encoder (rANS,
// flag 0x01).  Quality must be 1-11 (6 recommended).
func TextEncodeNative(text string, quality int) ([]byte, error) {
	if quality < 1 || quality > 11 {
		quality = 6
	}
	if len(text) == 0 {
		return nil, errors.New("boom: empty input")
	}

	textPtr := (*C.char)(unsafe.Pointer(unsafe.StringData(text)))
	textLen := C.int(len(text))

	maxSize := C.boom_text_max_size(textLen)
	out := make([]byte, maxSize)
	var outLen C.int

	rc := C.boom_text_encode(
		textPtr,
		textLen,
		C.int(quality),
		(*C.uchar)(unsafe.Pointer(&out[0])),
		maxSize,
		&outLen,
	)
	if rc != 0 {
		return nil, errors.New("boom: native text encode failed")
	}

	return out[:outLen], nil
}

// QuantumEncodeBinaryNative Quantum-compresses BOOM binary data (flag 0x26)
// using the C++ Quantum encoder for better compression on small/medium payloads.
// Returns the Quantum-compressed data, or an error if compression fails.
func QuantumEncodeBinaryNative(data []byte) ([]byte, error) {
	if len(data) == 0 {
		return nil, errors.New("boom: empty input")
	}

	inputLen := C.int(len(data))
	maxSize := C.boom_quantum_max_size(inputLen)
	out := make([]byte, maxSize)
	var outLen C.int

	rc := C.boom_quantum_encode_binary(
		(*C.uchar)(unsafe.Pointer(&data[0])),
		inputLen,
		(*C.uchar)(unsafe.Pointer(&out[0])),
		maxSize,
		&outLen,
	)
	if rc != 0 {
		return nil, errors.New("boom: quantum encode binary failed")
	}

	return out[:outLen], nil
}

// BinaryEncodeNative encodes JSON text as BOOM Binary Object (flag 0x00)
// using the native C++ encoder.  Produces byte-identical output across all
// servers that use the same libboom_lz library.
func BinaryEncodeNative(jsonText string) ([]byte, error) {
	if len(jsonText) == 0 {
		return nil, errors.New("boom: empty input")
	}

	jsonPtr := (*C.char)(unsafe.Pointer(unsafe.StringData(jsonText)))
	jsonLen := C.int(len(jsonText))

	maxSize := C.boom_text_max_size(jsonLen)
	out := make([]byte, maxSize)
	var outLen C.int

	rc := C.boom_binary_encode(
		jsonPtr,
		jsonLen,
		(*C.uchar)(unsafe.Pointer(&out[0])),
		maxSize,
		&outLen,
	)
	if rc != 0 {
		return nil, errors.New("boom: native binary encode failed (invalid JSON or buffer too small)")
	}

	return out[:outLen], nil
}

// TextEncodeStreamingNative compresses text using the C++ BOOM Streaming LZ
// encoder (flag 0x81, block-based).  Use for content >= 10KB.  Produces
// byte-identical output with nginx/Apache/lighttpd streaming mode.
// Quality must be 1-11 (6 recommended).
func TextEncodeStreamingNative(text string, quality int) ([]byte, error) {
	if quality < 1 || quality > 11 {
		quality = 6
	}
	if len(text) == 0 {
		return nil, errors.New("boom: empty input")
	}

	textPtr := (*C.char)(unsafe.Pointer(unsafe.StringData(text)))
	textLen := C.int(len(text))

	maxSize := C.boom_text_max_size(textLen)
	out := make([]byte, maxSize)
	var outLen C.int

	rc := C.boom_text_encode_streaming(
		textPtr,
		textLen,
		C.int(quality),
		(*C.uchar)(unsafe.Pointer(&out[0])),
		maxSize,
		&outLen,
	)
	if rc != 0 {
		return nil, errors.New("boom: native streaming text encode failed")
	}

	return out[:outLen], nil
}

// StreamingThreshold returns the size threshold (in bytes) above which
// streaming encoding should be used instead of buffered.  Currently 10240.
func StreamingThreshold() int {
	return int(C.boom_streaming_threshold())
}

// maxNativeDecodeBytes is the hard ceiling for any single native decode output.
// A decoder may legitimately expand its input, but never past this: the regrow
// target *out_len is derived from attacker-controlled frame fields, so an
// unbounded grow to the reported size is a decompression-bomb bypass. 64 MiB
// matches the Python binding (_MAX_DECODE_BYTES) and the zstandard path.
const maxNativeDecodeBytes = 64 * 1024 * 1024

// nativeDecodeTrustK / nativeDecodeTrustFloor tie the FIRST FFI decode buffer to the INPUT
// (ffi-outbuf, 2026-12-06): a caller's size hint - for TextDecodeNativeBytes the frame's own
// declared length - is never allocated past
// min(maxNativeDecodeBytes, max(nativeDecodeTrustFloor, nativeDecodeTrustK x input)).
// K = 1024 is libboom_lz's own 0x27 / 0x29 / Text LZ amplification bound; real Text LZ
// tops out near 22x. pact/ffi-outbuf-vectors/ffi_outbuf_text_declared_huge (811 B
// declaring 200,000,000 B) used to cost a 64 MiB make() here before the call.
// A LARGER size is allocated only when the library asks for it on -1 (it decoded the
// frame, and bounds its own declarations - Text LZ rc -3 from N0), still under
// maxNativeDecodeBytes: this helper serves every format, some legitimately past 1024x.
const (
	nativeDecodeTrustK     = 1024
	nativeDecodeTrustFloor = 64 * 1024
)

// nativeDecodeBound is the most any FFI decode of an n-byte input may allocate.
func nativeDecodeBound(n int) int {
	b := nativeDecodeTrustFloor
	if n > maxNativeDecodeBytes/nativeDecodeTrustK {
		return maxNativeDecodeBytes
	}
	if n*nativeDecodeTrustK > b {
		b = n * nativeDecodeTrustK
	}
	if b > maxNativeDecodeBytes {
		b = maxNativeDecodeBytes
	}
	return b
}

// nativeDecodeFn is the shape shared by every FFI decoder.
type nativeDecodeFn func(data *C.uchar, dataLen C.int, out *C.char, outCap C.int, outLen *C.int) C.int

// nativeDecode drives an FFI decoder with the buffer-size protocol: on -1 with
// *out_len larger than the capacity the call is retried once with the exact
// size the library asked for; -2 means the bytes are another format.
func nativeDecode(name string, format Format, data []byte, initialCap int, fn nativeDecodeFn) ([]byte, error) {
	if len(data) == 0 {
		return nil, ErrBufferTooShort
	}
	capacity := initialCap
	if capacity < 64 {
		capacity = 64
	}
	// Clamp the INITIAL allocation too, not only the regrow: several callers
	// size the first buffer from a length varint parsed out of the untrusted
	// frame (origSize), so a frame declaring a huge length would force a giant
	// allocation here before the FFI is ever called - a decompression bomb. The
	// native library bounds its real output against the compressed input, so a
	// legitimate body never needs more than this ceiling; anything that reports
	// a larger required size on -1 is refused below.
	if bound := nativeDecodeBound(len(data)); capacity > bound {
		capacity = bound
	}
	for attempt := 0; attempt < 2; attempt++ {
		out := make([]byte, capacity)
		var outLen C.int
		rc := fn(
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
			return nil, &UnsupportedFormatError{Format: format, Reason: name + " rejected the input as another format"}
		case -1:
			if int(outLen) > capacity {
				// Grow once to the size the library reports, but never past the
				// hard decompression-bomb ceiling: out_len is derived from
				// attacker-controlled frame fields, so an unbounded regrow to a
				// reported size is an amplification bypass. Matches the Python
				// _MAX_DECODE_BYTES cap and the zstandard path's 64 MiB limit.
				if int(outLen) > maxNativeDecodeBytes {
					return nil, fmt.Errorf("boom: native %s requested %d bytes for a %d-byte input, over the %d-byte decode ceiling (amplification refused)",
						name, int(outLen), len(data), maxNativeDecodeBytes)
				}
				capacity = int(outLen)
				continue
			}
			return nil, fmt.Errorf("boom: native %s failed (corrupt or truncated %s input)", name, format)
		case -3:
			return nil, fmt.Errorf("boom: native %s: a declared limit was exceeded (rc=-3) decoding a %d-byte %s input - a bounds refusal, not a corrupt payload",
				name, len(data), format)
		default:
			return nil, fmt.Errorf("boom: native %s returned %d", name, int(rc))
		}
	}
	return nil, fmt.Errorf("boom: native %s could not size its output buffer", name)
}

// BinaryDecodeNative decodes a BOOM Binary Object frame — (version 0x01,
// flag 0x00) or the (0x01, 0x01) shared-dictionary spelling — back to compact
// JSON TEXT with libboom_lz's boom_binary_decode.
//
// It exists so a server can VERIFY a Binary Object frame before shipping it
// under Content-Encoding: boom. Binary Object is a VALUE codec: it reconstructs
// the document, not the bytes, so a pretty-printed origin body comes back
// minified and the content coding is a protocol violation. The only sound test
// is to decode our own frame and compare it to the body we were handed — which
// needs exactly this entry point, and is why BinaryEncodeNative shipped without
// it for so long that nobody noticed. See
// docs/plans/VALUE-CODEC-BYTE-EXACTNESS-2026-10-14.md.
//
// Pairing matters: this decoder's compact-JSON WRITER is the one that decides
// what "the reconstructed document" is, and C++ writes 1e-06 where JavaScript
// writes 0.000001 for the same double. So verification is only meaningful when
// the frame was produced by the SAME library — which it is here, since both
// sides are libboom_lz.
//
// Returns an *UnsupportedFormatError (FFI -2) when the bytes are not a Binary
// Object header at all, rather than parsing a Text LZ bitstream as a value tree.
func BinaryDecodeNative(data []byte) ([]byte, error) {
	if len(data) < 6 {
		return nil, ErrBufferTooShort
	}
	if !IsValidBoom(data) {
		return nil, ErrInvalidMagic
	}
	// A Binary Object frame carries no decoded-size field, so start at 4x the
	// frame and let nativeDecode regrow once to the size the library reports.
	return nativeDecode("boom_binary_decode", SniffFormat(data), data, len(data)*4+64,
		func(d *C.uchar, n C.int, o *C.char, c C.int, l *C.int) C.int {
			return C.boom_binary_decode(d, n, o, c, l)
		})
}

// TextDecodeNativeBytes decompresses buffered Text LZ (flag 0x01) or a
// stored-text block (flag 0x06) with libboom_lz, returning the original bytes.
func TextDecodeNativeBytes(data []byte) ([]byte, error) {
	if len(data) < 6 {
		return nil, ErrBufferTooShort
	}
	if !IsValidBoom(data) {
		return nil, ErrInvalidMagic
	}
	// Original size varint at offset 6 sizes the buffer exactly.
	origSize, pos := 0, 6
	for shift := uint(0); pos < len(data); shift += 7 {
		b := data[pos]
		pos++
		origSize |= int(b&0x7F) << shift
		if b&0x80 == 0 {
			break
		}
	}
	if origSize <= 0 {
		return []byte{}, nil
	}
	return nativeDecode("boom_text_decode", SniffFormat(data), data, origSize+1,
		func(d *C.uchar, n C.int, o *C.char, c C.int, l *C.int) C.int {
			return C.boom_text_decode(d, n, o, c, l)
		})
}

// TextDecodeNative decompresses BOOM Text LZ data (flag 0x01 / 0x06) back to a
// UTF-8 string using the C++ decoder.
func TextDecodeNative(data []byte) (string, error) {
	out, err := TextDecodeNativeBytes(data)
	if err != nil {
		return "", err
	}
	return string(out), nil
}

// TextDecodeStreamingNative decodes streaming Text LZ (flag 0x81, what every
// server module emits for bodies >= 10 KB) block by block with libboom_lz.
// The streaming header carries no total size, so the output buffer starts at
// 8x the input and is regrown once to the size the library reports.
func TextDecodeStreamingNative(data []byte) ([]byte, error) {
	if len(data) < 6 {
		return nil, ErrBufferTooShort
	}
	if !IsValidBoom(data) {
		return nil, ErrInvalidMagic
	}
	initial := len(data) * 8
	if initial < 64*1024 {
		initial = 64 * 1024
	}
	return nativeDecode("boom_text_decode_streaming", FormatStreamingLZ, data, initial,
		func(d *C.uchar, n C.int, o *C.char, c C.int, l *C.int) C.int {
			return C.boom_text_decode_streaming(d, n, o, c, l)
		})
}

// CSSMicroDecodeNative decodes a CSS Micro payload ("CM" dictionary-only or
// "CL" dictionary + LZ; no BOOM header) with libboom_lz. Bytes 2-3 carry the
// original length (little-endian), which sizes the buffer exactly.
func CSSMicroDecodeNative(data []byte) ([]byte, error) {
	format := SniffFormat(data)
	if format != FormatCSSMicroCM && format != FormatCSSMicroCL {
		return nil, &UnsupportedFormatError{Format: format, Reason: "not a CSS Micro payload"}
	}
	initial := 64
	if len(data) >= 4 {
		initial = (int(data[2]) | int(data[3])<<8) + 1
	}
	return nativeDecode("boom_css_micro_decode", format, data, initial,
		func(d *C.uchar, n C.int, o *C.char, c C.int, l *C.int) C.int {
			return C.boom_css_micro_decode(d, n, o, c, l)
		})
}

// JSONLZTurboDecodeNative decodes a JSON LZ Turbo frame (base flag 0x16, wire
// byte 5 = 0x76 / 0x56 / 0x16 because the encoder ORs mode bits into the top
// three) back to the ORIGINAL JSON TEXT with libboom_lz's
// boom_json_lz_turbo_decode.
//
// The recovered bytes ARE the document: callers write them VERBATIM and never
// parse-then-re-marshal, which would reorder object keys and truncate large
// integers (the WRONG-VALUE this format's conformance row exists to catch).
//
// There is no pure-Go Turbo decoder, so the stub build returns a
// *NativeRequiredError naming the format. The native library decodes the direct,
// static-table rANS and numeric sub-modes the reference encoder emits; the
// columnar / string-extraction / transform sub-modes return FFI -1 (surfaced as
// a decode error), never a silent misread.
func JSONLZTurboDecodeNative(data []byte) ([]byte, error) {
	if len(data) < 6 {
		return nil, ErrBufferTooShort
	}
	if !IsValidBoom(data) {
		return nil, ErrInvalidMagic
	}
	// Size the first buffer from the INPUT, never from the frame's declared
	// original-length varint: that field is attacker-controlled, and trusting it
	// is the decompression-bomb hole this binding must not open. nativeDecode
	// regrows once to the size the library reports (capped at maxNativeDecodeBytes)
	// if the real output is larger, and the native decoder itself bounds that
	// output against the compressed byte count.
	initial := len(data)*4 + 64
	return nativeDecode("boom_json_lz_turbo_decode", FormatJSONLZTurbo, data, initial,
		func(d *C.uchar, n C.int, o *C.char, c C.int, l *C.int) C.int {
			return C.boom_json_lz_turbo_decode(d, n, o, c, l)
		})
}
