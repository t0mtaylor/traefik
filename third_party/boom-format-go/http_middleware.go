// Server-side BOOM transport encoding for net/http
// (docs/plans/HTTP-CLIENT-CONTRACT-2026-08-27.md "Middleware / handler").
//
//   - negotiation: only `Accept-Encoding` containing the token `boom`;
//   - strategy (CLAUDE.md "Server-Side Content Encoding Strategy"):
//     JSON <= MicroThreshold (opt-in)     -> BOOM Micro (self-framed 0xB1/0xB9)
//     body < MinLength (2048 B)          -> pass through
//     JSON < 10 KB                        -> 0x00 Binary Object
//     JSON >= 10 KB                       -> 0x81 streaming Text LZ (native)
//     HTML/CSS/JS/XML/text < 10 KB        -> 0x01 buffered Text LZ (native; 0x06 store guard)
//     HTML/CSS/JS/XML/text >= 10 KB       -> 0x81 streaming Text LZ (native)
//   - headers on every encoded response: Content-Encoding: boom,
//     Vary: Accept-Encoding (also on passthrough), Content-Length of the
//     encoded body (the response is buffered first), X-Boom-Original-Size,
//     X-Boom-Compressed-Size, X-Boom-Quality, X-Boom-Original-Type;
//     Content-Type unchanged;
//   - if encoding fails or would expand the body: plain, never a broken body.
//
// Text LZ (0x01/0x81) is produced only by the native libboom_lz encoder
// (CGO). Without it those responses pass through plain and the reason is
// logged once per process — never a foreign flag, never a silent fallback.
package boom

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"strconv"
	"strings"
	"sync"
)

// Strategy constants (bytes).
const (
	// DefaultMinLength is the smallest body the middleware encodes (rANS
	// frequency tables cost ~900 B, so smaller bodies expand).
	DefaultMinLength = 2048
	// DefaultStreamingThreshold is where the strategy switches from buffered
	// (0x00 / 0x01) to streaming Text LZ (0x81).
	DefaultStreamingThreshold = 10240
	// DefaultQuality is the Text LZ quality used by the middleware.
	DefaultQuality = 6
	// DefaultMicroThreshold is the largest JSON body BOOM Micro is offered,
	// INCLUSIVE: a body of exactly this size still takes the Micro row.
	//
	// 8192, raised from an EXCLUSIVE 2048 on 2026-10-08, matching
	// BOOM_MICRO_DEFAULT_MAX_LENGTH in the C server modules (nginx, Apache,
	// lighttpd, LiteSpeed), which have always tested `len <= ceiling`. The two
	// bounds disagreeing by one byte meant a body of exactly the ceiling
	// encoded differently on a Go integration than on a C one.
	//
	// The old value abutted DefaultMinLength so that adding the Micro row could
	// not move a byte of any bucket that already encoded. 8192 deliberately DOES
	// move the 2-8 KB JSON bucket, off Binary Object and onto Micro, because
	// that is where the bytes are: over the 18 real 2-8 KB API bodies in
	// benchmarks/micro-json/oversize (64,715 B) Micro ships 24,728 B against
	// Binary Object's 50,467 B - 25,739 B recovered, -51.0%, smaller on 18 of
	// 18 with none regressing, byte-exact round-trip on all 18. Measured through
	// the running nginx/Apache/lighttpd, so the Binary Object arm is the native
	// boom_binary_encode() the servers use, not a reference encoder.
	//
	// Against brotli-11 rather than Binary Object the same set is only -3.7%
	// (13/18), versus -58.4% below 2 KB, so this is the end of the useful range,
	// not a step on the way to a general encoder. Above it DefaultStreamingThreshold
	// takes over at 10240 anyway.
	//
	// It is NOT a default in MiddlewareOptions: EncodeForHTTP leaves Micro OFF
	// unless a caller sets MicroThreshold, because BOOM Micro has no registered
	// BOOM flag and a client only decodes it when Content-Encoding: boom has
	// authorised the sniff. A caller that cannot promise that header must not
	// turn it on. See MiddlewareOptions.MicroThreshold.
	DefaultMicroThreshold = 8192
)

// MiddlewareOptions tunes NewMiddleware / NewHandlerWithOptions. Zero values
// take the defaults above; Logger nil logs through the standard logger.
type MiddlewareOptions struct {
	MinLength          int
	StreamingThreshold int
	Quality            int
	// MicroThreshold turns on the BOOM Micro row for JSON bodies up to AND
	// INCLUDING this many bytes (DefaultMicroThreshold is the recommended
	// 8192, and matches the C server modules). Zero -
	// the zero value, and therefore the default - leaves Micro off entirely.
	//
	// Opt-in rather than on-by-default for a wire reason, not a quality one.
	// A Micro frame is SELF-FRAMED: byte 0 (0xB1 coded / 0xB9 stored) is the
	// whole header, there is no 6-byte BOOM envelope and no registered flag,
	// so a client can only tell a Micro body from arbitrary bytes because
	// Content-Encoding: boom authorised it to sniff (micro.go, spec 3.6).
	// Callers that always send that header - the server and proxy integrations
	// - set this; callers that might not, must not.
	//
	// MinLength does NOT gate this row. MinLength exists because rANS
	// frequency tables cost ~900 B, which is a fact about Text LZ and says
	// nothing about Micro: on all 156 files of benchmarks/micro-json/corpus
	// Micro shrinks the body, down to the smallest (19 B -> 11 B). The
	// never-expand guard below is what protects the pathological case.
	MicroThreshold int
	// Logger receives one line per distinct passthrough reason (e.g. the
	// native encoder being unavailable). Set to a no-op to silence.
	Logger func(format string, args ...interface{})
}

func (o MiddlewareOptions) withDefaults() MiddlewareOptions {
	if o.MinLength <= 0 {
		o.MinLength = DefaultMinLength
	}
	if o.StreamingThreshold <= 0 {
		o.StreamingThreshold = DefaultStreamingThreshold
	}
	if o.Quality < 1 || o.Quality > 11 {
		o.Quality = DefaultQuality
	}
	if o.Logger == nil {
		o.Logger = log.Printf
	}
	return o
}

// bodyKind classifies a response Content-Type for the strategy table.
type bodyKind int

const (
	kindOther bodyKind = iota
	kindJSON
	kindText
)

func classifyContentType(contentType string) bodyKind {
	switch {
	case IsJSONContentType(contentType):
		return kindJSON
	case IsTextContentType(contentType):
		return kindText
	default:
		return kindOther
	}
}

// Passthrough reasons reported by EncodeForHTTP.
const (
	ReasonBelowMinLength    = "below-min-length"
	ReasonNotCompressible   = "content-type-not-compressible"
	ReasonNativeUnavailable = "native-encoder-unavailable"
	ReasonExpands           = "encoding-expands-body"
	ReasonInvalidJSON       = "invalid-json"
	ReasonEncodeFailed      = "encode-failed"
	// ReasonNotByteExact means a VALUE codec was the only candidate left and
	// its frame does not reconstruct the body byte-for-byte, so shipping it
	// under Content-Encoding: boom would be a protocol violation. See
	// byteExactBinaryObject.
	ReasonNotByteExact = "value-codec-not-byte-exact"
)

// EncodeForHTTP applies the server-side strategy to one response body and
// returns the encoded bytes with their wire format. A nil body with a
// non-empty reason means "send the original body" (below minimum length,
// non-compressible type, native encoder missing, expansion, encode failure).
//
// JSON goes through jsonTournament; text keeps the single-engine ladder,
// because there is only one text engine per band.
func EncodeForHTTP(contentType string, body []byte, opts MiddlewareOptions) (encoded []byte, format Format, reason string) {
	o := opts.withDefaults()
	kind := classifyContentType(contentType)
	if kind == kindOther {
		return nil, FormatPlain, ReasonNotCompressible
	}
	if kind == kindJSON {
		return jsonTournament(body, o)
	}
	if len(body) < o.MinLength {
		return nil, FormatPlain, ReasonBelowMinLength
	}

	var err error
	if len(body) >= o.StreamingThreshold {
		if !NativeAvailable() {
			return nil, FormatPlain, ReasonNativeUnavailable + ": streaming Text LZ (0x81) needs libboom_lz"
		}
		encoded, err = TextEncodeStreamingNative(string(body), o.Quality)
		format = FormatStreamingLZ
	} else {
		if !NativeAvailable() {
			return nil, FormatPlain, ReasonNativeUnavailable + ": buffered Text LZ (0x01) needs libboom_lz"
		}
		encoded, err = TextEncodeNative(string(body), o.Quality)
		format = FormatTextLZ
	}
	if err != nil {
		return nil, FormatPlain, ReasonEncodeFailed + ": " + err.Error()
	}
	format, reason = confirmFormat(encoded, format)
	if reason != "" {
		return nil, FormatPlain, reason
	}
	if len(encoded) >= len(body) {
		return nil, FormatPlain, ReasonExpands
	}
	return encoded, format, ""
}

// confirmFormat checks that the frame the encoder produced really is the format
// that was asked for, and normalises the two legitimate substitutions: the
// store guard turning Text LZ into Stored Text, and libboom_lz spelling Binary
// Object with the shared dictionary.
func confirmFormat(frame []byte, want Format) (Format, string) {
	switch got := SniffFormat(frame); {
	case got == want:
		return want, ""
	case want == FormatTextLZ && got == FormatTextStored:
		// The store guard fired: rANS would have expanded the input.
		return FormatTextStored, ""
	case want == FormatBinaryObject && got == FormatBinaryObjectDict:
		// Both spellings carry a Binary Object value tree at offset 6 and every
		// BOOM decoder reads both. Which one appears depends on the encoder:
		// the pure-Go encoder declares the shared dictionary in byte 5 (the
		// spec's (0x01, 0x01)), while libboom_lz's boom_binary_encode still
		// declares 0x00 while using it.
		return FormatBinaryObjectDict, ""
	default:
		return FormatPlain, ReasonEncodeFailed + ": encoder produced " + string(got) + ", expected " + string(want)
	}
}

// jsonTournament runs every engine the size band allows and keeps the smallest
// VERIFIED frame.
//
// WHY A TOURNAMENT AND NOT A LADDER. The ladder this replaced asked "which
// engine does not refuse this body" and shipped that one. That is a different
// question from "which engine is smallest", and on real bodies the two answers
// disagree constantly. Worse, the ladder could run out of rungs: once the
// byte-exactness gate started refusing a pretty-printed body, sub-10 KB JSON
// had nothing left and went out UNCOMPRESSED — pact/fixtures/test-data.json at
// its full 3,690 B, with buffered Text LZ (1,963 B, byte-exact, the same
// libboom_lz that was already linked in) never asked. Above the streaming
// threshold the ladder committed to flag 0x81 and never compared it with
// anything, which on medium.json (26,812 B) costs 3,986 B against Micro's
// 2,518 and on large.json (300,499 B) 26,809 against Text LZ's 23,014.
//
// SIZE IS STILL DECIDED FIRST, structurally: `streamed` is computed once from
// len(body) and is what selects the candidate set, so a content-type test
// cannot precede it. That ordering is the -73.2% defect fixed on 2026-10-08.
//
// THE CANDIDATE LISTS MIRROR src/routing/routing-table.json's json rows, which
// is the single source of truth every language reads, and the C modules'
// tournaments:
//
//	buffered band (< StreamingThreshold)  -> micro, binary-object, text-lz
//	streamed band (>= StreamingThreshold) -> streaming-lz, micro, text-lz
//
// Columnar-E (0xC1) is named in the streamed row there and is NOT a candidate:
// Go has no 0xC1 encoder and no client in any language can decode one.
//
// NO THIRD-PARTY COMPRESSOR IS A CANDIDATE, EVER. brotli / gzip / zstd are the
// benchmark BOOM exists to beat. When every candidate declines, the body is
// passed through UNCOMPRESSED with the reason that explains it.
func jsonTournament(body []byte, o MiddlewareOptions) ([]byte, Format, string) {
	if len(body) == 0 {
		return nil, FormatPlain, ReasonBelowMinLength
	}

	streamed := len(body) >= o.StreamingThreshold
	// The C++ JSON scanner stops at the end of the first value, so an
	// unvalidated body would be silently truncated by the parsing engines.
	// It does NOT disqualify the octets engines: Text LZ and Streaming LZ are
	// content-agnostic and byte-exact, which is exactly what nginx's
	// tournament does with a body whose Content-Type lies.
	valid := json.Valid(body)

	var (
		bestFrame  []byte
		bestFormat = FormatPlain
		// Why the body went out plain, if it does. Priority order, most
		// specific first: a value codec that could not reproduce the bytes
		// beats "it expanded", because the operator's next question differs.
		refusedByteExact bool
		missingNative    string
	)

	keep := func(frame []byte, want Format) {
		if len(frame) == 0 || len(frame) >= len(body) {
			return // store guard: never ship a frame >= the body, inclusively
		}
		got, reason := confirmFormat(frame, want)
		if reason != "" {
			return
		}
		if bestFrame == nil || len(frame) < len(bestFrame) {
			bestFrame, bestFormat = frame, got
		}
	}

	// BOOM Micro, offered AHEAD of the MinLength gate: the sub-2 KB JSON row
	// exists precisely because MinLength skipped it. Opt-in (MicroThreshold
	// zero = off) because a Micro frame is only decodable by a client that was
	// told Content-Encoding: boom.
	//
	// In the streamed band the configured ceiling does NOT bind, mirroring
	// nginx: that ceiling is a POLICY number — the codec's own limit is
	// 0x7fffffff — and on the real json_4_tumblr_com.json (109,430 B, 13x the
	// 8,192 default) Micro is the smallest engine of all at 43,580 B. Below the
	// threshold it still binds, because that is the number the fleet agreed on.
	if valid && o.MicroThreshold > 0 && (streamed || len(body) <= o.MicroThreshold) && MicroAvailable() {
		if frame, err := MicroEncodeNative(body); err == nil && len(frame) > 0 {
			// The header byte is compared WHOLE. 0xB2 is a FUTURE version, not
			// a v1 frame with a different low nibble, and emitting one would be
			// undecodable by every shipped client.
			if frame[0] == MicroHeaderCoded || frame[0] == MicroHeaderStored {
				keep(frame, FormatMicro)
			}
		}
	}

	if len(body) < o.MinLength {
		// Below the floor, Micro is the only row that was ever offered. Its
		// frame still counts if it won; otherwise this is a size decline and
		// not a codec one.
		if bestFrame != nil {
			return bestFrame, bestFormat, ""
		}
		return nil, FormatPlain, ReasonBelowMinLength
	}

	if streamed {
		if NativeAvailable() {
			if frame, err := TextEncodeStreamingNative(string(body), o.Quality); err == nil {
				keep(frame, FormatStreamingLZ)
			}
		} else {
			missingNative = ": streaming Text LZ (0x81) needs libboom_lz"
		}
	} else if valid {
		// Binary Object is a VALUE codec and this is a Content-Encoding, so the
		// body has to be one it reconstructs EXACTLY. Tier 1 (no removable
		// whitespace) is a claim about the body alone and runs before the
		// encode so a body that cannot qualify never pays for one; tier 2
		// decodes the frame and compares, wherever a decoder is linked.
		if !jsonHasNoRemovableWhitespace(body) {
			refusedByteExact = true
		} else if frame, err := encodeBinaryObjectJSON(body); err == nil {
			if byteExactBinaryObject(body, frame) {
				keep(frame, FormatBinaryObject)
			} else {
				refusedByteExact = true
			}
		}
	}

	// Buffered Text LZ last in both bands, and it is the rung the ladder never
	// had: an OCTETS codec, so it is byte-exact on a pretty-printed body where
	// every value codec is refused. Worth 1,727 B on test-data.json alone.
	if NativeAvailable() {
		if frame, err := TextEncodeNative(string(body), o.Quality); err == nil {
			keep(frame, FormatTextLZ)
		}
	} else if missingNative == "" {
		missingNative = ": buffered Text LZ (0x01) needs libboom_lz"
	}

	if bestFrame != nil {
		return bestFrame, bestFormat, ""
	}
	switch {
	case refusedByteExact:
		return nil, FormatPlain, ReasonNotByteExact
	case !valid && !streamed:
		return nil, FormatPlain, ReasonInvalidJSON
	case missingNative != "":
		return nil, FormatPlain, ReasonNativeUnavailable + missingNative
	default:
		return nil, FormatPlain, ReasonExpands
	}
}

// encodeBinaryObjectJSON turns JSON text into a flag-0x00 Binary Object.
// With the native library linked in this is libboom_lz's boom_binary_encode
// (byte-identical to every server module); otherwise the JSON is parsed with
// the same number typing as the C++ parser (a literal containing '.', 'e' or
// 'E' is a float64, anything else an int64) and encoded by the Go encoder.
func encodeBinaryObjectJSON(body []byte) ([]byte, error) {
	if NativeAvailable() {
		return BinaryEncodeNative(string(body))
	}
	v, err := ParseJSONForBinaryObject(body)
	if err != nil {
		return nil, err
	}
	return NewEncoder().Encode(v)
}

// jsonHasNoRemovableWhitespace reports whether body is already free of
// insignificant JSON whitespace — the NECESSARY half of the byte-exactness gate
// for a value codec.
//
// json.Compact is the right primitive and json.Marshal is not: Compact removes
// only whitespace between tokens and copies number literals and string escapes
// THROUGH VERBATIM, where a re-serialise through a writer rewrites them. So an
// inequality here means "this body carries whitespace a value codec will eat",
// a claim about the body alone, with no dependency on whose writer runs later.
//
// It is necessary but NOT sufficient, and the counterexample is real: for
// pact/fixtures/edge-cases.json minified by JavaScript (682 B, already compact
// by this test) libboom_lz's Binary Object round-trip returns 679 B, because the
// C++ compact writer emits 1e-06 where JSON.stringify emits 0.000001. That is
// why byteExactBinaryObject runs as well wherever a decoder is linked.
func jsonHasNoRemovableWhitespace(body []byte) bool {
	var compact bytes.Buffer
	compact.Grow(len(body))
	if err := json.Compact(&compact, body); err != nil {
		return false
	}
	return bytes.Equal(compact.Bytes(), body)
}

// byteExactBinaryObject reports whether frame decodes back to body EXACTLY.
//
// This is the SUFFICIENT half of the gate and the only test that actually
// settles the question, because it asks the decoder rather than a model of it.
// It costs one decode: measured through libboom_lz on an Intel i7-6920HQ,
// +0.045 ms per file over benchmarks/micro-json/corpus (156 files, 81,816 B)
// and +0.29 ms over benchmarks/micro-json/oversize (18 files, 2-8 KB each) —
// 2.5x to 3.7x the Binary Object encode, and negligible against an HTTP round
// trip.
//
// WHEN NO DECODER IS LINKED it returns TRUE and the necessary half
// (jsonHasNoRemovableWhitespace, already passed by the caller) is the whole
// gate. That is a deliberate, stated limit rather than an oversight:
//
//   - The default pure-Go build has a Binary Object DECODER but no
//     compact-JSON WRITER, so it cannot render a value tree back to bytes.
//   - Tier 1 alone already removes 100% of the defect class actually observed
//     in the wild — whitespace. Every one of the 42 non-minified files in
//     benchmarks/micro-json/corpus and all 6 of pact/fixtures differ from their
//     reconstruction by whitespace ONLY.
//   - Refusing instead would disable the Binary Object row entirely on a build
//     configuration, which trades a narrow correctness risk for a total loss of
//     compression on every proxy built without cgo.
//
// The residual is the number-writer class and it is real, not hypothetical:
// edge-cases.json minified by JavaScript passes Tier 1 and still comes back 3
// bytes shorter through libboom_lz (1e-06 vs 0.000001). Tier 2 catches it; a
// Tier-1-only build does not. Record:
// docs/plans/VALUE-CODEC-BYTE-EXACTNESS-2026-10-14.md.
func byteExactBinaryObject(body, frame []byte) bool {
	back, err := BinaryDecodeNative(frame)
	if err != nil {
		var needsNative *NativeRequiredError
		if errors.As(err, &needsNative) {
			return true // Tier 1 is the whole gate; see the doc comment.
		}
		return false
	}
	return bytes.Equal(back, body)
}

// ParseJSONForBinaryObject parses JSON text into the Go value tree the encoder
// accepts, typing numbers BY THEIR LITERAL the way every other implementation
// does: a literal containing '.', 'e' or 'E' is a float64, anything else an
// int64. ParseJSON keeps encoding/json's interface{} semantics instead, where
// every number is a float64 - which is why boom-encode used to emit 0x21 +
// 8 bytes for "id":12345 where java/python/swift/php/dotnet emit 0x11 + 2, and
// why Go's small.json artifact was 155 B against everyone else's 149 B.
//
// It parses with the ordered parser so objects keep their document key order:
// json.Unmarshal into interface{} builds map[string]interface{}, and Go
// randomises map iteration order, which made this path emit a different byte
// sequence for the same input on every run.
//
// Any tool that produces a BOOM Binary Object from JSON TEXT must use this, not
// ParseJSON.
func ParseJSONForBinaryObject(body []byte) (interface{}, error) {
	v, err := parseJSONOrdered(body, true)
	if err != nil {
		return nil, err
	}
	return convertJSONNumbers(v), nil
}

func convertJSONNumbers(v interface{}) interface{} {
	switch t := v.(type) {
	case json.Number:
		s := t.String()
		if !strings.ContainsAny(s, ".eE") {
			if i, err := strconv.ParseInt(s, 10, 64); err == nil {
				return i
			}
		}
		f, err := strconv.ParseFloat(s, 64)
		if err != nil {
			return s
		}
		return f
	case []interface{}:
		for i := range t {
			t[i] = convertJSONNumbers(t[i])
		}
		return t
	case *Object:
		for i := range t.vals {
			t.vals[i] = convertJSONNumbers(t.vals[i])
		}
		return t
	case map[string]interface{}:
		for k := range t {
			t[k] = convertJSONNumbers(t[k])
		}
		return t
	default:
		return v
	}
}

// bufferedResponseWriter captures the downstream handler's status, headers and
// body so the middleware can decide on encoding and emit Content-Length before
// anything reaches the wire.
type bufferedResponseWriter struct {
	header      http.Header
	status      int
	body        bytes.Buffer
	wroteHeader bool
}

func (b *bufferedResponseWriter) Header() http.Header { return b.header }

func (b *bufferedResponseWriter) WriteHeader(code int) {
	if !b.wroteHeader {
		b.status = code
		b.wroteHeader = true
	}
}

func (b *bufferedResponseWriter) Write(p []byte) (int, error) {
	if !b.wroteHeader {
		b.WriteHeader(http.StatusOK)
	}
	return b.body.Write(p)
}

// Flush is a no-op: the whole body is buffered by design (Content-Length and
// X-Boom-Compressed-Size must precede the body).
func (b *bufferedResponseWriter) Flush() {}

type middleware struct {
	opts   MiddlewareOptions
	logged sync.Map // reason -> struct{}: log each passthrough reason once
}

// Middleware wraps next with BOOM transport encoding using the default
// options (min length 2048 B, streaming threshold 10 KB, quality 6).
func Middleware(next http.Handler) http.Handler {
	return NewMiddleware(MiddlewareOptions{})(next)
}

// NewMiddleware returns a middleware constructor with explicit options.
func NewMiddleware(opts MiddlewareOptions) func(http.Handler) http.Handler {
	m := &middleware{opts: opts.withDefaults()}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			bw := &bufferedResponseWriter{header: make(http.Header)}
			next.ServeHTTP(bw, r)
			m.finish(w, r, bw)
		})
	}
}

func (m *middleware) logOnce(reason string) {
	if _, seen := m.logged.LoadOrStore(reason, struct{}{}); !seen {
		m.opts.Logger("boom: response sent uncompressed: %s", reason)
	}
}

// finish writes the buffered response, encoded when the request negotiated
// boom and the strategy applies.
func (m *middleware) finish(w http.ResponseWriter, r *http.Request, bw *bufferedResponseWriter) {
	status := bw.status
	if !bw.wroteHeader {
		status = http.StatusOK
	}
	body := bw.body.Bytes()
	h := bw.header
	kind := classifyContentType(h.Get("Content-Type"))

	if kind != kindOther {
		addVaryAcceptEncoding(h)
	}

	if kind != kindOther && acceptsBoom(r.Header.Get("Accept-Encoding")) &&
		status >= 200 && status < 300 && status != http.StatusNoContent &&
		r.Method != http.MethodHead && normalizeContentEncoding(h.Get("Content-Encoding")) == "" {
		encoded, format, reason := EncodeForHTTP(h.Get("Content-Type"), body, m.opts)
		switch {
		case encoded != nil:
			setEncodedHeaders(h, format, len(body), len(encoded), m.opts.Quality)
			body = encoded
		// ReasonNotByteExact is logged with the failures, not swallowed with
		// the routine size/type declines: it means a compressible body in the
		// window went out uncompressed to keep Content-Encoding honest, which
		// an operator reading a ratio needs told. It is logged once per
		// process like the rest.
		case strings.HasPrefix(reason, ReasonNativeUnavailable), strings.HasPrefix(reason, ReasonEncodeFailed), strings.HasPrefix(reason, ReasonInvalidJSON), strings.HasPrefix(reason, ReasonNotByteExact):
			m.logOnce(reason)
		}
	}

	dst := w.Header()
	for k, v := range h {
		dst[k] = v
	}
	dst.Del("Transfer-Encoding")
	dst.Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(status)
	if r.Method != http.MethodHead {
		w.Write(body)
	}
}

// setEncodedHeaders stamps the contract headers on an encoded response.
// Content-Type is left untouched. A strong ETag is weakened because the
// representation changed.
func setEncodedHeaders(h http.Header, format Format, originalSize, compressedSize, quality int) {
	if h.Get(HeaderOriginalType) == "" {
		h.Set(HeaderOriginalType, h.Get("Content-Type"))
	}
	h.Set(HeaderOriginalContentType, h.Get(HeaderOriginalType))
	h.Set("Content-Encoding", "boom")
	h.Set(HeaderOriginalSize, strconv.Itoa(originalSize))
	h.Set(HeaderCompressedSize, strconv.Itoa(compressedSize))
	h.Set(HeaderQuality, strconv.Itoa(quality))
	h.Set(HeaderSource, "go-middleware")
	switch format {
	case FormatStreamingLZ:
		h.Set(HeaderMode, "streaming")
	case FormatMicro:
		// Micro is neither buffered Text LZ nor streaming: naming it in
		// X-Boom-Mode is the only place the wire tells an operator which of
		// the JSON rows ran, because the frame carries no BOOM flag byte.
		h.Set(HeaderMode, "micro")
	default:
		h.Set(HeaderMode, "buffered")
	}
	if etag := h.Get("ETag"); etag != "" && !strings.HasPrefix(etag, "W/") {
		h.Set("ETag", "W/"+etag)
	}
}

func addVaryAcceptEncoding(h http.Header) {
	vary := h.Get("Vary")
	if vary == "" {
		h.Set("Vary", "Accept-Encoding")
		return
	}
	for _, v := range strings.Split(vary, ",") {
		v = strings.TrimSpace(v)
		if v == "*" || strings.EqualFold(v, "Accept-Encoding") {
			return
		}
	}
	h.Set("Vary", vary+", Accept-Encoding")
}

// Handler adapts a `func(input) (output, error)` to net/http: it decodes a
// BOOM or JSON request body by Content-Type (sniffing when absent), calls the
// function, renders the result per its mode (ModeJSON: application/json;
// ModeBinary: application/x-boom Binary Object) and applies the transport
// encoding middleware to the JSON representation.
type Handler struct {
	handler func(interface{}) (interface{}, error)
	mode    BoomMode
	wrap    func(http.Handler) http.Handler
}

// NewHandler creates a BOOM-aware HTTP handler with default middleware options.
func NewHandler(handler func(interface{}) (interface{}, error), mode BoomMode) *Handler {
	return NewHandlerWithOptions(handler, mode, MiddlewareOptions{})
}

// NewHandlerWithOptions creates a BOOM-aware HTTP handler with explicit
// transport-encoding options.
func NewHandlerWithOptions(handler func(interface{}) (interface{}, error), mode BoomMode, opts MiddlewareOptions) *Handler {
	return &Handler{handler: handler, mode: mode, wrap: NewMiddleware(opts)}
}

// ServeHTTP implements http.Handler
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h.wrap(http.HandlerFunc(h.serve)).ServeHTTP(w, r)
}

func (h *Handler) serve(w http.ResponseWriter, r *http.Request) {
	input, err := decodeRequestBody(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	result, err := h.handler(input)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	var response []byte
	contentType := ContentTypeJSON
	if h.mode == ModeBinary {
		contentType = ContentTypeBoomBinary
		response, err = Encode(result)
	} else {
		response, err = json.Marshal(result)
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", contentType)
	w.Write(response)
}

// decodeRequestBody decodes a request body as BOOM Binary Object or JSON,
// choosing by Content-Type and sniffing the bytes when it is absent.
func decodeRequestBody(r *http.Request) (interface{}, error) {
	if r.Body == nil || r.ContentLength == 0 {
		return nil, nil
	}
	body, err := io.ReadAll(r.Body)
	if err != nil {
		return nil, err
	}
	if len(body) == 0 {
		return nil, nil
	}

	useBoom := false
	switch mediaType(r.Header.Get("Content-Type")) {
	case ContentTypeBoomBinary:
		useBoom = true
	case ContentTypeJSON:
		useBoom = false
	default:
		useBoom = IsValidBoom(body)
	}

	if useBoom {
		return Decode(body)
	}
	var input interface{}
	if err := json.Unmarshal(body, &input); err != nil {
		return nil, err
	}
	return input, nil
}
