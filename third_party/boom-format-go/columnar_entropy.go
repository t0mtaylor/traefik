// BOOM Columnar-E - framing, header naming and error surface (no cgo).
//
// Columnar-E is a self-framed JSON codec (reference: src/columnar-entropy.ts;
// C++ plugins/cpp/include/boom/columnar_entropy.hpp; Rust
// plugins/rust/src/columnar_entropy.rs). Like BOOM Micro it carries NO BOOM
// envelope: byte 0 is the whole header.
//
//	0xC1  Columnar-E v1, range-coded body
//	0xC9  Columnar-E v1, STORED body
//	0xC0  reserved (version 0) - never emitted, refused by name
//	0xC2..0xC8, 0xCA..0xCF  future versions - refused by name, NEVER mis-decoded as v1
//
// The codec is not ported to Go. It is reached through libboom_lz
// (boom_columnar_entropy_decode, ffi >= 13800) in columnar_entropy_native.go;
// the pure-Go build refuses it BY NAME in columnar_entropy_native_stub.go.
//
// Dispatch compares the WHOLE byte. Matching on (b & 0xF0) == 0xC0 would decode
// a future 0xC2 as if it were v1 - the byte-5 ambiguity of the BOOM envelope in
// a new namespace (CLAUDE.md, version/flag table).
//
// ## Context gating
//
// A one-byte header is a sniff, not a magic number: arbitrary binary can begin
// with 0xC1 (it is also a common UTF-8 lead-byte value in Latin-1 text). So, as
// for Micro, SniffFormat reports FormatColumnarEntropy honestly, but the HTTP
// dispatcher decodes it ONLY under Content-Encoding: boom and otherwise
// downgrades the sniff to FormatPlain and passes the bytes through.
//
// The decoded output is minified JSON TEXT and is returned VERBATIM - never
// parsed and re-serialised (Go's JSON round trip loses integer precision).
package boom

import (
	"errors"
	"fmt"
)

// Columnar-E header bytes (compare the WHOLE byte).
const (
	ColumnarEntropyHeaderCoded  byte = 0xC1 // v1, range-coded body
	ColumnarEntropyHeaderStored byte = 0xC9 // v1, stored body
)

// ColumnarEntropyMinFFIVersion is the libboom_lz boom_ffi_version() that first
// exported boom_columnar_entropy_decode. Below it there is no codec here.
const ColumnarEntropyMinFFIVersion = 13800

// FormatColumnarEntropy names Columnar-E for SniffFormat / DecodedBody and the
// error types that report a format.
const FormatColumnarEntropy Format = "columnar-e"

// Sentinels for errors.Is. A limit error also matches ErrColumnarEntropyIntegrity
// (the reference hierarchy: a limit is a subclass of an integrity failure), so
// a caller that handles "cannot trust this frame" keeps working, while one that
// wants "the decoder stopped early on purpose" can ask for ErrColumnarEntropyLimit.
var (
	ErrColumnarEntropyIntegrity = errors.New("boom: BOOM Columnar-E frame failed its integrity check")
	ErrColumnarEntropyLimit     = errors.New("boom: BOOM Columnar-E frame exceeded a declared limit, input-tied bound or work budget")
	ErrNotColumnarEntropy       = errors.New("boom: not a BOOM Columnar-E v1 frame")
)

// ColumnarEntropyIntegrityError reports a damaged frame: length, checksum or
// structure mismatch, truncation, trailing bytes, or nesting past the depth cap.
// Partially decoded data is NEVER returned.
type ColumnarEntropyIntegrityError struct{ Msg string }

func (e *ColumnarEntropyIntegrityError) Error() string { return "boom: " + e.Msg }

// Is makes errors.Is(err, ErrColumnarEntropyIntegrity) true.
func (e *ColumnarEntropyIntegrityError) Is(target error) bool {
	return target == ErrColumnarEntropyIntegrity
}

// ColumnarEntropyLimitError reports a declared LIMIT, an input-tied bound
// (declared length or model arena out of proportion to the frame bytes) or the
// decode work budget. Named on purpose: the conformance vectors
// (pact/columnar-entropy-vectors, expect "limit") require the condition to be
// distinguishable from damage - FFI rc -3.
type ColumnarEntropyLimitError struct{ Msg string }

func (e *ColumnarEntropyLimitError) Error() string { return "boom: " + e.Msg }

// Is makes errors.Is true for both ErrColumnarEntropyLimit and
// ErrColumnarEntropyIntegrity.
func (e *ColumnarEntropyLimitError) Is(target error) bool {
	return target == ErrColumnarEntropyLimit || target == ErrColumnarEntropyIntegrity
}

// ColumnarEntropyFormatError reports bytes that are not a decodable Columnar-E
// v1 frame: another format, the reserved 0xC0, or a FUTURE version. FFI rc -2.
type ColumnarEntropyFormatError struct {
	Byte    byte
	HasByte bool
	Reason  string
}

func (e *ColumnarEntropyFormatError) Error() string {
	if !e.HasByte {
		return "boom: not a BOOM Columnar-E frame: " + e.Reason
	}
	if name := ColumnarEntropyHeaderName(e.Byte); name != "" {
		return fmt.Sprintf("boom: not a decodable BOOM Columnar-E frame (header byte 0x%02x, %s): %s",
			e.Byte, name, e.Reason)
	}
	return fmt.Sprintf("boom: not a BOOM Columnar-E frame (first byte 0x%02x): %s", e.Byte, e.Reason)
}

// Is makes errors.Is(err, ErrNotColumnarEntropy) true.
func (e *ColumnarEntropyFormatError) Is(target error) bool { return target == ErrNotColumnarEntropy }

// ColumnarEntropyHeaderName describes a byte in the Columnar-E header range
// 0xC0..0xCF, or returns "" for any other byte. Naming the whole range is what
// lets a reserved or future header be REFUSED BY NAME; only 0xC1 and 0xC9 are
// decodable (see IsColumnarEntropyFrame).
func ColumnarEntropyHeaderName(b byte) string {
	if b < 0xC0 || b > 0xCF {
		return ""
	}
	switch b {
	case ColumnarEntropyHeaderCoded:
		return "BOOM Columnar-E v1 (range-coded body)"
	case ColumnarEntropyHeaderStored:
		return "BOOM Columnar-E v1 (stored body)"
	case 0xC0:
		return "BOOM Columnar-E, reserved version 0 (INVALID, never emitted)"
	}
	return fmt.Sprintf("BOOM Columnar-E future header 0x%02x - this build implements v1 only (0xC1 / 0xC9)", b)
}

// IsColumnarEntropyFrame reports whether byte 0 is a decodable Columnar-E v1
// header (0xC1 or 0xC9), compared WHOLE. A SNIFF, not proof - see the package
// comment on context gating. Length is not checked here: a frame too short to
// hold its length field is a DAMAGED Columnar-E frame (integrity), not plain
// bytes, once the caller has framed the body as BOOM.
func IsColumnarEntropyFrame(data []byte) bool {
	return len(data) >= 1 && (data[0] == ColumnarEntropyHeaderCoded || data[0] == ColumnarEntropyHeaderStored)
}

// columnarEntropyCheckHeader is the shared pre-FFI check: empty input and any
// byte 0 other than 0xC1/0xC9 are format errors, named.
func columnarEntropyCheckHeader(data []byte) error {
	if len(data) == 0 {
		return &ColumnarEntropyFormatError{Reason: "empty input"}
	}
	if !IsColumnarEntropyFrame(data) {
		reason := "byte 0 is not a BOOM Columnar-E header"
		if ColumnarEntropyHeaderName(data[0]) != "" {
			reason = "this build decodes Columnar-E v1 only (header bytes 0xC1 and 0xC9)"
		}
		return &ColumnarEntropyFormatError{Byte: data[0], HasByte: true, Reason: reason}
	}
	return nil
}

// columnarEntropyNativeRequired is the refusal for a build or library that
// cannot decode Columnar-E. It names the format and the library version it
// needs, and wraps *NativeRequiredError so errors.Is(err, ErrNativeRequired)
// still holds for callers that classify "no codec here".
func columnarEntropyNativeRequired(have int) error {
	return fmt.Errorf("boom: BOOM Columnar-E (0xC1/0xC9) decode needs libboom_lz >= %d "+
		"(boom_columnar_entropy_decode); this build has boom_ffi_version() = %d: %w",
		ColumnarEntropyMinFFIVersion, have, &NativeRequiredError{Format: FormatColumnarEntropy})
}
