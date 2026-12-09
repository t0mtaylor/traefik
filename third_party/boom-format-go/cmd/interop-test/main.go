// BOOM boom-decode CLI - Go plugin.
//
// Dispatches on the (version, flag) PAIR of the 6-byte BOOM header, per
// pact/conformance/flag-matrix.json and the boom-decode header-dispatch
// contract. Byte 5 alone is AMBIGUOUS: (1,0x01) is a Binary Object using the
// shared dictionary, (2,0x01) is a Text LZ rANS bitstream with NO value tree
// at offset 6. Branching on byte 5 alone is a bug in either direction.
//
// Binary Object formats print JSON. Text LZ / Stored Text / Streaming LZ /
// CSS Micro / BOOM Micro / BOOM Columnar-E print the ORIGINAL BYTES verbatim - never
// JSON-stringified, never with an added newline. Before 2026-08-31 this CLI handed every payload to
// boom.Decode and json.Marshal'ed the result, so a Text LZ payload came out as
// a JSON string literal (14,482 bytes of escaped CSS against a 14,465-byte
// expected file) and Streaming LZ was rejected as "unsupported version".
//
// Anything this implementation cannot decode is rejected BY NAME on stderr with
// a non-zero exit. Never null, never an empty document, never raw bytes for a
// format we did not actually decode.
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"

	boom "github.com/t0mtaylor/boom-format-go"
)

const langName = "go"

// Exit codes (shared by every BOOM CLI):
//
//	0 success | 1 usage/IO error | 2 decode error | 3 format not supported here
const (
	exitUsage       = 1
	exitDecodeError = 2
	exitUnsupported = 3
)

func main() {
	data, err := readInput("boom-decode")
	if err != nil {
		fail(exitUsage, "%v", err)
	}
	dispatch(data)
}

// readInput reads argv[1], or all of stdin when no path is given. The Docker
// images also install docker/boom-cli-shims.sh, which spools stdin to a temp
// file, so both paths work in a container; this keeps the bare binary honest
// to the same contract outside one.
func readInput(tool string) ([]byte, error) {
	if len(os.Args) >= 2 && os.Args[1] != "-" {
		data, err := os.ReadFile(os.Args[1])
		if err != nil {
			return nil, fmt.Errorf("%s: cannot read file %s: %v", tool, os.Args[1], err)
		}
		return data, nil
	}
	data, err := io.ReadAll(os.Stdin)
	if err != nil {
		return nil, fmt.Errorf("%s: cannot read stdin: %v", tool, err)
	}
	return data, nil
}

func fail(code int, format string, a ...interface{}) {
	fmt.Fprintf(os.Stderr, "boom-decode: "+format+"\n", a...)
	os.Exit(code)
}

// writeRaw writes decoded bytes verbatim. No trailing newline: the output IS
// the original file.
func writeRaw(b []byte) {
	if _, err := os.Stdout.Write(b); err != nil {
		fail(exitUsage, "cannot write to stdout: %v", err)
	}
}

func writeJSON(v interface{}) {
	out, err := json.Marshal(v)
	if err != nil {
		fail(exitDecodeError, "cannot render decoded value as JSON: %v", err)
	}
	fmt.Println(string(out))
}

func dispatch(data []byte) {
	// 1. The 6-byte BOOM envelope.
	if len(data) >= 6 && data[0] == 0x42 && data[1] == 0x4F && data[2] == 0x4F && data[3] == 0x4D {
		v, f := data[4], data[5]
		switch {
		case v == 0x01 && (f == 0x00 || f == 0x01):
			// Binary Object, plain (0x00) or shared-dictionary (0x01). Ruby
			// emits the dictionary variant by default, so it is ordinary
			// traffic, not an edge case.
			decoded, err := boom.DecodeOrdered(data)
			if err != nil {
				fail(exitDecodeError, "Binary Object (version 0x%02x flag 0x%02x) decode failed: %v", v, f, err)
			}
			writeJSON(decoded)

		case v == 0x02 && (f == 0x01 || f == 0x06):
			out, err := textLZDecode(data)
			if err != nil {
				fail(exitDecodeError, "%s (version 0x%02x flag 0x%02x) decode failed: %v",
					boom.FlagDescription(f), v, f, err)
			}
			writeRaw(out)

		case v == 0x02 && f == 0x81:
			out, err := boom.TextDecodeStreamingNative(data)
			if err != nil {
				fail(exitDecodeError, "Streaming LZ (version 0x%02x flag 0x%02x) decode failed: %v", v, f, err)
			}
			writeRaw(out)

		case v == 0x02 && f == 0x27:
			// Dict-primed PPMd large JSON. The frame carries a varint dictId
			// (0 = cold) + a varint declared length, then a Ppmd7 var.H stream;
			// the preset dictionary is NEVER on the wire. The decoded bytes ARE
			// the original JSON document, so they go out VERBATIM like Text LZ
			// and Turbo. Needs libboom_lz (ffi >= 11100); the stub build returns
			// a named error. An unknown dictId is refused BY NAME in
			// json_ppmd_dict.go, never substituted or misread.
			out, err := boom.JSONPpmdDictDecodeNative(data)
			if err != nil {
				fail(exitUnsupported, "dict-primed PPMd (version 0x%02x flag 0x%02x) is not decodable by the %s implementation: %v",
					v, f, langName, err)
			}
			writeRaw(out)

		case v == 0x02 && f == 0x28:
			// Primed PPMd text (web HTML/CSS/JS/XML; PPMd and CM coders, layouts
			// 1/2/3). Stream records name registry dictIds whose blobs are verified
			// by sha256 before registration; the ORIGINAL bytes go out VERBATIM.
			// Needs libboom_lz ffi >= 11400 (stub build = named error).
			out, err := boom.PrimedTextDecodeNative(data)
			if err != nil {
				fail(exitUnsupported, "primed PPMd text (version 0x%02x flag 0x%02x) is not decodable by the %s implementation: %v",
					v, f, langName, err)
			}
			writeRaw(out)

		case v == 0x02 && f == 0x29:
			// Structural PPMd large JSON (flag 0x29): 0x27's dict-primed Ppmd7
			// stage behind invertible DEDUP / SPLIT transforms. Decodes to the
			// ORIGINAL body bytes (whitespace included), CRC32-checked, so they go
			// out VERBATIM. Needs libboom_lz ffi >= 11200 (stub build = named
			// error). The C decoder charges the amplification bound before any
			// allocation and per back-reference copy; a bomb is a named refusal.
			out, err := boom.JSONStructPpmdDecodeNative(data)
			if err != nil {
				fail(exitUnsupported, "structural PPMd (version 0x%02x flag 0x%02x) is not decodable by the %s implementation: %v",
					v, f, langName, err)
			}
			writeRaw(out)

		case v == 0x02 && f&0x1F == 0x16:
			// JSON LZ Turbo. The encoder ORs mode bits into the top three bits
			// of byte 5, so the wire flag is 0x76 / 0x56 / 0x16; mask the 5-bit
			// base to recognise it. The decompressed bytes ARE the original JSON
			// document, so they go out VERBATIM - like the Text LZ and Quantum
			// JSON branches, and like JS/Rust/C++. Re-marshalling would reorder
			// keys and truncate large integers. Needs libboom_lz (no pure-Go
			// Turbo decoder); the stub build returns a *NativeRequiredError.
			out, err := boom.JSONLZTurboDecodeNative(data)
			if err != nil {
				fail(exitUnsupported, "%s (version 0x%02x flag 0x%02x) is not decodable by the %s implementation: %v",
					boom.FlagDescription(f), v, f, langName, err)
			}
			writeRaw(out)

		case v == 0x02 && f == 0x1B:
			// PPMd Text. Native-only and params-agnostic: the binding forwards
			// the whole frame and the library dispatches on the method byte
			// (0x01 var.I / 0x02 var.H). The recovered bytes ARE the original
			// text, so they go out verbatim like Text LZ and Streaming LZ.
			out, err := boom.PpmdTextDecodeNative(data)
			if err != nil {
				fail(exitDecodeError, "%s (version 0x%02x flag 0x%02x) decode failed: %v",
					boom.FlagDescription(f), v, f, err)
			}
			writeRaw(out)

		case v == 0x01 && f == 0x25:
			// Quantum JSON. The decompressed bytes ARE the original JSON
			// document, so they go out VERBATIM - exactly like the Text LZ and
			// Stored Text branches above, and exactly like JS, Rust and C++.
			//
			// This used to share the 0x26 branch below: DecodeOrdered then
			// writeJSON. That re-marshalled the recovered text and was lossy in
			// four ways at once, one of them real data loss - the integer
			// 12345678901234567890 came back as 12345678901234567000, keys were
			// re-emitted alphabetically, "<" and "&" became \u003c / \u0026,
			// and 1.0 became 1. Nothing caught it because there is still no
			// 0x25 conformance fixture.
			out, err := boom.QuantumJSONBytes(data)
			if err != nil {
				fail(exitUnsupported, "%s (version 0x%02x flag 0x%02x) is not decodable by the %s implementation: %v",
					boom.FlagDescription(f), v, f, langName, err)
			}
			writeRaw(out)

		case v == 0x01 && f == 0x26:
			// Quantum BOOM Binary. DecodeOrdered unwraps the ZSTD frame and
			// decodes the recovered Binary Object - which may itself be the
			// (1,0x01) dictionary variant, so the inner check must use the
			// same version-qualified predicate as this one.
			// ORDERED, like the Binary Object branch above: plain Decode returns
			// map[string]interface{} and json.Marshal then sorts the keys, which
			// made this CLI the only one of fifteen to re-order a 0x26 document.
			decoded, err := boom.DecodeOrdered(data)
			if err != nil {
				fail(exitUnsupported, "%s (version 0x%02x flag 0x%02x) is not decodable by the %s implementation: %v",
					boom.FlagDescription(f), v, f, langName, err)
			}
			writeJSON(decoded)

		default:
			fail(exitUnsupported, "unsupported BOOM version 0x%02x flag 0x%02x (%s) in the %s implementation",
				v, f, boom.FlagDescription(f), langName)
		}
		return
	}

	// 2. CSS Micro: "CM" (dictionary) or "CL" (dictionary + LZ). No BOOM
	//    envelope - the 6 bytes are a double-digit percentage of a sub-2KB CSS
	//    payload, so the format carries its own 4-byte header instead.
	if len(data) >= 2 && data[0] == 0x43 && (data[1] == 0x4D || data[1] == 0x4C) {
		out, err := boom.CSSMicroDecodeNative(data)
		if err != nil {
			fail(exitUnsupported,
				"CSS Micro payload (first bytes 0x%02x 0x%02x, no BOOM version/flag envelope) is not supported by the %s implementation: %v",
				data[0], data[1], langName, err)
		}
		writeRaw(out)
		return
	}

	// 3. BOOM Micro. The VERSION is the low 3 bits of the same byte, so
	//    matching on (b0 & 0xF0) would decode 0xB2 - a FUTURE version - as v1.
	//    Only 0xB1 (coded) and 0xB9 (stored) are v1 and decodable; every other
	//    value in the range is rejected BY NAME, naming the version it is.
	if len(data) >= 1 && data[0] >= 0xB0 && data[0] <= 0xBF {
		out, err := boom.MicroDecodeNative(data)
		if err != nil {
			// A future version, a foreign payload or a build without
			// libboom_lz is "not supported here"; a damaged v1 frame is a
			// decode failure. Neither ever prints bytes.
			var format *boom.MicroFormatError
			var native *boom.NativeRequiredError
			if errors.As(err, &format) || errors.As(err, &native) {
				fail(exitUnsupported,
					"BOOM Micro frame (first byte 0x%02x, no BOOM version/flag envelope) is not supported by the %s implementation: %v",
					data[0], langName, err)
			}
			fail(exitDecodeError,
				"BOOM Micro frame (first byte 0x%02x, %s) decode failed: %v",
				data[0], boom.MicroHeaderName(data[0]), err)
		}
		writeRaw(out)
		return
	}

	// 4. BOOM Columnar-E. WHOLE-byte rule again: only 0xC1 (range-coded) and
	//    0xC9 (stored) are v1. 0xC0 (reserved) and 0xC2..0xCF (future versions)
	//    reach ColumnarEntropyDecode too, which refuses them BY NAME - they are
	//    never decoded as v1 and never fall through to "not BOOM".
	if len(data) >= 1 && data[0] >= 0xC0 && data[0] <= 0xCF {
		out, err := boom.ColumnarEntropyDecode(data)
		if err != nil {
			// A reserved/future header or a build without libboom_lz >= 13800 is
			// "not supported here"; a damaged or limit-breaking v1 frame is a
			// decode failure. Neither ever prints bytes.
			var format *boom.ColumnarEntropyFormatError
			if errors.As(err, &format) || errors.Is(err, boom.ErrNativeRequired) {
				fail(exitUnsupported,
					"BOOM Columnar-E frame (first byte 0x%02x, no BOOM version/flag envelope) is not supported by the %s implementation: %v",
					data[0], langName, err)
			}
			fail(exitDecodeError,
				"BOOM Columnar-E frame (first byte 0x%02x, %s) decode failed: %v",
				data[0], boom.ColumnarEntropyHeaderName(data[0]), err)
		}
		writeRaw(out)
		return
	}

	// 5. Not BOOM at all.
	first := byte(0)
	if len(data) > 0 {
		first = data[0]
	}
	fail(exitDecodeError,
		"not a BOOM payload: first byte 0x%02x is neither the \"BOOM\" magic (version/flag envelope) nor a CSS Micro, BOOM Micro or BOOM Columnar-E frame",
		first)
}

// textLZDecode returns the ORIGINAL BYTES of a buffered Text LZ (0x01) or
// Stored Text (0x06) payload. Prefers the libboom_lz binding, which is byte-
// identical to every server's encoder; falls back to the pure-Go rANS decoder
// in builds without cgo (`-tags boom_native` off), so this CLI never silently
// loses the format just because the shared library is absent.
func textLZDecode(data []byte) ([]byte, error) {
	if boom.NativeAvailable() {
		return boom.TextDecodeNativeBytes(data)
	}
	text, err := boom.TextDecode(data)
	if err != nil {
		return nil, err
	}
	return []byte(text), nil
}
