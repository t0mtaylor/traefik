package boom

// Binary Object STRUCTURAL vectors (pact/bo-structural-vectors, main 33a7a1c6): 13 modes (TABLE,
// COLUMNAR typed / RLE / generic, packed 0x80-0x86, TABLE NESTED_OBJECT / NESTED_TABLE columns) x
// 5 contexts (root, object value, array element, TABLE cell, COLUMNAR cell). Every frame must decode
// to its `json` through both Binary Object entry points (Decode, DecodeOrdered). A red frame is a
// missing mode on one decoder path: a round-trip matrix never reaches them.

import (
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestBoStructuralVectors(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "pact", "bo-structural-vectors", "vectors.json"))
	if err != nil {
		t.Fatalf("read vectors: %v", err)
	}
	var doc struct {
		Vectors []struct {
			Name  string `json:"name"`
			Frame string `json:"frame"`
			JSON  string `json:"json"`
		} `json:"vectors"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatalf("parse vectors: %v", err)
	}
	if len(doc.Vectors) == 0 {
		t.Fatal("no structural vectors")
	}
	for _, d := range boHostileDecoders {
		var fails []string
		for _, v := range doc.Vectors {
			frame, err := hex.DecodeString(v.Frame)
			if err != nil {
				t.Fatalf("%s: hex: %v", v.Name, err)
			}
			var want interface{}
			if err := json.Unmarshal([]byte(v.JSON), &want); err != nil {
				t.Fatalf("%s: want json: %v", v.Name, err)
			}
			out, err := decodeNoPanic(t, d.fn, d.name+"/"+v.Name, frame)
			if err != nil {
				fails = append(fails, v.Name+": refused: "+err.Error())
				continue
			}
			if got := normalise(t, out); !reflect.DeepEqual(got, want) {
				b, _ := json.Marshal(got)
				fails = append(fails, v.Name+": WRONG VALUE "+string(b))
			}
		}
		if len(fails) > 0 {
			t.Errorf("%s: %d of %d structural frames failed:\n%s", d.name, len(fails), len(doc.Vectors), strings.Join(fails, "\n"))
		}
	}
}
