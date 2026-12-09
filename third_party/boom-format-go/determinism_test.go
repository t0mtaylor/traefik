package boom

import (
	"crypto/sha256"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// pactFixtureDir and readPactFixture live in http_testutil_test.go.

const boomGeneratedDir = "../../pact/boom-generated"

// determinismRuns is the N in "N encodes of the same input -> 1 distinct hash".
// Twenty is enough that a randomised map iteration order cannot plausibly
// coincide: before the fix, 20 runs over small.json gave 20 distinct hashes.
const determinismRuns = 20

func encodeFixture(t *testing.T, name string) []byte {
	t.Helper()
	raw := readPactFixture(t, name)
	v, err := ParseJSON(raw)
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	// cmd/interop-encode unwraps a top-level "fixtures" key; mirror it so the
	// test encodes exactly what boom-encode encodes.
	if o, ok := v.(*Object); ok {
		if fixtures, has := o.Get("fixtures"); has {
			v = fixtures
		}
	}
	opts := DefaultOptions()
	opts.ForCompression = false
	enc, err := NewEncoderWithOptions(opts).Encode(v)
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	out := make([]byte, len(enc))
	copy(out, enc)
	return out
}

// TestEncodeIsDeterministic is the regression test for the whole change: the
// encoder used to range over map[string]interface{}, whose iteration order Go
// randomises, so it produced a different byte sequence on every run.
func TestEncodeIsDeterministic(t *testing.T) {
	for _, name := range []string{"small.json", "test-data.json", "medium.json", "tabular.json", "large.json", "edge-cases.json"} {
		t.Run(name, func(t *testing.T) {
			seen := map[[32]byte]bool{}
			var first []byte
			for i := 0; i < determinismRuns; i++ {
				enc := encodeFixture(t, name)
				if first == nil {
					first = enc
				}
				seen[sha256.Sum256(enc)] = true
			}
			if len(seen) != 1 {
				t.Fatalf("%d encodes produced %d distinct byte sequences, want 1", determinismRuns, len(seen))
			}
		})
	}
}

// TestEncodeFromMapIsDeterministic covers the other input shape. A Go map has
// no order to preserve, so the encoder sorts its keys: that is deterministic
// even though it is not the document order.
func TestEncodeFromMapIsDeterministic(t *testing.T) {
	m := map[string]interface{}{
		"zebra": 1, "alpha": "a", "mid": []interface{}{1, 2, 3, 4},
		"nested": map[string]interface{}{"q": true, "b": nil, "a": 1.5},
	}
	seen := map[[32]byte]bool{}
	for i := 0; i < determinismRuns; i++ {
		enc, err := Encode(m)
		if err != nil {
			t.Fatal(err)
		}
		seen[sha256.Sum256(enc)] = true
	}
	if len(seen) != 1 {
		t.Fatalf("%d map encodes produced %d distinct byte sequences, want 1", determinismRuns, len(seen))
	}

	// ...and the sorted order is what actually reaches the wire.
	enc, err := Encode(m)
	if err != nil {
		t.Fatal(err)
	}
	v, err := DecodeOrdered(enc)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"alpha", "mid", "nested", "zebra"}
	if got := v.(*Object).Keys(); !reflect.DeepEqual(got, want) {
		t.Fatalf("map key order on the wire = %v, want sorted %v", got, want)
	}
}

// TestEncodeKeyOrderIsDocumentOrder pins the rule that key order on the wire is
// the source document order, not alphabetical and not insertion-random.
func TestEncodeKeyOrderIsDocumentOrder(t *testing.T) {
	src := []byte(`{"zebra":1,"alpha":2,"middle":{"z":1,"a":2},"list":[{"b":1,"a":2},{"a":3,"b":4}]}`)
	v, err := ParseJSON(src)
	if err != nil {
		t.Fatal(err)
	}
	enc, err := Encode(v)
	if err != nil {
		t.Fatal(err)
	}
	back, err := DecodeOrdered(enc)
	if err != nil {
		t.Fatal(err)
	}
	obj := back.(*Object)
	if got, want := obj.Keys(), []string{"zebra", "alpha", "middle", "list"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("top-level order = %v, want %v", got, want)
	}
	if got, want := obj.Value("middle").(*Object).Keys(), []string{"z", "a"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("nested order = %v, want %v", got, want)
	}
	// Row 1 declares its keys the other way round from row 0. Until 2026-11-16 this
	// test asserted the BUG: the array was table-encoded with row 0's column order
	// and row 1 came back as [b a], "matching the JS reference". That reordering is
	// a silent round-trip change (49 real npm api-json files failed the bench's
	// value check on it) and the JS reference was fixed the same day, so rows that
	// share a key SET but not an ORDER are no longer tabled and each keeps its own
	// document order - which is what this test's name always claimed.
	rows := obj.Value("list").([]interface{})
	for i, want := range [][]string{{"b", "a"}, {"a", "b"}} {
		if got := rows[i].(*Object).Keys(); !reflect.DeepEqual(got, want) {
			t.Fatalf("row %d order = %v, want its own document order %v", i, got, want)
		}
	}
}

// TestDecodeOrderedReEncodesIdentically is the round-trip that byte identity
// actually depends on: decode -> encode must reproduce the input exactly.
func TestDecodeOrderedReEncodesIdentically(t *testing.T) {
	for _, name := range []string{"small.json", "test-data.json", "medium.json", "tabular.json", "edge-cases.json"} {
		t.Run(name, func(t *testing.T) {
			enc := encodeFixture(t, name)
			v, err := DecodeOrdered(enc)
			if err != nil {
				t.Fatal(err)
			}
			re, err := Encode(v)
			if err != nil {
				t.Fatal(err)
			}
			if string(re) != string(enc) {
				t.Fatalf("re-encode differs: %d B vs %d B", len(re), len(enc))
			}
		})
	}
}

// TestDecodeOrderedMatchesDecode: the ordered tree must carry exactly the
// values the map decoder produces. Order is extra information, never different
// information.
func TestDecodeOrderedMatchesDecode(t *testing.T) {
	for _, name := range []string{"small.json", "test-data.json", "medium.json", "tabular.json", "edge-cases.json"} {
		enc := encodeFixture(t, name)
		plain, err := Decode(enc)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		ordered, err := DecodeOrdered(enc)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if !reflect.DeepEqual(plain, toPlainValue(ordered)) {
			t.Fatalf("%s: ordered decode does not carry the same values", name)
		}
	}
}

// TestDecodeCommittedArtifacts decodes every committed PACT artifact with both
// decoders. These are the bytes the other fifteen implementations wrote.
func TestDecodeCommittedArtifacts(t *testing.T) {
	files, err := filepath.Glob(filepath.Join(boomGeneratedDir, "*.boom"))
	if err != nil || len(files) == 0 {
		t.Skipf("pact/boom-generated not available (%v)", err)
	}
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			t.Fatalf("%s: %v", f, err)
		}
		plain, err := Decode(data)
		if err != nil {
			t.Fatalf("%s: Decode: %v", filepath.Base(f), err)
		}
		ordered, err := DecodeOrdered(data)
		if err != nil {
			t.Fatalf("%s: DecodeOrdered: %v", filepath.Base(f), err)
		}
		if !reflect.DeepEqual(plain, toPlainValue(ordered)) {
			t.Fatalf("%s: ordered and plain decode disagree", filepath.Base(f))
		}
		if _, err := json.Marshal(ordered); err != nil {
			t.Fatalf("%s: json.Marshal of ordered tree: %v", filepath.Base(f), err)
		}
	}
	t.Logf("decoded %d committed artifacts with both decoders", len(files))
}

func TestParseJSONPreservesOrderAndTypes(t *testing.T) {
	v, err := ParseJSON([]byte(`{"b":1,"a":"x","c":[true,null,2.5],"d":{"z":1,"y":2}}`))
	if err != nil {
		t.Fatal(err)
	}
	o, ok := v.(*Object)
	if !ok {
		t.Fatalf("got %T, want *Object", v)
	}
	if got, want := o.Keys(), []string{"b", "a", "c", "d"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("keys = %v, want %v", got, want)
	}
	// Number typing matches encoding/json's interface{} decoding: everything float64.
	if _, ok := o.Value("b").(float64); !ok {
		t.Fatalf("b = %T, want float64", o.Value("b"))
	}
	arr := o.Value("c").([]interface{})
	if arr[0] != true || arr[1] != nil || arr[2].(float64) != 2.5 {
		t.Fatalf("array = %v", arr)
	}
	if got, want := o.Value("d").(*Object).Keys(), []string{"z", "y"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("nested keys = %v, want %v", got, want)
	}
}

func TestParseJSONRejectsBadInput(t *testing.T) {
	for _, bad := range []string{`{"a":1} {"b":2}`, `{`, `{"a":}`, `[1,2`, ``} {
		if _, err := ParseJSON([]byte(bad)); err == nil {
			t.Fatalf("ParseJSON(%q) accepted invalid input", bad)
		}
	}
	// Deeply nested input must be refused rather than exhausting the stack.
	deep := strings.Repeat("[", maxJSONParseDepth+2) + strings.Repeat("]", maxJSONParseDepth+2)
	if _, err := ParseJSON([]byte(deep)); err != ErrJSONTooDeep {
		t.Fatalf("deep nesting error = %v, want ErrJSONTooDeep", err)
	}
}

// TestParseJSONDuplicateKeys: last value wins, first position kept - the same
// thing JSON.parse does.
func TestParseJSONDuplicateKeys(t *testing.T) {
	v, err := ParseJSON([]byte(`{"a":1,"b":2,"a":3}`))
	if err != nil {
		t.Fatal(err)
	}
	o := v.(*Object)
	if got, want := o.Keys(), []string{"a", "b"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("keys = %v, want %v", got, want)
	}
	if o.Value("a").(float64) != 3 {
		t.Fatalf("a = %v, want the last value 3", o.Value("a"))
	}
}

func TestObjectSemantics(t *testing.T) {
	var o Object // zero value must be usable
	o.Set("a", 1).Set("b", 2).Set("c", 3)
	if o.Len() != 3 {
		t.Fatalf("Len = %d", o.Len())
	}
	o.Set("b", 22) // overwrite keeps position
	if got, want := o.Keys(), []string{"a", "b", "c"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("keys = %v, want %v", got, want)
	}
	if o.Value("b") != 22 {
		t.Fatalf("b = %v", o.Value("b"))
	}
	if _, ok := o.Get("nope"); ok {
		t.Fatal("Get reported a missing key as present")
	}
	if !o.Has("c") || o.Has("nope") {
		t.Fatal("Has is wrong")
	}
	if k, v := o.At(0); k != "a" || v != 1 {
		t.Fatalf("At(0) = %q %v", k, v)
	}
	if !o.Delete("b") || o.Delete("b") {
		t.Fatal("Delete is wrong")
	}
	if got, want := o.Keys(), []string{"a", "c"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("after delete keys = %v, want %v", got, want)
	}
	// index must still be correct after the shift
	if v, ok := o.Get("c"); !ok || v != 3 {
		t.Fatalf("c after delete = %v %v", v, ok)
	}
	if !reflect.DeepEqual(o.Map(), map[string]interface{}{"a": 1, "c": 3}) {
		t.Fatalf("Map = %v", o.Map())
	}

	// Keys() must be a copy: mutating it cannot corrupt the object.
	ks := o.Set("d", 4).Keys()
	ks[0] = "clobbered"
	if k, _ := o.At(0); k != "a" {
		t.Fatal("Keys() handed out the internal slice")
	}

	// A nil *Object behaves like an empty one for reads.
	var nilObj *Object
	if nilObj.Len() != 0 || nilObj.Has("x") || nilObj.Keys() != nil || nilObj.Map() != nil {
		t.Fatal("nil *Object reads are not safe")
	}
}

func TestObjectJSONRoundTrip(t *testing.T) {
	src := `{"b":1,"a":"<x>&","c":[1,{"z":true,"y":null}],"d":{}}`
	v, err := ParseJSON([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	out, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	// Key order preserved; HTML escaping matches encoding/json's default so the
	// text stays comparable with json.Marshal of the equivalent map.
	want := `{"b":1,"a":"\u003cx\u003e\u0026","c":[1,{"z":true,"y":null}],"d":{}}`
	if string(out) != want {
		t.Fatalf("Marshal =\n  %s\nwant\n  %s", out, want)
	}

	var back Object
	if err := json.Unmarshal(out, &back); err != nil {
		t.Fatal(err)
	}
	if got, want := back.Keys(), []string{"b", "a", "c", "d"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("unmarshalled keys = %v, want %v", got, want)
	}

	var nilObj *Object
	if b, err := json.Marshal(nilObj); err != nil || string(b) != "null" {
		t.Fatalf("nil *Object marshals to %s (%v), want null", b, err)
	}

	// A JSON null must leave the receiver untouched (encoding/json's documented
	// convention for Unmarshaler), not error and not blank the object.
	keep := NewObject().Set("kept", 1)
	if err := keep.UnmarshalJSON([]byte("null")); err != nil {
		t.Fatalf("null into Object: %v", err)
	}
	if keep.Len() != 1 || keep.Value("kept") != 1 {
		t.Fatalf("null wiped the object: %v", keep.Map())
	}
	if err := keep.UnmarshalJSON([]byte(`[1,2]`)); err == nil {
		t.Fatal("array unmarshalled into an Object without error")
	}
}

func TestObjectFromMapSorts(t *testing.T) {
	o := ObjectFromMap(map[string]interface{}{"z": 1, "a": 2, "m": 3})
	if got, want := o.Keys(), []string{"a", "m", "z"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("keys = %v, want %v", got, want)
	}
}

// TestEncodeAcceptsAllObjectShapes: *Object, Object and OrderedObject
// ([]KeyValue, the LLM encoder's shape) must all encode, and all three must
// agree with the map form once key order is normalised.
func TestEncodeAcceptsAllObjectShapes(t *testing.T) {
	ptr := NewObject().Set("a", "x").Set("b", int64(2))
	val := *ptr
	kvs := OrderedObject{{Key: "a", Value: "x"}, {Key: "b", Value: int64(2)}}

	var encs [][]byte
	for _, in := range []interface{}{ptr, val, kvs} {
		enc, err := Encode(in)
		if err != nil {
			t.Fatalf("%T: %v", in, err)
		}
		cp := make([]byte, len(enc))
		copy(cp, enc)
		encs = append(encs, cp)
	}
	for i := 1; i < len(encs); i++ {
		if string(encs[i]) != string(encs[0]) {
			t.Fatalf("object shape %d encodes differently from *Object", i)
		}
	}
	got, err := Decode(encs[0])
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, map[string]interface{}{"a": "x", "b": int64(2)}) {
		t.Fatalf("decoded = %#v", got)
	}
}

// TestColumnarOrderedRoundTrip exercises the COLUMNAR path (ForCompression),
// which reads every column key once per row through the same accessor.
func TestColumnarOrderedRoundTrip(t *testing.T) {
	rows := []interface{}{}
	for i := 0; i < 8; i++ {
		rows = append(rows, NewObject().
			Set("id", int64(i)).
			Set("name", "row").
			Set("ok", i%2 == 0).
			Set("score", float64(i)+0.5))
	}
	in := NewObject().Set("rows", rows)
	enc, err := EncodeForCompression(in)
	if err != nil {
		t.Fatal(err)
	}
	back, err := DecodeOrdered(enc)
	if err != nil {
		t.Fatal(err)
	}
	out := back.(*Object).Value("rows").([]interface{})
	if len(out) != 8 {
		t.Fatalf("rows = %d", len(out))
	}
	for i, r := range out {
		o := r.(*Object)
		if got, want := o.Keys(), []string{"id", "name", "ok", "score"}; !reflect.DeepEqual(got, want) {
			t.Fatalf("row %d keys = %v, want %v", i, got, want)
		}
		if o.Value("id").(int64) != int64(i) || o.Value("name").(string) != "row" ||
			o.Value("ok").(bool) != (i%2 == 0) || o.Value("score").(float64) != float64(i)+0.5 {
			t.Fatalf("row %d = %v", i, o.Map())
		}
	}
}

// TestLLMEncoderAcceptsOrderedObjects: a tree from ParseJSON / DecodeOrdered
// must work with the LLM encoder too, and its keys must come out in document
// order (what the JS reference does) rather than sorted.
func TestLLMEncoderAcceptsOrderedObjects(t *testing.T) {
	v, err := ParseJSON([]byte(`{"zebra":1,"alpha":2}`))
	if err != nil {
		t.Fatal(err)
	}
	got := StringifyLLM(v, &LLMOptions{Compact: true})
	if !strings.Contains(got, "zebra") || !strings.Contains(got, "alpha") {
		t.Fatalf("LLM output lost keys: %q", got)
	}
	if strings.Index(got, "zebra") > strings.Index(got, "alpha") {
		t.Fatalf("LLM output sorted the keys instead of keeping document order: %q", got)
	}

	// The map form still sorts, and both round-trip to the same value.
	back, err := ParseLLM(got)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]interface{}{"zebra": float64(1), "alpha": float64(2)}
	if !reflect.DeepEqual(toPlainValue(back), want) {
		t.Fatalf("round trip = %#v, want %#v", toPlainValue(back), want)
	}
}

// TestOrderedObjectsToKeyValuesLeavesPlainTreesAlone: the normaliser must not
// rebuild a tree that contains no Object.
func TestOrderedObjectsToKeyValuesLeavesPlainTreesAlone(t *testing.T) {
	in := []interface{}{
		map[string]interface{}{"a": 1},
		OrderedObject{{Key: "b", Value: 2}},
		"x", 1.5, nil, true,
	}
	out, changed := orderedObjectsToKeyValues(in)
	if changed {
		t.Fatal("plain tree reported as changed")
	}
	if &out.([]interface{})[0] != &in[0] {
		t.Fatal("plain tree was rebuilt")
	}
}

// TestObjectValueMarshalsCorrectly: a bare Object (not a pointer) sitting in an
// interface must still marshal as an object. With a pointer-receiver
// MarshalJSON, encoding/json would silently emit {} - every field is
// unexported.
func TestObjectValueMarshalsCorrectly(t *testing.T) {
	o := *NewObject().Set("b", 1).Set("a", 2)

	b, err := json.Marshal(o)
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != `{"b":1,"a":2}` {
		t.Fatalf("Object value marshalled as %s", b)
	}

	b, err = json.Marshal(&o)
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != `{"b":1,"a":2}` {
		t.Fatalf("*Object marshalled as %s", b)
	}

	// nested in a slice and a map
	b, err = json.Marshal([]interface{}{o, &o})
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != `[{"b":1,"a":2},{"b":1,"a":2}]` {
		t.Fatalf("nested marshalled as %s", b)
	}

	var nilObj *Object
	if b, err := json.Marshal(nilObj); err != nil || string(b) != "null" {
		t.Fatalf("nil *Object marshalled as %s (%v)", b, err)
	}
	if b, err := json.Marshal(map[string]interface{}{"k": nilObj}); err != nil || string(b) != `{"k":null}` {
		t.Fatalf("nested nil *Object marshalled as %s (%v)", b, err)
	}

	// Object value must also encode to BOOM identically to the pointer form.
	e1, err := Encode(o)
	if err != nil {
		t.Fatal(err)
	}
	c1 := append([]byte(nil), e1...)
	e2, err := Encode(&o)
	if err != nil {
		t.Fatal(err)
	}
	if string(c1) != string(e2) {
		t.Fatal("Object value and *Object encode differently")
	}
}

// TestOrderedObjectsToKeyValuesRebuildsContainers covers the branches where an
// Object is nested inside a map, a slice, or an OrderedObject: each container
// must be rebuilt with the converted child and the original left untouched.
func TestOrderedObjectsToKeyValuesRebuildsContainers(t *testing.T) {
	inner := NewObject().Set("b", 1).Set("a", 2)

	t.Run("in map", func(t *testing.T) {
		in := map[string]interface{}{"k": inner, "plain": 7}
		out, changed := orderedObjectsToKeyValues(in)
		if !changed {
			t.Fatal("not reported as changed")
		}
		m := out.(map[string]interface{})
		if _, ok := m["k"].(OrderedObject); !ok {
			t.Fatalf("map value is %T, want OrderedObject", m["k"])
		}
		if m["plain"] != 7 {
			t.Fatalf("untouched sibling changed: %v", m["plain"])
		}
		if _, ok := in["k"].(*Object); !ok {
			t.Fatal("the input map was mutated")
		}
	})

	t.Run("in slice", func(t *testing.T) {
		in := []interface{}{"x", inner}
		out, changed := orderedObjectsToKeyValues(in)
		if !changed {
			t.Fatal("not reported as changed")
		}
		s := out.([]interface{})
		if s[0] != "x" {
			t.Fatalf("untouched element changed: %v", s[0])
		}
		kvs, ok := s[1].(OrderedObject)
		if !ok {
			t.Fatalf("slice element is %T, want OrderedObject", s[1])
		}
		if kvs[0].Key != "b" || kvs[1].Key != "a" {
			t.Fatalf("order lost: %v", kvs)
		}
		if _, ok := in[1].(*Object); !ok {
			t.Fatal("the input slice was mutated")
		}
	})

	t.Run("in OrderedObject", func(t *testing.T) {
		in := OrderedObject{{Key: "keep", Value: 1}, {Key: "nested", Value: inner}}
		out, changed := orderedObjectsToKeyValues(in)
		if !changed {
			t.Fatal("not reported as changed")
		}
		kvs := out.(OrderedObject)
		if kvs[0].Value != 1 {
			t.Fatalf("untouched pair changed: %v", kvs[0])
		}
		if _, ok := kvs[1].Value.(OrderedObject); !ok {
			t.Fatalf("nested value is %T, want OrderedObject", kvs[1].Value)
		}
		if _, ok := in[1].Value.(*Object); !ok {
			t.Fatal("the input OrderedObject was mutated")
		}
	})

	t.Run("nil and value forms", func(t *testing.T) {
		var nilObj *Object
		if v, changed := orderedObjectsToKeyValues(nilObj); !changed || v != nil {
			t.Fatalf("nil *Object -> %v %v, want nil true", v, changed)
		}
		if v, changed := orderedObjectsToKeyValues(*inner); !changed {
			t.Fatalf("Object value -> %v %v, want changed", v, changed)
		}
	})
}
