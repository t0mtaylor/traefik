package boom

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// Binary Object must preserve object KEY ORDER through TABLE / COLUMNAR encoding.
// isUniformObjectArray compared key SETS, so an array whose rows share a key set but not an
// order (npm dist.signatures: {sig,keyid} then {keyid,sig}) was table-encoded with ONE column
// order and every row decoded with it - a silent round-trip change, found on 49 real npm
// api-json files (2026-11-16). Key order is part of BOOM's value contract.
func keyOrderRoundTrip(t *testing.T, name string, raw []byte) {
	t.Helper()
	v, err := ParseJSON(raw) // *Object: document key order
	if err != nil {
		t.Fatalf("%s: parse: %v", name, err)
	}
	want, _ := json.Marshal(v)
	for _, forCompression := range []bool{false, true} { // TABLE, then COLUMNAR
		opts := DefaultOptions()
		opts.ForCompression = forCompression
		enc, err := NewEncoderWithOptions(opts).Encode(v)
		if err != nil {
			t.Fatalf("%s: encode: %v", name, err)
		}
		d, err := DecodeOrdered(enc)
		if err != nil {
			t.Fatalf("%s: decode: %v", name, err)
		}
		got, _ := json.Marshal(d)
		if string(got) != string(want) {
			t.Fatalf("%s (ForCompression=%v): key order / value changed through Binary Object", name, forCompression)
		}
	}
}

func TestBinaryObjectKeyOrderSharedVector(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "pact", "binary-object-vectors", "key-order.json"))
	if err != nil {
		t.Fatal(err)
	}
	keyOrderRoundTrip(t, "key-order.json", raw)
}

func TestBinaryObjectKeyOrderRealReproducer(t *testing.T) {
	// Smallest of the 49 real failing files (private, not redistributed).
	raw, err := os.ReadFile(filepath.Join("..", "..", "test", "fixtures", "api-json-private",
		"npm-abbrev__@csstools_selector-resolve-nested.json"))
	if err != nil {
		t.Fatal(err)
	}
	keyOrderRoundTrip(t, "npm-abbrev__@csstools_selector-resolve-nested.json", raw)
}
