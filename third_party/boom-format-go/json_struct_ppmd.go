// BOOM structural PPMd large-JSON decode - wire flag 0x29 (FLAG_JSON_STRUCT_PPMD).
//
// Spec: docs/plans/JSON-STRUCTURAL-PPMD-FRAME-2026-11-14.md. A 0x29 frame is
// 0x27's dict-primed Ppmd7 stage behind invertible DEDUP / SPLIT transforms and
// decodes to the ORIGINAL body bytes (whitespace, key order and number text
// preserved, CRC32-checked). Go has no native PPMd: it decodes through the
// shared libboom_lz entry points boom_json_struct_ppmd_dict_id +
// boom_json_struct_ppmd_decode (ffi >= 11200), see json_struct_ppmd_native.go.
//
// The preset dictionary is resolved with the SAME registry resolver as 0x27
// (ppmdResolveDict in json_ppmd_dict.go); this file holds only the pure-Go
// constants and the version-qualified header check, so it compiles in every
// build.
package boom

import "fmt"

// FlagJSONStructPpmd is wire flag 0x29 (structural PPMd large JSON, version 0x02).
const FlagJSONStructPpmd = 0x29

// JsonStructPpmdMinFFIVersion is the first libboom_lz ffi version that exports
// boom_json_struct_ppmd_dict_id / boom_json_struct_ppmd_decode (1.12.0).
const JsonStructPpmdMinFFIVersion = 11200

// FormatJSONStructPpmd is the HTTP-dispatch Format for a (2,0x29) body.
// SniffFormat renders an unlisted BOOM flag as "0x%02x", so this matches it.
const FormatJSONStructPpmd Format = "0x29"

// IsJSONStructPpmdFrame reports whether data is a structural PPMd (version
// 0x02, flag 0x29) frame. The check is VERSION-QUALIFIED: byte 4 must be 0x02.
func IsJSONStructPpmdFrame(data []byte) bool {
	return len(data) >= 6 &&
		data[0] == 0x42 && data[1] == 0x4F && data[2] == 0x4F && data[3] == 0x4D &&
		data[4] == 0x02 && data[5] == FlagJSONStructPpmd
}

// jsonStructPpmdWrapDictErr re-wraps a 0x27-registry resolver refusal for a
// 0x29 frame. %w keeps the *PpmdDictUnavailableError (code -4) reachable with
// errors.As, and the inner text ("dictId N", "removed before release", ...)
// survives verbatim.
func jsonStructPpmdWrapDictErr(err error) error {
	return fmt.Errorf("boom: flag 0x29 preset dictionary: %w", err)
}
