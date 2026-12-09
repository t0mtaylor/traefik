//go:build !cgo || !boom_native

// Pure-Go stub for structural PPMd (flag 0x29) decode - the DEFAULT build.
//
// There is no Go port of the PPMd var.H engine or the 0x29 inverse transforms:
// they live in libboom_lz. Without the native library this entry point returns
// an error naming the format; it never returns raw bytes, an empty document, or
// nil-without-error. Exact complement of json_struct_ppmd_native.go.
package boom

import "errors"

// JSONStructPpmdAvailable reports false: this build has no PPMd engine.
func JSONStructPpmdAvailable() bool { return false }

// JSONStructPpmdDecodeNative cannot decode flag 0x29 without libboom_lz.
func JSONStructPpmdDecodeNative(frame []byte) ([]byte, error) {
	return nil, errors.New(
		"boom: flag 0x29 (structural PPMd large JSON) needs the native libboom_lz decoder " +
			"(build with -tags boom_native and link plugins/native/libboom_lz >= 1.12.0)")
}
