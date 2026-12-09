//go:build cgo && boom_native

// BOOM Columnar-E conformance for the CGO binding: every vector in
// pact/columnar-entropy-vectors/vectors.json, byte-exact for `ok`, and the
// error CLASS for `limit` / `integrity` / `format`.
//
// FAILS, never skips, when the linked libboom_lz predates 13800: in a
// boom_native build the library is present by construction, so a missing codec
// is a broken build, not an absent capability (an assumption-guard here would
// report green without executing a single vector - CLAUDE.md, the 23 skipped
// JVM tests). A library LACKING the symbol fails earlier still: at link time.
package boom

import (
	"bytes"
	"errors"
	"testing"
)

func columnarEntropyRequire(t *testing.T) {
	t.Helper()
	if !ColumnarEntropyAvailable() {
		t.Fatalf("libboom_lz boom_ffi_version() = %d; Columnar-E decode needs >= %d - rebuild plugins/native",
			NativeVersion(), ColumnarEntropyMinFFIVersion)
	}
}

func columnarEntropyCheck(t *testing.T, v columnarEntropyVector, where string, out []byte, err error) {
	t.Helper()
	var limit *ColumnarEntropyLimitError
	var integrity *ColumnarEntropyIntegrityError
	var format *ColumnarEntropyFormatError
	switch v.Expect {
	case "ok":
		if err != nil {
			t.Errorf("%s [%s]: decode failed: %v", v.Name, where, err)
		} else if !bytes.Equal(out, v.output) {
			t.Errorf("%s [%s]: %d bytes, NOT byte-identical to the reference's %d", v.Name, where, len(out), len(v.output))
		}
		return
	case "limit":
		if !errors.As(err, &limit) || !errors.Is(err, ErrColumnarEntropyLimit) {
			t.Errorf("%s [%s]: want *ColumnarEntropyLimitError, got %T %v", v.Name, where, err, err)
		}
	case "integrity":
		// Exactly integrity: a limit error would also satisfy the superclass
		// sentinel, so check that it is NOT one.
		if !errors.As(err, &integrity) || errors.Is(err, ErrColumnarEntropyLimit) {
			t.Errorf("%s [%s]: want *ColumnarEntropyIntegrityError (not a limit), got %T %v", v.Name, where, err, err)
		}
	case "format":
		if !errors.As(err, &format) && !errors.Is(err, ErrEncodingMismatch) {
			t.Errorf("%s [%s]: want a format refusal, got %T %v", v.Name, where, err, err)
		}
	default:
		t.Fatalf("%s: unknown expect %q", v.Name, v.Expect)
	}
	if out != nil {
		t.Errorf("%s [%s]: %d bytes returned alongside the error", v.Name, where, len(out))
	}
}

func TestColumnarEntropyVectors(t *testing.T) {
	columnarEntropyRequire(t)
	counts := map[string]int{}
	for _, v := range columnarEntropyVectors(t) {
		out, err := ColumnarEntropyDecode(v.frame)
		columnarEntropyCheck(t, v, "ColumnarEntropyDecode", out, err)
		counts[v.Expect]++
	}
	t.Logf("Columnar-E vectors: ok=%d limit=%d integrity=%d format=%d (libboom_lz %d)",
		counts["ok"], counts["limit"], counts["integrity"], counts["format"], NativeVersion())
}

// The buffer-too-small retry arm: a 1-byte first buffer forces rc=-1 with the
// needed size on every non-empty document, then one exact-size retry.
func TestColumnarEntropyRetryAtReportedSize(t *testing.T) {
	columnarEntropyRequire(t)
	for _, v := range columnarEntropyVectors(t) {
		out, err := columnarEntropyDecodeCap(v.frame, 1)
		columnarEntropyCheck(t, v, "capacity=1", out, err)
	}
}

// The core dispatcher (DecodeBody) and the HTTP dispatcher under
// Content-Encoding: boom reach the same codec and keep the error class.
func TestColumnarEntropyDispatchers(t *testing.T) {
	columnarEntropyRequire(t)
	for _, v := range columnarEntropyVectors(t) {
		if v.Expect == "format" && !IsColumnarEntropyFrame(v.frame) {
			// Not a Columnar-E header: DecodeBody sniffs these as something
			// else (plain / Micro); the HTTP path must still refuse them.
			if v.frame[0] >= 0xC0 && v.frame[0] <= 0xCF {
				_, err := DecodeHTTPResponse("boom", "application/octet-stream", v.frame)
				columnarEntropyCheck(t, v, "DecodeHTTPResponse", nil, err)
			}
			continue
		}
		d, err := DecodeBody(v.frame)
		if err == nil && d.Format != FormatColumnarEntropy {
			t.Errorf("%s: DecodeBody format %s, want %s", v.Name, d.Format, FormatColumnarEntropy)
		}
		columnarEntropyCheck(t, v, "DecodeBody", d.Bytes, err)

		shaped, err := DecodeHTTPResponse("boom", "application/octet-stream", v.frame)
		var b []byte
		if shaped != nil {
			b, _ = shaped.([]byte)
		}
		columnarEntropyCheck(t, v, "DecodeHTTPResponse", b, err)
	}
}

// JSON / text Content-Types under CE boom: the text shape is the verbatim
// bytes, and the JSON shape parses (the output is minified JSON TEXT).
func TestColumnarEntropyHTTPShapes(t *testing.T) {
	columnarEntropyRequire(t)
	for _, v := range columnarEntropyVectors(t) {
		if v.Expect != "ok" {
			continue
		}
		s, err := DecodeHTTPResponse("BOOM", "text/plain", v.frame)
		if err != nil || s.(string) != string(v.output) {
			t.Errorf("%s: text/plain shape: err=%v", v.Name, err)
		}
		if _, err := DecodeHTTPResponse("boom", "application/json; charset=utf-8", v.frame); err != nil {
			t.Errorf("%s: application/json shape: %v", v.Name, err)
		}
	}
}
