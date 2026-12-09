// HTTP body dispatch for the BOOM HTTP contract
// (docs/plans/HTTP-CLIENT-CONTRACT-2026-08-27.md).
//
// Servers negotiate on `Accept-Encoding: boom` and answer with
// `Content-Encoding: boom` while leaving Content-Type unchanged. The body is
// therefore dispatched on its leading BYTES (never on Content-Type), in the
// same order as the browser extension's decodeBuffer():
//
//	CM / CL (no BOOM header)      -> CSS Micro decode            -> bytes
//	0xB1 / 0xB9 (no BOOM header)  -> BOOM Micro decode           -> bytes
//	0xC1 / 0xC9 (no BOOM header)  -> BOOM Columnar-E decode      -> bytes
//	                                 (ONLY under Content-Encoding: boom - see
//	                                  decodeHTTPBody; one byte is not a magic)
//	BOOM + 0x81                   -> streaming Text LZ decode    -> bytes
//	BOOM v2 + 0x01, or 0x06       -> buffered Text LZ decode     -> bytes
//	BOOM + 0x00, or v1 + 0x01     -> Binary Object decode        -> value
//	BOOM + 0x16                   -> JSON LZ Turbo               -> (no Go decoder: error)
//	BOOM + 0x25                   -> Quantum decompress          -> bytes (verbatim JSON text)
//	BOOM + 0x26                   -> Quantum -> Binary Object    -> value
//	anything else                 -> error naming the flag
//
// The decoded body is then shaped by the response Content-Type: JSON types
// yield a value, text types a string, everything else bytes.
package boom

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
)

// Format identifies the wire format of an HTTP body, as sniffed from its
// leading bytes. BOOM flags are rendered as "0xNN"; CSS Micro carries no BOOM
// header and is identified by its two-letter magic.
type Format string

const (
	FormatPlain        Format = "plain"
	FormatBinaryObject Format = "0x00"
	FormatTextLZ       Format = "0x01"
	// FormatBinaryObjectDict is flag 0x01 at VERSION 0x01: a Binary Object
	// whose strings use the 0x61 DICT_REF marker into the shared 299-word
	// dictionary (dictionary.go). Byte 5 alone cannot tell it apart from
	// FormatTextLZ, which is flag 0x01 at version 0x02 - see SniffFormat.
	FormatBinaryObjectDict Format = "0x01-dict"
	FormatTextStored       Format = "0x06"
	FormatJSONLZTurbo      Format = "0x16"
	FormatQuantumJSON      Format = "0x25"
	FormatQuantumBOOM      Format = "0x26"
	FormatStreamingLZ      Format = "0x81"
	// FormatPpmdText is flag 0x1B at version 0x02: the PPMd Text wire (large
	// JS/HTML, opt-in). DECODE ONLY and native-only - it is inverted by
	// libboom_lz's PPMd decoder (boom_ppmd_text_decode_frame), which handles
	// both method bytes (0x01 Ppmd8 var.I, 0x02 Ppmd7 var.H) internally, so
	// the binding forwards the whole frame.
	FormatPpmdText   Format = "0x1b"
	FormatCSSMicroCM Format = "CSS-Micro-CM"
	FormatCSSMicroCL Format = "CSS-Micro-CL"
	// FormatBC7Lossless is the BOOMStorage BC7 lossless game-asset codec: a
	// Quantum-native standalone-DDS payload (NO BOOM header; byte 0 = 0xD1,
	// byte 1 = 0x70). Decoded only through the libboom_lz FFI
	// (boom_bc7_decode_lossless); it is not an HTTP wire format.
	FormatBC7Lossless Format = "BC7-lossless"
)

// IsBoom reports whether the format is a BOOM-encoded body (anything but plain).
func (f Format) IsBoom() bool { return f != FormatPlain && f != "" }

// IsBinaryObject reports whether the format carries a Binary Object value tree
// at offset 6, i.e. whether Decode can read it. Both spellings of the header
// qualify: flag 0x00, and flag 0x01 at version 0x01 (the dictionary form).
func (f Format) IsBinaryObject() bool {
	return f == FormatBinaryObject || f == FormatBinaryObjectDict
}

// SniffFormat identifies the wire format from the leading bytes of a body.
// Returns FormatPlain when the body carries none of the BOOM magic, the
// CSS Micro magic, or a BOOM Micro header byte.
//
// FormatMicro is reported HONESTLY here and gated elsewhere. A BOOM Micro
// frame is self-framed: byte 0 (0xB1 coded / 0xB9 stored) is the whole header,
// so the sniff is ONE byte of evidence where "BOOM", "CM" and "CL" are chosen
// magics. decodeHTTPBody therefore decodes a micro-sniffing body only when
// Content-Encoding: boom framed it as BOOM, and downgrades it to FormatPlain
// otherwise (spec 3.6) - decoding on the byte alone would corrupt any binary
// download that happens to start 0xB1.
//
// Byte 5 is VERSION-QUALIFIED: 0x01 is genuinely ambiguous and MUST be read
// together with byte 4.
//
//	version 0x02 + 0x01 -> Text LZ (an rANS bitstream; no value tree at offset 6)
//	version 0x01 + 0x01 -> Binary Object whose strings use 0x61 DICT_REF into
//	                       the shared 299-word dictionary (dictionary.go)
//
// Ruby (pure and C ext) sets that bit whenever dictionary interning is on,
// which is its DEFAULT, so ordinary Ruby output is "BOOM 01 01". Sniffing on
// byte 5 alone routed it to the Text LZ branch, which in the pure-Go build
// reported *NativeRequiredError ("rebuild with -tags boom_native") for a body
// that Decode reads perfectly. Decode itself (boom.go) has always been
// version-qualified; this mirrors it.
func SniffFormat(body []byte) Format {
	if len(body) >= 2 && body[0] == 'C' {
		switch body[1] {
		case 'M':
			return FormatCSSMicroCM
		case 'L':
			return FormatCSSMicroCL
		}
	}
	if IsValidBoom(body) {
		if body[5] == FlagTextLZ && body[4] == FormatVersion {
			return FormatBinaryObjectDict
		}
		// JSON LZ Turbo ORs mode bits into the top three bits of byte 5, so the
		// wire byte is 0x76 / 0x56 / 0x16, never a bare 0x16. Recognise it by
		// the 5-bit base (flag & 0x1F == 0x16); nothing else in the flag set
		// (0x00/0x01/0x06/0x25/0x26/0x81) shares that base, so the match is
		// unambiguous. Without this a real Turbo frame sniffs as "0x76" and
		// matches no case in DecodeBody.
		if body[5]&0x1F == 0x16 {
			return FormatJSONLZTurbo
		}
		return Format(fmt.Sprintf("0x%02x", body[5]))
	}
	// Checked LAST, deliberately: a body carrying the BOOM magic is never
	// Micro ('B' = 0x42), and CM/CL ('C' = 0x43) never collide with 0xB1/0xB9,
	// so ordering one ambiguous byte ahead of a four-byte chosen magic would
	// only ever weaken the sniff. IsMicroFrame compares the WHOLE header byte:
	// 0xB2 is a FUTURE version and must not sniff as v1 (micro.go).
	if IsMicroFrame(body) {
		return FormatMicro
	}
	// BOOM Columnar-E: the same one-byte, context-gated sniff as Micro, and the
	// same WHOLE-byte rule - 0xC1/0xC9 only. 0xC0 (reserved) and 0xC2..0xCF
	// (future versions) are NOT sniffed as Columnar-E; under Content-Encoding:
	// boom decodeHTTPBody refuses them by name (ColumnarEntropyHeaderName).
	if IsColumnarEntropyFrame(body) {
		return FormatColumnarEntropy
	}
	return FormatPlain
}

// ErrNativeRequired is the sentinel matched (via errors.Is) by every
// *NativeRequiredError: the wire format can only be decoded by the native
// libboom_lz library and this binary was built without CGO.
var ErrNativeRequired = errors.New("boom: native libboom_lz library required")

// ErrNativeUnavailable is returned by the native encoder/decoder entry points
// in the DEFAULT (pure-Go) build, where the C++ libboom_lz library is not linked
// in. The native path is opt-in behind the boom_native build tag so that a bare
// `go get` works on a stock toolchain; see text_lz_native_stub.go.
// errors.Is(err, ErrNativeUnavailable) also matches every *NativeRequiredError.
var ErrNativeUnavailable = errors.New("boom: native Text LZ unavailable; rebuild with -tags boom_native (requires CGO and libboom_lz)")

// NativeRequiredError reports a body whose format (0x81 streaming Text LZ,
// CSS Micro, ...) the pure-Go build cannot decode. It is never swallowed: the
// client returns it instead of guessing or handing back raw bytes.
type NativeRequiredError struct {
	Format Format
}

func (e *NativeRequiredError) Error() string {
	return fmt.Sprintf("boom: decoding %s requires the native libboom_lz library "+
		"(rebuild with -tags boom_native, CGO_ENABLED=1 and libboom_lz.{so,dylib} on the library path)", e.Format)
}

// Is makes errors.Is(err, ErrNativeRequired) and errors.Is(err, ErrNativeUnavailable) true.
func (e *NativeRequiredError) Is(target error) bool {
	return target == ErrNativeRequired || target == ErrNativeUnavailable
}

// UnsupportedFormatError reports a BOOM flag (or CSS Micro variant) that no Go
// decoder handles, e.g. 0x16 JSON LZ Turbo or a corrupt/unknown flag byte.
type UnsupportedFormatError struct {
	Format Format
	Reason string
}

func (e *UnsupportedFormatError) Error() string {
	if e.Reason != "" {
		return fmt.Sprintf("boom: unsupported wire format %s: %s", e.Format, e.Reason)
	}
	return fmt.Sprintf("boom: unsupported wire format %s", e.Format)
}

// UnsupportedEncodingError reports a Content-Encoding the client does not
// handle: a chained value such as "boom, gzip", or an encoding other than
// boom/identity that the transport did not undo.
type UnsupportedEncodingError struct {
	Encoding string
}

func (e *UnsupportedEncodingError) Error() string {
	return fmt.Sprintf("boom: unsupported Content-Encoding %q (only \"boom\" or identity are handled; chained encodings are not)", e.Encoding)
}

// ErrEncodingMismatch is returned when the response claims Content-Encoding: boom
// but the body carries neither the BOOM magic nor the CSS Micro magic.
var ErrEncodingMismatch = errors.New("boom: Content-Encoding is boom but the body has no BOOM/CSS Micro magic")

// Stats mirrors the X-Boom-* response headers every BOOM server module sends.
type Stats struct {
	OriginalSize   int64  // X-Boom-Original-Size
	CompressedSize int64  // X-Boom-Compressed-Size
	Quality        int    // X-Boom-Quality
	OriginalType   string // X-Boom-Original-Type (nginx: X-Boom-Original-Content-Type)
	Source         string // X-Boom-Source, informational (nginx-filter, go-middleware, ...)
	Mode           string // X-Boom-Mode, informational (buffered / streaming)
}

// Present reports whether any X-Boom-* stats header was found.
func (s Stats) Present() bool {
	return s.OriginalSize != 0 || s.CompressedSize != 0 || s.Quality != 0 || s.OriginalType != "" || s.Source != "" || s.Mode != ""
}

// Stats header names (the middleware emits them, the client parses them).
const (
	HeaderOriginalSize        = "X-Boom-Original-Size"
	HeaderCompressedSize      = "X-Boom-Compressed-Size"
	HeaderQuality             = "X-Boom-Quality"
	HeaderOriginalType        = "X-Boom-Original-Type"
	HeaderOriginalContentType = "X-Boom-Original-Content-Type" // nginx / browser-extension spelling
	HeaderSource              = "X-Boom-Source"
	HeaderMode                = "X-Boom-Mode"
)

// ParseStats reads the X-Boom-* stats headers (missing headers stay zero).
func ParseStats(h http.Header) Stats {
	atoi := func(v string) int64 {
		n, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
		if err != nil {
			return 0
		}
		return n
	}
	s := Stats{
		OriginalSize:   atoi(h.Get(HeaderOriginalSize)),
		CompressedSize: atoi(h.Get(HeaderCompressedSize)),
		Quality:        int(atoi(h.Get(HeaderQuality))),
		OriginalType:   h.Get(HeaderOriginalType),
		Source:         h.Get(HeaderSource),
		Mode:           h.Get(HeaderMode),
	}
	if s.OriginalType == "" {
		s.OriginalType = h.Get(HeaderOriginalContentType)
	}
	return s
}

// DecodedBody is the result of DecodeBody: the wire format that was found and
// either the decoded bytes (text formats, CSS Micro, plain passthrough) or the
// decoded value (Binary Object and Quantum formats).
type DecodedBody struct {
	Format  Format
	Bytes   []byte      // set when !IsValue (for FormatPlain: the body itself)
	Value   interface{} // set when IsValue
	IsValue bool
}

// DecodeBody dispatches on the leading bytes of body (see the package comment
// for the order) and decodes it. A plain body is returned untouched with
// Format == FormatPlain. Formats without a Go decoder return an
// *UnsupportedFormatError; formats that need libboom_lz return a
// *NativeRequiredError from a non-CGO build.
func DecodeBody(body []byte) (DecodedBody, error) {
	format := SniffFormat(body)
	switch format {
	case FormatPlain:
		return DecodedBody{Format: format, Bytes: body}, nil

	case FormatCSSMicroCM, FormatCSSMicroCL:
		out, err := CSSMicroDecodeNative(body)
		if err != nil {
			return DecodedBody{Format: format}, err
		}
		return DecodedBody{Format: format, Bytes: out}, nil

	case FormatMicro:
		// BOOM Micro recovers the ORIGINAL JSON TEXT, so it joins the other
		// byte-yielding formats and is shaped by the Content-Type exactly as
		// they are - never parsed and re-serialised (re-marshalling recovered
		// JSON lost precision in the Go CLI: 12345678901234567890 came back as
		// ...567000).
		//
		// Reaching this case means the CALLER framed the body as BOOM: either
		// Content-Encoding: boom (decodeHTTPBody gates it) or an explicit
		// DecodeBody call. In a build without libboom_lz, MicroDecodeNative
		// returns a *NativeRequiredError naming the format - never raw bytes.
		out, err := MicroDecodeNative(body)
		if err != nil {
			// Name the format in the message while keeping the wrapped error's
			// CLASS intact: errors.Is(err, ErrMicroLimit) must still separate a
			// deliberate limit stop from a damaged frame, and
			// errors.Is(err, ErrNativeRequired) must still say "no codec here".
			return DecodedBody{Format: format}, fmt.Errorf("%s: %w", MicroHeaderName(body[0]), err)
		}
		return DecodedBody{Format: format, Bytes: out}, nil

	case FormatColumnarEntropy:
		// Columnar-E recovers minified JSON TEXT, returned verbatim and shaped
		// by the Content-Type like Micro - never parsed and re-serialised. As
		// for Micro, reaching this case means the caller framed the body as
		// BOOM (Content-Encoding: boom, or an explicit DecodeBody call). The
		// pure-Go build refuses it by name (needs libboom_lz >= 13800).
		out, err := ColumnarEntropyDecode(body)
		if err != nil {
			return DecodedBody{Format: format}, fmt.Errorf("%s: %w", ColumnarEntropyHeaderName(body[0]), err)
		}
		return DecodedBody{Format: format, Bytes: out}, nil

	case FormatStreamingLZ:
		out, err := TextDecodeStreamingNative(body)
		if err != nil {
			return DecodedBody{Format: format}, err
		}
		return DecodedBody{Format: format, Bytes: out}, nil

	case FormatPpmdText:
		// PPMd Text (flag 0x1B) recovers the original text bytes. Native-only:
		// there is no pure-Go PPMd decoder, so a non-CGO build returns a
		// *NativeRequiredError naming the format rather than raw bytes.
		out, err := PpmdTextDecodeNative(body)
		if err != nil {
			return DecodedBody{Format: format}, err
		}
		return DecodedBody{Format: format, Bytes: out}, nil

	case FormatTextLZ, FormatTextStored:
		out, err := textDecodeBytes(body)
		if err != nil {
			return DecodedBody{Format: format}, err
		}
		return DecodedBody{Format: format, Bytes: out}, nil

	case FormatQuantumJSON:
		// 0x25 recovers the ORIGINAL JSON TEXT, so it yields BYTES and is shaped
		// by the Content-Type exactly like Micro and the text formats - never
		// decoded to a value and re-serialised. Decode(body) would hand back a
		// parsed map, which shapeBody then re-marshals under octet-stream, and
		// Go reorders object keys on re-marshal: that was the WRONG-VALUE this
		// surface caught against pact/conformance/fixtures/quantum_json.expected
		// (the recovered JSON is byte-compared, not re-rendered).
		out, err := QuantumJSONBytes(body)
		if err != nil {
			return DecodedBody{Format: format}, fmt.Errorf("boom: %s decode failed: %w", format, err)
		}
		return DecodedBody{Format: format, Bytes: out}, nil

	case FormatBinaryObject, FormatBinaryObjectDict, FormatQuantumBOOM:
		// Decode handles 0x00 and the v1 0x01 dictionary form directly, and
		// 0x26 through the pure-Go Quantum decompressor (unwraps to a Binary
		// Object value tree).
		v, err := Decode(body)
		if err != nil {
			return DecodedBody{Format: format}, fmt.Errorf("boom: %s decode failed: %w", format, err)
		}
		return DecodedBody{Format: format, Value: v, IsValue: true}, nil

	case FormatJSONLZTurbo:
		// 0x16 (wire 0x76/0x56) recovers the ORIGINAL JSON TEXT through
		// libboom_lz (boom_json_lz_turbo_decode). It yields BYTES, shaped by the
		// Content-Type exactly like Micro and the text formats, and is NEVER
		// decoded to a value and re-serialised: Go reorders object keys and
		// truncates large integers on re-marshal. The stub build (no CGO) returns
		// a *NativeRequiredError naming the format - never a silent pass-through.
		out, err := JSONLZTurboDecodeNative(body)
		if err != nil {
			return DecodedBody{Format: format}, fmt.Errorf("boom: %s decode failed: %w", format, err)
		}
		return DecodedBody{Format: format, Bytes: out}, nil

	case FormatJSONPpmdDict:
		// 0x27 dict-primed PPMd recovers the ORIGINAL JSON bytes through
		// libboom_lz (ffi >= 11100). Version-qualified HERE because SniffFormat
		// renders byte 5 alone: a (1,0x27) body is not this format.
		if body[4] != 0x02 {
			return DecodedBody{Format: format}, &UnsupportedFormatError{Format: format, Reason: "flag 0x27 is defined only for version 0x02"}
		}
		out, err := JSONPpmdDictDecodeNative(body)
		if err != nil {
			return DecodedBody{Format: format}, fmt.Errorf("boom: %s decode failed: %w", format, err)
		}
		return DecodedBody{Format: format, Bytes: out}, nil

	case FormatPrimedText:
		// 0x28 primed PPMd text (web HTML/CSS/JS/XML) recovers the ORIGINAL
		// bytes through libboom_lz (ffi >= 11400) against registry dictionaries
		// verified by sha256. PrimedTextDecodeNative re-checks the version byte
		// and names "flag 0x28" + its rc in every refusal.
		out, err := PrimedTextDecodeNative(body)
		if err != nil {
			return DecodedBody{Format: format}, fmt.Errorf("boom: %s decode failed: %w", format, err)
		}
		return DecodedBody{Format: format, Bytes: out}, nil

	case FormatJSONStructPpmd:
		// 0x29 structural PPMd recovers the ORIGINAL body BYTES (whitespace and
		// key order included, CRC32-checked) through libboom_lz ffi >= 11200, so
		// it yields BYTES like Turbo and the text formats - never re-rendered.
		// JSONStructPpmdDecodeNative re-checks the VERSION byte (SniffFormat
		// renders byte 5 alone) and names "flag 0x29" in every refusal; the stub
		// build returns a named error.
		out, err := JSONStructPpmdDecodeNative(body)
		if err != nil {
			return DecodedBody{Format: format}, fmt.Errorf("boom: %s decode failed: %w", format, err)
		}
		return DecodedBody{Format: format, Bytes: out}, nil

	default:
		return DecodedBody{Format: format}, &UnsupportedFormatError{Format: format, Reason: "unknown BOOM flag"}
	}
}

// textDecodeBytes decodes a buffered Text LZ body (flag 0x01) or a stored-text
// block (flag 0x06). Flag 0x01 needs libboom_lz: the C++ encoder writes its
// rANS block in the 0x80 layout, which the pure-Go decoder in text_lz_rans.go
// does not implement (it only reads the pure-Go encoder's markers 4-11, see
// http_native_test.go), so a non-CGO build reports *NativeRequiredError rather
// than attempting it. A stored block (0x06) is the raw bytes behind a varint
// length and decodes in pure Go everywhere.
func textDecodeBytes(body []byte) ([]byte, error) {
	if NativeAvailable() {
		return TextDecodeNativeBytes(body)
	}
	if SniffFormat(body) != FormatTextStored {
		return nil, &NativeRequiredError{Format: FormatTextLZ}
	}
	s, err := TextDecode(body)
	if err != nil {
		return nil, err
	}
	return []byte(s), nil
}

// mediaType lowercases a Content-Type and strips its parameters.
func mediaType(contentType string) string {
	if i := strings.IndexByte(contentType, ';'); i >= 0 {
		contentType = contentType[:i]
	}
	return strings.ToLower(strings.TrimSpace(contentType))
}

// IsJSONContentType reports whether a Content-Type is JSON (application/json
// or any */*+json type). JSON bodies decode to a value.
func IsJSONContentType(contentType string) bool {
	mt := mediaType(contentType)
	return mt == "application/json" || strings.HasSuffix(mt, "+json")
}

// IsTextContentType reports whether a Content-Type decodes to a UTF-8 string:
// text/*, JavaScript, XML (including */*+xml) and SVG.
func IsTextContentType(contentType string) bool {
	mt := mediaType(contentType)
	switch {
	case strings.HasPrefix(mt, "text/"):
		return true
	case mt == "application/javascript", mt == "application/x-javascript", mt == "application/ecmascript":
		return true
	case mt == "application/xml", mt == "image/svg+xml", strings.HasSuffix(mt, "+xml"):
		return true
	}
	return false
}

// normalizeContentEncoding lowercases and trims a Content-Encoding value and
// maps the identity spellings to "".
func normalizeContentEncoding(ce string) string {
	ce = strings.ToLower(strings.TrimSpace(ce))
	if ce == "identity" {
		return ""
	}
	return ce
}

// decodeHTTPBody applies the contract's response rules: decide whether the
// body is BOOM (header or sniff), decode it, and shape the result by
// contentType. encoded reports whether a BOOM decode happened.
func decodeHTTPBody(contentEncoding, contentType string, body []byte) (decoded DecodedBody, shaped interface{}, encoded bool, err error) {
	ce := normalizeContentEncoding(contentEncoding)
	format := SniffFormat(body)

	// BOOM Micro is identified by CONTEXT, never by its bytes alone. Byte 0 is
	// the whole header (0xB1/0xB9), which a JPEG, a font or a zstd frame can
	// legitimately begin with, so without Content-Encoding: boom the sniff is
	// DOWNGRADED to plain and the body passes through byte-for-byte, unreported
	// as BOOM (spec 3.6). Decoding on the byte alone corrupts arbitrary binary
	// downloads - far worse than having no Micro support.
	// BOOM Columnar-E (0xC1/0xC9) is gated identically: one byte of evidence.
	if (format == FormatMicro || format == FormatColumnarEntropy) && ce != "boom" {
		format = FormatPlain
		decoded := DecodedBody{Format: FormatPlain, Bytes: body}
		if ce != "" {
			// A foreign coding the transport did not undo is still refused,
			// exactly as it is for every other body: the bytes are not what
			// they claim to be, whatever they start with.
			return decoded, nil, false, &UnsupportedEncodingError{Encoding: strings.TrimSpace(contentEncoding)}
		}
		shaped, err := shapeBody(decoded, contentType)
		return decoded, shaped, false, err
	}

	switch {
	case ce == "boom":
		if !format.IsBoom() {
			if len(body) == 0 {
				// Empty encoded body (HEAD, 204): nothing to decode.
				return DecodedBody{Format: FormatPlain, Bytes: body}, shapePlainEmpty(contentType), false, nil
			}
			// A body whose first byte IS a BOOM Micro header, but not one this
			// build implements (0xB2 is a FUTURE version, 0xB0 the reserved
			// version 0), gets a message that says so. The error CLASS is
			// unchanged - errors.Is(err, ErrEncodingMismatch) still holds -
			// because "Content-Encoding: boom but this is not a body I can
			// read" is the same failure; only the diagnosis gets richer.
			// Matching on (b0 & 0xF0) would instead DECODE 0xB2 as v1, which
			// is the conformance violation this branch exists to prevent.
			if name := MicroHeaderName(body[0]); name != "" {
				return DecodedBody{Format: format, Bytes: body}, nil, false,
					fmt.Errorf("%w (first byte 0x%02x is %s)", ErrEncodingMismatch, body[0], name)
			}
			// Same for the Columnar-E range: 0xC0 is reserved, 0xC2..0xCF are
			// future versions. Refused by NAME, never decoded as v1.
			if name := ColumnarEntropyHeaderName(body[0]); name != "" {
				return DecodedBody{Format: format, Bytes: body}, nil, false,
					fmt.Errorf("%w (first byte 0x%02x is %s)", ErrEncodingMismatch, body[0], name)
			}
			return DecodedBody{Format: format, Bytes: body}, nil, false, ErrEncodingMismatch
		}
	case ce == "":
		// No (or identity) encoding: still honour the bytes — proxies sometimes
		// strip Content-Encoding.
	default:
		return DecodedBody{Format: format, Bytes: body}, nil, false, &UnsupportedEncodingError{Encoding: strings.TrimSpace(contentEncoding)}
	}

	decoded, err = DecodeBody(body)
	if err != nil {
		return decoded, nil, false, err
	}
	shaped, err = shapeBody(decoded, contentType)
	if err != nil {
		return decoded, nil, decoded.Format.IsBoom(), err
	}
	return decoded, shaped, decoded.Format.IsBoom(), nil
}

// DecodeHTTPResponse decodes an HTTP response body per the contract and
// returns it in the shape the response Content-Type calls for:
//
//   - application/json and */*+json: a value (map[string]interface{},
//     []interface{}, string, float64/int64, bool, nil) — decoded directly from
//     Binary Object / Quantum bodies, or parsed from the decoded JSON text of
//     text-format bodies and plain bodies.
//   - text/*, application/javascript, application/xml, image/svg+xml: a string.
//   - anything else: []byte.
//
// The body is treated as BOOM when contentEncoding is "boom" (case-insensitive)
// or when its bytes sniff as BOOM / CSS Micro even without the header. BOOM
// Micro (0xB1/0xB9) is the one exception: a self-framed body is decoded ONLY
// under Content-Encoding: boom, and otherwise passes through untouched. Plain
// bodies (below the server's minimum length) pass through with the same shape
// rules. Chained or foreign encodings, unknown flags, and formats that need the
// native library in a non-CGO build all return typed errors — never raw bytes.
func DecodeHTTPResponse(contentEncoding, contentType string, body []byte) (interface{}, error) {
	_, shaped, _, err := decodeHTTPBody(contentEncoding, contentType, body)
	return shaped, err
}

func shapePlainEmpty(contentType string) interface{} {
	switch {
	case IsJSONContentType(contentType):
		return nil
	case IsTextContentType(contentType):
		return ""
	default:
		return []byte{}
	}
}

// shapeBody converts a decoded body into the contract's return shape for contentType.
func shapeBody(d DecodedBody, contentType string) (interface{}, error) {
	switch {
	case IsJSONContentType(contentType):
		if d.IsValue {
			return d.Value, nil
		}
		if len(d.Bytes) == 0 {
			return nil, nil
		}
		var v interface{}
		if err := json.Unmarshal(d.Bytes, &v); err != nil {
			return nil, fmt.Errorf("boom: %s body (format %s) is not valid JSON: %w", mediaType(contentType), d.Format, err)
		}
		return v, nil

	case IsTextContentType(contentType):
		if !d.IsValue {
			return string(d.Bytes), nil
		}
		if s, ok := d.Value.(string); ok {
			return s, nil
		}
		b, err := json.Marshal(d.Value)
		if err != nil {
			return nil, err
		}
		return string(b), nil

	default:
		if !d.IsValue {
			return d.Bytes, nil
		}
		if s, ok := d.Value.(string); ok {
			return []byte(s), nil
		}
		return json.Marshal(d.Value)
	}
}

// acceptsBoom reports whether an Accept-Encoding header value lists the boom
// token (with or without a q-value; q=0 refuses it).
func acceptsBoom(acceptEncoding string) bool {
	for _, part := range strings.Split(acceptEncoding, ",") {
		token, params, _ := strings.Cut(strings.TrimSpace(part), ";")
		if !strings.EqualFold(strings.TrimSpace(token), "boom") {
			continue
		}
		q := strings.TrimSpace(params)
		if strings.HasPrefix(strings.ToLower(q), "q=") {
			if v, err := strconv.ParseFloat(strings.TrimSpace(q[2:]), 64); err == nil && v <= 0 {
				return false
			}
		}
		return true
	}
	return false
}

// withBoomAcceptEncoding returns acceptEncoding with the boom token appended
// (or "boom" alone when empty).
func withBoomAcceptEncoding(acceptEncoding string) string {
	if acceptsBoom(acceptEncoding) {
		return acceptEncoding
	}
	if strings.TrimSpace(acceptEncoding) == "" {
		return "boom"
	}
	return strings.TrimSpace(acceptEncoding) + ", boom"
}
