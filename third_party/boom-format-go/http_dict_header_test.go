package boom

// Regression tests for the VERSION-QUALIFIED reading of header byte 5.
//
// Byte 5 = 0x01 is ambiguous and must be read together with byte 4:
//
//	version 0x02 + 0x01 -> Text LZ (an rANS bitstream; NO value tree at offset 6)
//	version 0x01 + 0x01 -> Binary Object whose strings use the 0x61 DICT_REF
//	                       marker into the shared 299-word dictionary
//
// Ruby (pure and C ext) sets the dictionary bit by DEFAULT, so ordinary Ruby
// output is "BOOM 01 01". SniffFormat used to key on byte 5 alone, so those
// bodies were routed to the buffered Text LZ branch: the default pure-Go build
// answered with *NativeRequiredError ("rebuild with -tags boom_native") for a
// body Decode reads perfectly.
//
// These tests decode the REAL committed PACT artifacts, not synthetic headers.

import (
	"bytes"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// pactGeneratedDir holds the committed cross-language PACT encode artifacts.
const pactGeneratedDir = "../../pact/boom-generated"

// rubyDictArtifacts are the two Ruby implementations' committed encodes of
// pact/fixtures/small.json. Both start "BOOM 01 01".
var rubyDictArtifacts = []string{"ruby_encode.boom", "ruby_ext_encode.boom"}

func readPactArtifact(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(pactGeneratedDir, name))
	if err != nil {
		t.Skipf("PACT artifact %s not available (%v)", name, err)
	}
	return b
}

// TestSniffFormatRubyDictionaryArtifacts pins the header of the real artifacts
// and the format they now sniff as.
func TestSniffFormatRubyDictionaryArtifacts(t *testing.T) {
	for _, name := range rubyDictArtifacts {
		name := name
		t.Run(name, func(t *testing.T) {
			raw := readPactArtifact(t, name)
			if !bytes.HasPrefix(raw, []byte{'B', 'O', 'O', 'M', 0x01, 0x01}) {
				t.Fatalf("artifact no longer starts BOOM 01 01: % x", raw[:minInt(6, len(raw))])
			}
			if got := SniffFormat(raw); got != FormatBinaryObjectDict {
				t.Fatalf("SniffFormat = %s, want %s", got, FormatBinaryObjectDict)
			}
			if !SniffFormat(raw).IsBinaryObject() || !SniffFormat(raw).IsBoom() {
				t.Fatalf("%s should be a BOOM Binary Object format", SniffFormat(raw))
			}
			// Why the old byte-5-only sniff was fatal: the pure-Go Text LZ
			// decoder rejects this body, so it could not be read at all.
			if _, err := TextDecode(raw); err == nil {
				t.Fatalf("TextDecode unexpectedly accepted a v1 dictionary Binary Object")
			}
		})
	}
}

// TestDecodeBodyRubyDictionaryArtifacts proves the body decodes to a value in
// the DEFAULT (non-CGO) build instead of erroring with *NativeRequiredError.
func TestDecodeBodyRubyDictionaryArtifacts(t *testing.T) {
	want := canonicalJSONText(t, readPactFixture(t, "small.json"))
	for _, name := range rubyDictArtifacts {
		name := name
		t.Run(name, func(t *testing.T) {
			raw := readPactArtifact(t, name)

			decoded, err := DecodeBody(raw)
			if err != nil {
				if errors.Is(err, ErrNativeRequired) {
					t.Fatalf("regression: dictionary Binary Object routed to the native Text LZ path: %v", err)
				}
				t.Fatalf("DecodeBody: %v", err)
			}
			if decoded.Format != FormatBinaryObjectDict || !decoded.IsValue {
				t.Fatalf("format %s isValue %v, want %s / true", decoded.Format, decoded.IsValue, FormatBinaryObjectDict)
			}
			if got := canonicalJSON(decoded.Value); got != want {
				t.Fatalf("decoded JSON differs from small.json:\n got %s\nwant %s", got, want)
			}

			// Decode() has always read this header; DecodeBody must agree.
			direct, err := Decode(raw)
			if err != nil {
				t.Fatalf("Decode: %v", err)
			}
			if canonicalJSON(direct) != want {
				t.Fatalf("Decode disagrees with DecodeBody")
			}
		})
	}
}

// TestDecodeResponseRubyDictionaryArtifacts runs the whole HTTP client path a
// server response would take: Content-Encoding: boom, Content-Type unchanged.
func TestDecodeResponseRubyDictionaryArtifacts(t *testing.T) {
	want := canonicalJSONText(t, readPactFixture(t, "small.json"))
	for _, name := range rubyDictArtifacts {
		name := name
		t.Run(name, func(t *testing.T) {
			raw := readPactArtifact(t, name)
			h := http.Header{}
			h.Set("Content-Encoding", "boom")
			h.Set("Content-Type", ContentTypeJSON)
			resp := &http.Response{StatusCode: http.StatusOK, Header: h}

			out, err := DecodeResponse(resp, raw)
			if err != nil {
				t.Fatalf("DecodeResponse: %v", err)
			}
			if !out.Encoded || out.Format != FormatBinaryObjectDict {
				t.Fatalf("encoded %v format %s", out.Encoded, out.Format)
			}
			if got := canonicalJSON(out.Body); got != want {
				t.Fatalf("decoded JSON differs from small.json:\n got %s\nwant %s", got, want)
			}
		})
	}
}

// TestSniffFormatVersionQualifiedTruthTable proves the fix is NARROW: only
// version 0x01 + flag 0x01 moved. Every other version/flag pair is unchanged.
func TestSniffFormatVersionQualifiedTruthTable(t *testing.T) {
	cases := []struct {
		version, flag byte
		want          Format
	}{
		{0x01, 0x00, FormatBinaryObject},
		{0x02, 0x00, FormatBinaryObject},
		{0x01, 0x01, FormatBinaryObjectDict}, // Ruby's default output
		{0x02, 0x01, FormatTextLZ},           // rANS bitstream - MUST NOT move
		{0x02, 0x06, FormatTextStored},
		{0x01, 0x06, FormatTextStored},
		{0x02, 0x81, FormatStreamingLZ},
		{0x01, 0x16, FormatJSONLZTurbo},
		{0x01, 0x25, FormatQuantumJSON},
		{0x01, 0x26, FormatQuantumBOOM},
		{0x03, 0x01, FormatTextLZ}, // unknown version: unchanged, still 0x01
		{0x02, 0x77, Format("0x77")},
	}
	for _, c := range cases {
		body := append([]byte{'B', 'O', 'O', 'M', c.version, c.flag}, 0x00, 0x00)
		if got := SniffFormat(body); got != c.want {
			t.Fatalf("version 0x%02x flag 0x%02x: SniffFormat = %s, want %s", c.version, c.flag, got, c.want)
		}
	}
}

// TestSniffFormatRealTextLZStillTextLZ proves version 0x02 + flag 0x01 is still
// Text LZ using a REAL top-100 file run through the pure-Go encoder (never
// synthetic content).
func TestSniffFormatRealTextLZStillTextLZ(t *testing.T) {
	for _, path := range realWorldFiles(t, 200*1024, 3) {
		content, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		enc, err := TextEncode(string(content), 6)
		if err != nil {
			t.Fatalf("TextEncode %s: %v", path, err)
		}
		if len(enc) < 6 || enc[4] != 0x02 {
			t.Fatalf("%s: encoder no longer writes version 0x02 (% x)", path, enc[:minInt(6, len(enc))])
		}
		format := SniffFormat(enc)
		if enc[5] == 0x01 && format != FormatTextLZ {
			t.Fatalf("%s: version 02 flag 01 sniffed as %s, want %s", path, format, FormatTextLZ)
		}
		if format == FormatBinaryObjectDict {
			t.Fatalf("%s: Text LZ body must never sniff as the dictionary Binary Object", path)
		}
	}
}

// TestCommittedTextLZFixtureStaysTextLZ pins the narrowness of the fix against
// the committed conformance artifact: text_lz.boom is a REAL
// textEncodeWithQuality(css_0_google_com.css, q6) body with header
// 42 4F 4F 4D 02 01, and must still sniff as buffered Text LZ.
func TestCommittedTextLZFixtureStaysTextLZ(t *testing.T) {
	raw, err := os.ReadFile("../../pact/conformance/fixtures/text_lz.boom")
	if err != nil {
		t.Skipf("conformance fixture not present: %v", err)
	}
	if raw[4] != 0x02 || raw[5] != 0x01 {
		t.Fatalf("fixture header changed: % x", raw[:minInt(6, len(raw))])
	}
	if got := SniffFormat(raw); got != FormatTextLZ {
		t.Fatalf("SniffFormat = %s, want %s", got, FormatTextLZ)
	}
	if SniffFormat(raw).IsBinaryObject() {
		t.Fatal("a Text LZ body must never be treated as a Binary Object")
	}
}

// TestBinaryObjectDecoderRejectsForeignFlagsByName: a (version, flag) pair the
// Binary Object decoder cannot read must FAIL BY NAME. Returning a bare null
// with no error is the worst outcome - the caller cannot tell it apart from a
// null document. Proven reachable: JS textEncode(real CSS) emits header
// 42 4F 4F 4D 01 11 (v1 + the deprecated CSS Binary marker).
func TestBinaryObjectDecoderRejectsForeignFlagsByName(t *testing.T) {
	rows := []struct {
		file    string
		flag    byte
		meaning string
	}{
		// legacy_content_flag.boom is the REAL artifact JS textEncode(css_0_google_com.css)
		// produces: header 42 4F 4F 4D 01 11. deprecated_css.boom is the forged
		// short form of the same header, unknown_flag.boom a forged 0x7f.
		{"legacy_content_flag.boom", 0x11, "CSS Binary (deprecated)"},
		{"deprecated_css.boom", 0x11, "CSS Binary (deprecated)"},
		{"unknown_flag.boom", 0x7f, "unknown"},
	}
	checked := 0
	for _, row := range rows {
		raw, err := os.ReadFile(filepath.Join("../../pact/conformance/fixtures", row.file))
		if err != nil {
			t.Logf("skip %s: %v", row.file, err)
			continue
		}
		if raw[4] != 0x01 || raw[5] != row.flag {
			t.Fatalf("%s: header changed (% x)", row.file, raw[:minInt(6, len(raw))])
		}
		v, err := Decode(raw)
		if err == nil {
			t.Fatalf("%s: decoded to %v instead of erroring", row.file, v)
		}
		var flagErr *UnsupportedFlagError
		if !errors.As(err, &flagErr) {
			t.Fatalf("%s: want *UnsupportedFlagError, got %T: %v", row.file, err, err)
		}
		msg := err.Error()
		for _, want := range []string{fmt.Sprintf("0x%02x", row.flag), row.meaning, "value tree"} {
			if !strings.Contains(msg, want) {
				t.Fatalf("%s: error %q does not name %q", row.file, msg, want)
			}
		}
		checked++
	}
	if checked == 0 {
		t.Skip("conformance fixtures not present")
	}

	// ...and the two accepted spellings still decode. The DEFAULT encoder uses
	// the shared dictionary, so it declares v1+0x01; turning the dictionary off
	// is what produces v1+0x00. Both must decode, forever: every artifact
	// committed before 2026-09-01 declares 0x00 while using the dictionary.
	sample := map[string]interface{}{"a": []interface{}{1, 2, 3}}
	enc, err := Encode(sample)
	if err != nil {
		t.Fatalf("Encode: %v", err)
	}
	if enc[4] != 0x01 || enc[5] != FlagBinaryObjectDict {
		t.Fatalf("default encoder must declare the dictionary: % x", enc[:6])
	}
	if _, err := Decode(enc); err != nil {
		t.Fatalf("v1+0x01 must still decode: %v", err)
	}
	noDictOpts := DefaultOptions()
	noDictOpts.UseBuiltInDictionary = false
	plainEnc, err := NewEncoderWithOptions(noDictOpts).Encode(sample)
	if err != nil {
		t.Fatalf("Encode without dictionary: %v", err)
	}
	if plainEnc[4] != 0x01 || plainEnc[5] != FlagBinaryObject {
		t.Fatalf("dictionary-off encoder header: % x", plainEnc[:6])
	}
	if _, err := Decode(plainEnc); err != nil {
		t.Fatalf("v1+0x00 must still decode: %v", err)
	}
	for _, name := range rubyDictArtifacts {
		raw := readPactArtifact(t, name)
		if _, err := Decode(raw); err != nil {
			t.Fatalf("%s: v1+0x01 must still decode: %v", name, err)
		}
	}
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}
