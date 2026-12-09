//go:build !cgo || !boom_native

// BOOM Columnar-E in the PURE-Go build: every decodable frame is refused BY
// NAME (Columnar-E + libboom_lz >= 13800), through the entry point, the core
// dispatcher and the HTTP dispatcher. Never raw bytes, never a silent misread.
package boom

import (
	"errors"
	"strings"
	"testing"
)

func columnarEntropyAssertNamedRefusal(t *testing.T, where string, err error) {
	t.Helper()
	if err == nil {
		t.Fatalf("%s: a pure-Go build decoded Columnar-E (it has no codec)", where)
	}
	if !errors.Is(err, ErrNativeRequired) {
		t.Fatalf("%s: want an error matching ErrNativeRequired, got %T %v", where, err, err)
	}
	msg := err.Error()
	if !strings.Contains(msg, "Columnar-E") || !strings.Contains(msg, "13800") {
		t.Fatalf("%s: refusal must name Columnar-E and libboom_lz >= 13800: %v", where, msg)
	}
}

func TestColumnarEntropyPureBuildRefusesByName(t *testing.T) {
	if ColumnarEntropyAvailable() {
		t.Fatal("ColumnarEntropyAvailable() is true in a build without libboom_lz")
	}
	n := 0
	for _, v := range columnarEntropyVectors(t) {
		if v.Expect == "format" {
			continue // not a decodable header: covered by the format-error test
		}
		out, err := ColumnarEntropyDecode(v.frame)
		if out != nil {
			t.Fatalf("%s: returned %d bytes from a build with no codec", v.Name, len(out))
		}
		columnarEntropyAssertNamedRefusal(t, v.Name+" ColumnarEntropyDecode", err)

		d, err := DecodeBody(v.frame)
		if d.Bytes != nil {
			t.Fatalf("%s: DecodeBody returned bytes", v.Name)
		}
		columnarEntropyAssertNamedRefusal(t, v.Name+" DecodeBody", err)

		shaped, err := DecodeHTTPResponse("boom", "application/octet-stream", v.frame)
		if shaped != nil {
			t.Fatalf("%s: HTTP dispatcher returned a body", v.Name)
		}
		columnarEntropyAssertNamedRefusal(t, v.Name+" DecodeHTTPResponse", err)
		n++
	}
	t.Logf("pure build: %d decodable-header vectors refused by name on 3 surfaces", n)
}
