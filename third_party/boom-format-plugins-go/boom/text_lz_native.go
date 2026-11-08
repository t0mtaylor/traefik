//go:build cgo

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

package boom

/*
#cgo CFLAGS: -I${SRCDIR}/../../../plugins/native
#cgo LDFLAGS: -L${SRCDIR}/../../../plugins/native -lboom_lz -lstdc++
#include "boom_lz_ffi.h"
*/
import "C"

import (
	"errors"
	"unsafe"
)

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

// TextDecodeNative decompresses BOOM Text LZ data (flag 0x01) back to a
// UTF-8 string using the C++ decoder.
func TextDecodeNative(data []byte) (string, error) {
	if len(data) < 6 {
		return "", ErrBufferTooShort
	}

	// Validate magic
	if data[0] != 0x42 || data[1] != 0x4F || data[2] != 0x4F || data[3] != 0x4D {
		return "", ErrInvalidMagic
	}

	// Read original size from varint starting at offset 6
	pos := 6
	origSize := 0
	shift := 0
	for pos < len(data) {
		b := data[pos]
		pos++
		origSize |= int(b&0x7F) << shift
		if b&0x80 == 0 {
			break
		}
		shift += 7
	}

	if origSize <= 0 {
		return "", nil
	}

	out := make([]byte, origSize+1)
	var outLen C.int

	rc := C.boom_text_decode(
		(*C.uchar)(unsafe.Pointer(&data[0])),
		C.int(len(data)),
		(*C.char)(unsafe.Pointer(&out[0])),
		C.int(origSize+1),
		&outLen,
	)
	if rc != 0 {
		return "", errors.New("boom: native text decode failed")
	}

	return string(out[:outLen]), nil
}
