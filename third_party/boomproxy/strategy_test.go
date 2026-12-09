package boomproxy

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"testing"

	boom "github.com/t0mtaylor/boom-format-go"
)

// These tests run against REAL payloads only (CLAUDE.md "Real-World Test Data
// (MANDATORY)"): the PACT JSON fixtures, a real top-100 CSS file and the real
// BOOM test page. No synthetic `"x".repeat(n)` anywhere.
//
// They are compiled and executed INSIDE the haproxy and squid images (see each
// Dockerfile's `go test ./shared/` step) so that "the checked-in source is not
// what the image builds" cannot happen again.
//
// Paths come from BOOM_FIXTURES / BOOM_REAL_CONTENT when set (the Dockerfiles
// set both); otherwise they are found by walking up from the test's directory
// to the repo root.

func repoRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	for i := 0; i < 8; i++ {
		if _, err := os.Stat(filepath.Join(dir, "pact", "fixtures", "small.json")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	t.Fatalf("could not locate the repo root (no pact/fixtures/small.json above %s); "+
		"set BOOM_FIXTURES and BOOM_REAL_CONTENT", dir)
	return ""
}

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	dir := os.Getenv("BOOM_FIXTURES")
	if dir == "" {
		dir = filepath.Join(repoRoot(t), "pact", "fixtures")
	}
	b, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		t.Fatalf("fixture %s: %v", name, err)
	}
	return b
}

// realMinifiedFixture reads one of the 18 real 2-8 KB API bodies in
// benchmarks/micro-json/oversize and PROVES it is already minified, which is
// the only condition under which a value codec can legally take it. A pact
// fixture cannot serve here: all six are pretty-printed by construction.
func realMinifiedFixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(repoRoot(t), "benchmarks", "micro-json", "oversize", name))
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

// realContent reads a real top-100 asset (CSS/JS) or the real BOOM test page.
func realContent(t *testing.T, name string) []byte {
	t.Helper()
	dir := os.Getenv("BOOM_REAL_CONTENT")
	if dir == "" {
		dir = filepath.Join(repoRoot(t), "integrations", "servers", "nginx", "benchmark", "real-world-content")
	}
	b, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		t.Fatalf("real content %s: %v", name, err)
	}
	return b
}

// ---------------------------------------------------------------------------
// Strategy table
// ---------------------------------------------------------------------------

// TestBelowMinLengthTextPassesThrough — a real sub-2 KB CSS body is under the
// 2048 B floor and is NOT JSON, so no row claims it and it is served plain.
//
// The JSON half of this row moved to BOOM Micro; see TestSmallJSONIsMicro. The
// fixture is real top-100 CSS truncated at a rule boundary, not synthetic
// filler, per CLAUDE.md "Real-World Test Data".
func TestBelowMinLengthTextPassesThrough(t *testing.T) {
	// css_103_target_com.css is the one real-world asset every proxy image
	// copies (the haproxy/squid Dockerfiles COPY exactly that file), so this
	// row runs IN-IMAGE rather than skipping there.
	css := realContent(t, "css_103_target_com.css")
	body := css[:1024]
	res := Config{}.Encode("text/css", body)
	if res.OK() {
		t.Fatalf("expected passthrough, got %d B of %s", len(res.Encoded), res.Format)
	}
	if res.Reason != boom.ReasonBelowMinLength {
		t.Fatalf("reason = %q, want %q", res.Reason, boom.ReasonBelowMinLength)
	}
}

// TestSmallJSONIsMicro — small.json is 236 B: JSON under MicroThreshold, the
// bucket that used to pass through untouched. It must now come back as a BOOM
// Micro frame whose FIRST BYTE is the whole header (0xB1 coded / 0xB9 stored) —
// there is no BOOM envelope and no flag byte 5 to read.
//
// Without libboom_lz there is no Micro codec in this build, and the row must
// fall back to the Binary Object row — NOT to a Micro frame, and not (since
// 2026-10-09) to a passthrough. The pure-Go Binary Object encoder needs no
// native library, and JSONMinLength is now the floor for a JSON body in this
// window, so 236 B of JSON comes back as 149 B of 0x01-dict instead of
// 236 B of plain text. That is the same row nginx takes when its Micro row
// declines.
func TestSmallJSONIsMicro(t *testing.T) {
	body := fixture(t, "small.json")
	if len(body) >= DefaultMicroThreshold {
		t.Fatalf("small.json is %d B, expected < %d", len(body), DefaultMicroThreshold)
	}
	res := Config{}.Encode("application/json", body)

	if !boom.MicroAvailable() {
		// Assert the fallback SHAPE rather than skipping: a skip on the
		// capability the row exists to prove is a green-while-broken
		// generator (CLAUDE.md).
		//
		// small.json is PRETTY-printed. Binary Object reconstructs the
		// document, not its bytes, so since the byte-exactness gate
		// (264ef545) such a body must pass through rather than be
		// re-rendered - and in this build nothing else is left.
		if res.OK() || res.Reason != boom.ReasonNotByteExact {
			t.Fatalf("no Micro codec in this build: pretty small.json must pass through (%s), got format %s reason %q",
				boom.ReasonNotByteExact, res.Format, res.Reason)
		}
		// A COMPACT real body is one Binary Object reproduces byte for byte,
		// so it takes the Binary Object row.
		body = compactJSONBody(t)
		res = Config{}.Encode("application/json", body)
		if !res.OK() {
			t.Fatalf("no Micro codec in this build, expected the Binary Object row for a compact body, got passthrough: %s", res.Reason)
		}
		if res.Format == boom.FormatMicro {
			t.Fatalf("no Micro codec in this build, yet a Micro body was produced")
		}
		if res.Format != boom.FormatBinaryObject && res.Format != boom.FormatBinaryObjectDict {
			t.Fatalf("fallback format = %s, want 0x00 or 0x01-dict", res.Format)
		}
		if len(res.Encoded) >= len(body) {
			t.Fatalf("fallback expanded the body: %d -> %d", len(body), len(res.Encoded))
		}
		assertRoundTripJSON(t, body, res)
		return
	}

	if !res.OK() {
		t.Fatalf("expected a Micro body, got passthrough: %s", res.Reason)
	}
	if res.Format != boom.FormatMicro {
		t.Fatalf("format = %s, want %s", res.Format, boom.FormatMicro)
	}
	if res.Mode != ModeMicro {
		t.Fatalf("mode = %q, want %q", res.Mode, ModeMicro)
	}
	if got := res.Encoded[0]; got != boom.MicroHeaderCoded && got != boom.MicroHeaderStored {
		t.Fatalf("header byte = 0x%02x (%s), want 0xB1 or 0xB9", got, boom.MicroHeaderName(got))
	}
	if len(res.Encoded) >= len(body) {
		t.Fatalf("micro expanded the body: %d -> %d", len(body), len(res.Encoded))
	}
	// The whole point of the row: it must decode back BYTE-IDENTICAL.
	back, err := boom.MicroDecodeNative(res.Encoded)
	if err != nil {
		t.Fatalf("micro decode: %v", err)
	}
	if !bytes.Equal(back, body) {
		t.Fatalf("round trip differs: %d B in, %d B out", len(body), len(back))
	}
}

// TestMicroRowCanBeDisabled — MicroDisabled restores the pre-Micro behaviour
// exactly. Zero must NOT mean off: zero is "unset" for every other Config
// field, so a proxy that forgot the field gets the default.
func TestMicroRowCanBeDisabled(t *testing.T) {
	body := fixture(t, "small.json")
	res := Config{MicroThreshold: MicroDisabled}.Encode("application/json", body)
	if res.OK() {
		t.Fatalf("expected passthrough with the row off, got %d B of %s", len(res.Encoded), res.Format)
	}
	if res.Reason != boom.ReasonBelowMinLength {
		t.Fatalf("reason = %q, want %q", res.Reason, boom.ReasonBelowMinLength)
	}
	zero := Config{}.WithDefaults()
	if zero.MicroThreshold != DefaultMicroThreshold {
		t.Fatalf("zero MicroThreshold defaulted to %d, want %d", zero.MicroThreshold, DefaultMicroThreshold)
	}
}

// TestStreamedBandOffersMicroAndTheSmallestWins — THE OPPOSITE OF WHAT THIS
// TEST USED TO ASSERT, deliberately.
//
// It was TestMicroDoesNotTouchTheStreamingBucket and it required that no
// >= 10 KB JSON body ever come back as a Micro frame. That rule was a
// CONFIGURATION ceiling mistaken for a codec limit: Micro's own limit is
// 0x7fffffff, and above 10 KB it routinely beats the streaming encoder it was
// being kept away from. Measured through this package, 2026-10-15:
//
//	fixture        streaming   micro    text-lz   winner
//	medium.json        3,986   2,518      3,735   micro   -36.8% vs streaming
//	tabular.json       4,742   3,979      4,246   micro   -16.1%
//	large.json        27,027  23,079     23,014   text-lz -14.8%
//
// So the streamed band OFFERS Micro and lets bytes decide, exactly as nginx's
// tournament does. The ceiling still binds BELOW the streaming threshold,
// because that is the number the fleet agreed on. What the band must still
// guarantee is that whatever ships reproduces the origin bytes.
func TestStreamedBandOffersMicroAndTheSmallestWins(t *testing.T) {
	for _, name := range []string{"medium.json", "large.json", "tabular.json"} {
		body := fixture(t, name)
		if len(body) <= DefaultMicroThreshold {
			t.Fatalf("%s is %d B, inside the Micro window — this test proves nothing", name, len(body))
		}
		if len(body) < StreamingThreshold {
			t.Fatalf("%s is %d B, below the streaming threshold %d — wrong witness", name, len(body), StreamingThreshold)
		}
		res := Config{}.Encode("application/json", body)
		if !boom.NativeAvailable() {
			if res.OK() {
				t.Fatalf("%s: no libboom_lz, yet a %s body was produced", name, res.Format)
			}
			continue
		}
		if !res.OK() {
			t.Fatalf("%s: passthrough (%s) for a %d B body", name, res.Reason, len(body))
		}
		if res.Format.IsBinaryObject() {
			t.Fatalf("%s: a VALUE codec reached the wire (%s)", name, res.Format)
		}
		assertRoundTripBytes(t, body, res)
		st, err := boom.TextEncodeStreamingNative(string(body), DefaultQuality)
		if err != nil {
			t.Fatalf("%s: TextEncodeStreamingNative: %v", name, err)
		}
		if len(res.Encoded) > len(st) {
			t.Fatalf("%s: shipped %d B with a %d B streaming frame available",
				name, len(res.Encoded), len(st))
		}
	}
}

// TestMicroCeilingIsInclusive — pins BOTH halves of the 2026-10-08 change: the
// VALUE (8192, so the 2-8 KB JSON bucket is inside the window) and the BOUND
// (inclusive, so a body of exactly the ceiling is Micro too).
//
// The inclusive half is not cosmetic. The C server modules (nginx, Apache,
// lighttpd, LiteSpeed) have always tested `len <= micro_max_length`; this Go
// path tested `len >= threshold -> skip`. While the two numbers were equal the
// one-byte disagreement was invisible, and once they diverged a body of exactly
// the ceiling would encode differently depending on which server answered —
// the per-server divergence the wire contract forbids.
//
// The boundary is probed with small.json because the bound has to be exercised
// on a body Micro actually WINS. A file Micro declines cannot distinguish "the
// ceiling excluded it" from "the never-expand guard rejected it", so it would
// pass with the comparison backwards.
func TestMicroCeilingIsInclusive(t *testing.T) {
	if DefaultMicroThreshold != 8192 {
		t.Fatalf("DefaultMicroThreshold = %d, want 8192 (see the 2026-10-08 measurement)", DefaultMicroThreshold)
	}
	if DefaultMicroThreshold <= DefaultMinLength {
		t.Fatalf("ceiling %d is not above MinLength %d — the 2-8 KB bucket is not in the window",
			DefaultMicroThreshold, DefaultMinLength)
	}
	if DefaultMicroThreshold >= StreamingThreshold {
		t.Fatalf("ceiling %d reaches the streaming threshold %d", DefaultMicroThreshold, StreamingThreshold)
	}
	if !boom.MicroAvailable() {
		// Assert the fallback shape rather than reporting green: a skip on the
		// capability the test exists to prove is a green-while-broken generator.
		res := Config{MicroThreshold: DefaultMicroThreshold}.Encode("application/json", fixture(t, "small.json"))
		if res.OK() && res.Format == boom.FormatMicro {
			t.Fatalf("no Micro codec in this build, yet a Micro body was produced")
		}
		return
	}

	body := fixture(t, "small.json")

	// Exactly at the ceiling: Micro.
	at := Config{MicroThreshold: len(body)}.Encode("application/json", body)
	if !at.OK() || at.Format != boom.FormatMicro {
		t.Fatalf("MicroThreshold == len(body) (%d): format = %s ok = %v, want Micro",
			len(body), at.Format, at.OK())
	}

	// One byte below it: not Micro. Any other outcome is fine; Micro is not.
	below := Config{MicroThreshold: len(body) - 1}.Encode("application/json", body)
	if below.OK() && below.Format == boom.FormatMicro {
		t.Fatalf("MicroThreshold == len(body)-1 (%d) still routed %d B to Micro",
			len(body)-1, len(body))
	}
}

// TestMidSizeJSONThatMicroExpandsTakesTextLZ — RENAMED AND RE-AIMED 2026-10-15.
//
// It was TestMidSizeJSONThatMicroExpandsStaysBinaryObject. test-data.json is
// 3,690 B and PRETTY-PRINTED, and the Binary Object frame it used to require is
// 1,604 B decoding to 2,728 B of minified JSON — not a legal Content-Encoding,
// and refused by the byte-exactness gate since 2026-10-14. Engines:
//
//	micro 3,696 (expands)   binobj 1,604 (REFUSED)   text-lz 1,963 (wins)
//
// What it is still about — the expanding Micro frame never shipping — is
// unchanged. What it now additionally pins is that the body is compressed at
// all: with the gate and no tournament it went out plain at its full 3,690 B.
func TestMidSizeJSONThatMicroExpandsTakesTextLZ(t *testing.T) {
	body := fixture(t, "test-data.json")
	if len(body) <= DefaultMinLength || len(body) > DefaultMicroThreshold {
		t.Fatalf("test-data.json is %d B, expected (%d, %d] — the bucket this test is about",
			len(body), DefaultMinLength, DefaultMicroThreshold)
	}

	res := Config{}.Encode("application/json", body)
	if !boom.NativeAvailable() {
		if res.OK() {
			t.Fatalf("no libboom_lz, yet a %s body was produced", res.Format)
		}
		return
	}
	if !res.OK() {
		t.Fatalf("expected an encoded body, got passthrough: %s", res.Reason)
	}
	if res.Format == boom.FormatMicro {
		t.Fatalf("test-data.json came back as Micro at %d B; Micro expands it to 3696 B "+
			"and the never-expand guard should have refused", len(res.Encoded))
	}
	if res.Format.IsBinaryObject() {
		t.Fatalf("a VALUE codec reached the wire (%s) for a pretty-printed body", res.Format)
	}
	if res.Format != boom.FormatTextLZ && res.Format != boom.FormatTextStored {
		t.Fatalf("format = %s, want Text LZ — the only byte-exact engine that shrinks this body", res.Format)
	}
	if len(res.Encoded) >= len(body) {
		t.Fatalf("encoded body is not smaller: %d -> %d", len(body), len(res.Encoded))
	}
	assertRoundTripBytes(t, body, res)
}

// TestBinaryObjectRowIsOfferedAndLosesOnMERIT — restated 2026-10-15, and the
// restatement is itself the finding.
//
// This was TestBinaryObjectRowSurvivesTheCeilingRaise and it asserted a Binary
// Object frame for test-data.json with the Micro row switched off. It cannot:
// that body is pretty-printed, so the byte-exactness gate refuses the row
// outright, and even on an already-MINIFIED body where the gate accepts it,
// Binary Object is simply not the smallest engine any more.
//
// MEASURED 2026-10-15 over every JSON corpus in this repo —
// benchmarks/micro-json/oversize (18 real 2-8 KB API bodies) and
// benchmarks/micro-json/corpus (156 real API bodies), all already minified so
// the gate accepts every one of them:
//
//	binary-object wins   0 of 174
//	micro wins         174 of 174
//
// So the row is REACHABLE and CORRECT and never wins. That is a fact worth a
// test rather than a test worth deleting: what is asserted here is that the
// row still produces a well-formed, value-identical frame, and that the
// tournament's winner is no larger than it. If Binary Object ever starts
// winning again, nothing here breaks — only the comment goes stale.
func TestBinaryObjectRowIsOfferedAndLosesOnMERIT(t *testing.T) {
	body := realMinifiedFixture(t, "npmver_ms_2.1.3.json")
	if len(body) < DefaultMinLength || len(body) >= StreamingThreshold {
		t.Fatalf("witness is %d B, expected [%d, %d)", len(body), DefaultMinLength, StreamingThreshold)
	}
	// The row itself: a well-formed frame carrying TYPE_OBJECT at offset 6.
	row := Config{MicroThreshold: MicroDisabled, Quality: 1}.Encode("application/json", body)
	if !boom.NativeAvailable() {
		if !row.OK() || !row.Format.IsBinaryObject() {
			t.Fatalf("pure build: format = %s ok = %v reason = %q, want a Binary Object spelling",
				row.Format, row.OK(), row.Reason)
		}
		assertRoundTripJSON(t, body, row)
		return
	}
	if !row.OK() {
		t.Fatalf("expected an encoded body, got passthrough: %s", row.Reason)
	}
	if row.Mode != ModeBuffered {
		t.Fatalf("mode = %q, want %q", row.Mode, ModeBuffered)
	}
	// The full tournament never ships a frame larger than any single row.
	full := Config{}.Encode("application/json", body)
	if !full.OK() {
		t.Fatalf("full tournament passthrough: %s", full.Reason)
	}
	if len(full.Encoded) > len(row.Encoded) {
		t.Fatalf("tournament shipped %d B of %s with a %d B %s frame available",
			len(full.Encoded), full.Format, len(row.Encoded), row.Format)
	}
	assertRoundTripBytes(t, body, full)
}

// TestLargeJSONIsTheSmallestStreamedCandidate — large.json is 300,499 B, so the
// STREAMED candidate set applies. It asserted FormatStreamingLZ until
// 2026-10-15; flag 0x81 is not the smallest engine there (27,027 B against
// buffered Text LZ's 23,014 and Micro's 23,079), and committing to it on size
// alone threw 4,013 B away on this one body.
//
// Without libboom_lz there is no Text LZ encoder at all and the correct
// behaviour is passthrough with the native-unavailable reason — never a foreign
// flag.
func TestLargeJSONIsTheSmallestStreamedCandidate(t *testing.T) {
	body := fixture(t, "large.json")
	if len(body) < StreamingThreshold {
		t.Fatalf("large.json is %d B, expected >= %d", len(body), StreamingThreshold)
	}
	res := Config{}.Encode("application/json", body)
	if !boom.NativeAvailable() {
		if res.OK() {
			t.Fatalf("no libboom_lz, yet a %s body was produced", res.Format)
		}
		t.Skipf("libboom_lz not linked in; passthrough reason = %q", res.Reason)
	}
	if !res.OK() {
		t.Fatalf("expected an encoded body, got passthrough: %s", res.Reason)
	}
	if res.Format.IsBinaryObject() {
		t.Fatalf("a VALUE codec reached the wire (%s)", res.Format)
	}
	st, err := boom.TextEncodeStreamingNative(string(body), DefaultQuality)
	if err != nil {
		t.Fatalf("TextEncodeStreamingNative: %v", err)
	}
	if len(res.Encoded) > len(st) {
		t.Fatalf("shipped %d B of %s with a %d B streaming frame available",
			len(res.Encoded), res.Format, len(st))
	}
	// X-Boom-Mode must describe the FRAME, not the band.
	wantMode := ModeBuffered
	switch res.Format {
	case boom.FormatStreamingLZ:
		wantMode = ModeStreaming
	case boom.FormatMicro:
		wantMode = ModeMicro
	}
	if res.Mode != wantMode {
		t.Fatalf("mode = %q for a %s frame, want %q", res.Mode, res.Format, wantMode)
	}
	assertRoundTripBytes(t, body, res)
}

// TestSizeIsDecidedBeforeContentType — the 2026-10-08 ordering rule, pinned
// as a table so it cannot regress into the nginx shape.
//
// nginx asked `if (ctx->is_json)` BEFORE testing the size, so a JSON body that
// reached its buffered path never saw Streaming Text LZ however large it was;
// it took Binary Object instead. Measured through nginx's own /proxy-test/
// over a CHUNKED upstream on 2026-10-08: medium.json 9,838 -> 3,986 B,
// tabular.json 20,780 -> 4,733 B, large.json 98,272 -> 26,809 B (-72.4 %), and
// on the 12 real >= 10 KB HTTP JSON bodies 3,555,781 -> 951,422 B (-73.2 %)
// with one 368,178 B response that Binary Object EXPANDED going out completely
// uncompressed. Full record: docs/plans/HTTP-COMPRESSION-FIXES-2026-10-08.md.
//
// HOW THE RULE IS STATED CHANGED ON 2026-10-15, and the distinction is the
// whole point of the tournament. "Both content types take the streaming ROW"
// was the old assertion and it is now too strong: size chooses the candidate
// SET, and within the streamed set a JSON body may legitimately win under
// Micro (a JSON-only engine) where a text body cannot. What must still hold,
// and is what the bug actually violated, is that a JSON body is never DENIED
// the streamed candidate set because it is JSON — so the streaming engine must
// be offered to both, and whatever wins must never be larger than the frame
// the text column ships.
func TestSizeIsDecidedBeforeContentType(t *testing.T) {
	for _, name := range []string{"medium.json", "tabular.json", "large.json"} {
		body := fixture(t, name)
		if len(body) < StreamingThreshold {
			t.Fatalf("%s is %d B, below the streaming threshold %d — wrong witness",
				name, len(body), StreamingThreshold)
		}
		if !boom.NativeAvailable() {
			for _, ct := range []string{"application/json", "text/plain; charset=utf-8"} {
				if res := (Config{}).Encode(ct, body); res.OK() {
					t.Fatalf("%s/%s: no libboom_lz, yet a %s body was produced", name, ct, res.Format)
				}
			}
			continue
		}
		// The text column is the control: it has exactly one engine in this
		// band, so it IS the streaming row.
		text := Config{}.Encode("text/plain; charset=utf-8", body)
		if !text.OK() || text.Format != boom.FormatStreamingLZ || text.Mode != ModeStreaming {
			t.Fatalf("%s as text/plain: format = %s mode = %q ok = %v reason = %q, want 0x81/streaming",
				name, text.Format, text.Mode, text.OK(), text.Reason)
		}
		assertRoundTripBytes(t, body, text)

		// The JSON column must do at least as well. If a content-type test ever
		// gets ahead of the size test, the streamed set is denied to JSON and
		// this comparison is what moves.
		jsonRes := Config{}.Encode("application/json", body)
		if !jsonRes.OK() {
			t.Fatalf("%s as application/json: passthrough (%s)", name, jsonRes.Reason)
		}
		if jsonRes.Format.IsBinaryObject() {
			t.Fatalf("%s as application/json: Binary Object in the streamed band — "+
				"that is the pre-2026-10-08 nginx bug exactly", name)
		}
		if len(jsonRes.Encoded) > len(text.Encoded) {
			t.Fatalf("%s: JSON shipped %d B of %s where the text column managed %d B of 0x81 — "+
				"the streamed candidate set was not offered to JSON",
				name, len(jsonRes.Encoded), jsonRes.Format, len(text.Encoded))
		}
		if len(jsonRes.Encoded) >= len(body) {
			t.Fatalf("%s as application/json: encoded body is not smaller: %d -> %d",
				name, len(body), len(jsonRes.Encoded))
		}
		assertRoundTripBytes(t, body, jsonRes)
	}
}

// TestMicroRowCannotPreemptTheStreamedCandidateSet — the other half of the
// ordering rule, restated 2026-10-15.
//
// It was TestStreamingBeatsTheMicroRowToo and it required a >= 10 KB JSON body
// to come back as 0x81 even with the Micro ceiling pushed above the threshold.
// That is no longer the rule: the streamed band offers Micro ON PURPOSE and
// medium.json wins under it at 2,518 B against streaming's 3,986 (-36.8%).
//
// What must still hold is that the Micro row cannot SHORT-CIRCUIT the band —
// it has to win on bytes, with the streaming engine actually run and compared.
// Probed by making the wrong answer reachable: a ceiling above the threshold
// must not change which frame ships, because above the threshold the ceiling
// is ignored either way.
func TestMicroRowCannotPreemptTheStreamedCandidateSet(t *testing.T) {
	body := fixture(t, "medium.json")
	if len(body) < StreamingThreshold {
		t.Fatalf("medium.json is %d B, below the streaming threshold %d", len(body), StreamingThreshold)
	}
	defaults := Config{}.Encode("application/json", body)
	raised := Config{MicroThreshold: len(body) + 1}.Encode("application/json", body)
	if !boom.NativeAvailable() {
		if defaults.OK() || raised.OK() {
			t.Fatalf("no libboom_lz, yet a body was produced")
		}
		return
	}
	if !defaults.OK() || !raised.OK() {
		t.Fatalf("passthrough: defaults %q raised %q", defaults.Reason, raised.Reason)
	}
	if defaults.Format != raised.Format || len(defaults.Encoded) != len(raised.Encoded) {
		t.Fatalf("the ceiling changed the streamed outcome: %s %d B vs %s %d B — above the "+
			"threshold it must be ignored", defaults.Format, len(defaults.Encoded),
			raised.Format, len(raised.Encoded))
	}
	st, err := boom.TextEncodeStreamingNative(string(body), DefaultQuality)
	if err != nil {
		t.Fatalf("TextEncodeStreamingNative: %v", err)
	}
	if len(defaults.Encoded) > len(st) {
		t.Fatalf("Micro short-circuited the band: shipped %d B with a %d B streaming frame available",
			len(defaults.Encoded), len(st))
	}
	assertRoundTripBytes(t, body, defaults)
}

// TestSubMinLengthJSONThatMicroDeclinesTakesBinaryObject — the 2026-10-09 fix.
//
// pact/fixtures/edge-cases.json is 964 B: under MinLength and inside the Micro
// window, and BOOM Micro EXPANDS it. This package used to pass it through at
// 964 B, because MinLength (which exists for ~900 B of rANS frequency tables)
// was applied to a body whose only remaining row was Binary Object, at ~20 B of
// overhead. nginx, Apache and lighttpd all ship it as a 510 B Binary Object and
// agree byte for byte; measured 2026-10-09, this package's 510 B frame is
// BYTE-IDENTICAL to the one nginx serves for the same file.
//
// RE-AIMED 2026-10-15: see the comment on the assertion inside. The floor half
// of the fix stands; the "and then it ships 510 B of Binary Object" half was
// asserting an illegal content coding, down to the literal byte count.
func TestSubMinLengthJSONThatNoCodecCanShrinkPassesThrough(t *testing.T) {
	body := fixture(t, "edge-cases.json")
	cfg := Config{}.WithDefaults()
	if len(body) >= cfg.MinLength {
		t.Fatalf("edge-cases.json is %d B, not under MinLength %d — this test proves nothing",
			len(body), cfg.MinLength)
	}
	if len(body) > cfg.MicroThreshold {
		t.Fatalf("edge-cases.json is %d B, outside the %d B Micro window", len(body), cfg.MicroThreshold)
	}

	res := Config{}.Encode("application/json", body)
	if !boom.MicroAvailable() || !boom.NativeAvailable() {
		if res.OK() && res.Format == boom.FormatMicro {
			t.Fatalf("no Micro codec in this build, yet a Micro body was produced")
		}
		return
	}
	// THE 510 B ASSERTION IS GONE, and its removal is the finding.
	//
	// 510 B is a Binary Object frame that decodes to 679 B for a 964 B
	// pretty-printed body, so it was never a legal Content-Encoding and the
	// byte-exactness gate refuses it. This body has NO byte-exact candidate
	// that SHRINKS it either — Micro 970 B, Text LZ 972 B, streaming 973 B,
	// every one larger than the 964 B original — so passing it through is the
	// correct and FINAL answer, and it is what nginx, Apache, lighttpd and
	// LiteSpeed all do as of 2026-10-15.
	//
	// What the 2026-10-09 fix was really about survives, and is asserted: the
	// floor is JSONMinLength, so the body REACHES the codecs and is declined
	// by them on merit rather than dropped as below-min-length. The reason
	// distinguishes those two outcomes, which is exactly why it exists.
	if res.OK() {
		t.Fatalf("shipped %d B of %s: no candidate reproduces this body's bytes at a "+
			"smaller size, so nothing may be announced as an encoding",
			len(res.Encoded), res.Format)
	}
	if res.Reason == boom.ReasonBelowMinLength {
		t.Fatalf("reason = %q: the JSON floor regressed to MinLength and the body never "+
			"reached a codec — that IS the pre-2026-10-09 bug", res.Reason)
	}
	if res.Reason != boom.ReasonNotByteExact && res.Reason != boom.ReasonExpands {
		t.Fatalf("reason = %q, want %q or %q", res.Reason,
			boom.ReasonNotByteExact, boom.ReasonExpands)
	}
}

// TestEffectiveMinLength — the floor moved for JSON inside the Micro window
// and NOWHERE else. A table, because every other combination is a regression
// risk: text must keep MinLength (Text LZ really does need ~900 B amortised),
// and so must JSON with the Micro row switched off, which is what nginx does
// (its micro_path requires micro_max_length > 0).
func TestEffectiveMinLength(t *testing.T) {
	def := Config{}.WithDefaults()
	for _, c := range []struct {
		name  string
		cfg   Config
		ct    string
		size  int
		floor int
	}{
		{"json inside the micro window", Config{}, "application/json", 964, JSONMinLength},
		{"json at the ceiling", Config{}, "application/json", def.MicroThreshold, JSONMinLength},
		{"json one byte above the ceiling", Config{}, "application/json", def.MicroThreshold + 1, def.MinLength},
		{"json with the micro row off", Config{MicroThreshold: MicroDisabled}, "application/json", 964, def.MinLength},
		{"text inside the window size", Config{}, "text/css", 964, def.MinLength},
		{"html inside the window size", Config{}, "text/html; charset=utf-8", 964, def.MinLength},
	} {
		if got := c.cfg.effectiveMinLength(c.ct, c.size); got != c.floor {
			t.Errorf("%s: effectiveMinLength(%q, %d) = %d, want %d", c.name, c.ct, c.size, got, c.floor)
		}
	}
	if JSONMinLength != 16 {
		t.Errorf("JSONMinLength = %d, want 16 (nginx BOOM_MICRO_MIN_LENGTH)", JSONMinLength)
	}
}

// TestSmallTextIsBufferedTextLZ — a real 4888 B top-100 CSS file: text under
// the threshold, so buffered Text LZ (flag 0x01), or the 0x06 stored-text guard
// when rANS would expand it.
func TestSmallTextIsBufferedTextLZ(t *testing.T) {
	body := realContent(t, "css_103_target_com.css")
	if len(body) < DefaultMinLength || len(body) >= StreamingThreshold {
		t.Fatalf("css fixture is %d B, expected [%d, %d)", len(body), DefaultMinLength, StreamingThreshold)
	}
	res := Config{}.Encode("text/css", body)
	if !boom.NativeAvailable() {
		if res.OK() {
			t.Fatalf("no libboom_lz, yet a %s body was produced", res.Format)
		}
		t.Skipf("libboom_lz not linked in; passthrough reason = %q", res.Reason)
	}
	if !res.OK() {
		t.Fatalf("expected an encoded body, got passthrough: %s", res.Reason)
	}
	if res.Format != boom.FormatTextLZ && res.Format != boom.FormatTextStored {
		t.Fatalf("format = %s, want 0x01 or 0x06", res.Format)
	}
	assertRoundTripBytes(t, body, res)
}

// TestLargeTextIsStreaming — the real BOOM test page (>10 KB HTML) must take
// the streaming row, exactly like large JSON.
func TestLargeTextIsStreaming(t *testing.T) {
	body := testPage(t)
	res := Config{}.Encode("text/html; charset=utf-8", body)
	if !boom.NativeAvailable() {
		if res.OK() {
			t.Fatalf("no libboom_lz, yet a %s body was produced", res.Format)
		}
		t.Skipf("libboom_lz not linked in; passthrough reason = %q", res.Reason)
	}
	if !res.OK() {
		t.Fatalf("expected an encoded body, got passthrough: %s", res.Reason)
	}
	if res.Format != boom.FormatStreamingLZ {
		t.Fatalf("format = %s, want 0x81", res.Format)
	}
	assertRoundTripBytes(t, body, res)
}

func testPage(t *testing.T) []byte {
	t.Helper()
	if p := os.Getenv("BOOM_TEST_PAGE"); p != "" {
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatalf("test page %s: %v", p, err)
		}
		return b
	}
	p := filepath.Join(repoRoot(t), "integrations", "servers", "shared", "test-page.html")
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("test page %s: %v", p, err)
	}
	return b
}

// TestNonCompressibleTypePassesThrough — a Content-Type outside the allowlist
// is never touched, however large the body.
func TestNonCompressibleTypePassesThrough(t *testing.T) {
	body := fixture(t, "large.json")
	res := Config{}.Encode("image/png", body)
	if res.OK() {
		t.Fatalf("image/png was encoded as %s", res.Format)
	}
	if res.Reason != boom.ReasonNotCompressible {
		t.Fatalf("reason = %q, want %q", res.Reason, boom.ReasonNotCompressible)
	}
}

// TestBOOMMagicTakesQuantum — a pre-encoded .boom body bypasses the
// Content-Type allowlist and the minimum length and is Quantum-compressed
// (flag 0x26), which is what nginx/Apache/lighttpd do for .boom files.
func TestBOOMMagicTakesQuantum(t *testing.T) {
	if !boom.NativeAvailable() {
		t.Skip("Quantum BOOM Binary needs libboom_lz")
	}
	source := fixture(t, "test-data.json")
	binary, err := boom.BinaryEncodeNative(string(source))
	if err != nil {
		t.Fatalf("BinaryEncodeNative: %v", err)
	}
	if !HasBOOMMagic(binary) {
		t.Fatalf("encoder produced no BOOM magic: % x", binary[:4])
	}
	// application/octet-stream is NOT in the allowlist: the magic must win.
	res := Config{}.Encode("application/octet-stream", binary)
	if !res.OK() {
		t.Fatalf("expected Quantum encoding, got passthrough: %s", res.Reason)
	}
	if res.Format != boom.FormatQuantumBOOM {
		t.Fatalf("format = %s, want 0x26", res.Format)
	}
	if res.Mode != ModeQuantum {
		t.Fatalf("mode = %q, want %q", res.Mode, ModeQuantum)
	}
	// The Go Quantum DECODER is behind `-tags boom_quantum` (the encoder source
	// must never reach the public snapshot, quantum_stub.go). The proxies only
	// ever encode, so the images are built without it; when it is present the
	// round-trip is checked, and when it is not the only acceptable outcome is
	// the explicit ErrQuantumUnavailable — never wrong bytes.
	decoded, err := boom.DecodeBody(res.Encoded)
	switch {
	case err == nil:
		if !decoded.IsValue {
			t.Fatalf("0x26 decoded to bytes, expected a value")
		}
	case errors.Is(err, boom.ErrQuantumUnavailable):
		t.Logf("0x26 encode verified; decode skipped (built without -tags boom_quantum)")
	default:
		t.Fatalf("decode 0x26: %v", err)
	}
}

// ---------------------------------------------------------------------------
// Round-trip helpers — every encoded body is decoded again and compared with
// the origin bytes. A proxy that emits a body no decoder can read is worse
// than one that compresses nothing.
// ---------------------------------------------------------------------------

func assertRoundTripBytes(t *testing.T, original []byte, res Result) {
	t.Helper()
	decoded, err := boom.DecodeBody(res.Encoded)
	if err != nil {
		t.Fatalf("decode %s: %v", res.Format, err)
	}
	if decoded.IsValue {
		t.Fatalf("%s decoded to a value, expected bytes", res.Format)
	}
	if !reflect.DeepEqual(decoded.Bytes, original) {
		t.Fatalf("%s round-trip differs: %d B in, %d B out", res.Format, len(original), len(decoded.Bytes))
	}
}

func assertRoundTripJSON(t *testing.T, original []byte, res Result) {
	t.Helper()
	decoded, err := boom.DecodeBody(res.Encoded)
	if err != nil {
		t.Fatalf("decode %s: %v", res.Format, err)
	}
	if !decoded.IsValue {
		t.Fatalf("%s decoded to bytes, expected a value", res.Format)
	}
	got, err := json.Marshal(decoded.Value)
	if err != nil {
		t.Fatalf("re-marshal: %v", err)
	}
	var a, b interface{}
	if err := json.Unmarshal(original, &a); err != nil {
		t.Fatalf("unmarshal original: %v", err)
	}
	if err := json.Unmarshal(got, &b); err != nil {
		t.Fatalf("unmarshal decoded: %v", err)
	}
	if !reflect.DeepEqual(a, b) {
		t.Fatalf("%s round-trip is not value-identical to the origin JSON", res.Format)
	}
}

// ---------------------------------------------------------------------------
// Negotiation + headers
// ---------------------------------------------------------------------------

// TestShouldEncodeStatus — only successful responses that carry a body.
func TestShouldEncodeStatus(t *testing.T) {
	for _, c := range []struct {
		code int
		want bool
	}{
		{0, true}, {200, true}, {201, true}, {206, true},
		{204, false}, {304, false}, {301, false}, {404, false}, {500, false},
	} {
		if got := ShouldEncodeStatus(c.code); got != c.want {
			t.Errorf("ShouldEncodeStatus(%d) = %v, want %v", c.code, got, c.want)
		}
	}
}

func TestAcceptsBoom(t *testing.T) {
	cases := []struct {
		header string
		want   bool
	}{
		{"", false},
		{"boom", true},
		{"BOOM", true},
		{" boom ", true},
		{"gzip, deflate, br, boom", true}, // what LiteSpeed and browsers send
		{"boom;q=1.0", true},
		{"boom; q=0.5", true},
		{"boom;q=0", false},
		{"gzip, deflate, br", false},
		{"boomerang", false},
		{"not-boom", false},
		{"identity", false},
	}
	for _, c := range cases {
		if got := AcceptsBoom(c.header); got != c.want {
			t.Errorf("AcceptsBoom(%q) = %v, want %v", c.header, got, c.want)
		}
	}
}

func TestResponseHeaders(t *testing.T) {
	// A real body that encodes in this build. Natively, test-data.json (pact/fixtures, which every
	// proxy image copies in) takes Text LZ. In pure Go it is pretty-printed and passes through (no
	// Text LZ, and Binary Object is byte-exactness gated), so that build uses the compact
	// micro-json corpus body instead. The proxy images do NOT copy that corpus: using it
	// unconditionally broke their builds (server-live-proof #71-#74, 2026-11-22).
	body := fixture(t, "test-data.json")
	if !boom.NativeAvailable() {
		body = compactJSONBody(t)
	}
	cfg := Config{Quality: 6}
	res := cfg.Encode("application/json", body)
	if !res.OK() {
		t.Fatalf("passthrough: %s", res.Reason)
	}
	h := cfg.ResponseHeaders(res, "haproxy-spoe", "application/json")
	for _, k := range []string{
		"Content-Encoding", "Vary", "Content-Length",
		"X-Boom-Source", "X-Boom-Original-Type", "X-Boom-Original-Content-Type",
		"X-Boom-Quality", "X-Boom-Original-Size", "X-Boom-Compressed-Size", "X-Boom-Mode",
	} {
		if h[k] == "" {
			t.Errorf("missing header %s", k)
		}
	}
	if h["Content-Encoding"] != "boom" {
		t.Errorf("Content-Encoding = %q", h["Content-Encoding"])
	}
	if h["Vary"] != "Accept-Encoding" {
		t.Errorf("Vary = %q", h["Vary"])
	}
	if h["X-Boom-Original-Size"] != itoa(len(body)) {
		t.Errorf("X-Boom-Original-Size = %q, want %d", h["X-Boom-Original-Size"], len(body))
	}
	if h["X-Boom-Compressed-Size"] != itoa(len(res.Encoded)) || h["Content-Length"] != itoa(len(res.Encoded)) {
		t.Errorf("size headers disagree with the %d B body", len(res.Encoded))
	}
}

func itoa(n int) string { return strconv.Itoa(n) }

// TestConfigDefaults pins the strategy constants the whole fleet shares.
func TestConfigDefaults(t *testing.T) {
	c := Config{}.WithDefaults()
	if c.Quality != 6 || c.MinLength != 2048 {
		t.Fatalf("defaults = quality %d, min length %d; want 6 / 2048", c.Quality, c.MinLength)
	}
	if StreamingThreshold != 10240 {
		t.Fatalf("StreamingThreshold = %d, want 10240", StreamingThreshold)
	}
	for _, ct := range []string{"application/json", "text/html; charset=utf-8", "TEXT/CSS", "application/javascript"} {
		if !c.IsCompressibleType(ct) {
			t.Errorf("%q should be compressible", ct)
		}
	}
	for _, ct := range []string{"image/png", "application/octet-stream", "video/mp4", ""} {
		if c.IsCompressibleType(ct) {
			t.Errorf("%q should NOT be compressible", ct)
		}
	}
}

// compactJSONBody is a real, COMPACT API response (no insignificant whitespace), the shape every
// build can encode: Binary Object reproduces it byte for byte, so the byte-exactness gate admits it.
func compactJSONBody(t *testing.T) []byte {
	t.Helper()
	p := filepath.Join(repoRoot(t), "benchmarks", "micro-json", "corpus", "doh_amazon.com_A.json")
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("compact body %s: %v", p, err)
	}
	return b
}
