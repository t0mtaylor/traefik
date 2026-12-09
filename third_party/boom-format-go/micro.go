// BOOM Micro - framing, limits and error surface (no cgo).
//
// BOOM Micro is the sub-2 KB JSON codec (src/micro in the reference). The codec
// itself is NOT ported to Go: the arithmetic coder and its ~126 KB of trained
// tables live in libboom_lz, which this package reaches through CGO in
// micro_native.go. What lives HERE is everything that must be true before a
// single byte reaches the C++ decoder, because the FFI cannot express it:
//
//   - the header byte, compared WHOLE (see MicroHeaderName)
//   - the LEB128 declared length, with the two limit rules that have their own
//     error NAME in the conformance vectors (pact/micro-vectors/MANIFEST.json)
//
// ## Wire layout (spec: src/micro/framing.ts)
//
//	[header byte] [varint originalLength] [checksum24 LE] [body]
//
// The header byte is 0xB0 | (stored << 3) | version, version in 1..7:
//
//	0xB1  BOOM Micro v1, arithmetic-coded body
//	0xB9  BOOM Micro v1, STORED body (payload verbatim)
//	0xB2..0xB7, 0xBA..0xBF  future versions - MUST be rejected, not decoded
//	0xB0, 0xB8              reserved version 0 - never emitted, invalid
//
// The version is the LOW THREE BITS OF THE SAME BYTE. Matching on
// (b & 0xF0) is a conformance violation, not a shortcut: it decodes 0xB2, a
// FUTURE version this build cannot read, as if it were v1. That is the byte-5
// ambiguity (CLAUDE.md's version/flag table) in a new namespace, and the whole
// reason the format spends a bit on the version rather than implying it.
//
// ## Context gating
//
// A one-byte header is a SNIFF, not a magic number: arbitrary binary can begin
// with 0xB1. IsMicroFrame is therefore safe to use only where the container has
// already said the body is BOOM (an explicit MicroDecodeNative call, or
// Content-Encoding: boom). SniffFormat reports the sniff honestly as
// FormatMicro, but the HTTP dispatcher (decodeHTTPBody) DECODES it only under
// Content-Encoding: boom and downgrades it to FormatPlain otherwise - decoding
// on the sniff alone corrupts binary bodies (spec 3.6).
package boom

import (
	"errors"
	"fmt"
)

// BOOM Micro header bytes (compare the WHOLE byte; see the package comment).
const (
	MicroHeaderCoded   byte = 0xB1 // v1, arithmetic-coded body
	MicroHeaderStored  byte = 0xB9 // v1, stored body (payload verbatim)
	MicroHeaderCodedLz byte = 0xB2 // v2, infix-LZ coded body
)

// MicroVersion is the (base) frame version this build implements. BOOM Micro v2
// (infix-LZ, header 0xB2) is also decoded; see MicroVersionLz. v2 is inherited
// through libboom_lz's boom_micro_decode, which accepts 0xB2 as of ffi 11000.
const MicroVersion = 1

// MicroVersionLz is the infix-LZ frame version (header byte 0xB2).
const MicroVersionLz = 2

// FormatMicro names BOOM Micro for the error types that report a format
// (NativeRequiredError, ...).
//
// SniffFormat RETURNS IT, and that is only half the contract. A one-byte
// header is a sniff, not a magic number, so the sniff is honest but the HTTP
// dispatcher must not ACT on a bare 0xB* body: decodeHTTPBody decodes it only
// under Content-Encoding: boom and otherwise downgrades the sniff to
// FormatPlain and passes the bytes through, exactly as the JS and Rust
// reference clients do, because decoding on the sniff alone corrupts binary
// (spec 3.6).
const FormatMicro Format = "micro"

// Limits from src/micro/framing.ts. NORMATIVE for every port: a frame that
// violates either one raises MicroLimitError BY NAME, so the conformance
// vectors stay classifiable.
const (
	// MicroMaxLength is the largest original length a frame may declare
	// (2^31 - 1). Capped there for ARITHMETIC portability, not policy: the
	// value fits an int32 in every one of the sixteen languages, so a hostile
	// frame cannot take a different error path in Go than in JavaScript.
	MicroMaxLength = 0x7fffffff
	// MicroVarintGroups is ceil(31/7): the most LEB128 groups a legal length
	// can occupy.
	MicroVarintGroups = 5
)

// FFI version gates. Both are libboom_lz boom_ffi_version() values.
const (
	// MicroMinFFIVersion is the version that first exported boom_micro_encode /
	// boom_micro_decode / boom_micro_max_size. Below it there is no codec here
	// at all.
	MicroMinFFIVersion = 10600

	// MicroLimitNamingFFIVersion is the version at which boom_micro_decode
	// began returning a DISTINCT code (-3) for a declared limit instead of
	// folding it into the generic -1.
	//
	// A SEPARATE, HIGHER gate than MicroMinFFIVersion on purpose. 10600 is
	// "the codec exists"; 10700 is "the codec can tell a limit from damage".
	// A binding compiled against 10700 and run against 10600 will never see
	// -3, so it must still degrade to *MicroIntegrityError - the superclass -
	// rather than mis-report a damaged frame as a limit. That is what
	// MicroNamesLimits guards.
	MicroLimitNamingFFIVersion = 10700
)

// Sentinels for errors.Is. MicroLimitError also matches ErrMicroIntegrity,
// mirroring the reference hierarchy where MicroLimitError is a SUBCLASS of
// MicroIntegrityError: a caller that already handles integrity failures keeps
// working, while a caller that wants to tell "damaged in transit" from
// "hostile or foreign input, and the decoder stopped early on purpose" can.
var (
	ErrMicroIntegrity = errors.New("boom: BOOM Micro frame failed its integrity check")
	ErrMicroLimit     = errors.New("boom: BOOM Micro frame exceeded a declared or implied limit")
	ErrNotMicro       = errors.New("boom: not a BOOM Micro v1 frame")
)

// MicroIntegrityError reports a frame whose declared length or 24-bit checksum
// does not match the bytes decoded from it, or that is truncated. A range coder
// NEVER fails on bad input - any bit sequence decodes to SOME symbol sequence -
// so this is the only thing standing between a damaged payload and silently
// wrong JSON. Partially decoded data is NEVER returned.
type MicroIntegrityError struct{ Msg string }

func (e *MicroIntegrityError) Error() string { return "boom: " + e.Msg }

// Is makes errors.Is(err, ErrMicroIntegrity) true.
func (e *MicroIntegrityError) Is(target error) bool { return target == ErrMicroIntegrity }

// MicroLimitError reports a declared or implied resource limit: a declared
// length above MicroMaxLength, a length varint longer than MicroVarintGroups
// groups, or the decoder's work budget.
//
// NAMED ON PURPOSE. pact/micro-vectors/MANIFEST.json requires these conditions
// to surface by error NAME - "not a generic parse error, not a timeout, and
// never a value" - so that a conformance run can tell a decoder that stopped
// deliberately from one that merely fell over.
type MicroLimitError struct{ Msg string }

func (e *MicroLimitError) Error() string { return "boom: " + e.Msg }

// Is makes both errors.Is(err, ErrMicroLimit) and errors.Is(err,
// ErrMicroIntegrity) true - the subclass relation of the reference.
func (e *MicroLimitError) Is(target error) bool {
	return target == ErrMicroLimit || target == ErrMicroIntegrity
}

// MicroFormatError reports bytes that are not a BOOM Micro v1 frame at all:
// another format entirely, or a FUTURE Micro version (0xB2, ...) this build
// does not implement. Distinct from MicroIntegrityError on purpose - "I cannot
// read this kind of frame" and "this frame is damaged" are different answers,
// and the FFI keeps them apart too (rc -2 vs rc -1).
type MicroFormatError struct {
	Byte    byte // first byte, when there was one
	HasByte bool
	Reason  string
}

func (e *MicroFormatError) Error() string {
	if !e.HasByte {
		return "boom: not a BOOM Micro frame: " + e.Reason
	}
	if name := MicroHeaderName(e.Byte); name != "" {
		return fmt.Sprintf("boom: not a decodable BOOM Micro frame (header byte 0x%02x, %s): %s",
			e.Byte, name, e.Reason)
	}
	return fmt.Sprintf("boom: not a BOOM Micro frame (first byte 0x%02x): %s", e.Byte, e.Reason)
}

// Is makes errors.Is(err, ErrNotMicro) true.
func (e *MicroFormatError) Is(target error) bool { return target == ErrNotMicro }

// MicroHeaderName describes a BOOM Micro header byte, or returns "" when the
// byte is not one. Version-qualified by construction: the version is the low
// three bits of the same byte, so there is no second byte to forget to read.
func MicroHeaderName(b byte) string {
	if b&0xf0 != 0xb0 {
		return ""
	}
	version := int(b & 0x07)
	stored := b&0x08 != 0
	if version == 0 {
		return "BOOM Micro, reserved version 0 (INVALID, never emitted)"
	}
	body := "arithmetic-coded body"
	if stored {
		body = "stored body"
	}
	if version != MicroVersion && version != MicroVersionLz {
		return fmt.Sprintf("BOOM Micro v%d (%s) - this build implements v%d and v%d only",
			version, body, MicroVersion, MicroVersionLz)
	}
	return fmt.Sprintf("BOOM Micro v%d (%s)", version, body)
}

// IsMicroFrame reports whether data is plausibly a BOOM Micro v1 frame: a
// 0xB1/0xB9 header byte plus room for the length varint and the 24-bit
// checksum.
//
// A SNIFF, not proof - see the package comment on context gating. Byte 0 in
// 0xB0..0xBF cannot collide with the BOOM envelope ('B' = 0x42), CSS Micro
// ('C' = 0x43) or any first byte of JSON (all < 0x80), so byte 0 alone
// separates the families; it does not separate Micro from arbitrary binary.
func IsMicroFrame(data []byte) bool {
	return len(data) >= 5 && (data[0] == MicroHeaderCoded || data[0] == MicroHeaderCodedLz || data[0] == MicroHeaderStored)
}

// microDeclaredLength validates the frame header and returns the declared
// original length. The two limit rules live here rather than in the FFI
// because libboom_lz collapses every decode failure to rc=-1, which cannot
// tell MicroLimitError from a checksum mismatch (see micro_native.go).
//
// Mirrors readVarint in src/micro/framing.ts exactly: at most
// MicroVarintGroups groups, value at most MicroMaxLength, both violations
// MicroLimitError. The accumulator never exceeds 5 groups = 2^35 - 1, which is
// exact in every language on the way to the check - that arithmetic agreement
// is the point of the cap.
func microDeclaredLength(data []byte) (int, error) {
	if len(data) == 0 {
		return 0, &MicroFormatError{Reason: "empty input"}
	}
	if data[0] != MicroHeaderCoded && data[0] != MicroHeaderCodedLz && data[0] != MicroHeaderStored {
		reason := "byte 0 is not a BOOM Micro header"
		if MicroHeaderName(data[0]) != "" {
			reason = "this build decodes v1/v2 only (header bytes 0xB1, 0xB2 and 0xB9)"
		}
		return 0, &MicroFormatError{Byte: data[0], HasByte: true, Reason: reason}
	}
	if len(data) < 5 {
		return 0, &MicroIntegrityError{Msg: fmt.Sprintf(
			"micro: frame is %d bytes; a header, length field and 24-bit checksum need at least 5", len(data))}
	}

	value, pos, mul := 0, 1, 1
	for i := 0; i < MicroVarintGroups; i++ {
		if pos >= len(data) {
			return 0, &MicroIntegrityError{Msg: "micro: truncated length field"}
		}
		b := data[pos]
		pos++
		value += int(b&0x7f) * mul
		if b&0x80 == 0 {
			if value > MicroMaxLength {
				return 0, &MicroLimitError{Msg: fmt.Sprintf(
					"micro: declared length %d exceeds the maximum %d (MICRO_MAX_LENGTH)",
					value, MicroMaxLength)}
			}
			return value, nil
		}
		mul *= 128
	}
	return 0, &MicroLimitError{Msg: fmt.Sprintf(
		"micro: length field longer than %d groups; the maximum declared length is %d (MICRO_MAX_LENGTH)",
		MicroVarintGroups, MicroMaxLength)}
}
