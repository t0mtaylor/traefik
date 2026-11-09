//go:build !cgo || !boom_native

// Pure-Go stubs for BOOM Micro - the DEFAULT build of this package.
//
// There is no Go port of the BOOM Micro codec: the arithmetic coder and its
// ~126 KB of trained tables live in libboom_lz. So in a build without the
// native library these entry points return a *NativeRequiredError naming the
// format, and the CLI turns that into a NAMED rejection. Nothing here returns
// raw bytes, an empty document, or nil-without-error - "cannot decode here" and
// "decoded" must never look the same to a caller.
//
// Exact complement of micro_native.go's `cgo && boom_native`.
package boom

// MicroAvailable reports false: this build has no BOOM Micro codec.
func MicroAvailable() bool { return false }

// MicroNamesLimits reports false: with no library linked in there is no
// rc=-3 to receive.
func MicroNamesLimits() bool { return false }

// MicroMaxSize returns the stored-form ceiling, which is defined by the wire
// format rather than by the library: 1 header byte + up to 5 LEB128 length
// groups + a 3-byte checksum + the payload verbatim.
func MicroMaxSize(inputLen int) int {
	if inputLen < 0 {
		return 9
	}
	return inputLen + 9
}

// MicroEncodeNative cannot encode BOOM Micro without libboom_lz.
func MicroEncodeNative(json []byte) ([]byte, error) {
	return nil, &NativeRequiredError{Format: FormatMicro}
}

// MicroEncodeNativeText cannot encode BOOM Micro without libboom_lz.
func MicroEncodeNativeText(json string) ([]byte, error) {
	return nil, &NativeRequiredError{Format: FormatMicro}
}

// MicroDecodeNative cannot decode BOOM Micro without libboom_lz. The frame
// header is still validated first, so a frame that is not Micro at all - or is
// a future version, or breaks a declared limit - is reported as what it is
// rather than as a missing library.
func MicroDecodeNative(data []byte) ([]byte, error) {
	if _, err := microDeclaredLength(data); err != nil {
		return nil, err
	}
	return nil, &NativeRequiredError{Format: FormatMicro}
}

// MicroDecodeNativeText cannot decode BOOM Micro without libboom_lz.
func MicroDecodeNativeText(data []byte) (string, error) {
	if _, err := microDeclaredLength(data); err != nil {
		return "", err
	}
	return "", &NativeRequiredError{Format: FormatMicro}
}
