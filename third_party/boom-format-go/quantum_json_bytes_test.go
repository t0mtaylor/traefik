package boom

import (
	"bytes"
	"encoding/json"
	"testing"
)

// The flag-0x25 contract is VERBATIM: the decompressed bytes are the original
// JSON document and must be handed back unchanged. This test pins the reason
// that matters, by demonstrating on real syntax what Decode-then-Marshal does
// to it. Marshal reorders keys, destroys large-integer precision, HTML-escapes
// <, > and &, and rewrites 1.0 as 1 -- so a "round trip" through encoding/json
// is not a round trip at all.
//
// Nothing enforced this until 2026-09-14: there is no 0x25 conformance fixture,
// and the Go CLI shared the 0x26 branch, which re-marshalled.
func TestJSONRoundTripIsLossy_whyQuantumJSONBytesExists(t *testing.T) {
	const orig = `{"b":1,"a":2,"html":"<a href=\"x\">&amp;</a>","n":1.0,"big":12345678901234567890}`

	var v interface{}
	if err := json.Unmarshal([]byte(orig), &v); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	out, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}

	if string(out) == orig {
		t.Fatal("encoding/json round trip was lossless here -- this test's premise " +
			"no longer holds and the 0x25 verbatim rule needs re-justifying, not deleting")
	}

	// The specific damage, asserted so a future Go release that fixes one of
	// these does not quietly weaken the rationale.
	for _, c := range []struct{ name, want string }{
		{"large integer loses precision", "12345678901234567000"},
		{"< becomes \\u003c", `\u003c`},
		{"& becomes \\u0026", `\u0026`},
	} {
		if !bytes.Contains(out, []byte(c.want)) {
			t.Errorf("%s: expected %q in re-marshalled output %s", c.name, c.want, out)
		}
	}
	// ...and the literal characters are gone, which is the damage itself.
	for _, gone := range []string{`"<a href`, `>&amp;<`} {
		if bytes.Contains(out, []byte(gone)) {
			t.Errorf("expected %q to have been escaped away, but it survived in %s", gone, out)
		}
	}
	if bytes.Contains(out, []byte(`"b":1,"a":2`)) {
		t.Error("expected Marshal to reorder keys alphabetically")
	}
}

// QuantumJSONBytes must refuse a flag it cannot honour rather than returning
// bytes that are not JSON. A 0x26 payload's inner bytes are BOOM binary.
func TestQuantumJSONBytesRejectsWrongFlag(t *testing.T) {
	for _, tc := range []struct {
		name string
		data []byte
	}{
		{"flag 0x26 (Quantum BOOM Binary)", append([]byte("BOOM\x01\x26"), make([]byte, 16)...)},
		{"flag 0x00 (Binary Object)", append([]byte("BOOM\x01\x00"), make([]byte, 16)...)},
		{"flag 0x01 at version 2 (Text LZ)", append([]byte("BOOM\x02\x01"), make([]byte, 16)...)},
		{"not BOOM at all", append([]byte("NOPE\x01\x25"), make([]byte, 16)...)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := QuantumJSONBytes(tc.data); err == nil {
				t.Fatal("expected an error, got nil -- returning non-JSON bytes as JSON is the failure this guards")
			}
		})
	}

	if _, err := QuantumJSONBytes([]byte("BOOM\x01\x25")); err == nil {
		t.Fatal("expected ErrBufferTooShort for a header with no payload")
	}
}
