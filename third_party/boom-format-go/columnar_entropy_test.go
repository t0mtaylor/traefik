// BOOM Columnar-E - tests that hold in EVERY build (pure Go and boom_native):
// whole-byte header naming, sniffing, and the HTTP context gate. The codec
// itself is tested in columnar_entropy_native_test.go (byte-exact on all
// pact/columnar-entropy-vectors) and its by-name refusal in
// columnar_entropy_pure_test.go.
package boom

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type columnarEntropyVector struct {
	Name      string `json:"name"`
	Covers    string `json:"covers"`
	FrameHex  string `json:"frame_hex"`
	Expect    string `json:"expect"`
	OutputHex string `json:"output_hex"`
	frame     []byte
	output    []byte
}

// columnarEntropyVectors loads pact/columnar-entropy-vectors/vectors.json. It
// FAILS (never skips) when the file is missing or empty: a conformance suite
// that silently finds nothing to check reports success-shaped silence.
func columnarEntropyVectors(t *testing.T) []columnarEntropyVector {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "pact", "columnar-entropy-vectors", "vectors.json"))
	if err != nil {
		t.Fatalf("cannot read the Columnar-E vectors: %v", err)
	}
	var doc struct {
		Vectors []columnarEntropyVector `json:"vectors"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("cannot parse the Columnar-E vectors: %v", err)
	}
	if len(doc.Vectors) == 0 {
		t.Fatal("vectors.json carries no vectors")
	}
	seen := map[string]int{}
	for i := range doc.Vectors {
		v := &doc.Vectors[i]
		if v.frame, err = hex.DecodeString(v.FrameHex); err != nil {
			t.Fatalf("%s: bad frame_hex: %v", v.Name, err)
		}
		if v.Expect == "ok" {
			if v.output, err = hex.DecodeString(v.OutputHex); err != nil {
				t.Fatalf("%s: bad output_hex: %v", v.Name, err)
			}
		}
		seen[v.Expect]++
	}
	for _, class := range []string{"ok", "limit", "integrity", "format"} {
		if seen[class] == 0 {
			t.Fatalf("vectors.json has no %q vector; the suite would not reach that error class", class)
		}
	}
	return doc.Vectors
}

func TestColumnarEntropyHeaderWholeByte(t *testing.T) {
	for b := 0; b < 256; b++ {
		frame := []byte{byte(b), 0x01, 0, 0, 0, 0, 0x30}
		decodable := b == 0xC1 || b == 0xC9
		if got := IsColumnarEntropyFrame(frame); got != decodable {
			t.Errorf("IsColumnarEntropyFrame(0x%02x) = %v, want %v", b, got, decodable)
		}
		named := ColumnarEntropyHeaderName(byte(b)) != ""
		if inRange := b >= 0xC0 && b <= 0xCF; named != inRange {
			t.Errorf("ColumnarEntropyHeaderName(0x%02x) named=%v, want %v", b, named, inRange)
		}
		if decodable && SniffFormat(frame) != FormatColumnarEntropy {
			t.Errorf("SniffFormat(0x%02x...) = %s, want %s", b, SniffFormat(frame), FormatColumnarEntropy)
		}
		if b >= 0xC0 && b <= 0xCF && !decodable && SniffFormat(frame) == FormatColumnarEntropy {
			t.Errorf("0x%02x (reserved/future) sniffed as Columnar-E v1: the (b & 0xF0) mistake", b)
		}
	}
	if !strings.Contains(ColumnarEntropyHeaderName(0xC0), "reserved") {
		t.Errorf("0xC0 must be named as reserved: %q", ColumnarEntropyHeaderName(0xC0))
	}
	if !strings.Contains(ColumnarEntropyHeaderName(0xC2), "future") {
		t.Errorf("0xC2 must be named as a future version: %q", ColumnarEntropyHeaderName(0xC2))
	}
}

// Reserved and future headers are refused BY NAME by the decode entry point in
// both builds - before any library is consulted.
func TestColumnarEntropyRefusesReservedAndFutureByName(t *testing.T) {
	for _, b := range []byte{0xC0, 0xC2, 0xC8, 0xCA, 0xCF} {
		_, err := ColumnarEntropyDecode([]byte{b, 0x01, 0, 0, 0, 0, 0x30})
		var fe *ColumnarEntropyFormatError
		if !errors.As(err, &fe) || !errors.Is(err, ErrNotColumnarEntropy) {
			t.Fatalf("0x%02x: want *ColumnarEntropyFormatError, got %T %v", b, err, err)
		}
		if !strings.Contains(err.Error(), "Columnar-E") {
			t.Errorf("0x%02x: refusal does not name Columnar-E: %v", b, err)
		}
	}
	if _, err := ColumnarEntropyDecode(nil); !errors.Is(err, ErrNotColumnarEntropy) {
		t.Errorf("empty input: want ErrNotColumnarEntropy, got %v", err)
	}
	// A BOOM Micro header is not Columnar-E.
	if _, err := ColumnarEntropyDecode([]byte{0xB1, 1, 0, 0, 0, 0x30}); !errors.Is(err, ErrNotColumnarEntropy) {
		t.Errorf("0xB1: want ErrNotColumnarEntropy, got %v", err)
	}
}

// Without Content-Encoding: boom a 0xC1/0xC9 body is NOT decoded: one byte is a
// sniff, not a magic number, and the body passes through byte-for-byte.
func TestColumnarEntropyHTTPPassthroughWithoutBoomEncoding(t *testing.T) {
	for _, v := range columnarEntropyVectors(t) {
		if v.Expect != "ok" {
			continue
		}
		for _, ce := range []string{"", "identity"} {
			decoded, shaped, encoded, err := decodeHTTPBody(ce, "application/octet-stream", v.frame)
			if err != nil {
				t.Fatalf("%s (CE %q): plain body refused: %v", v.Name, ce, err)
			}
			if encoded || decoded.Format != FormatPlain {
				t.Fatalf("%s (CE %q): decoded on the sniff alone (format %s)", v.Name, ce, decoded.Format)
			}
			if got, ok := shaped.([]byte); !ok || !bytes.Equal(got, v.frame) {
				t.Fatalf("%s (CE %q): body not passed through untouched", v.Name, ce)
			}
		}
		// A foreign coding the transport did not undo is still refused.
		if _, err := DecodeHTTPResponse("gzip", "application/octet-stream", v.frame); err == nil {
			t.Fatalf("%s: Content-Encoding gzip accepted", v.Name)
		}
	}
}

// Under Content-Encoding: boom a reserved/future Columnar-E header is refused
// by name (ErrEncodingMismatch, enriched with the header name), never decoded.
func TestColumnarEntropyHTTPReservedAndFutureRefusedByName(t *testing.T) {
	for _, b := range []byte{0xC0, 0xC2, 0xCF} {
		_, err := DecodeHTTPResponse("boom", "application/json", []byte{b, 0x01, 0, 0, 0, 0, 0x30})
		if !errors.Is(err, ErrEncodingMismatch) || !strings.Contains(err.Error(), "Columnar-E") {
			t.Fatalf("0x%02x under CE boom: want ErrEncodingMismatch naming Columnar-E, got %v", b, err)
		}
	}
}
