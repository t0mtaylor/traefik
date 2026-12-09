package boom

// BOOM Micro over HTTP - the CLIENT half (http_format.go dispatch, http.go
// entry points). The encode half lives in http_micro_test.go.
//
// BOOM Micro is SELF-FRAMED: byte 0 (0xB1 coded / 0xB9 stored) is the whole
// header, there is no 6-byte BOOM envelope and no registered flag byte. That
// makes the sniff ONE byte of evidence where "BOOM", "CM" and "CL" are chosen
// magics, so the contract splits into two halves that must BOTH hold:
//
//	sniff HONESTLY                 - SniffFormat reports FormatMicro
//	decode only WHEN FRAMED AS BOOM - decodeHTTPBody acts on it only under
//	                                  Content-Encoding: boom
//
// The second half is the one that matters: decoding on the byte alone corrupts
// any binary download that happens to start 0xB1, which is strictly worse than
// having no Micro support at all. Ported from the canonical list at the bottom
// of plugins/rust/src/http.rs and mirroring src/http/decode.ts.
//
// Real payloads only: the recorded conformance frames, the hostile vectors in
// pact/micro-vectors, pact/fixtures/small.json and benchmarks/micro-json/corpus
// (156 real sub-2 KB API responses).

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// microClientRepoFile reads a file by its path relative to the repo root, or
// skips when the test is running outside a checkout (the published Go module
// carries no fixtures).
func microClientRepoFile(t *testing.T, rel string) []byte {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	for i := 0; i < 8; i++ {
		if _, statErr := os.Stat(filepath.Join(dir, "pact", "fixtures", "small.json")); statErr == nil {
			b, readErr := os.ReadFile(filepath.Join(dir, rel))
			if readErr != nil {
				t.Fatalf("%s: %v", rel, readErr)
			}
			return b
		}
		dir = filepath.Dir(dir)
	}
	t.Skip("repo root not found from the test's working directory")
	return nil
}

// microClientResponse builds the *http.Response a transport would hand to
// DecodeResponse, so the header path is exercised and not just the two strings.
func microClientResponse(headers map[string]string) *http.Response {
	h := make(http.Header, len(headers))
	for k, v := range headers {
		h.Set(k, v)
	}
	return &http.Response{StatusCode: 200, Header: h}
}

func microClientSkipWithoutCodec(t *testing.T) {
	t.Helper()
	if !MicroAvailable() {
		t.Skipf("no BOOM Micro codec in this build (MicroAvailable() = false, boom_ffi_version() = %d); "+
			"TestMicroClientWithoutCodecFailsByName covers this build", NativeVersion())
	}
}

// -----------------------------------------------------------------------------
// 1. Sniff honestly
// -----------------------------------------------------------------------------

func TestMicroClientIsSniffedHonestly(t *testing.T) {
	for _, name := range []string{"micro_short_frame.boom", "micro_stored_frame.boom"} {
		frame := microClientRepoFile(t, filepath.Join("pact", "conformance", "fixtures", name))
		if got := SniffFormat(frame); got != FormatMicro {
			t.Fatalf("%s (first byte 0x%02x): SniffFormat = %q, want %q", name, frame[0], got, FormatMicro)
		}
		if !SniffFormat(frame).IsBoom() {
			t.Fatalf("%s: FormatMicro must report IsBoom()", name)
		}
	}
}

// A genuine BOOM envelope must never lose to one ambiguous byte, even when
// 0xB1/0xB9 appear right after the header.
func TestMicroClientBoomMagicBodyIsNeverSniffedAsMicro(t *testing.T) {
	body := append([]byte("BOOM\x01\x00"), 0xB1, 0xB9, 0x50)
	if got := SniffFormat(body); got == FormatMicro {
		t.Fatalf("a BOOM-magic body sniffed as %q", got)
	}
	if got := SniffFormat(body); got != FormatBinaryObject {
		t.Fatalf("SniffFormat = %q, want %q", got, FormatBinaryObject)
	}
}

// A frame shorter than 5 bytes has no room for a length field and a 24-bit
// checksum, so it is not a frame at all. This also pins that Micro is tested
// BEFORE body[5] is read as a flag: there is no byte 5 to read here.
func TestMicroClientShortBodyIsNotAFrame(t *testing.T) {
	for _, body := range [][]byte{{0xB1}, {0xB1, 0x02}, {0xB9, 0x01, 0x02, 0x03}} {
		if got := SniffFormat(body); got != FormatPlain {
			t.Fatalf("%d-byte body sniffed as %q, want %q", len(body), got, FormatPlain)
		}
	}
}

// -----------------------------------------------------------------------------
// 2. Decode when the container framed it as BOOM
// -----------------------------------------------------------------------------

func TestMicroClientDecodesWhenFramedAsBoom(t *testing.T) {
	microClientSkipWithoutCodec(t)

	for _, fixture := range []struct{ frame, expected string }{
		{"micro_short_frame.boom", "micro_short_frame.expected"},
		{"micro_stored_frame.boom", "micro_stored_frame.expected"},
	} {
		frame := microClientRepoFile(t, filepath.Join("pact", "conformance", "fixtures", fixture.frame))
		want := microClientRepoFile(t, filepath.Join("pact", "conformance", "fixtures", fixture.expected))

		// A non-JSON Content-Type is where byte-exactness is observable: the
		// recovered ORIGINAL JSON TEXT must come back unshaped, never
		// re-serialised (re-marshalling recovered JSON is real data loss -
		// 12345678901234567890 came back as ...567000 in the Go CLI).
		got, err := DecodeHTTPResponse("boom", "application/octet-stream", frame)
		if err != nil {
			t.Fatalf("%s: %v", fixture.frame, err)
		}
		raw, ok := got.([]byte)
		if !ok {
			t.Fatalf("%s: octet-stream yielded %T, want []byte", fixture.frame, got)
		}
		if !bytes.Equal(raw, want) {
			t.Fatalf("%s: recovered %d B, want %d B (byte-exact recovery failed)", fixture.frame, len(raw), len(want))
		}

		// A JSON Content-Type shapes the same bytes into a value.
		v, err := DecodeHTTPResponse("boom", "application/json", frame)
		if err != nil {
			t.Fatalf("%s (json): %v", fixture.frame, err)
		}
		var wantValue interface{}
		if err := json.Unmarshal(want, &wantValue); err != nil {
			t.Fatalf("%s: fixture is not JSON: %v", fixture.expected, err)
		}
		if !reflect.DeepEqual(v, wantValue) {
			t.Fatalf("%s: shaped value differs from the fixture", fixture.frame)
		}
	}
}

// The same thing through the client entry point that a caller actually uses,
// with the header on a real http.Response rather than a bare string.
func TestMicroClientDecodeResponseReportsFormatAndStats(t *testing.T) {
	microClientSkipWithoutCodec(t)

	plain := microClientRepoFile(t, filepath.Join("pact", "fixtures", "small.json"))
	frame, err := MicroEncodeNative(plain)
	if err != nil {
		t.Fatalf("MicroEncodeNative: %v", err)
	}
	if frame[0] != MicroHeaderCoded && frame[0] != MicroHeaderStored {
		t.Fatalf("encoder produced header byte 0x%02x", frame[0])
	}

	resp := microClientResponse(map[string]string{
		"Content-Encoding":       "boom",
		"Content-Type":           "application/octet-stream",
		"X-Boom-Original-Size":   "236",
		"X-Boom-Compressed-Size": "86",
	})
	decoded, err := DecodeResponse(resp, frame)
	if err != nil {
		t.Fatalf("DecodeResponse: %v", err)
	}
	if decoded.Format != FormatMicro {
		t.Fatalf("Format = %q, want %q", decoded.Format, FormatMicro)
	}
	if !decoded.Encoded {
		t.Fatal("Encoded = false for a framed Micro body")
	}
	raw, ok := decoded.Body.([]byte)
	if !ok {
		t.Fatalf("Body is %T, want []byte", decoded.Body)
	}
	if !bytes.Equal(raw, plain) {
		t.Fatalf("recovered %d B, want the original %d B", len(raw), len(plain))
	}
	if decoded.Stats.OriginalSize != 236 || decoded.Stats.CompressedSize != 86 {
		t.Fatalf("X-Boom-* stats lost: %+v", decoded.Stats)
	}
}

// Real corpus, through the HTTP dispatcher rather than the codec directly: the
// point is that the ROUTING preserves byte-exactness, on payloads nobody
// generated for this test.
func TestMicroClientCorpusRoundTripsThroughHTTP(t *testing.T) {
	microClientSkipWithoutCodec(t)

	dir := filepath.Join(microClientRepoDir(t), "benchmarks", "micro-json", "corpus")
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Skipf("corpus not available: %v", err)
	}
	checked := 0
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		plain, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			t.Fatalf("%s: %v", e.Name(), err)
		}
		frame, err := MicroEncodeNative(plain)
		if err != nil {
			t.Fatalf("%s: MicroEncodeNative: %v", e.Name(), err)
		}
		got, err := DecodeHTTPResponse("boom", "application/octet-stream", frame)
		if err != nil {
			t.Fatalf("%s: DecodeHTTPResponse: %v", e.Name(), err)
		}
		raw, _ := got.([]byte)
		if !bytes.Equal(raw, plain) {
			t.Fatalf("%s: HTTP round trip is not byte-exact (%d B vs %d B)", e.Name(), len(raw), len(plain))
		}
		checked++
	}
	if checked == 0 {
		t.Skip("no corpus files found")
	}
	t.Logf("%d real corpus payloads round-tripped byte-exactly through the HTTP client", checked)
}

// -----------------------------------------------------------------------------
// 3. THE test that matters most: an unframed body passes through untouched
// -----------------------------------------------------------------------------

func TestMicroClientUnframedBodyPassesThroughUntouched(t *testing.T) {
	frame := microClientRepoFile(t, filepath.Join("pact", "conformance", "fixtures", "micro_short_frame.boom"))

	// Absent and identity encodings: byte-for-byte pass-through, NOT reported
	// as BOOM. These hold in EVERY build - the codec being present must not
	// change the answer.
	for _, ce := range []string{"", "identity", "IDENTITY", "  "} {
		decoded, shaped, encoded, err := decodeHTTPBody(ce, "application/octet-stream", frame)
		if err != nil {
			t.Fatalf("ce=%q must not error: %v", ce, err)
		}
		if encoded {
			t.Fatalf("ce=%q: an unframed 0xB1 body was reported as BOOM-encoded", ce)
		}
		if decoded.Format != FormatPlain {
			t.Fatalf("ce=%q: Format = %q, want %q (the sniff must be DOWNGRADED)", ce, decoded.Format, FormatPlain)
		}
		raw, ok := shaped.([]byte)
		if !ok {
			t.Fatalf("ce=%q: shaped %T, want []byte", ce, shaped)
		}
		if !bytes.Equal(raw, frame) {
			t.Fatalf("ce=%q: body was not passed through BYTE-FOR-BYTE", ce)
		}
	}

	// A foreign coding the transport did not undo stays refused, exactly as it
	// is for every other body (this predates Micro and is deliberate: the bytes
	// are not what they claim to be, whatever they start with). What matters
	// here is that it is NOT decoded as Micro.
	_, _, encoded, err := decodeHTTPBody("gzip", "application/octet-stream", frame)
	var encErr *UnsupportedEncodingError
	if !errors.As(err, &encErr) {
		t.Fatalf("ce=gzip: err = %v, want *UnsupportedEncodingError", err)
	}
	if encoded {
		t.Fatal("ce=gzip: body was reported as BOOM-encoded")
	}
}

// The same rule on a body that is NOT a Micro frame but begins with 0xB1: a
// real binary download. Nothing may touch it.
func TestMicroClientUnframedBinaryBodyIsNotMangled(t *testing.T) {
	// A 0xB1-leading body that is not Micro at all (a lying length field).
	body := microClientRepoFile(t, filepath.Join("pact", "micro-vectors", "work_budget_lying_length.micro"))
	got, err := DecodeHTTPResponse("", "application/octet-stream", body)
	if err != nil {
		t.Fatalf("unframed: %v", err)
	}
	raw, ok := got.([]byte)
	if !ok || !bytes.Equal(raw, body) {
		t.Fatalf("a hostile unframed 0xB1 body must pass through untouched, got %T", got)
	}
}

// -----------------------------------------------------------------------------
// 4. Whole-byte version match: 0xB2 is a FUTURE version
// -----------------------------------------------------------------------------

func TestMicroClientFutureVersionIsNeverDecodedAsV1(t *testing.T) {
	future := microClientRepoFile(t, filepath.Join("pact", "conformance", "fixtures", "micro_future_version.boom"))
	if future[0] != 0xB3 {
		t.Fatalf("fixture first byte is 0x%02x, expected 0xB3 (0xB2 is now real v2)", future[0])
	}

	// Matching on (b0 & 0xF0) == 0xB0 would sniff this as v1/v2. It must not.
	if got := SniffFormat(future); got == FormatMicro {
		t.Fatal("0xB3 sniffed as a BOOM Micro frame")
	}

	// Under Content-Encoding: boom it is REFUSED - same error class as any
	// other "declared boom, body is not BOOM" - with a message that names it.
	_, err := DecodeHTTPResponse("boom", "application/json", future)
	if !errors.Is(err, ErrEncodingMismatch) {
		t.Fatalf("err = %v, want ErrEncodingMismatch", err)
	}
	if !strings.Contains(err.Error(), "BOOM Micro v3") {
		t.Fatalf("the error must name the header this build cannot read, got: %v", err)
	}

	// Unframed, it is just bytes.
	got, err := DecodeHTTPResponse("", "application/octet-stream", future)
	if err != nil {
		t.Fatalf("unframed 0xB2: %v", err)
	}
	if raw, ok := got.([]byte); !ok || !bytes.Equal(raw, future) {
		t.Fatal("unframed 0xB2 must pass through untouched")
	}
}

// -----------------------------------------------------------------------------
// 5. Damage and declared limits stay distinguishable, and both name BOOM Micro
// -----------------------------------------------------------------------------

func TestMicroClientDamagedFrameErrorsAndNamesMicro(t *testing.T) {
	microClientSkipWithoutCodec(t)

	frame := microClientRepoFile(t, filepath.Join("pact", "conformance", "fixtures", "micro_short_frame.boom"))
	damaged := append([]byte(nil), frame...)
	damaged[len(damaged)/2] ^= 0xFF

	got, err := DecodeHTTPResponse("boom", "application/json", damaged)
	if err == nil {
		t.Fatalf("a damaged frame decoded to %#v instead of erroring", got)
	}
	if got != nil {
		t.Fatalf("a failed decode must return no body, got %T", got)
	}
	if !strings.Contains(err.Error(), "BOOM Micro") {
		t.Fatalf("the error must name BOOM Micro, got: %v", err)
	}
	if !errors.Is(err, ErrMicroIntegrity) {
		t.Fatalf("a damaged frame must be an integrity failure, got: %v", err)
	}
	// Damage is NOT a limit: the two diagnoses must stay apart.
	if errors.Is(err, ErrMicroLimit) {
		t.Fatalf("a damaged frame was reported as a declared limit: %v", err)
	}
}

func TestMicroClientLimitVectorsErrorByName(t *testing.T) {
	for _, name := range []string{
		"length_over_cap.micro",
		"length_eight_groups.micro",
		"work_budget_truncated.micro",
		"work_budget_lying_length.micro",
	} {
		frame := microClientRepoFile(t, filepath.Join("pact", "micro-vectors", name))
		got, err := DecodeHTTPResponse("boom", "application/json", frame)
		if err == nil {
			t.Fatalf("%s: a limit breach decoded to %#v instead of erroring", name, got)
		}
		if got != nil {
			t.Fatalf("%s: a failed decode must return no body, got %T", name, got)
		}
		if !strings.Contains(err.Error(), "BOOM Micro") {
			t.Fatalf("%s: the error must name BOOM Micro, got: %v", name, err)
		}
		// The two conditions micro.go validates from the frame header are named
		// as limits in EVERY build, with or without the library. The work-budget
		// pair can only be named by a decoder that ran, and only when the linked
		// libboom_lz distinguishes rc -3 (>= 10700).
		headerLimit := strings.HasPrefix(name, "length_")
		if headerLimit || (MicroAvailable() && MicroNamesLimits()) {
			if !errors.Is(err, ErrMicroLimit) {
				t.Fatalf("%s: err = %v, want *MicroLimitError (errors.Is ErrMicroLimit)", name, err)
			}
		}
	}
}

// -----------------------------------------------------------------------------
// The no-codec build: a NAMED, actionable refusal - never a silent pass-through
// -----------------------------------------------------------------------------

func TestMicroClientWithoutCodecFailsByName(t *testing.T) {
	if MicroAvailable() {
		t.Skip("this build has the BOOM Micro codec; the stub path is covered in the pure-Go row")
	}
	frame := microClientRepoFile(t, filepath.Join("pact", "conformance", "fixtures", "micro_short_frame.boom"))

	got, err := DecodeHTTPResponse("boom", "application/octet-stream", frame)
	if err == nil {
		t.Fatalf("a build with no Micro codec returned %T instead of refusing", got)
	}
	if got != nil {
		t.Fatalf("raw bytes must never be handed back as content, got %T", got)
	}
	if !errors.Is(err, ErrNativeRequired) {
		t.Fatalf("err = %v, want a *NativeRequiredError", err)
	}
	for _, want := range []string{"BOOM Micro", "boom_native"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("the refusal must be actionable and mention %q, got: %v", want, err)
		}
	}
}

// -----------------------------------------------------------------------------
// No regression: adding the Micro row must not move any other format
// -----------------------------------------------------------------------------

func TestMicroClientDoesNotDisturbOtherFormats(t *testing.T) {
	cases := []struct {
		name string
		body []byte
		want Format
	}{
		{"binary object 0x00", []byte("BOOM\x01\x00\x50\x00"), FormatBinaryObject},
		{"dictionary binary object (0x01, 0x01)", []byte("BOOM\x01\x01\x50\x00"), FormatBinaryObjectDict},
		{"text lz (0x02, 0x01)", []byte("BOOM\x02\x01\x00\x00"), FormatTextLZ},
		{"stored text 0x06", []byte("BOOM\x02\x06\x00\x00"), FormatTextStored},
		{"streaming 0x81", []byte("BOOM\x02\x81\x00\x00"), FormatStreamingLZ},
		{"json lz turbo 0x16", []byte("BOOM\x02\x16\x00\x00"), FormatJSONLZTurbo},
		{"quantum json 0x25", []byte("BOOM\x02\x25\x00\x00"), FormatQuantumJSON},
		{"quantum boom 0x26", []byte("BOOM\x02\x26\x00\x00"), FormatQuantumBOOM},
		{"css micro CM", []byte("CM\x00\x10rest"), FormatCSSMicroCM},
		{"css micro CL", []byte("CL\x00\x10rest"), FormatCSSMicroCL},
		{"plain json", []byte(`{"a":1}`), FormatPlain},
	}
	for _, c := range cases {
		if got := SniffFormat(c.body); got != c.want {
			t.Fatalf("%s: SniffFormat = %q, want %q", c.name, got, c.want)
		}
	}
}

// microClientRepoDir returns the repo root (or skips), for tests that need a
// directory rather than a single file.
func microClientRepoDir(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	for i := 0; i < 8; i++ {
		if _, statErr := os.Stat(filepath.Join(dir, "pact", "fixtures", "small.json")); statErr == nil {
			return dir
		}
		dir = filepath.Dir(dir)
	}
	t.Skip("repo root not found from the test's working directory")
	return ""
}
