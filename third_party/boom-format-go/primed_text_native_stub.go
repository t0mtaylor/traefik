//go:build !cgo || !boom_native

// Pure-Go stub for primed PPMd text (flag 0x28) - the DEFAULT build. There is no
// Go PPMd/CM engine; without libboom_lz this returns an error naming the format,
// never raw bytes. Exact complement of primed_text_native.go.
package boom

import "errors"

// PrimedTextAvailable reports false: this build has no PPMd engine.
func PrimedTextAvailable() bool { return false }

// PrimedTextCMAvailable reports false: this build has no PPMd engine.
func PrimedTextCMAvailable() bool { return false }

// PrimedTextDecodeNative cannot decode flag 0x28 without libboom_lz.
func PrimedTextDecodeNative(frame []byte) ([]byte, error) {
	return nil, errors.New("boom: flag 0x28 (primed PPMd text) needs the native libboom_lz decoder " +
		"(build with -tags boom_native and link plugins/native/libboom_lz >= 1.14.0)")
}

// ErrPrimedTextDeclined: the encoder produced no frame smaller than the body (never returned by
// this stub, which has no encoder; declared so callers compile in every build).
var ErrPrimedTextDeclined = errors.New("boom: flag 0x28 encoder declined: no frame smaller than the body")

var errPrimedTextNoNative = errors.New("boom: flag 0x28 (primed PPMd text) ENCODE needs the native libboom_lz " +
	"(build with -tags boom_native and link plugins/native/libboom_lz >= 1.22.0)")

// PrimedTextRegisterForEncode cannot register without libboom_lz.
func PrimedTextRegisterForEncode(typeMask uint32) error { return errPrimedTextNoNative }

// PrimedTextEncodeNative cannot encode flag 0x28 without libboom_lz.
func PrimedTextEncodeNative(body []byte, ct PrimedTextType, mode PrimedTextMode) ([]byte, error) {
	return nil, errPrimedTextNoNative
}

// PrimedTextPrime needs libboom_lz.
func PrimedTextPrime(typeMask uint32) (int, error) { return 0, errPrimedTextNoNative }

// PrimedTextWarmThread needs libboom_lz.
func PrimedTextWarmThread(typeMask uint32) (int, error) { return 0, errPrimedTextNoNative }

// PrimedTextReleaseThread needs libboom_lz.
func PrimedTextReleaseThread() (int64, error) { return 0, errPrimedTextNoNative }

// PrimedTextPrefault needs libboom_lz.
func PrimedTextPrefault(typeMask uint32) (int64, error) { return 0, errPrimedTextNoNative }
