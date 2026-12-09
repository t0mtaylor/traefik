package boomrouting

// Cheap structural probes.
//
// Every probe here is ONE pass over the body, with no allocation proportional
// to the input and no encode. That budget is the whole point: the brain must be
// affordable at an edge worker's ~10 ms CPU limit, where a single brotli-11
// encode of a 20 KB body already costs more.
//
// A probe is a HINT. Nothing here is permitted to be the last word on
// correctness -- LooksMinified in particular is necessary-but-not-sufficient and
// the byte comparison at verify-on-selection is the authority. The division of
// labour is deliberate: probes decide what is WORTH ENCODING, verification
// decides what is SAFE TO SERVE.

import "strings"

const (
	byteSP        = 0x20
	byteTAB       = 0x09
	byteLF        = 0x0a
	byteCR        = 0x0d
	byteQUOTE     = 0x22
	byteBACKSLASH = 0x5c
	byteLBRACE    = 0x7b
	byteLBRACKET  = 0x5b
	byteMINUS     = 0x2d
)

func isSpaceByte(b byte) bool {
	return b == byteSP || b == byteTAB || b == byteLF || b == byteCR
}

// FirstNonSpaceByte returns the first non-whitespace byte, or -1 for an
// all-whitespace or empty body. The int return is what makes -1 expressible;
// a byte return would have to pick a sentinel that is also a legal byte.
func FirstNonSpaceByte(body []byte) int {
	for i := 0; i < len(body); i++ {
		if !isSpaceByte(body[i]) {
			return int(body[i])
		}
	}
	return -1
}

// BareContentType strips parameters and case-folds:
// `Application/JSON; charset=utf-8` -> `application/json`.
func BareContentType(contentType string) string {
	if semi := strings.IndexByte(contentType, ';'); semi != -1 {
		contentType = contentType[:semi]
	}
	return strings.ToLower(strings.TrimSpace(contentType))
}

// DefaultTextTypes are the content types eligible for ShapeText. JSON is
// handled separately. Must stay in step with DEFAULT_TEXT_TYPES in
// src/routing/probe.ts.
var DefaultTextTypes = []string{
	"application/javascript",
	"application/xhtml+xml",
	"application/xml",
	"image/svg+xml",
	"text/css",
	"text/html",
	"text/javascript",
	"text/plain",
	"text/xml",
}

func claimsJSON(bare string) bool {
	return bare == "application/json" || bare == "text/json" || strings.HasSuffix(bare, "+json")
}

func claimsText(bare string, textTypes []string) bool {
	for _, t := range textTypes {
		if t == bare {
			return true
		}
	}
	return strings.HasSuffix(bare, "+xml")
}

// HasBoomMagic reports whether the body starts with the 4-byte BOOM magic.
func HasBoomMagic(body []byte) bool {
	return len(body) >= 4 &&
		body[0] == 0x42 && body[1] == 0x4f && body[2] == 0x4f && body[3] == 0x4d
}

// isJSONStart reports whether b can begin a JSON document: { [ " - 0-9 t f n.
func isJSONStart(first int) bool {
	return first == byteLBRACE ||
		first == byteLBRACKET ||
		first == byteQUOTE ||
		first == byteMINUS ||
		(first >= 0x30 && first <= 0x39) ||
		first == 0x74 || // t: true
		first == 0x66 || // f: false
		first == 0x6e //   n: null
}

// HasUTF8BOM reports whether the body starts with the UTF-8 byte-order mark EF BB BF.
func HasUTF8BOM(body []byte) bool {
	return len(body) >= 3 && body[0] == 0xef && body[1] == 0xbb && body[2] == 0xbf
}

// ValidUTF8 is a strict, linear UTF-8 validator (Unicode Table 3-7): it rejects
// overlong forms, UTF-16 surrogates encoded as UTF-8 (CESU-8), code points above
// U+10FFFF, stray continuation bytes and truncated sequences. It is a byte-for-byte
// port of isValidUtf8 in src/routing/probe.ts and valid_utf8 in routing.hpp rather
// than a call to unicode/utf8.Valid, so that the three ports are visibly the same
// function; the shared classify vectors pin that they agree (and utf8.Valid
// implements the same definition).
func ValidUTF8(body []byte) bool {
	n := len(body)
	i := 0
	for i < n {
		c := body[i]
		switch {
		case c < 0x80:
			i++
		case c >= 0xc2 && c <= 0xdf:
			if i+1 >= n || body[i+1]&0xc0 != 0x80 {
				return false
			}
			i += 2
		case c >= 0xe0 && c <= 0xef:
			if i+2 >= n {
				return false
			}
			lo, hi := byte(0x80), byte(0xbf)
			if c == 0xe0 {
				lo = 0xa0 // no overlongs
			}
			if c == 0xed {
				hi = 0x9f // no surrogates
			}
			if c1 := body[i+1]; c1 < lo || c1 > hi || body[i+2]&0xc0 != 0x80 {
				return false
			}
			i += 3
		case c >= 0xf0 && c <= 0xf4:
			if i+3 >= n {
				return false
			}
			lo, hi := byte(0x80), byte(0xbf)
			if c == 0xf0 {
				lo = 0x90 // no overlongs
			}
			if c == 0xf4 {
				hi = 0x8f // nothing above U+10FFFF
			}
			if c1 := body[i+1]; c1 < lo || c1 > hi || body[i+2]&0xc0 != 0x80 || body[i+3]&0xc0 != 0x80 {
				return false
			}
			i += 4
		default:
			return false // 80..C1 as a lead byte, or F5..FF
		}
	}
	return true
}

// ClassifyShape classifies the body.
//
// A Content-Type is a CLAIM; the first byte is EVIDENCE, and where they
// disagree the evidence wins. `application/json` whose first non-space byte is
// `<` is not JSON, and handing it to a JSON engine buys a guaranteed-failed
// encode. The reverse -- a JSON body mislabelled `text/plain` -- stays ShapeText
// on purpose: Content-Type is what the client will dispatch on, and a shape the
// client cannot guess is not a shape we may encode to.
//
// ORDER OF CHECKS (identical to classifyShape in src/routing/probe.ts, which
// states the reasons; pinned by the shared classify vectors):
//
//  1. BOOM magic -> ShapeBoom_binary; 2. no Content-Type -> ShapeOpaque;
//  3. Content-Type claims JSON: skip ONE leading UTF-8 BOM; a first non-space
//     byte (after it) that is not a JSON start -> ShapeText; a BOM ->
//     ShapeJson_octets; a body that is not valid UTF-8 -> ShapeJson_octets;
//     otherwise ShapeJson;
//  4. Content-Type claims text -> ShapeText; 5. otherwise ShapeOpaque.
//
// A nil textTypes means DefaultTextTypes. A non-nil EMPTY slice means "no text
// types are eligible", which is a different instruction and is honoured.
func ClassifyShape(body []byte, contentType string, textTypes []string) Shape {
	if HasBoomMagic(body) {
		return ShapeBoom_binary
	}
	if textTypes == nil {
		textTypes = DefaultTextTypes
	}
	bare := BareContentType(contentType)
	if bare == "" {
		return ShapeOpaque
	}
	if claimsJSON(bare) {
		bom := HasUTF8BOM(body)
		rest := body
		if bom {
			rest = body[3:]
		}
		if !isJSONStart(FirstNonSpaceByte(rest)) {
			return ShapeText
		}
		if bom || !ValidUTF8(body) {
			return ShapeJson_octets
		}
		return ShapeJson
	}
	if claimsText(bare, textTypes) {
		return ShapeText
	}
	return ShapeOpaque
}

// LooksMinified reports that there is no insignificant whitespace outside
// string literals.
//
// This is the GATE PRE-FILTER for every KindDocument engine under ByteExact.
// Pretty-printed JSON is the overwhelmingly common failing case and this catches
// all of it in one pass: 42 of the 156 real payloads in
// benchmarks/micro-json/corpus and all six pact/fixtures bodies are
// pretty-printed on disk.
//
// It is NOT a proof that the body equals its own re-serialisation -- {"a":1.0}
// has no stray whitespace and still re-serialises to {"a":1}. That residue is
// caught by the byte comparison at verify-on-selection, which is why this probe
// is allowed to be cheap and approximate.
func LooksMinified(body []byte) bool {
	inString := false
	escaped := false
	for i := 0; i < len(body); i++ {
		b := body[i]
		if inString {
			switch {
			case escaped:
				escaped = false
			case b == byteBACKSLASH:
				escaped = true
			case b == byteQUOTE:
				inString = false
			}
			continue
		}
		if b == byteQUOTE {
			inString = true
			continue
		}
		if isSpaceByte(b) {
			return false
		}
	}
	return true
}

// Probe computes every feature the brain reads, in one pass each, using
// DefaultTextTypes.
//
// exactness is a CALLER DECLARATION, never inferred. An HTTP response coding is
// always ByteExact; ValueExact has to be asked for by a caller that knows its
// consumer only ever parses. An empty exactness is read as ByteExact, so a
// caller who thinks about none of this gets the correct behaviour.
func Probe(body []byte, contentType string, ex Exactness) Features {
	return ProbeWith(body, contentType, ex, nil)
}

// ProbeWith is Probe with an explicit text-type list. A nil list means
// DefaultTextTypes.
func ProbeWith(body []byte, contentType string, ex Exactness, textTypes []string) Features {
	if ex == "" {
		ex = ByteExact
	}
	shape := ClassifyShape(body, contentType, textTypes)
	// LooksMinified is only MEANINGFUL for json -- it is the pre-filter for the
	// document codecs, and those accept only json. Computing it for text would
	// invite a reader to treat it as a general property of the body, and spend
	// an O(n) pass to produce a field nothing may act on.
	minified := false
	if shape == ShapeJson {
		minified = LooksMinified(body)
	}
	return Features{
		Size:          int64(len(body)),
		Shape:         shape,
		Exactness:     ex,
		LooksMinified: minified,
	}
}
