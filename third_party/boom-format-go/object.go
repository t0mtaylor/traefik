package boom

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
)

// Object is an order-preserving JSON object.
//
// Go's `map[string]interface{}` deliberately randomises iteration order, so an
// encoder that ranges over one emits object keys in a different order on every
// run: twenty `boom-encode` runs over pact/fixtures/small.json produced twenty
// distinct md5s. Nothing caught it, because the PACT matrix and
// ci/wire-contract.mjs both compare the decoded VALUE and treat key order as
// outside the contract. BOOM Micro's acceptance criterion is byte identity
// across implementations, and Caddy plus five Go proxies serve Go-encoded BOOM
// to real clients, so a non-reproducible encoder is not acceptable.
//
// Object stores the wire order in a parallel key/value pair of slices and keeps
// a key -> position index alongside. The index is what makes it a drop-in for
// the map: encodeTable and encodeColumnar look up every column key once per
// row, so a plain []KeyValue would have turned those into O(rows x cols^2).
//
// Key order is the SOURCE DOCUMENT order: ParseJSON appends as it parses, the
// decoder appends as it reads the wire, and Set appends on first sight of a
// key. A value written twice keeps its first position and takes the last value,
// which is what JSON.parse does.
//
// The zero Object is ready to use.
type Object struct {
	keys  []string
	vals  []interface{}
	index map[string]int
}

// NewObject returns an empty Object.
func NewObject() *Object { return &Object{} }

// NewObjectSize returns an empty Object pre-sized for n entries.
func NewObjectSize(n int) *Object {
	if n < 0 {
		n = 0
	}
	return &Object{
		keys:  make([]string, 0, n),
		vals:  make([]interface{}, 0, n),
		index: make(map[string]int, n),
	}
}

// ObjectFromMap converts a plain map to an Object.
//
// A Go map carries no order, so there is nothing to recover: keys are SORTED,
// which is deterministic rather than randomised. Use ParseJSON (or build the
// Object directly) when the document order matters.
func ObjectFromMap(m map[string]interface{}) *Object {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	o := NewObjectSize(len(keys))
	for _, k := range keys {
		o.Set(k, m[k])
	}
	return o
}

// Len returns the number of entries.
func (o *Object) Len() int {
	if o == nil {
		return 0
	}
	return len(o.keys)
}

// Set stores val under key. A new key is appended; an existing key keeps its
// position and takes the new value. Returns o so calls can be chained.
func (o *Object) Set(key string, val interface{}) *Object {
	if o.index == nil {
		o.index = make(map[string]int, len(o.keys)+4)
		for i, k := range o.keys {
			o.index[k] = i
		}
	}
	if i, ok := o.index[key]; ok {
		o.vals[i] = val
		return o
	}
	o.index[key] = len(o.keys)
	o.keys = append(o.keys, key)
	o.vals = append(o.vals, val)
	return o
}

// Get returns the value stored under key and whether it was present.
func (o *Object) Get(key string) (interface{}, bool) {
	if o == nil || o.index == nil {
		return nil, false
	}
	i, ok := o.index[key]
	if !ok {
		return nil, false
	}
	return o.vals[i], true
}

// Value returns the value stored under key, or nil if absent. It cannot tell a
// missing key from a stored null; use Get for that.
func (o *Object) Value(key string) interface{} {
	v, _ := o.Get(key)
	return v
}

// Has reports whether key is present.
func (o *Object) Has(key string) bool {
	_, ok := o.Get(key)
	return ok
}

// Delete removes key, preserving the order of the remaining entries. It
// reports whether the key was present.
func (o *Object) Delete(key string) bool {
	if o == nil || o.index == nil {
		return false
	}
	i, ok := o.index[key]
	if !ok {
		return false
	}
	o.keys = append(o.keys[:i], o.keys[i+1:]...)
	o.vals = append(o.vals[:i], o.vals[i+1:]...)
	delete(o.index, key)
	for j := i; j < len(o.keys); j++ {
		o.index[o.keys[j]] = j
	}
	return true
}

// Keys returns a copy of the keys in wire order.
func (o *Object) Keys() []string {
	if o == nil {
		return nil
	}
	out := make([]string, len(o.keys))
	copy(out, o.keys)
	return out
}

// At returns the i'th key and value in wire order. It panics when i is out of
// range, like a slice index.
func (o *Object) At(i int) (string, interface{}) {
	return o.keys[i], o.vals[i]
}

// Map returns a plain map with the same entries. Order is lost; nested Objects
// are NOT converted (use MapDeep for that).
func (o *Object) Map() map[string]interface{} {
	if o == nil {
		return nil
	}
	m := make(map[string]interface{}, len(o.keys))
	for i, k := range o.keys {
		m[k] = o.vals[i]
	}
	return m
}

// MapDeep returns a plain map with every nested Object (including those inside
// arrays) converted too. Order is lost throughout.
func (o *Object) MapDeep() map[string]interface{} {
	if o == nil {
		return nil
	}
	m := make(map[string]interface{}, len(o.keys))
	for i, k := range o.keys {
		m[k] = toPlainValue(o.vals[i])
	}
	return m
}

func toPlainValue(v interface{}) interface{} {
	switch t := v.(type) {
	case *Object:
		return t.MapDeep()
	case Object:
		return t.MapDeep()
	case []interface{}:
		out := make([]interface{}, len(t))
		for i, item := range t {
			out[i] = toPlainValue(item)
		}
		return out
	default:
		return v
	}
}

// MarshalJSON writes the object in wire order.
//
// Escaping matches encoding/json's default (HTML characters escaped), so
// output stays byte-comparable with json.Marshal of the equivalent map apart
// from key order.
//
// The receiver is a VALUE on purpose: with a pointer receiver a bare Object
// sitting in an interface would not satisfy json.Marshaler, and encoding/json
// would silently emit {} for it (every field is unexported). A nil *Object
// still marshals as null - encoding/json special-cases a nil pointer before
// calling the method.
func (o Object) MarshalJSON() ([]byte, error) {
	var buf bytes.Buffer
	buf.WriteByte('{')
	for i, k := range o.keys {
		if i > 0 {
			buf.WriteByte(',')
		}
		kb, err := json.Marshal(k)
		if err != nil {
			return nil, err
		}
		buf.Write(kb)
		buf.WriteByte(':')
		vb, err := json.Marshal(o.vals[i])
		if err != nil {
			return nil, err
		}
		buf.Write(vb)
	}
	buf.WriteByte('}')
	return buf.Bytes(), nil
}

// UnmarshalJSON parses a JSON object, preserving key order.
//
// A JSON null leaves the receiver untouched, which is the convention
// encoding/json documents for Unmarshaler implementations.
func (o *Object) UnmarshalJSON(data []byte) error {
	if string(bytes.TrimSpace(data)) == "null" {
		return nil
	}
	v, err := ParseJSON(data)
	if err != nil {
		return err
	}
	parsed, ok := v.(*Object)
	if !ok {
		return fmt.Errorf("boom: cannot unmarshal %T into boom.Object", v)
	}
	*o = *parsed
	return nil
}

// ErrJSONTooDeep is returned by ParseJSON for documents nested past
// maxJSONParseDepth. The recursive descent below would otherwise be able to
// exhaust the goroutine stack on hostile input.
var ErrJSONTooDeep = errors.New("boom: JSON nesting too deep")

// maxJSONParseDepth is well below encoding/json's own 10000-deep limit, and far
// above anything the encoder will accept: Options.MaxDepth defaults to 64, so a
// document that trips this guard could never have been encoded anyway.
const maxJSONParseDepth = 1000

// ParseJSON parses JSON text into the value tree the encoder accepts, with
// objects as *Object so key order survives.
//
// Types match encoding/json's interface{} decoding exactly - float64 for every
// number, string, bool, nil, []interface{} - so it is a drop-in for
// json.Unmarshal(data, &v) apart from objects being *Object rather than
// map[string]interface{}.
func ParseJSON(data []byte) (interface{}, error) {
	return parseJSONOrdered(data, false)
}

// parseJSONOrdered is ParseJSON with control over number typing. With
// useNumber set, numbers come back as json.Number so a caller can type them by
// their literal the way the C++ parser does (see ParseJSONForBinaryObject).
func parseJSONOrdered(data []byte, useNumber bool) (interface{}, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	if useNumber {
		dec.UseNumber()
	}
	v, err := parseJSONValue(dec, 0)
	if err != nil {
		return nil, err
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, fmt.Errorf("boom: trailing data after JSON value")
	}
	return v, nil
}

func parseJSONValue(dec *json.Decoder, depth int) (interface{}, error) {
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	return parseJSONToken(dec, tok, depth)
}

func parseJSONToken(dec *json.Decoder, tok json.Token, depth int) (interface{}, error) {
	delim, isDelim := tok.(json.Delim)
	if !isDelim {
		// string, float64, bool, or nil - already the value we want.
		return tok, nil
	}
	if depth >= maxJSONParseDepth {
		return nil, ErrJSONTooDeep
	}

	switch delim {
	case '{':
		obj := NewObject()
		for dec.More() {
			keyTok, err := dec.Token()
			if err != nil {
				return nil, err
			}
			key, ok := keyTok.(string)
			if !ok {
				return nil, fmt.Errorf("boom: object key is not a string: %v", keyTok)
			}
			val, err := parseJSONValue(dec, depth+1)
			if err != nil {
				return nil, err
			}
			obj.Set(key, val)
		}
		if _, err := dec.Token(); err != nil { // closing '}'
			return nil, err
		}
		return obj, nil

	case '[':
		arr := []interface{}{}
		for dec.More() {
			val, err := parseJSONValue(dec, depth+1)
			if err != nil {
				return nil, err
			}
			arr = append(arr, val)
		}
		if _, err := dec.Token(); err != nil { // closing ']'
			return nil, err
		}
		return arr, nil
	}

	return nil, fmt.Errorf("boom: unexpected JSON delimiter %q", delim)
}

// objRef is a zero-allocation read accessor over whichever object
// representation the caller handed the encoder. Keeping it a value type means
// the hot column loops in encodeTable/encodeColumnar do a type switch once per
// row instead of allocating a wrapper.
//
// OrderedObject ([]KeyValue, from the LLM encoder) is deliberately NOT accepted
// here: it has no index, so admitting it to the table path would make column
// lookups O(cols) per cell. Such arrays fall back to per-object encoding, which
// is correct and still deterministic.
type objRef struct {
	o *Object
	m map[string]interface{}
}

func asObjRef(v interface{}) (objRef, bool) {
	switch t := v.(type) {
	case *Object:
		if t == nil {
			return objRef{}, false
		}
		return objRef{o: t}, true
	case Object:
		return objRef{o: &t}, true
	case map[string]interface{}:
		return objRef{m: t}, true
	default:
		return objRef{}, false
	}
}

func (r objRef) len() int {
	if r.o != nil {
		return r.o.Len()
	}
	return len(r.m)
}

func (r objRef) has(key string) bool {
	if r.o != nil {
		return r.o.Has(key)
	}
	_, ok := r.m[key]
	return ok
}

func (r objRef) get(key string) interface{} {
	if r.o != nil {
		return r.o.Value(key)
	}
	return r.m[key]
}

// orderedKeys returns the keys in the order they must go on the wire: document
// order for an Object, sorted for a map (which has none).
func (r objRef) orderedKeys() []string {
	if r.o != nil {
		return r.o.keys
	}
	keys := make([]string, 0, len(r.m))
	for k := range r.m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// objBuilder is the decode-side counterpart: it fills either an *Object (wire
// order preserved) or a plain map, chosen once per decode.
type objBuilder struct {
	o *Object
	m map[string]interface{}
}

// maxObjectPrealloc caps the capacity hint taken from a wire-supplied entry
// count. The count is attacker-controlled, so a corrupt varint must not turn
// straight into a huge allocation; both containers grow on demand anyway.
const maxObjectPrealloc = 1024

func newObjBuilder(ordered bool, size int) objBuilder {
	if size < 0 || size > maxObjectPrealloc {
		size = maxObjectPrealloc
	}
	if ordered {
		return objBuilder{o: NewObjectSize(size)}
	}
	return objBuilder{m: make(map[string]interface{}, size)}
}

func (b objBuilder) set(key string, val interface{}) {
	if b.o != nil {
		b.o.Set(key, val)
		return
	}
	b.m[key] = val
}

func (b objBuilder) value() interface{} {
	if b.o != nil {
		return b.o
	}
	return b.m
}

// orderedObjectsToKeyValues rewrites every *Object / Object in a value tree
// into OrderedObject ([]KeyValue), leaving everything else untouched, and
// reports whether anything changed.
//
// It exists so the LLM encoder - which already has a full ordered path built on
// OrderedObject - accepts trees that came out of ParseJSON or DecodeOrdered.
// Nothing is rebuilt when there is nothing to convert, so callers that never
// touch Object pay one type switch per node and no allocation.
func orderedObjectsToKeyValues(v interface{}) (interface{}, bool) {
	switch t := v.(type) {
	case *Object:
		if t == nil {
			return nil, true
		}
		return objectToKeyValues(t), true

	case Object:
		return objectToKeyValues(&t), true

	case []interface{}:
		var out []interface{}
		for i, item := range t {
			conv, changed := orderedObjectsToKeyValues(item)
			if !changed {
				continue
			}
			if out == nil {
				out = make([]interface{}, len(t))
				copy(out, t)
			}
			out[i] = conv
		}
		if out == nil {
			return t, false
		}
		return out, true

	case []KeyValue:
		var out []KeyValue
		for i, kv := range t {
			conv, changed := orderedObjectsToKeyValues(kv.Value)
			if !changed {
				continue
			}
			if out == nil {
				out = make([]KeyValue, len(t))
				copy(out, t)
			}
			out[i].Value = conv
		}
		if out == nil {
			return t, false
		}
		return out, true

	case map[string]interface{}:
		var out map[string]interface{}
		for k, item := range t {
			conv, changed := orderedObjectsToKeyValues(item)
			if !changed {
				continue
			}
			if out == nil {
				out = make(map[string]interface{}, len(t))
				for k2, v2 := range t {
					out[k2] = v2
				}
			}
			out[k] = conv
		}
		if out == nil {
			return t, false
		}
		return out, true

	default:
		return v, false
	}
}

func objectToKeyValues(o *Object) OrderedObject {
	kvs := make(OrderedObject, len(o.keys))
	for i, k := range o.keys {
		val, _ := orderedObjectsToKeyValues(o.vals[i])
		kvs[i] = KeyValue{Key: k, Value: val}
	}
	return kvs
}
