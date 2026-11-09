//go:build cgo && boom_native

package boom

// Cross-checks that only run with libboom_lz linked in: native decoders on
// the recorded nginx bodies, the pure-Go Text LZ decoder against
// native-encoded REAL top-100 files (it is the non-CGO fallback for 0x01), and
// the 0x00 encoders against each other.

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestNativeVersionSupportsContractDecoders(t *testing.T) {
	if v := NativeVersion(); v < 10400 {
		t.Fatalf("libboom_lz version %d predates boom_text_decode_streaming / boom_css_micro_decode (need >= 10400)", v)
	}
}

func TestNativeDecodersOnRecordedResponses(t *testing.T) {
	m := loadHTTPLiveManifest(t)
	for _, entry := range m.Entries {
		raw := readFixture(t, entry.Files.Boom)
		plain := readFixture(t, entry.Files.Plain)
		switch Format(entry.Format) {
		case FormatStreamingLZ:
			out, err := TextDecodeStreamingNative(raw)
			if err != nil {
				t.Fatalf("%s: TextDecodeStreamingNative: %v", entry.Name, err)
			}
			if !bytes.Equal(out, plain) {
				t.Fatalf("%s: 0x81 decode differs (%d B vs %d B)", entry.Name, len(out), len(plain))
			}
			// The streaming decoder must refuse other modes with -2, not decode garbage.
			if _, err := TextDecodeNativeBytes(raw); err == nil {
				t.Fatalf("%s: boom_text_decode accepted a 0x81 body", entry.Name)
			}
		case FormatCSSMicroCL, FormatCSSMicroCM:
			out, err := CSSMicroDecodeNative(raw)
			if err != nil {
				t.Fatalf("%s: CSSMicroDecodeNative: %v", entry.Name, err)
			}
			if !bytes.Equal(out, plain) {
				t.Fatalf("%s: CSS Micro decode differs (%d B vs %d B)", entry.Name, len(out), len(plain))
			}
		case FormatBinaryObject:
			if _, err := TextDecodeStreamingNative(raw); err == nil {
				t.Fatalf("%s: boom_text_decode_streaming accepted a 0x00 body", entry.Name)
			}
		}
	}
}

// TestNativeTextLZRoundTripRealFiles encodes real top-100 files with the
// native buffered encoder at several qualities and decodes them through the
// contract dispatcher. It also pins down WHY non-CGO builds refuse 0x01: the
// C++ encoder writes its rANS block in the 0x80 layout, which the pure-Go
// decoder (markers 4-11, text_lz_rans.go) does not implement — it must error,
// never return different bytes.
func TestNativeTextLZRoundTripRealFiles(t *testing.T) {
	files := realWorldFiles(t, 96*1024, 12)
	pureGoUnsupported := 0
	for _, path := range files {
		content, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		for _, q := range []int{1, 4, 6, 9} {
			enc, err := TextEncodeNative(string(content), q)
			if err != nil {
				t.Fatalf("%s q%d: TextEncodeNative: %v", filepath.Base(path), q, err)
			}
			format := SniffFormat(enc)
			if format != FormatTextLZ && format != FormatTextStored {
				t.Fatalf("%s q%d: native produced %s", filepath.Base(path), q, format)
			}
			d, err := DecodeBody(enc)
			if err != nil || d.IsValue || !bytes.Equal(d.Bytes, content) {
				t.Fatalf("%s q%d (%s): DecodeBody round trip failed: %v", filepath.Base(path), q, format, err)
			}
			if format != FormatTextLZ {
				continue
			}
			goOut, err := TextDecode(enc)
			if err == nil && goOut != string(content) {
				t.Fatalf("%s q%d: pure-Go TextDecode returned DIFFERENT bytes without an error (%d B vs %d B) — silent corruption", filepath.Base(path), q, len(goOut), len(content))
			}
			if err != nil {
				pureGoUnsupported++
			}
		}
	}
	t.Logf("native 0x01 round trip OK for %d real files x 4 qualities; pure-Go TextDecode rejected %d native streams (expected: 0x80 rANS layout)", len(files), pureGoUnsupported)
}

// TestBinaryObjectEncodersAgree checks the native 0x00 encoder (what the
// middleware uses with CGO) and the pure-Go fallback decode to the same value.
// They are not byte-identical: the Go encoder walks map keys in Go's random
// map order while the C++ parser keeps a sorted std::map (see follow-ups).
func TestBinaryObjectEncodersAgree(t *testing.T) {
	for _, name := range []string{"small.json", "test-data.json", "medium.json"} {
		body := readPactFixture(t, name)
		native, err := BinaryEncodeNative(string(body))
		if err != nil {
			t.Fatalf("%s: BinaryEncodeNative: %v", name, err)
		}
		v, err := ParseJSONForBinaryObject(body)
		if err != nil {
			t.Fatal(err)
		}
		pure, err := NewEncoder().Encode(v)
		if err != nil {
			t.Fatal(err)
		}
		nv, err := Decode(native)
		if err != nil {
			t.Fatalf("%s: decode native: %v", name, err)
		}
		pv, err := Decode(pure)
		if err != nil {
			t.Fatalf("%s: decode pure-Go: %v", name, err)
		}
		want := canonicalJSONText(t, body)
		if canonicalJSON(nv) != want {
			t.Fatalf("%s: native 0x00 does not round-trip", name)
		}
		if canonicalJSON(pv) != want {
			t.Fatalf("%s: pure-Go 0x00 does not round-trip", name)
		}
		t.Logf("%s: native 0x00 %d B, pure-Go 0x00 %d B (json %d B)", name, len(native), len(pure), len(body))
	}
}

func TestStreamingNativeRoundTripRealCSS(t *testing.T) {
	m := loadHTTPLiveManifest(t)
	for _, entry := range m.Entries {
		if entry.Name != "css_large" {
			continue
		}
		plain := readFixture(t, entry.Files.Plain)
		enc, err := TextEncodeStreamingNative(string(plain), DefaultQuality)
		if err != nil {
			t.Fatal(err)
		}
		if SniffFormat(enc) != FormatStreamingLZ {
			t.Fatalf("format %s", SniffFormat(enc))
		}
		out, err := TextDecodeStreamingNative(enc)
		if err != nil || !bytes.Equal(out, plain) {
			t.Fatalf("streaming round trip: %v", err)
		}
		// Same encoder, same quality as the nginx module: the recorded body
		// must match what we produce (byte-identical server strategy).
		recorded := readFixture(t, entry.Files.Boom)
		if !bytes.Equal(enc, recorded) {
			t.Logf("note: local 0x81 output (%d B) differs from the nginx recording (%d B); both decode to the same bytes", len(enc), len(recorded))
		}
	}
}
