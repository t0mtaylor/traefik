//go:build !cgo || !boom_native

// Pure-Go stubs for the BOOMStorage BC7 lossless codec: the DEFAULT build.
//
// The complement of bc7_native.go's `cgo && boom_native`. There is no pure-Go
// BC7 decoder (the codec lives entirely in libboom_lz / the Rust reference), so
// the decoder returns a *NativeRequiredError naming the format rather than nil
// - "cannot decode here" must never read as "decoded".
//
// To get the native codec, install libboom_lz and rebuild with
// `-tags boom_native`.

package boom

// Bc7Available reports whether the BC7 codec is reachable (false without the
// native library linked in).
func Bc7Available() bool { return false }

// Bc7MaxSize is unavailable without the native library.
func Bc7MaxSize(inputLen int) int { return 0 }

// Bc7DecodeLosslessNative is a stub: there is no pure-Go BC7 decoder.
func Bc7DecodeLosslessNative(data []byte) ([]byte, error) {
	return nil, &NativeRequiredError{Format: FormatBC7Lossless}
}

// Bc7EncodeLosslessNative is a stub: there is no pure-Go BC7 encoder.
func Bc7EncodeLosslessNative(dds []byte) ([]byte, error) {
	return nil, &NativeRequiredError{Format: FormatBC7Lossless}
}
