// PACKED_FLOAT32 (0x83) encoder tests.
//
// Uses the REAL OpenAI text-embedding-3-large fixture (1536 float32-exact
// values) — never synthetic. Mirrors the JS reference (src/core.ts): a
// homogeneous float array packs as float32 LE only when every element
// round-trips through float32 bit-exactly; otherwise PACKED_FLOAT64.

package boom

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"testing"
)

const embeddingFixtureName = "openai-text-embedding-3-large-2.json"

// embeddingFixturePath resolves the embeddings fixture relative to the
// package directory (Go tests run from plugins/go/boom).
func embeddingFixturePath() string {
	return filepath.Join("..", "..", "test", "fixtures", "embeddings", embeddingFixtureName)
}

// loadEmbeddingFixture returns the raw parsed fixture document.
func loadEmbeddingFixture(t *testing.T) interface{} {
	t.Helper()
	path := embeddingFixturePath()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read fixture %s: %v", path, err)
	}
	var v interface{}
	if err := json.Unmarshal(data, &v); err != nil {
		t.Fatalf("parse fixture %s: %v", path, err)
	}
	return v
}

// embeddingVector returns data[0].embedding from the fixture as the
// []interface{} of float64 that encoding/json produces for JSON numbers.
func embeddingVector(t *testing.T) []interface{} {
	t.Helper()
	doc, ok := loadEmbeddingFixture(t).(map[string]interface{})
	if !ok {
		t.Fatalf("fixture root: want object")
	}
	rows, ok := doc["data"].([]interface{})
	if !ok || len(rows) == 0 {
		t.Fatalf("fixture data: want non-empty array")
	}
	row, ok := rows[0].(map[string]interface{})
	if !ok {
		t.Fatalf("fixture data[0]: want object")
	}
	vec, ok := row["embedding"].([]interface{})
	if !ok {
		t.Fatalf("fixture data[0].embedding: want array")
	}
	if len(vec) != 1536 {
		t.Fatalf("fixture data[0].embedding length: got %d, want 1536", len(vec))
	}
	return vec
}

// assertFloatsBitIdentical checks decoded is a []interface{} of float64 whose
// bit patterns match want exactly (so -0, +/-Inf and NaN payloads survive).
func assertFloatsBitIdentical(t *testing.T, decoded interface{}, want []interface{}) {
	t.Helper()
	got, ok := decoded.([]interface{})
	if !ok {
		t.Fatalf("decoded type: got %T, want []interface{}", decoded)
	}
	if len(got) != len(want) {
		t.Fatalf("length: got %d, want %d", len(got), len(want))
	}
	for i := range want {
		w := want[i].(float64)
		g, ok := got[i].(float64)
		if !ok {
			t.Fatalf("element %d type: got %T, want float64", i, got[i])
		}
		if math.Float64bits(g) != math.Float64bits(w) {
			t.Fatalf("element %d: got %v (0x%016x), want %v (0x%016x)",
				i, g, math.Float64bits(g), w, math.Float64bits(w))
		}
	}
}

// encodeMarker encodes v and returns the encoded bytes plus the type marker
// that immediately follows the 6-byte BOOM header.
func encodeMarker(t *testing.T, v interface{}) ([]byte, byte) {
	t.Helper()
	encoded, err := Encode(v)
	if err != nil {
		t.Fatalf("Encode error: %v", err)
	}
	if len(encoded) < 7 {
		t.Fatalf("encoded too short: %d bytes", len(encoded))
	}
	return encoded, encoded[6]
}

func TestPackedFloat32EmbeddingFixture(t *testing.T) {
	vec := embeddingVector(t)

	encoded, marker := encodeMarker(t, vec)
	if marker != TypePackedFloat32 {
		t.Errorf("marker: got 0x%02x, want PACKED_FLOAT32 (0x%02x)", marker, TypePackedFloat32)
	}
	// 6-byte header + 1 marker + 2-byte varint(1536) + 1536*4 = 6153 (JS reference)
	if len(encoded) != 6153 {
		t.Errorf("encoded size: got %d, want 6153", len(encoded))
	}

	decoded, err := Decode(encoded)
	if err != nil {
		t.Fatalf("Decode error: %v", err)
	}
	assertFloatsBitIdentical(t, decoded, vec)
}

func TestPackedFloat32PerturbedFallsBackToFloat64(t *testing.T) {
	vec := embeddingVector(t)
	perturbed := make([]interface{}, len(vec))
	copy(perturbed, vec)
	// +1e-12 is far below float32 spacing near 0.03 (~1.9e-9), so the first
	// element no longer round-trips through float32.
	perturbed[0] = vec[0].(float64) + 1e-12

	encoded, marker := encodeMarker(t, perturbed)
	if marker != TypePackedFloat64 {
		t.Errorf("marker: got 0x%02x, want PACKED_FLOAT64 (0x%02x)", marker, TypePackedFloat64)
	}
	// 6 + 1 + 2 + 1536*8
	if len(encoded) != 12297 {
		t.Errorf("encoded size: got %d, want 12297", len(encoded))
	}

	decoded, err := Decode(encoded)
	if err != nil {
		t.Fatalf("Decode error: %v", err)
	}
	assertFloatsBitIdentical(t, decoded, perturbed)
}

func TestPackedFloat32DenormalNotPacked(t *testing.T) {
	// 1e-45 is below the smallest float32 denormal (~1.4e-45) and rounds
	// away, so the array must not pack as float32. (>=4 elements so the
	// packed path is exercised at all.)
	arr := []interface{}{1e-45, 0.5, 0.25, 0.125}

	encoded, marker := encodeMarker(t, arr)
	if marker == TypePackedFloat32 {
		t.Errorf("marker: got PACKED_FLOAT32 for denormal input")
	}
	if marker != TypePackedFloat64 {
		t.Errorf("marker: got 0x%02x, want PACKED_FLOAT64 (0x%02x)", marker, TypePackedFloat64)
	}

	decoded, err := Decode(encoded)
	if err != nil {
		t.Fatalf("Decode error: %v", err)
	}
	assertFloatsBitIdentical(t, decoded, arr)
}

func TestPackedFloat32NaNNotPacked(t *testing.T) {
	arr := []interface{}{math.NaN(), 0.5, 0.25, 0.125}

	encoded, marker := encodeMarker(t, arr)
	if marker == TypePackedFloat32 {
		t.Errorf("marker: got PACKED_FLOAT32 for NaN input")
	}
	if marker != TypePackedFloat64 {
		t.Errorf("marker: got 0x%02x, want PACKED_FLOAT64 (0x%02x)", marker, TypePackedFloat64)
	}

	decoded, err := Decode(encoded)
	if err != nil {
		t.Fatalf("Decode error: %v", err)
	}
	result, ok := decoded.([]interface{})
	if !ok || len(result) != len(arr) {
		t.Fatalf("decoded: got %T len %d", decoded, len(result))
	}
	if f, ok := result[0].(float64); !ok || !math.IsNaN(f) {
		t.Errorf("element 0: got %v, want NaN", result[0])
	}
	assertFloatsBitIdentical(t, result[1:], arr[1:])
}

func TestPackedFloat32SpecialValuesPacked(t *testing.T) {
	// -0, +/-Inf and ordinary dyadic fractions are all float32-exact.
	arr := []interface{}{math.Copysign(0, -1), math.Inf(1), math.Inf(-1), 0.5, -1.5, 65504.0}

	encoded, marker := encodeMarker(t, arr)
	if marker != TypePackedFloat32 {
		t.Errorf("marker: got 0x%02x, want PACKED_FLOAT32 (0x%02x)", marker, TypePackedFloat32)
	}
	// 6 + 1 + 1 + 6*4
	if len(encoded) != 32 {
		t.Errorf("encoded size: got %d, want 32", len(encoded))
	}

	decoded, err := Decode(encoded)
	if err != nil {
		t.Fatalf("Decode error: %v", err)
	}
	assertFloatsBitIdentical(t, decoded, arr)
}

func TestPackedFloat32IntArraysUnchanged(t *testing.T) {
	cases := []struct {
		name string
		arr  []interface{}
		want byte
	}{
		{"int8", []interface{}{1, 2, 3, 4}, TypePackedInt8},
		{"int16", []interface{}{1000, 2000, 3000, 4000}, TypePackedInt16},
		{"int32", []interface{}{100000, 200000, 300000, 400000}, TypePackedInt32},
		{"int64", []interface{}{int64(1), int64(2), int64(3), int64(4)}, TypePackedInt8},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			encoded, marker := encodeMarker(t, tc.arr)
			if marker != tc.want {
				t.Errorf("marker: got 0x%02x, want 0x%02x", marker, tc.want)
			}
			decoded, err := Decode(encoded)
			if err != nil {
				t.Fatalf("Decode error: %v", err)
			}
			if !jsonEqual(decoded, tc.arr) {
				t.Errorf("round-trip mismatch: got %v, want %v", decoded, tc.arr)
			}
		})
	}
}

func TestPackedFloat32NestedPayloadRoundTrip(t *testing.T) {
	// Whole fixture document: object -> data (2-row uniform object array,
	// takes the table path) -> embedding arrays nested inside a column.
	doc := loadEmbeddingFixture(t)

	encoded, err := Encode(doc)
	if err != nil {
		t.Fatalf("Encode error: %v", err)
	}
	decoded, err := Decode(encoded)
	if err != nil {
		t.Fatalf("Decode error: %v", err)
	}
	if !jsonEqual(doc, decoded) {
		t.Errorf("nested payload round-trip mismatch")
	}

	// The embedding inside the decoded document must still be bit-identical.
	rows := decoded.(map[string]interface{})["data"].([]interface{})
	gotVec := rows[0].(map[string]interface{})["embedding"]
	assertFloatsBitIdentical(t, gotVec, embeddingVector(t))
}
