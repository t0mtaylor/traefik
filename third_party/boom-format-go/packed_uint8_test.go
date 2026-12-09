// PACKED_UINT8 (value marker 0x86, ffi 12800) conformance tests.
//
// Drives the committed vectors (pact/bo-packed-uint8-vectors/vectors.json, generated from the
// JS reference src/core.ts) through the Go encoder and decoder: every positive frame decodes to
// its json, every refuse frame is rejected immediately before allocation, and every positive
// vector with frameMarker set (not boundary_*) encodes byte-for-byte to the JS frame.

package boom

import (
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

type uint8Vector struct {
	Name        string `json:"name"`
	JSON        string `json:"json"`
	Marker      *int   `json:"marker"`
	Expect      string `json:"expect"`
	Frame       string `json:"frame"`
	FrameMarker *int   `json:"frameMarker"`
}

func loadUint8Vectors(t *testing.T) []uint8Vector {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "pact", "bo-packed-uint8-vectors", "vectors.json"))
	if err != nil {
		t.Fatalf("read vectors: %v", err)
	}
	var doc struct {
		Marker  string        `json:"marker"`
		Vectors []uint8Vector `json:"vectors"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatalf("parse vectors: %v", err)
	}
	if doc.Marker != "0x86" || len(doc.Vectors) != 11 {
		t.Fatalf("unexpected vector file: marker %q, %d vectors", doc.Marker, len(doc.Vectors))
	}
	return doc.Vectors
}

// canonical re-renders a value through encoding/json so decoded int64s and parsed float64s
// compare by value.
func canonical(t *testing.T, v interface{}) interface{} {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var out interface{}
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	return out
}

func TestPackedUint8VectorsDecode(t *testing.T) {
	for _, v := range loadUint8Vectors(t) {
		v := v
		t.Run(v.Name, func(t *testing.T) {
			frame, err := hex.DecodeString(v.Frame)
			if err != nil {
				t.Fatal(err)
			}
			if v.Expect == "refuse" {
				t0 := time.Now()
				out, err := Decode(frame)
				if err == nil {
					t.Fatalf("hostile frame decoded to %v; must be refused", out)
				}
				if !strings.Contains(err.Error(), "PACKED_UINT8 count") {
					t.Fatalf("refusal does not name the bound: %v", err)
				}
				if d := time.Since(t0); d > 200*time.Millisecond {
					t.Fatalf("refusal took %v; must be immediate", d)
				}
				return
			}
			got, err := Decode(frame)
			if err != nil {
				t.Fatalf("decode: %v", err)
			}
			var want interface{}
			if err := json.Unmarshal([]byte(v.JSON), &want); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(canonical(t, got), want) {
				t.Fatalf("decoded %v, want %s", got, v.JSON)
			}
		})
	}
}

func TestPackedUint8VectorsEncode(t *testing.T) {
	for _, v := range loadUint8Vectors(t) {
		if v.Expect != "decode" || strings.HasPrefix(v.Name, "boundary") {
			continue
		}
		v := v
		t.Run(v.Name, func(t *testing.T) {
			parsed, err := ParseJSONForBinaryObject([]byte(v.JSON))
			if err != nil {
				t.Fatal(err)
			}
			enc, err := Encode(parsed)
			if err != nil {
				t.Fatalf("encode: %v", err)
			}
			if v.FrameMarker != nil && int(enc[6]) != *v.Marker {
				t.Fatalf("marker 0x%02x, want 0x%02x", enc[6], *v.Marker)
			}
			// frameMarker vectors are byte-exact contracts; the nested vector is compared too
			// (Go emits the same dictionary-variant header and string encoding as JS).
			if got := hex.EncodeToString(enc); got != v.Frame {
				t.Fatalf("encode mismatch\n got %s\nwant %s", got, v.Frame)
			}
		})
	}
}

func TestPackedUint8Precedence(t *testing.T) {
	cases := []struct {
		json   string
		marker byte
	}{
		{"[0,1,2,127]", TypePackedInt8},
		{"[0,1,2,128]", TypePackedUint8},
		{"[0,0,0,255]", TypePackedUint8},
		{"[0,0,0,256]", TypePackedInt16},
		{"[-1,0,0,128]", TypePackedInt16},
		// JSON 255.0 parses as float64 in Go: it is excluded from every integer tier exactly as
		// the int8 tier already excludes floats, so it packs as float32, never uint8.
		{"[0.0,1.0,2.0,255.0]", TypePackedFloat32},
		{"[true,200,201,202]", TypeArray},
	}
	for _, c := range cases {
		parsed, err := ParseJSONForBinaryObject([]byte(c.json))
		if err != nil {
			t.Fatal(err)
		}
		enc, err := Encode(parsed)
		if err != nil {
			t.Fatalf("%s: %v", c.json, err)
		}
		if enc[6] != c.marker {
			t.Errorf("%s: marker 0x%02x, want 0x%02x", c.json, enc[6], c.marker)
		}
	}
}

func TestPackedUint8LongVarintCount(t *testing.T) {
	arr := make([]interface{}, 1000)
	for i := range arr {
		arr[i] = int64(i % 256)
	}
	enc, err := Encode(arr)
	if err != nil {
		t.Fatal(err)
	}
	if enc[6] != TypePackedUint8 || enc[7] != 0xE8 || enc[8] != 0x07 || len(enc) != 6+3+1000 {
		t.Fatalf("unexpected frame head % x, len %d", enc[:9], len(enc))
	}
	got, err := Decode(enc)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, arr) {
		t.Fatal("round trip mismatch")
	}
}
