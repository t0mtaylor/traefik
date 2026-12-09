//go:build !cgo || !boom_native

// Pure-Go stubs: the DEFAULT build of this package.
//
// This file is the exact complement of text_lz_native.go's
// `cgo && boom_native`, so it builds whenever cgo is off OR the boom_native tag
// is absent. That makes a bare `go get` work on a stock toolchain with
// CGO_ENABLED=1 and no libboom_lz / boom_lz_ffi.h anywhere on the machine.
//
// These allow the package to compile and tests to run without the native
// C++ library (libboom_lz.so). Encoders return ErrNativeUnavailable; the
// decoders for formats that only libboom_lz can decode (0x81 streaming Text
// LZ, CSS Micro) return a *NativeRequiredError naming the format so callers
// never mistake "cannot decode here" for "decoded".
//
// To get the native encoder, install libboom_lz and rebuild with
// `-tags boom_native`.

package boom

// NativeAvailable reports whether the native libboom_lz library is linked in
// (false in non-CGO builds).
func NativeAvailable() bool { return false }

// NativeVersion returns 0 when the native library is not linked in.
func NativeVersion() int { return 0 }

// TextEncodeNative is a stub that returns an error when CGO is disabled.
func TextEncodeNative(text string, quality int) ([]byte, error) {
	return nil, ErrNativeUnavailable
}

// QuantumEncodeBinaryNative is a stub that returns an error when CGO is disabled.
func QuantumEncodeBinaryNative(data []byte) ([]byte, error) {
	return nil, ErrNativeUnavailable
}

// BinaryEncodeNative is a stub that returns an error when CGO is disabled.
func BinaryEncodeNative(jsonText string) ([]byte, error) {
	return nil, ErrNativeUnavailable
}

// TextEncodeStreamingNative is a stub that returns an error when CGO is disabled.
func TextEncodeStreamingNative(text string, quality int) ([]byte, error) {
	return nil, ErrNativeUnavailable
}

// StreamingThreshold returns the default streaming threshold (10240 bytes).
func StreamingThreshold() int {
	return DefaultStreamingThreshold
}

// BinaryDecodeNative cannot decode a Binary Object frame to JSON TEXT without
// libboom_lz: this package has a pure-Go Binary Object DECODER (Decode) but no
// compact-JSON WRITER to render its value tree back to bytes, and verification
// needs the bytes. Returning *NativeRequiredError rather than nil keeps the
// distinction the byte-exactness gate depends on — "cannot verify" must never
// read as "verified".
func BinaryDecodeNative(data []byte) ([]byte, error) {
	return nil, &NativeRequiredError{Format: FormatBinaryObject}
}

// TextDecodeNativeBytes is a stub that returns an error when CGO is disabled
// (use TextDecode, the pure-Go decoder, for flags 0x01 / 0x06).
func TextDecodeNativeBytes(data []byte) ([]byte, error) {
	return nil, ErrNativeUnavailable
}

// TextDecodeNative is a stub that returns an error when CGO is disabled.
func TextDecodeNative(data []byte) (string, error) {
	return "", ErrNativeUnavailable
}

// TextDecodeStreamingNative cannot decode flag 0x81 without libboom_lz.
func TextDecodeStreamingNative(data []byte) ([]byte, error) {
	return nil, &NativeRequiredError{Format: FormatStreamingLZ}
}

// CSSMicroDecodeNative cannot decode CSS Micro without libboom_lz.
func CSSMicroDecodeNative(data []byte) ([]byte, error) {
	format := SniffFormat(data)
	if format != FormatCSSMicroCM && format != FormatCSSMicroCL {
		return nil, &UnsupportedFormatError{Format: format, Reason: "not a CSS Micro payload"}
	}
	return nil, &NativeRequiredError{Format: format}
}

// JSONLZTurboDecodeNative cannot decode JSON LZ Turbo (flag 0x16) without
// libboom_lz: there is no pure-Go Turbo decoder. Returning *NativeRequiredError
// naming the format keeps "cannot decode here" from ever reading as "decoded".
func JSONLZTurboDecodeNative(data []byte) ([]byte, error) {
	return nil, &NativeRequiredError{Format: FormatJSONLZTurbo}
}
