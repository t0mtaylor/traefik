//go:build !cgo || !boom_native

// Pure-Go stub for PPMd Text (flag 0x1B), the DEFAULT build.
//
// PPMd Text has NO pure-Go decoder: it is inverted only by the native
// libboom_lz PPMd decoder. So the stub returns a *NativeRequiredError naming the
// format, never raw bytes and never a nil error - a caller can never mistake
// "cannot decode here" for "decoded". Install libboom_lz and rebuild with
// `-tags boom_native` to reach the real decoder in ppmd_text_native.go.
package boom

import "errors"

// PpmdTextMinFFIVersion mirrors the cgo build's constant so callers can
// reference it unconditionally.
const PpmdTextMinFFIVersion = 12000

// ErrPpmdAmplification mirrors the cgo build's sentinel so errors.Is checks
// compile in a pure-Go build (it is never returned here).
var ErrPpmdAmplification = errors.New("boom: PPMd Text frame exceeded the decompression-amplification bound")

// ErrPpmdIntegrity is returned (wrapped) when a PPMd Text method 0x03 / 0x04 frame decodes but
// fails its CRC-32 (libboom_lz rc -5, ffi >= 12900): the frame is corrupt, not merely unusual.
var ErrPpmdIntegrity = errors.New("boom: PPMd Text integrity check failed (CRC-32)")

// PpmdTextDecodeNative cannot decode flag 0x1B without libboom_lz.
func PpmdTextDecodeNative(data []byte) ([]byte, error) {
	return nil, &NativeRequiredError{Format: FormatPpmdText}
}

// PpmdTextDecodeNativeString cannot decode flag 0x1B without libboom_lz.
func PpmdTextDecodeNativeString(data []byte) (string, error) {
	return "", &NativeRequiredError{Format: FormatPpmdText}
}

// PpmdTextServerOrder is the PPMd var.H order every server module encodes 0x1B with.
const PpmdTextServerOrder = 32

// PpmdTextEncodeMinFFIVersion: boom_ppmd_text_encode_bounded and the fleet DoS policy.
const PpmdTextEncodeMinFFIVersion = 12000

// ErrPpmdTextDeclined: no 0x1B frame within the store guard (never returned by this stub).
var ErrPpmdTextDeclined = errors.New("boom: flag 0x1B encoder declined: no frame within the store guard")

// ErrPpmdTextBusy: the per-process PPMd gate is full (never returned by this stub).
var ErrPpmdTextBusy = errors.New("boom: flag 0x1B encode shed: the per-process PPMd gate is full")

// PpmdTextEncodeBoundedNative cannot encode flag 0x1B without libboom_lz.
func PpmdTextEncodeBoundedNative(body []byte, maxStream int) ([]byte, error) {
	return nil, &NativeRequiredError{Format: FormatPpmdText}
}
