//go:build !cgo || !boom_native

// Pure-Go stub for dict-primed PPMd (flag 0x27) decode - the DEFAULT build.
//
// There is no Go port of the PPMd var.H engine: it lives in libboom_lz. So in a
// build without the native library this entry point returns an error naming the
// format, and the CLI turns that into a NAMED rejection. It never returns raw
// bytes, an empty document, or nil-without-error.
//
// Exact complement of json_ppmd_dict_native.go's `cgo && boom_native`.
package boom

import "errors"

// JSONPpmdDictAvailable reports false: this build has no PPMd engine.
func JSONPpmdDictAvailable() bool { return false }

// JSONPpmdDictDecodeNative cannot decode flag 0x27 without libboom_lz.
func JSONPpmdDictDecodeNative(frame []byte) ([]byte, error) {
	return nil, errors.New(
		"boom: flag 0x27 (dict-primed PPMd large JSON) needs the native libboom_lz decoder " +
			"(build with -tags boom_native and link plugins/native/libboom_lz)")
}
