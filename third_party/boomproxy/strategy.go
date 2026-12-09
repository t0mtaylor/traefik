// Package boomproxy is the ONE checked-in implementation of the BOOM
// server-side content-encoding strategy for the proxy integrations.
//
// Before this package existed the same 178-line dispatch was pasted into a
// `cat > cmd/proxy/main.go` heredoc inside four different Dockerfiles, and the
// checked-in sources next to those Dockerfiles (an HAProxy SPOE agent, a Squid
// ICAP server, an Envoy Go filter, a Varnish VMOD) were built nowhere. Auditing
// the source told you nothing about the shipped artifact and vice versa — see
// docs/plans/PROXY-INTEGRATIONS-ARE-MOCKS-2026-09-01.md.
//
// The rule this package exists to enforce: a proxy integration owns its
// TRANSPORT (SPOE frames, ICAP RESPMOD, an Envoy filter chain) and nothing
// else. Every byte-level decision — which flag, which threshold, which header —
// lives here, is COPY'd into each image, and has its tests run IN-IMAGE.
//
// Strategy (CLAUDE.md "Server-Side Content Encoding Strategy"):
//
//	body starts with the BOOM magic     -> Quantum BOOM Binary   (flag 0x26)
//	Content-Type not in Types           -> pass through
//	JSON      >= 10 KB                  -> streaming Text LZ     (flag 0x81)
//	JSON      <=  8 KB                  -> BOOM Micro            (0xB1 / 0xB9)
//	JSON      <  10 KB                  -> Binary Object         (flag 0x00 / 0x01-dict)
//	text/HTML/CSS/JS/XML >= 10 KB       -> streaming Text LZ     (flag 0x81)
//	text      <  MinLength (2048 B)     -> pass through
//	text      <  10 KB                  -> buffered Text LZ      (flag 0x01, 0x06 store guard)
//	encoding fails or expands the body  -> pass through
//
// SIZE IS TESTED BEFORE CONTENT TYPE, and MinLength gates TEXT only. Both are
// the same defect in two places, fixed in the C modules on 2026-10-08
// (docs/plans/HTTP-COMPRESSION-FIXES-2026-10-08.md) and here on 2026-10-09:
//
//   - A content-type test ahead of the size test sends large JSON to Binary
//     Object instead of streaming Text LZ. This package never had that bug
//     (boom.EncodeForHTTP tests len(body) >= StreamingThreshold first), and the
//     live chunked arm confirms it; the ordering is now pinned by tests so it
//     cannot regress into the nginx shape.
//   - MinLength exists because rANS frequency tables cost ~900 B, which is a
//     fact about Text LZ and says nothing about Binary Object (~20 B of
//     overhead) or BOOM Micro (~5 B). Applying it to JSON meant a sub-2 KB JSON
//     body that Micro declined shipped UNCOMPRESSED, where nginx/Apache/lighttpd
//     ship Binary Object: pact/fixtures/edge-cases.json (964 B) came back at
//     964 B here and 510 B from all three C servers. JSON inside the Micro
//     window therefore uses JSONMinLength (16 B), exactly as nginx does
//     (effective_min = BOOM_MICRO_MIN_LENGTH, ngx_http_boom_filter_module.c).
//
// The actual encoding is boom.EncodeForHTTP from plugins/go, which calls the
// native C++ libboom_lz encoder (the same boom_binary_encode /
// boom_text_encode_streaming every other server module calls) when CGO and the
// boom_native build tag are present, and the pure-Go Binary Object encoder
// otherwise. Text LZ has NO pure-Go encoder: without libboom_lz those rows pass
// through uncompressed rather than emitting a foreign flag.
package boomproxy

import (
	"strconv"
	"strings"

	boom "github.com/t0mtaylor/boom-format-go"
)

// Default strategy constants.
const (
	// DefaultQuality is the Text LZ quality level (1-11).
	DefaultQuality = 6
	// DefaultMinLength is the smallest body worth encoding: rANS frequency
	// tables cost ~900 B, so smaller text bodies expand.
	//
	// It does NOT gate the BOOM Micro row. That ~900 B is a fact about rANS
	// frequency tables, i.e. about Text LZ, and Micro has no rANS stage: on
	// all 156 files of benchmarks/micro-json/corpus it shrinks the body, the
	// smallest being 19 B -> 11 B. Micro is bounded from ABOVE instead, by
	// MicroThreshold.
	DefaultMinLength = 2048
	// DefaultMicroThreshold is the INCLUSIVE upper bound of the BOOM Micro
	// row: a JSON body of exactly this many bytes is still Micro-encoded, one
	// byte more takes the Binary Object row. 8192 since 2026-10-08, measured
	// through the running nginx over the 18 real 2-8 KB API bodies in
	// benchmarks/micro-json/oversize: 50,467 B of Binary Object became
	// 24,728 B of Micro, -51.0 %, better on 18/18 with none regressing.
	DefaultMicroThreshold = boom.DefaultMicroThreshold
	// JSONMinLength is the floor applied to a JSON body inside the Micro
	// window instead of MinLength, so a body BOOM Micro declines still reaches
	// the Binary Object row rather than passing through uncompressed.
	//
	// 16 B, the same value and the same reasoning as nginx's
	// BOOM_MICRO_MIN_LENGTH (integrations/servers/nginx/src/boom_lz_wrapper.h):
	// MinLength and nginx's BOOM_MIN_LENGTH_HARD both exist to keep a ~900 B
	// rANS frequency table off a body too small to amortise it, and neither
	// Binary Object (~20 B of overhead) nor Micro (~5 B) has one. Nothing
	// smaller than a two-key object can shrink at all, and the never-expand
	// guard in EncodeForHTTP is what actually protects the pathological case.
	JSONMinLength = 16
	// StreamingThreshold is where buffered (0x00/0x01) becomes streaming
	// (0x81). 10240 B, identical to BOOM_STREAMING_THRESHOLD in the C modules.
	StreamingThreshold = boom.DefaultStreamingThreshold
)

// Encoding modes reported in X-Boom-Mode.
const (
	ModeBuffered  = "buffered"
	ModeStreaming = "streaming"
	ModeQuantum   = "quantum-boom"
	// ModeMicro names the BOOM Micro row. The frame carries no BOOM flag byte
	// (byte 0 IS the whole header), so X-Boom-Mode is the only place the wire
	// says which JSON row ran.
	ModeMicro = "micro"
)

// Passthrough reasons in addition to the boom.Reason* set.
const (
	// ReasonQuantumFailed means the body carried the BOOM magic but Quantum
	// BOOM Binary either errored or produced a larger body.
	ReasonQuantumFailed = "quantum-boom-failed"
)

// DefaultTypes is the compressible MIME allowlist shared by every proxy.
func DefaultTypes() []string {
	return []string{
		"application/json",
		"text/html",
		"text/css",
		"text/javascript",
		"application/javascript",
		"application/xml",
		"text/xml",
		"text/plain",
	}
}

// Config is the per-proxy tunable surface. Zero values take the defaults.
type Config struct {
	// Quality is the Text LZ compression level (1-11, default 6).
	Quality int
	// MinLength is the smallest body to encode (default 2048).
	MinLength int
	// Types is the compressible Content-Type allowlist; a response is eligible
	// when its Content-Type CONTAINS any entry (default DefaultTypes()).
	Types []string
	// MicroThreshold is the inclusive upper bound of the BOOM Micro row for
	// JSON bodies (default DefaultMicroThreshold). Set MicroDisabled (or any
	// value < 0) to turn the row off; 0 takes the default.
	//
	// Micro needs the response to carry Content-Encoding: boom, because the
	// frame is self-framed - byte 0 (0xB1 coded / 0xB9 stored) is the whole
	// header, there is no BOOM envelope and no registered flag, so that header
	// is what authorises a client to decode a 0xB1 body at all. Every proxy in
	// this package sends it on each encoded response (ResponseHeaders), which
	// is why the row is on by default HERE and off by default in plugins/go.
	MicroThreshold int
}

// MicroDisabled is the MicroThreshold value that turns the BOOM Micro row off.
// Zero cannot mean "off" because zero also means "unset" for every other field
// on Config, and a proxy that forgot to set it must get the default, not a
// silently disabled row.
const MicroDisabled = -1

// WithDefaults returns a copy with every zero/out-of-range field filled in.
func (c Config) WithDefaults() Config {
	if c.Quality < 1 || c.Quality > 11 {
		c.Quality = DefaultQuality
	}
	if c.MinLength <= 0 {
		c.MinLength = DefaultMinLength
	}
	if len(c.Types) == 0 {
		c.Types = DefaultTypes()
	}
	if c.MicroThreshold == 0 {
		c.MicroThreshold = DefaultMicroThreshold
	}
	// The Micro window can never reach the streaming row.
	//
	// boom.EncodeForHTTP puts the Micro row AHEAD of its size test, so Micro is
	// the one row that could claim a body the >= 10 KB streaming row should
	// have had. With the default ceiling (8192) that is unreachable, but a
	// configured micro_threshold above StreamingThreshold made it reachable and
	// medium.json (26,812 B) then came back as a 2,518 B Micro frame instead of
	// a 3,986 B streaming one — smaller, but NOT what nginx does with the same
	// configuration (its body filter tests the size first and the Micro row
	// only inside the sub-10 KB JSON arm). A size-vs-content-type ordering that
	// holds only because of a default is not an ordering rule, so clamp the
	// window instead of relying on the number.
	if c.MicroThreshold >= StreamingThreshold {
		c.MicroThreshold = StreamingThreshold - 1
	}
	return c
}

// microEnabled reports whether the BOOM Micro row is on for this config.
func (c Config) microEnabled() bool { return c.WithDefaults().MicroThreshold > 0 }

// effectiveMinLength is the smallest body this config will hand to an encoder.
//
// It is MinLength for text, and JSONMinLength for a JSON body inside the Micro
// window — the two rows that window can reach (Micro, then Binary Object on a
// Micro decline) both have an overhead measured in bytes, not in frequency
// tables. Tied to microEnabled on purpose: with the Micro row switched off,
// MinLength is the only floor again, which is what nginx does too (its
// micro_path requires micro_max_length > 0).
func (c Config) effectiveMinLength(contentType string, size int) int {
	cfg := c.WithDefaults()
	if cfg.MicroThreshold > 0 && size <= cfg.MicroThreshold && boom.IsJSONContentType(contentType) {
		return JSONMinLength
	}
	return cfg.MinLength
}

// IsCompressibleType reports whether contentType matches the allowlist.
func (c Config) IsCompressibleType(contentType string) bool {
	ct := strings.ToLower(contentType)
	for _, t := range c.WithDefaults().Types {
		if strings.Contains(ct, strings.ToLower(t)) {
			return true
		}
	}
	return false
}

// Result is the outcome of one strategy decision.
type Result struct {
	// Encoded holds the wire bytes, or nil when the body must be sent as-is.
	Encoded []byte
	// Format is the sniffed wire format of Encoded (boom.FormatPlain when
	// passing through).
	Format boom.Format
	// Mode is the X-Boom-Mode value (buffered / streaming / quantum-boom).
	Mode string
	// Reason is non-empty exactly when Encoded is nil, and explains why the
	// body is passing through unencoded.
	Reason string
	// OriginalSize is len(body) as handed to Encode.
	OriginalSize int
}

// OK reports whether the body was encoded and should replace the original.
func (r Result) OK() bool { return r.Encoded != nil }

// Encode applies the strategy table to one response body.
//
// A nil Result.Encoded with a non-empty Result.Reason means "send the original
// body unchanged" — never an error the caller may turn into a 5xx, and never a
// half-encoded body.
func (c Config) Encode(contentType string, body []byte) Result {
	cfg := c.WithDefaults()
	res := Result{Format: boom.FormatPlain, Mode: ModeBuffered, OriginalSize: len(body)}

	// Pre-encoded .boom payloads first: Quantum BOOM Binary (flag 0x26)
	// bypasses the Content-Type allowlist and MinLength entirely, exactly as
	// nginx/Apache/lighttpd do for .boom files.
	if HasBOOMMagic(body) {
		encoded, err := boom.QuantumEncodeBinaryNative(body)
		if err != nil || len(encoded) >= len(body) {
			res.Reason = ReasonQuantumFailed
			return res
		}
		res.Encoded = encoded
		res.Format = boom.SniffFormat(encoded)
		res.Mode = ModeQuantum
		return res
	}

	if !cfg.IsCompressibleType(contentType) {
		res.Reason = boom.ReasonNotCompressible
		return res
	}
	// MinLength gates the rANS formats only — see JSONMinLength. A JSON body
	// inside the Micro window gets that floor instead, for BOTH the gate here
	// and the ladder inside EncodeForHTTP, so the two cannot disagree: when
	// they did, this gate let a 964 B JSON body through and EncodeForHTTP then
	// reported below-min-length for it the moment Micro declined, which is how
	// the body ended up uncompressed instead of on the Binary Object row.
	minLength := cfg.effectiveMinLength(contentType, len(body))
	if len(body) < minLength {
		res.Reason = boom.ReasonBelowMinLength
		return res
	}

	microThreshold := cfg.MicroThreshold
	if microThreshold < 0 {
		microThreshold = 0 // boom.MiddlewareOptions spells "off" as zero
	}
	encoded, format, reason := boom.EncodeForHTTP(contentType, body, boom.MiddlewareOptions{
		MinLength:          minLength,
		StreamingThreshold: StreamingThreshold,
		MicroThreshold:     microThreshold,
		Quality:            cfg.Quality,
		// Passthrough reasons are surfaced in Result.Reason; the proxies log
		// them through their own logger, so silence the library's.
		Logger: func(string, ...interface{}) {},
	})
	if reason != "" {
		res.Reason = reason
		return res
	}
	res.Encoded = encoded
	res.Format = format
	switch format {
	case boom.FormatStreamingLZ:
		res.Mode = ModeStreaming
	case boom.FormatMicro:
		res.Mode = ModeMicro
	}
	return res
}

// ShouldEncodeStatus reports whether a response with this status code may be
// encoded. It mirrors plugins/go's middleware: only successful responses that
// carry a body. 204 and 304 have no body to encode, and encoding an error body
// only makes a failure harder to read.
func ShouldEncodeStatus(code int) bool {
	if code == 0 {
		// The transport could not tell us; assume a normal 200 response.
		return true
	}
	if code == 204 || code == 304 {
		return false
	}
	return code >= 200 && code < 300
}

// HasBOOMMagic reports whether body starts with the 4-byte "BOOM" magic.
func HasBOOMMagic(body []byte) bool {
	return len(body) >= 4 && body[0] == 0x42 && body[1] == 0x4F && body[2] == 0x4F && body[3] == 0x4D
}

// AcceptsBoom reports whether an Accept-Encoding header value carries the
// `boom` token. This is the ONLY negotiation mechanism (see
// docs/plans/HTTP-CLIENT-CONTRACT-2026-08-27.md): the legacy
// `Accept: application/x-boom` content-type dispatch is not honoured here.
//
// `boom` must be a whole token: "boomerang" and "not-boom" must not match, and
// an explicit q=0 is a refusal.
func AcceptsBoom(acceptEncoding string) bool {
	if acceptEncoding == "" {
		return false
	}
	for _, part := range strings.Split(acceptEncoding, ",") {
		token := strings.TrimSpace(strings.ToLower(part))
		if token == "" {
			continue
		}
		name := token
		params := ""
		if i := strings.Index(token, ";"); i >= 0 {
			name = strings.TrimSpace(token[:i])
			params = token[i+1:]
		}
		if name != "boom" {
			continue
		}
		if qZero(params) {
			return false
		}
		return true
	}
	return false
}

// qZero reports whether an Accept-Encoding parameter list says q=0.
func qZero(params string) bool {
	for _, p := range strings.Split(params, ";") {
		p = strings.TrimSpace(p)
		if !strings.HasPrefix(p, "q=") {
			continue
		}
		if v, err := strconv.ParseFloat(strings.TrimSpace(p[2:]), 64); err == nil && v == 0 {
			return true
		}
	}
	return false
}

// ResponseHeaders returns the header set every BOOM response must carry, per
// CLAUDE.md "Required response headers for comparison displays" and
// docs/plans/HTTP-CLIENT-CONTRACT-2026-08-27.md.
//
// source is the X-Boom-Source value identifying the integration
// ("haproxy-spoe", "squid-icap"). originalContentType is echoed and the
// response Content-Type is deliberately NOT changed by the caller.
func (c Config) ResponseHeaders(res Result, source, originalContentType string) map[string]string {
	cfg := c.WithDefaults()
	return map[string]string{
		"Content-Encoding":             "boom",
		"Vary":                         "Accept-Encoding",
		"Content-Length":               strconv.Itoa(len(res.Encoded)),
		boom.HeaderSource:              source,
		boom.HeaderOriginalType:        originalContentType,
		boom.HeaderOriginalContentType: originalContentType,
		boom.HeaderQuality:             strconv.Itoa(cfg.Quality),
		boom.HeaderOriginalSize:        strconv.Itoa(res.OriginalSize),
		boom.HeaderCompressedSize:      strconv.Itoa(len(res.Encoded)),
		boom.HeaderMode:                res.Mode,
	}
}
