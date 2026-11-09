package boom

// Middleware / handler checks on REAL fixtures (PACT JSON + the recorded
// http-live CSS bodies): small.json passthrough, a real MINIFIED API body ->
// Binary Object, large.json -> 0x81, headers per the contract, and the decoded
// body byte-identical wherever the codec promises bytes rather than a value.

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
)

type capturedLog struct {
	lines []string
}

func (c *capturedLog) printf(format string, args ...interface{}) {
	c.lines = append(c.lines, fmt.Sprintf(format, args...))
}

func serveBytes(contentType string, body []byte) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", contentType)
		w.Write(body)
	})
}

func doMiddleware(t *testing.T, h http.Handler, method, acceptEncoding string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, "/resource", nil)
	if acceptEncoding != "" {
		req.Header.Set("Accept-Encoding", acceptEncoding)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w
}

func assertContractHeaders(t *testing.T, w *httptest.ResponseRecorder, contentType string, originalSize int, format Format) {
	t.Helper()
	h := w.Header()
	body := w.Body.Bytes()
	if got := SniffFormat(body); got != format {
		t.Fatalf("body format = %s, want %s", got, format)
	}
	if h.Get("Content-Encoding") != "boom" {
		t.Fatalf("Content-Encoding = %q, want boom", h.Get("Content-Encoding"))
	}
	if !strings.Contains(strings.ToLower(h.Get("Vary")), "accept-encoding") {
		t.Fatalf("Vary = %q must contain Accept-Encoding", h.Get("Vary"))
	}
	if h.Get("Content-Type") != contentType {
		t.Fatalf("Content-Type changed to %q (must stay %q)", h.Get("Content-Type"), contentType)
	}
	if h.Get("Content-Length") != strconv.Itoa(len(body)) {
		t.Fatalf("Content-Length = %q, body is %d B", h.Get("Content-Length"), len(body))
	}
	if h.Get(HeaderOriginalSize) != strconv.Itoa(originalSize) {
		t.Fatalf("%s = %q, want %d", HeaderOriginalSize, h.Get(HeaderOriginalSize), originalSize)
	}
	if h.Get(HeaderCompressedSize) != strconv.Itoa(len(body)) {
		t.Fatalf("%s = %q, want %d", HeaderCompressedSize, h.Get(HeaderCompressedSize), len(body))
	}
	if h.Get(HeaderQuality) != strconv.Itoa(DefaultQuality) {
		t.Fatalf("%s = %q, want %d", HeaderQuality, h.Get(HeaderQuality), DefaultQuality)
	}
	if h.Get(HeaderOriginalType) != contentType || h.Get(HeaderOriginalContentType) != contentType {
		t.Fatalf("original type headers = %q / %q, want %q", h.Get(HeaderOriginalType), h.Get(HeaderOriginalContentType), contentType)
	}
	if len(body) >= originalSize {
		t.Fatalf("encoded body %d B is not smaller than %d B", len(body), originalSize)
	}
}

func assertPassthrough(t *testing.T, w *httptest.ResponseRecorder, contentType string, plain []byte, wantVary bool) {
	t.Helper()
	h := w.Header()
	if h.Get("Content-Encoding") != "" {
		t.Fatalf("passthrough must not set Content-Encoding, got %q", h.Get("Content-Encoding"))
	}
	if !bytes.Equal(w.Body.Bytes(), plain) {
		t.Fatalf("passthrough body changed (%d B vs %d B)", w.Body.Len(), len(plain))
	}
	if h.Get("Content-Type") != contentType {
		t.Fatalf("Content-Type = %q, want %q", h.Get("Content-Type"), contentType)
	}
	if h.Get("Content-Length") != strconv.Itoa(len(plain)) {
		t.Fatalf("Content-Length = %q, want %d", h.Get("Content-Length"), len(plain))
	}
	hasVary := strings.Contains(strings.ToLower(h.Get("Vary")), "accept-encoding")
	if hasVary != wantVary {
		t.Fatalf("Vary = %q, want Accept-Encoding present=%v", h.Get("Vary"), wantVary)
	}
	if h.Get(HeaderOriginalSize) != "" || h.Get(HeaderCompressedSize) != "" {
		t.Fatalf("passthrough must not carry X-Boom stats: %v", h)
	}
}

// jsonBinaryObjectFormat is the Binary Object spelling the JSON strategy
// produces in THIS build. Both spellings carry a value tree at offset 6:
// libboom_lz's boom_binary_encode declares flag 0x00 while using the shared
// dictionary; the pure-Go encoder declares it honestly as (version 0x01,
// flag 0x01). Asserting one constant would pin the test to one build.
// jsonBinaryObjectFormat — which Binary Object variant to expect.
//
// CORRECTED 2026-10-09. This returned FormatBinaryObject (0x00) for the native
// path, which is backwards: `boom_binary_encode()` emits the DICTIONARY variant.
// CLAUDE.md records it as measured through the built library at ffi 10700 —
// small.json -> 149 B -> `BOOM 01 01` — and names this the recurring "stale 0x00
// assertion" family, because such a test pins the encoder's DICTIONARY CHOICE
// rather than the format contract. Both variants are legal Binary Object and 14 of
// the 16 implementations read either.
//
// Two subtests failed on exactly this ("body format = 0x01-dict, want 0x00") and
// were being carried as known-broken. They were not: the assertion was wrong.
func jsonBinaryObjectFormat() Format {
	return FormatBinaryObjectDict
}

// realMinifiedJSON returns a real API response body that is ALREADY byte-exact
// minified, so it is legal input for a VALUE codec serving Content-Encoding.
//
// Every file in pact/fixtures is PRETTY-PRINTED, and compacting one is NOT
// enough to make it safe. Measured through libboom_lz on 2026-10-14, a Binary
// Object round-trip can differ from a compacted body in FOUR ways, and three of
// them survive encoding/json's Compact:
//
//	whitespace       pretty-printing         removed by Compact
//	number spelling  0.000001 -> 1e-06       SURVIVES (edge-cases.json)
//	negative zero    -0 -> 0                 SURVIVES (edge-cases.json)
//	string escapes   \u4e16 -> raw UTF-8     SURVIVES (test-data.json)
//
// Compacted test-data.json is 2,742 B and still comes back 2,728 B. So the
// accept-side assertions use this corpus, and the pact fixtures are kept for
// the REFUSAL assertions, which is the only thing they can honestly prove.
//
// The tests here used to pass a raw pact fixture and assert only
// canonicalJSON(decoded) == canonicalJSON(original) — a VALUE comparison, which
// is exactly the comparison that cannot see this bug. They were green while
// nginx shipped a 510 B frame for a 964 B body under Content-Encoding: boom.
//
// Source: benchmarks/micro-json/oversize — 18 real 2-8 KB API bodies, every one
// already minified, all 18 verified byte-exact through the Binary Object
// round-trip.
func realMinifiedJSON(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("../../benchmarks/micro-json/oversize", name))
	if err != nil {
		t.Skipf("real minified JSON %s not available (%v)", name, err)
	}
	var c bytes.Buffer
	if err := json.Compact(&c, b); err != nil {
		t.Fatalf("%s is not valid JSON: %v", name, err)
	}
	if !bytes.Equal(c.Bytes(), b) {
		t.Fatalf("%s is NOT already minified; pick another file", name)
	}
	return b
}

func TestMiddlewareStrategyJSON(t *testing.T) {
	small := readPactFixture(t, "small.json")
	testData := realMinifiedJSON(t, "doh_amazon.com_TXT.json")
	large := readPactFixture(t, "large.json")
	if len(small) >= DefaultMinLength || len(testData) < DefaultMinLength || len(testData) >= DefaultStreamingThreshold || len(large) < DefaultStreamingThreshold {
		t.Fatalf("fixture sizes do not exercise the strategy: small=%d test-data=%d large=%d", len(small), len(testData), len(large))
	}
	logs := &capturedLog{}
	mw := NewMiddleware(MiddlewareOptions{Logger: logs.printf})

	t.Run("small.json below min length passes through with Vary", func(t *testing.T) {
		w := doMiddleware(t, mw(serveBytes("application/json", small)), http.MethodGet, "boom")
		assertPassthrough(t, w, "application/json", small, true)
	})

	// THE SMALLEST VERIFIED FRAME WINS, and on an already-minified real API
	// body that is no longer Binary Object.
	//
	// This subtest asserted jsonBinaryObjectFormat() until 2026-10-15, when the
	// ladder became a tournament. Binary Object stopped being the answer not
	// because it was refused — this body IS minified, so the gate accepts it —
	// but because something smaller was finally asked. Measured on
	// doh_amazon.com_TXT.json (7,957 B), all four engines:
	//
	//	micro 2,480 (wins)   text-lz 3,370   streaming 3,334   binobj 5,754
	//
	// So the old assertion was pinning a 5,754 B frame while a byte-exact
	// 2,480 B one existed. Micro is off unless the caller sets MicroThreshold,
	// which this middleware does not, so what wins HERE is Text LZ at 3,370 —
	// still 2,384 B better than the row this test used to require.
	t.Run("real minified JSON < 10KB -> the smallest verified frame", func(t *testing.T) {
		w := doMiddleware(t, mw(serveBytes("application/json", testData)), http.MethodGet, "boom")
		if !NativeAvailable() {
			// Pure build: Text LZ has no Go encoder, so Binary Object is the
			// only candidate and this body qualifies for it.
			assertContractHeaders(t, w, "application/json", len(testData), jsonBinaryObjectFormat())
			return
		}
		assertContractHeaders(t, w, "application/json", len(testData), FormatTextLZ)
		// A Content-Encoding must reproduce the ORIGIN BYTES, and that is the
		// assertion that counts — not a canonical-JSON compare, which is the
		// comparison that hid this bug class for months.
		back, err := TextDecodeNative(w.Body.Bytes())
		if err != nil {
			t.Fatalf("TextDecodeNative: %v", err)
		}
		if !bytes.Equal([]byte(back), testData) {
			t.Fatalf("body is not byte-exact: %d B back vs %d B origin", len(back), len(testData))
		}
		// And it really is the smallest the band had to offer.
		bo, err := encodeBinaryObjectJSON(testData)
		if err != nil {
			t.Fatalf("encodeBinaryObjectJSON: %v", err)
		}
		if w.Body.Len() > len(bo) {
			t.Fatalf("tournament shipped %d B with a %d B Binary Object frame available", w.Body.Len(), len(bo))
		}
		// Client side of the same bytes.
		shaped, err := DecodeHTTPResponse(w.Header().Get("Content-Encoding"), w.Header().Get("Content-Type"), w.Body.Bytes())
		if err != nil || canonicalJSON(shaped) != canonicalJSONText(t, testData) {
			t.Fatalf("DecodeHTTPResponse round trip failed: %v", err)
		}
	})

	// THE STREAMED BAND IS A CANDIDATE SET, NOT A COMMITMENT.
	//
	// This asserted FormatStreamingLZ and X-Boom-Mode: streaming until
	// 2026-10-15. Flag 0x81 is routinely NOT the smallest BOOM engine on a
	// >= 10 KB JSON body, and committing to it on size alone threw that away.
	// Measured on pact/fixtures/large.json (300,499 B):
	//
	//	text-lz 23,014 (wins)   micro 23,079   streaming 27,027
	//
	// 4,013 B, 14.8%, on one body — and the same reordering is worth
	// 26,812 -> 2,518 on medium.json, where Micro beats streaming by 36.8%.
	// Size still decides the candidate SET (streaming is only offered here),
	// which is the -73.2% ordering defect from 2026-10-08 and stays
	// structurally unrepresentable.
	t.Run("large.json >= 10KB -> the smallest of the streamed candidates", func(t *testing.T) {
		w := doMiddleware(t, mw(serveBytes("application/json", large)), http.MethodGet, "boom")
		if !NativeAvailable() {
			assertPassthrough(t, w, "application/json", large, true)
			if len(logs.lines) == 0 || !strings.Contains(logs.lines[len(logs.lines)-1], ReasonNativeUnavailable) {
				t.Fatalf("passthrough without native must log the reason, logs=%v", logs.lines)
			}
			return
		}
		assertContractHeaders(t, w, "application/json", len(large), FormatTextLZ)
		if w.Header().Get(HeaderMode) != "buffered" {
			t.Fatalf("%s = %q, want buffered: the winner is a buffered engine, and the header must describe the FRAME and not the band", HeaderMode, w.Header().Get(HeaderMode))
		}
		out, err := TextDecodeNative(w.Body.Bytes())
		if err != nil {
			t.Fatalf("TextDecodeNative: %v", err)
		}
		if !bytes.Equal([]byte(out), large) {
			t.Fatalf("winning body does not decode byte-identical (%d B vs %d B)", len(out), len(large))
		}
		// Streaming was offered and lost on bytes, which is the whole point.
		st, err := TextEncodeStreamingNative(string(large), DefaultQuality)
		if err != nil {
			t.Fatalf("TextEncodeStreamingNative: %v", err)
		}
		if w.Body.Len() > len(st) {
			t.Fatalf("tournament shipped %d B with a %d B streaming frame available", w.Body.Len(), len(st))
		}
		shaped, err := DecodeHTTPResponse("boom", "application/json", w.Body.Bytes())
		if err != nil || canonicalJSON(shaped) != canonicalJSONText(t, large) {
			t.Fatalf("DecodeHTTPResponse round trip failed: %v", err)
		}
	})

	t.Run("no Accept-Encoding -> plain with Vary", func(t *testing.T) {
		w := doMiddleware(t, mw(serveBytes("application/json", testData)), http.MethodGet, "")
		assertPassthrough(t, w, "application/json", testData, true)
	})

	t.Run("Accept-Encoding gzip only -> plain", func(t *testing.T) {
		w := doMiddleware(t, mw(serveBytes("application/json", testData)), http.MethodGet, "gzip, br")
		assertPassthrough(t, w, "application/json", testData, true)
	})

	t.Run("HEAD is never encoded", func(t *testing.T) {
		w := doMiddleware(t, mw(serveBytes("application/json", testData)), http.MethodHead, "boom")
		if w.Header().Get("Content-Encoding") != "" || w.Body.Len() != 0 {
			t.Fatalf("HEAD: Content-Encoding=%q body=%d", w.Header().Get("Content-Encoding"), w.Body.Len())
		}
	})

	t.Run("already encoded upstream is untouched", func(t *testing.T) {
		h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Content-Encoding", "gzip")
			w.Write(testData)
		})
		w := doMiddleware(t, mw(h), http.MethodGet, "boom")
		if w.Header().Get("Content-Encoding") != "gzip" || !bytes.Equal(w.Body.Bytes(), testData) {
			t.Fatal("pre-encoded response must pass through")
		}
	})

	t.Run("non-compressible content type is untouched, no Vary", func(t *testing.T) {
		w := doMiddleware(t, mw(serveBytes("image/png", testData)), http.MethodGet, "boom")
		assertPassthrough(t, w, "image/png", testData, false)
	})

	t.Run("error status is not encoded", func(t *testing.T) {
		h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusInternalServerError)
			w.Write(testData)
		})
		w := doMiddleware(t, mw(h), http.MethodGet, "boom")
		if w.Code != http.StatusInternalServerError || w.Header().Get("Content-Encoding") != "" {
			t.Fatalf("status %d encoding %q", w.Code, w.Header().Get("Content-Encoding"))
		}
	})

	t.Run("existing Vary is merged, strong ETag weakened", func(t *testing.T) {
		h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Vary", "Origin")
			w.Header().Set("ETag", `"abc"`)
			w.Write(testData)
		})
		w := doMiddleware(t, mw(h), http.MethodGet, "boom")
		if w.Header().Get("Vary") != "Origin, Accept-Encoding" {
			t.Fatalf("Vary = %q", w.Header().Get("Vary"))
		}
		if w.Header().Get("ETag") != `W/"abc"` {
			t.Fatalf("ETag = %q", w.Header().Get("ETag"))
		}
	})

	// THE REGRESSION GUARD. This is the test whose absence let the bug ship:
	// a pretty-printed JSON body must never go out as a VALUE codec, because
	// Binary Object reconstructs the document and not the bytes.
	//
	// What the right answer IS changed on 2026-10-15. The gate alone left this
	// body uncompressed at 3,690 B, which this subtest asserted; the tournament
	// then asked byte-exact Text LZ and got 1,963 B. So the guard is now stated
	// the way it should always have been: whatever ships must decode back to
	// the origin bytes, and must not be a Binary Object frame.
	t.Run("pretty-printed JSON never ships as a value codec", func(t *testing.T) {
		pretty := readPactFixture(t, "test-data.json")
		var compact bytes.Buffer
		if err := json.Compact(&compact, pretty); err != nil || bytes.Equal(compact.Bytes(), pretty) {
			t.Fatalf("test-data.json is not pretty-printed; this test proves nothing (err=%v)", err)
		}
		// And it IS inside the Binary Object window, so a decline here is
		// about the codec and not about size or type.
		if len(pretty) < DefaultMinLength || len(pretty) >= DefaultStreamingThreshold {
			t.Fatalf("test-data.json (%d B) left the Binary Object window", len(pretty))
		}
		local := &capturedLog{}
		w := doMiddleware(t, NewMiddleware(MiddlewareOptions{Logger: local.printf})(
			serveBytes("application/json", pretty)), http.MethodGet, "boom")

		if !NativeAvailable() {
			// No byte-exact encoder in a pure build, so the only honest answer
			// is to pass it through and say why.
			assertPassthrough(t, w, "application/json", pretty, true)
			if len(local.lines) != 1 || !strings.Contains(local.lines[0], ReasonNotByteExact) {
				t.Fatalf("logs = %v, want one line naming %q", local.lines, ReasonNotByteExact)
			}
			return
		}
		if f := SniffFormat(w.Body.Bytes()); f.IsBinaryObject() {
			t.Fatalf("shipped %s for a pretty-printed body: the gate is gone", f)
		}
		back, err := TextDecodeNative(w.Body.Bytes())
		if err != nil || !bytes.Equal([]byte(back), pretty) {
			t.Fatalf("shipped body is not byte-exact (err=%v, %d B back vs %d B origin)", err, len(back), len(pretty))
		}
		if w.Body.Len() >= len(pretty) {
			t.Fatalf("shipped %d B for a %d B body", w.Body.Len(), len(pretty))
		}
	})

	// A CONTENT-TYPE THAT LIES still gets compressed — by an OCTETS engine.
	//
	// This asserted a passthrough with a logged ReasonInvalidJSON until
	// 2026-10-15. json.Valid still disqualifies the PARSING engines (Micro and
	// Binary Object: the C++ scanner stops at the end of the first value and
	// would silently truncate), but Text LZ and Streaming LZ do not care what
	// the bytes mean and reproduce them exactly. nginx's tournament has always
	// behaved this way, so refusing here was a fleet divergence as well as
	// bandwidth left on the table. ReasonInvalidJSON now appears when the
	// octets engines ALSO decline, which is what it should always have meant.
	t.Run("invalid JSON is encoded by an octets engine, not refused", func(t *testing.T) {
		broken := append(append([]byte(nil), testData...), '}')
		local := &capturedLog{}
		w := doMiddleware(t, NewMiddleware(MiddlewareOptions{Logger: local.printf})(serveBytes("application/json", broken)), http.MethodGet, "boom")
		if !NativeAvailable() {
			assertPassthrough(t, w, "application/json", broken, true)
			if len(local.lines) != 1 || !strings.Contains(local.lines[0], ReasonInvalidJSON) {
				t.Fatalf("logs = %v", local.lines)
			}
			return
		}
		if f := SniffFormat(w.Body.Bytes()); f != FormatTextLZ && f != FormatTextStored {
			t.Fatalf("invalid JSON shipped as %s; only an octets engine may take it", f)
		}
		back, err := TextDecodeNative(w.Body.Bytes())
		if err != nil || !bytes.Equal([]byte(back), broken) {
			t.Fatalf("not byte-exact (err=%v, %d B back vs %d B origin)", err, len(back), len(broken))
		}
		if len(local.lines) != 0 {
			t.Fatalf("logged a decline for a body it encoded: %v", local.lines)
		}
	})
}

func TestMiddlewareStrategyText(t *testing.T) {
	m := loadHTTPLiveManifest(t)
	var cssSmall, cssLarge []byte
	for _, e := range m.Entries {
		switch e.Name {
		case "css_small":
			cssSmall = readFixture(t, e.Files.Plain)
		case "css_large":
			cssLarge = readFixture(t, e.Files.Plain)
		}
	}
	if len(cssSmall) < DefaultMinLength || len(cssSmall) >= DefaultStreamingThreshold || len(cssLarge) < DefaultStreamingThreshold {
		t.Fatalf("CSS fixture sizes do not exercise the strategy: small=%d large=%d", len(cssSmall), len(cssLarge))
	}
	logs := &capturedLog{}
	mw := NewMiddleware(MiddlewareOptions{Logger: logs.printf})

	t.Run("text/css < 10KB -> 0x01", func(t *testing.T) {
		w := doMiddleware(t, mw(serveBytes("text/css", cssSmall)), http.MethodGet, "boom")
		if !NativeAvailable() {
			assertPassthrough(t, w, "text/css", cssSmall, true)
			if len(logs.lines) == 0 || !strings.Contains(logs.lines[len(logs.lines)-1], "0x01") {
				t.Fatalf("expected logged 0x01 native-unavailable reason, logs=%v", logs.lines)
			}
			return
		}
		format := SniffFormat(w.Body.Bytes())
		if format != FormatTextLZ && format != FormatTextStored {
			t.Fatalf("format = %s, want 0x01 (or 0x06 store guard)", format)
		}
		assertContractHeaders(t, w, "text/css", len(cssSmall), format)
		shaped, err := DecodeHTTPResponse("boom", "text/css", w.Body.Bytes())
		if err != nil {
			t.Fatal(err)
		}
		if shaped.(string) != string(cssSmall) {
			t.Fatal("0x01 body does not decode byte-identical")
		}
	})

	t.Run("text/css >= 10KB -> 0x81", func(t *testing.T) {
		w := doMiddleware(t, mw(serveBytes("text/css", cssLarge)), http.MethodGet, "boom")
		if !NativeAvailable() {
			assertPassthrough(t, w, "text/css", cssLarge, true)
			return
		}
		assertContractHeaders(t, w, "text/css", len(cssLarge), FormatStreamingLZ)
		shaped, err := DecodeHTTPResponse("boom", "text/css", w.Body.Bytes())
		if err != nil {
			t.Fatal(err)
		}
		if shaped.(string) != string(cssLarge) {
			t.Fatal("0x81 body does not decode byte-identical")
		}
	})

	t.Run("reason is logged once per process", func(t *testing.T) {
		if NativeAvailable() {
			t.Skip("native encoder present: nothing to log")
		}
		before := len(logs.lines)
		doMiddleware(t, mw(serveBytes("text/css", cssSmall)), http.MethodGet, "boom")
		doMiddleware(t, mw(serveBytes("text/css", cssSmall)), http.MethodGet, "boom")
		if len(logs.lines) != before {
			t.Fatalf("reason logged again: %v", logs.lines[before:])
		}
	})
}

func TestEncodeForHTTPReasons(t *testing.T) {
	small := readPactFixture(t, "small.json")
	if enc, f, reason := EncodeForHTTP("application/json", small, MiddlewareOptions{}); enc != nil || f != FormatPlain || reason != ReasonBelowMinLength {
		t.Fatalf("small.json: %v %s %q", enc, f, reason)
	}
	if enc, _, reason := EncodeForHTTP("image/png", small, MiddlewareOptions{MinLength: 1}); enc != nil || reason != ReasonNotCompressible {
		t.Fatalf("image/png: %v %q", enc, reason)
	}
	// With the minimum lowered, PRETTY-PRINTED small.json (236 B) is still
	// refused: Binary Object would reconstruct 183 B of minified JSON, and a
	// content coding that does not reproduce the origin bytes is not a content
	// coding. This assertion was `!f.IsBinaryObject()` inverted until
	// 2026-10-14; it is the unit-level twin of the live nginx bug.
	if enc, f, reason := EncodeForHTTP("application/json; charset=utf-8", small, MiddlewareOptions{MinLength: 1}); enc != nil || f != FormatPlain || reason != ReasonNotByteExact {
		t.Fatalf("pretty small.json min=1: %d B %s %q, want plain/%s", len(enc), f, reason, ReasonNotByteExact)
	}
	// The MINIFIED same document is accepted. Which engine takes it moved on
	// 2026-10-15: `!f.IsBinaryObject()` was the assertion, and the tournament
	// now beats that row on bytes. npmver_ms_2.1.3.json (5,200 B), all four:
	//
	//	micro 2,155   text-lz 3,319   streaming 3,305   binobj 4,268
	//
	// Micro is off here (no MicroThreshold), so Text LZ wins at 3,319 — 949 B
	// better than the frame this test used to require. In a pure build Text LZ
	// has no encoder and Binary Object wins by default.
	mini := realMinifiedJSON(t, "npmver_ms_2.1.3.json")
	enc, f, reason := EncodeForHTTP("application/json; charset=utf-8", mini, MiddlewareOptions{MinLength: 1})
	if enc == nil || reason != "" {
		t.Fatalf("real minified JSON min=1: %d B %s %q", len(enc), f, reason)
	}
	if NativeAvailable() {
		if f != FormatTextLZ && f != FormatTextStored {
			t.Fatalf("real minified JSON min=1: %s, want Text LZ (the smallest candidate at this threshold)", f)
		}
		bo, err := encodeBinaryObjectJSON(mini)
		if err != nil {
			t.Fatalf("encodeBinaryObjectJSON: %v", err)
		}
		if len(enc) > len(bo) {
			t.Fatalf("shipped %d B with a %d B Binary Object frame available", len(enc), len(bo))
		}
	} else if !f.IsBinaryObject() {
		t.Fatalf("pure build: %s, want a Binary Object spelling", f)
	}
	// Byte-exactness is asserted through whichever decoder matches the frame
	// the tournament actually picked. Decoding a Text LZ frame with Decode()
	// fails with "unsupported LZ marker 128", which is the right error and the
	// wrong decoder.
	if NativeAvailable() {
		back, err := TextDecodeNative(enc)
		if err != nil || !bytes.Equal([]byte(back), mini) {
			t.Fatalf("winning frame is not byte-exact: %v (%d B back vs %d B origin)", err, len(back), len(mini))
		}
	} else {
		v, err := Decode(enc)
		if err != nil || canonicalJSON(v) != canonicalJSONText(t, mini) {
			t.Fatalf("minified Binary Object round trip: %v", err)
		}
	}
}

func TestParseJSONForBinaryObjectNumberTyping(t *testing.T) {
	v, err := ParseJSONForBinaryObject([]byte(`{"i":30,"neg":-7,"f":1.5,"e":1e3,"big":9007199254740993,"huge":123456789012345678901234567890,"arr":[1,2,3]}`))
	if err != nil {
		t.Fatal(err)
	}
	// Objects come back as *Object, not map[string]interface{}: the server
	// fallback has to put keys on the wire in document order or it re-encodes
	// the same response differently on every request.
	m, ok := v.(*Object)
	if !ok {
		t.Fatalf("parse result %T, want *boom.Object", v)
	}
	wantOrder := []string{"i", "neg", "f", "e", "big", "huge", "arr"}
	if got := m.Keys(); !reflect.DeepEqual(got, wantOrder) {
		t.Fatalf("key order = %v, want document order %v", got, wantOrder)
	}
	if _, ok := m.Value("i").(int64); !ok || m.Value("i").(int64) != 30 {
		t.Fatalf("i = %T %v, want int64 30 (C++ parser types integer literals as int64)", m.Value("i"), m.Value("i"))
	}
	if m.Value("neg").(int64) != -7 {
		t.Fatalf("neg = %v", m.Value("neg"))
	}
	if _, ok := m.Value("f").(float64); !ok {
		t.Fatalf("f = %T, want float64", m.Value("f"))
	}
	if _, ok := m.Value("e").(float64); !ok {
		t.Fatalf("e = %T, want float64 (exponent literal)", m.Value("e"))
	}
	if m.Value("big").(int64) != 9007199254740993 {
		t.Fatalf("big = %v, int64 must not round through float64", m.Value("big"))
	}
	if _, ok := m.Value("huge").(float64); !ok {
		t.Fatalf("huge = %T, want float64 (int64 overflow)", m.Value("huge"))
	}
	for _, e := range m.Value("arr").([]interface{}) {
		if _, ok := e.(int64); !ok {
			t.Fatalf("array element %T, want int64", e)
		}
	}
	if _, err := ParseJSONForBinaryObject([]byte(`{"a":1} {"b":2}`)); err == nil {
		t.Fatal("trailing data must be rejected")
	}
}

func TestNewHandlerContract(t *testing.T) {
	testData := readPactFixture(t, "test-data.json")
	var fixture interface{}
	if err := json.Unmarshal(testData, &fixture); err != nil {
		t.Fatal(err)
	}
	echo := func(input interface{}) (interface{}, error) {
		if input == nil {
			return fixture, nil
		}
		return map[string]interface{}{"received": input}, nil
	}

	t.Run("JSON mode negotiates on Accept-Encoding", func(t *testing.T) {
		h := NewHandler(echo, ModeJSON)
		w := doMiddleware(t, h, http.MethodGet, "boom")
		plain, _ := json.Marshal(fixture)
		assertContractHeaders(t, w, ContentTypeJSON, len(plain), jsonBinaryObjectFormat())
		v, err := Decode(w.Body.Bytes())
		if err != nil || canonicalJSON(v) != canonicalJSON(fixture) {
			t.Fatalf("Binary Object body: %v", err)
		}

		w = doMiddleware(t, h, http.MethodGet, "")
		assertPassthrough(t, w, ContentTypeJSON, plain, true)

		// Accept: application/x-boom alone is NOT a negotiation signal.
		req := httptest.NewRequest(http.MethodGet, "/x", nil)
		req.Header.Set("Accept", ContentTypeBoomBinary)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		assertPassthrough(t, rec, ContentTypeJSON, plain, true)
	})

	t.Run("binary mode answers application/x-boom without Content-Encoding", func(t *testing.T) {
		w := doMiddleware(t, NewHandler(echo, ModeBinary), http.MethodGet, "boom")
		if w.Header().Get("Content-Type") != ContentTypeBoomBinary || w.Header().Get("Content-Encoding") != "" {
			t.Fatalf("headers = %v", w.Header())
		}
		v, err := Decode(w.Body.Bytes())
		if err != nil || canonicalJSON(v) != canonicalJSON(fixture) {
			t.Fatalf("binary body: %v", err)
		}
	})

	t.Run("request bodies: BOOM, JSON, sniffed", func(t *testing.T) {
		h := NewHandler(echo, ModeJSON)
		boomBody, _ := Encode(map[string]interface{}{"data": "boom"})
		cases := []struct {
			name, contentType string
			body              []byte
			want              string
		}{
			{"boom", ContentTypeBoomBinary, boomBody, "boom"},
			{"json", ContentTypeJSON, []byte(`{"data":"json"}`), "json"},
			{"sniff boom", "", boomBody, "boom"},
			{"sniff json", "", []byte(`{"data":"json"}`), "json"},
		}
		for _, c := range cases {
			req := httptest.NewRequest(http.MethodPost, "/x", bytes.NewReader(c.body))
			if c.contentType != "" {
				req.Header.Set("Content-Type", c.contentType)
			}
			w := httptest.NewRecorder()
			h.ServeHTTP(w, req)
			if w.Code != http.StatusOK {
				t.Fatalf("%s: status %d: %s", c.name, w.Code, w.Body.String())
			}
			var got map[string]interface{}
			if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
				t.Fatalf("%s: %v", c.name, err)
			}
			if got["received"].(map[string]interface{})["data"] != c.want {
				t.Fatalf("%s: got %v", c.name, got)
			}
		}
	})

	t.Run("bad request bodies and handler errors", func(t *testing.T) {
		h := NewHandler(echo, ModeJSON)
		req := httptest.NewRequest(http.MethodPost, "/x", bytes.NewReader([]byte{0x42, 0x4F, 0x4F, 0x4D, 0xFF, 0x00}))
		req.Header.Set("Content-Type", ContentTypeBoomBinary)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("invalid BOOM body: status %d", w.Code)
		}
		req = httptest.NewRequest(http.MethodPost, "/x", strings.NewReader(`{invalid`))
		req.Header.Set("Content-Type", ContentTypeJSON)
		w = httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("invalid JSON body: status %d", w.Code)
		}
		failing := NewHandler(func(interface{}) (interface{}, error) { return nil, errors.New("boom") }, ModeJSON)
		w = doMiddleware(t, failing, http.MethodGet, "boom")
		if w.Code != http.StatusInternalServerError || w.Header().Get("Content-Encoding") != "" {
			t.Fatalf("handler error: status %d encoding %q", w.Code, w.Header().Get("Content-Encoding"))
		}
	})

	t.Run("Middleware around NewHandler encodes once", func(t *testing.T) {
		mux := http.NewServeMux()
		mux.Handle("/x", NewHandler(echo, ModeJSON))
		w := doMiddleware(t, Middleware(mux), http.MethodGet, "boom")
		req := httptest.NewRequest(http.MethodGet, "/x", nil)
		req.Header.Set("Accept-Encoding", "boom")
		w = httptest.NewRecorder()
		Middleware(mux).ServeHTTP(w, req)
		if !SniffFormat(w.Body.Bytes()).IsBinaryObject() || w.Header().Get("Content-Encoding") != "boom" {
			t.Fatalf("double wrap: format %s encoding %q", SniffFormat(w.Body.Bytes()), w.Header().Get("Content-Encoding"))
		}
		if v, err := Decode(w.Body.Bytes()); err != nil || canonicalJSON(v) != canonicalJSON(fixture) {
			t.Fatalf("double wrap decode: %v", err)
		}
	})
}

// TestClientAgainstMiddleware closes the loop: the Go client talks to the Go
// middleware over a real socket and gets the fixture back.
func TestClientAgainstMiddleware(t *testing.T) {
	// Minified: the middleware refuses a pretty-printed body for the Binary
	// Object row, which is what the subtest above pins. Which engine wins the
	// minified body is a tournament outcome (Text LZ natively, Binary Object in
	// a pure build) and this test asserts the CLIENT reads whatever it is.
	testData := realMinifiedJSON(t, "doh_amazon.com_TXT.json")
	large := readPactFixture(t, "large.json")
	mux := http.NewServeMux()
	mux.Handle("/minified.json", serveBytes("application/json", testData))
	mux.Handle("/large.json", serveBytes("application/json", large))
	srv := httptest.NewServer(Middleware(mux))
	defer srv.Close()

	c := NewClient(WithBaseURL(srv.URL))
	resp, err := c.Do(http.MethodGet, "/minified.json", nil)
	if err != nil {
		t.Fatal(err)
	}
	wantMinified := FormatTextLZ
	if !NativeAvailable() {
		wantMinified = jsonBinaryObjectFormat()
	}
	if resp.Format != wantMinified || !resp.Encoded || resp.Stats.OriginalSize != int64(len(testData)) {
		t.Fatalf("resp = format %s (want %s) encoded %v stats %+v", resp.Format, wantMinified, resp.Encoded, resp.Stats)
	}
	if canonicalJSON(resp.Body) != canonicalJSONText(t, testData) {
		t.Fatal("minified body round trip differs")
	}

	resp, err = c.Do(http.MethodGet, "/large.json", nil)
	if err != nil {
		t.Fatal(err)
	}
	// large.json: the streamed band's candidates are streaming-lz, micro and
	// text-lz, and text-lz wins it at 23,014 B against streaming's 27,027.
	if NativeAvailable() && resp.Format != FormatTextLZ {
		t.Fatalf("large.json format = %s, want 0x81", resp.Format)
	}
	if !NativeAvailable() && resp.Format != FormatPlain {
		t.Fatalf("large.json without native must pass through, got %s", resp.Format)
	}
	if canonicalJSON(resp.Body) != canonicalJSONText(t, large) {
		t.Fatal("large.json round trip differs")
	}
}
