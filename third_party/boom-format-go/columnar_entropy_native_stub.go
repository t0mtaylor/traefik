//go:build !cgo || !boom_native

// Pure-Go stubs for BOOM Columnar-E - the DEFAULT build of this package.
//
// There is no Go port of the Columnar-E range coder: it lives in libboom_lz.
// So without the native library every decode is REFUSED BY NAME - an error
// naming Columnar-E and libboom_lz >= 13800, wrapping *NativeRequiredError.
// Never raw bytes, never an empty document, never nil-without-error.
//
// Exact complement of columnar_entropy_native.go's `cgo && boom_native`.
package boom

// ColumnarEntropyAvailable reports false: this build has no Columnar-E codec.
func ColumnarEntropyAvailable() bool { return false }

// ColumnarEntropyDecode cannot decode Columnar-E without libboom_lz. The header
// is still checked first, so bytes that are not a Columnar-E v1 frame (a
// reserved or future header included) are reported as what they are.
func ColumnarEntropyDecode(data []byte) ([]byte, error) {
	if err := columnarEntropyCheckHeader(data); err != nil {
		return nil, err
	}
	return nil, columnarEntropyNativeRequired(0)
}

// ColumnarEntropyDecodeText cannot decode Columnar-E without libboom_lz.
func ColumnarEntropyDecodeText(data []byte) (string, error) {
	out, err := ColumnarEntropyDecode(data)
	if err != nil {
		return "", err
	}
	return string(out), nil
}
