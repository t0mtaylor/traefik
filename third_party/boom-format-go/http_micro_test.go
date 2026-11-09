package boom

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

// The BOOM Micro row of EncodeForHTTP: JSON bodies below MicroThreshold, which
// the MinLength gate skipped entirely before it existed.
//
// Real payloads only (CLAUDE.md "Real-World Test Data (MANDATORY)"): the PACT
// fixtures and benchmarks/micro-json/corpus, which is 156 real sub-2 KB
// responses from eight public API families.

func httpMicroRepoRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	for i := 0; i < 8; i++ {
		if _, err := os.Stat(filepath.Join(dir, "pact", "fixtures", "small.json")); err == nil {
			return dir
		}
		dir = filepath.Dir(dir)
	}
	t.Skip("repo root not found from the test's working directory")
	return ""
}

func httpMicroFixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(httpMicroRepoRoot(t), "pact", "fixtures", name))
	if err != nil {
		t.Fatalf("fixture %s: %v", name, err)
	}
	return b
}

// TestEncodeForHTTPMicroIsOffByDefault pins the opt-in. A caller that does not
// set MicroThreshold must see byte-for-byte the behaviour it saw before the row
// existed, because Micro frames are only decodable by a client that was told
// Content-Encoding: boom (micro.go, spec 3.6) and this library cannot promise
// its callers send that.
func TestEncodeForHTTPMicroIsOffByDefault(t *testing.T) {
	body := httpMicroFixture(t, "small.json")
	encoded, format, reason := EncodeForHTTP("application/json", body, MiddlewareOptions{
		Logger: func(string, ...interface{}) {},
	})
	if encoded != nil {
		t.Fatalf("Micro ran without MicroThreshold: %d B of %s", len(encoded), format)
	}
	if reason != ReasonBelowMinLength {
		t.Fatalf("reason = %q, want %q", reason, ReasonBelowMinLength)
	}
}

// TestEncodeForHTTPMicroRow turns the row on and checks the frame: the FIRST
// byte is the whole header (0xB1 coded / 0xB9 stored), there is no BOOM
// envelope, and it round-trips byte-identical.
func TestEncodeForHTTPMicroRow(t *testing.T) {
	if !MicroAvailable() {
		t.Skip("no Micro codec in this build (needs cgo + boom_native + libboom_lz)")
	}
	body := httpMicroFixture(t, "small.json")
	encoded, format, reason := EncodeForHTTP("application/json", body, MiddlewareOptions{
		MicroThreshold: DefaultMicroThreshold,
		Logger:         func(string, ...interface{}) {},
	})
	if encoded == nil {
		t.Fatalf("expected a Micro frame, got passthrough: %s", reason)
	}
	if format != FormatMicro {
		t.Fatalf("format = %s, want %s", format, FormatMicro)
	}
	if got := encoded[0]; got != MicroHeaderCoded && got != MicroHeaderStored {
		t.Fatalf("header byte = 0x%02x (%s), want 0xB1 or 0xB9", got, MicroHeaderName(got))
	}
	if IsValidBoom(encoded) {
		t.Fatalf("Micro frame must NOT carry the 6-byte BOOM envelope")
	}
	if len(encoded) >= len(body) {
		t.Fatalf("Micro expanded the body: %d -> %d", len(body), len(encoded))
	}
	back, err := MicroDecodeNative(encoded)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if !bytes.Equal(back, body) {
		t.Fatalf("round trip differs: %d B in, %d B out", len(body), len(back))
	}
}

// TestEncodeForHTTPMicroBoundIsInclusive — the threshold is an INCLUSIVE upper
// bound, tested on the byte.
//
// RENAMED AND INVERTED 2026-10-09. It was ...BoundIsExclusive and asserted the
// opposite, because Go tested `<` where the four C server modules tested `<=`.
// That one-byte disagreement meant a body of exactly MicroThreshold bytes was
// Micro-encoded by nginx/Apache/lighttpd/LiteSpeed and NOT by the Go middleware,
// which breaks the byte-identical-output-across-servers property CLAUDE.md
// documents. Go was brought in line with the C modules, so the old test name
// pinned the retired behaviour and the test failed by its own premise.
//
// Asserting BOTH directions on the boundary is the point: a row that silently
// declined everything, or claimed everything, would pass one half alone.
func TestEncodeForHTTPMicroBoundIsInclusive(t *testing.T) {
	if !MicroAvailable() {
		t.Skip("no Micro codec in this build")
	}
	body := httpMicroFixture(t, "small.json")
	n := len(body)

	// bound == len(body): INSIDE the row, matching the C modules' `<=`.
	encoded, format, reason := EncodeForHTTP("application/json", body, MiddlewareOptions{
		MicroThreshold: n,
		Logger:         func(string, ...interface{}) {},
	})
	if encoded == nil || format != FormatMicro {
		t.Fatalf("a %d B body with an inclusive bound of %d: format = %s (%s), want Micro",
			n, n, format, reason)
	}

	// bound == len(body)-1: outside it.
	_, format, _ = EncodeForHTTP("application/json", body, MiddlewareOptions{
		MicroThreshold: n - 1,
		Logger:         func(string, ...interface{}) {},
	})
	if format == FormatMicro {
		t.Fatalf("a %d B body was Micro-encoded with a bound of %d", n, n-1)
	}
}

// TestEncodeForHTTPMicroDeclinesWhenItWouldExpand — the never-ship-an-expansion
// guard, on a REAL body that actually triggers it. test-data.json is 3690 B and
// the codec answers with a 3696 B STORED frame (header 0xB9): outside Micro's
// range the model cannot beat the raw bytes and the frame grows by its own
// 6-byte overhead. EncodeForHTTP must drop that on the floor and never put it
// on the wire.
//
// This is also the measured reason the default bound is 2048 and not "a few
// KB": the margin narrows with size and the crossover has not been located.
func TestEncodeForHTTPMicroDeclinesWhenItWouldExpand(t *testing.T) {
	if !MicroAvailable() {
		t.Skip("no Micro codec in this build")
	}
	body := httpMicroFixture(t, "test-data.json")
	raw, err := MicroEncodeNative(body)
	if err != nil {
		t.Fatalf("micro encode: %v", err)
	}
	if len(raw) < len(body) {
		t.Skipf("test-data.json now COMPRESSES under Micro (%d -> %d); this test needs a body that expands",
			len(body), len(raw))
	}
	encoded, format, _ := EncodeForHTTP("application/json", body, MiddlewareOptions{
		MicroThreshold: len(body) + 1,
		Logger:         func(string, ...interface{}) {},
	})
	if format == FormatMicro {
		t.Fatalf("shipped an expanding Micro frame: %d -> %d", len(body), len(encoded))
	}
	// WHERE IT FALLS THROUGH TO has changed TWICE, and both changes are
	// recorded here because the sequence is the argument for the tournament.
	//
	// Originally: the Binary Object row. On 2026-10-14 the byte-exactness gate
	// refused it — test-data.json is PRETTY-PRINTED and Binary Object is a
	// VALUE codec, reconstructing 2,728 B of minified JSON for a 3,690 B body —
	// and the body went out PLAIN at its full 3,690 B, which this test then
	// asserted. On 2026-10-15 the ladder became a tournament and buffered
	// Text LZ, byte-exact and linked in all along, was finally asked: 1,963 B.
	//
	// Measured engines for this body, which is why the plain assertion was
	// wrong rather than merely different:
	//   micro 3,696 (expands)   binobj 1,604 (REFUSED, not byte-exact)
	//   text-lz 1,963 (wins)    streaming 1,946 (streamed band only)
	//
	// What this test is about — the expanding Micro frame never reaching the
	// wire — is asserted above and is unchanged.
	if format == FormatMicro {
		t.Fatalf("fell through to %s, which is the frame this test forbids", format)
	}
	if NativeAvailable() {
		if encoded == nil {
			t.Fatal("fell through to plain: the tournament must offer byte-exact Text LZ")
		}
		if format != FormatTextLZ && format != FormatTextStored {
			t.Fatalf("fell through to %s, want Text LZ (the only byte-exact engine that shrinks this body)", format)
		}
		if len(encoded) >= len(body) {
			t.Fatalf("Text LZ frame %d B is not smaller than the %d B body", len(encoded), len(body))
		}
		back, err := TextDecodeNative(encoded)
		if err != nil || !bytes.Equal([]byte(back), body) {
			t.Fatalf("Text LZ frame is not byte-exact (err=%v, %d B back vs %d B origin)", err, len(back), len(body))
		}
	} else if encoded != nil {
		// No libboom_lz: Text LZ has no pure-Go encoder, so Binary Object was
		// the only non-Micro candidate and the gate refuses it.
		t.Fatalf("pure build produced %s (%d B); without native there is no byte-exact candidate", format, len(encoded))
	}
}

// TestEncodeForHTTPMicroRejectsNonJSON — the row is JSON-only. A text/css body
// under the threshold must fall through to the unchanged ladder (and then to
// below-min-length), never to a Micro frame: the codec's model assumes JSON.
func TestEncodeForHTTPMicroRejectsNonJSON(t *testing.T) {
	root := httpMicroRepoRoot(t)
	css, err := os.ReadFile(filepath.Join(root, "integrations", "servers", "nginx",
		"benchmark", "real-world-content", "css_0_google_com.css"))
	if err != nil {
		t.Skipf("real CSS corpus unavailable: %v", err)
	}
	body := css[:1024]
	encoded, _, reason := EncodeForHTTP("text/css", body, MiddlewareOptions{
		MicroThreshold: DefaultMicroThreshold,
		Logger:         func(string, ...interface{}) {},
	})
	if encoded != nil {
		t.Fatalf("CSS was Micro-encoded: %d B", len(encoded))
	}
	if reason != ReasonBelowMinLength {
		t.Fatalf("reason = %q, want %q", reason, ReasonBelowMinLength)
	}
}

// TestEncodeForHTTPMicroInvalidJSONFallsThrough — a Content-Type that lies.
// The C++ JSON scanner stops at the end of the first value, so an unvalidated
// body would be silently truncated; the row must decline instead.
func TestEncodeForHTTPMicroInvalidJSONFallsThrough(t *testing.T) {
	if !MicroAvailable() {
		t.Skip("no Micro codec in this build")
	}
	body := append(httpMicroFixture(t, "small.json"), []byte("trailing garbage")...)
	encoded, _, reason := EncodeForHTTP("application/json", body, MiddlewareOptions{
		MicroThreshold: len(body) + 1,
		Logger:         func(string, ...interface{}) {},
	})
	if encoded != nil {
		t.Fatalf("invalid JSON was encoded as %d B", len(encoded))
	}
	if reason == "" {
		t.Fatal("expected a passthrough reason")
	}
}

// TestEncodeForHTTPMicroOverCorpus runs the whole real corpus through the row:
// every frame must be a v1 header, strictly smaller than its input, and decode
// back byte-identical. This is the assertion that would catch a 0xB2 (a FUTURE
// version) ever reaching the wire.
func TestEncodeForHTTPMicroOverCorpus(t *testing.T) {
	if !MicroAvailable() {
		t.Skip("no Micro codec in this build")
	}
	dir := filepath.Join(httpMicroRepoRoot(t), "benchmarks", "micro-json", "corpus")
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Skipf("micro corpus unavailable: %v", err)
	}
	n := 0
	for _, e := range entries {
		if e.IsDir() || filepath.Ext(e.Name()) != ".json" {
			continue
		}
		body, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			t.Fatalf("%s: %v", e.Name(), err)
		}
		encoded, format, reason := EncodeForHTTP("application/json", body, MiddlewareOptions{
			MicroThreshold: DefaultMicroThreshold,
			Logger:         func(string, ...interface{}) {},
		})
		if len(body) >= DefaultMicroThreshold {
			continue // outside the row by construction
		}
		if encoded == nil {
			t.Fatalf("%s (%d B): passthrough %q", e.Name(), len(body), reason)
		}
		if format != FormatMicro {
			t.Fatalf("%s: format = %s", e.Name(), format)
		}
		if encoded[0] != MicroHeaderCoded && encoded[0] != MicroHeaderStored {
			t.Fatalf("%s: header 0x%02x (%s)", e.Name(), encoded[0], MicroHeaderName(encoded[0]))
		}
		if len(encoded) >= len(body) {
			t.Fatalf("%s: expanded %d -> %d", e.Name(), len(body), len(encoded))
		}
		back, err := MicroDecodeNative(encoded)
		if err != nil {
			t.Fatalf("%s: decode: %v", e.Name(), err)
		}
		if !bytes.Equal(back, body) {
			t.Fatalf("%s: round trip differs", e.Name())
		}
		n++
	}
	if n < 100 {
		t.Fatalf("only %d corpus files exercised the Micro row, expected the whole corpus", n)
	}
}
