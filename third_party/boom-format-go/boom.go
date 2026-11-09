// Package boom implements BOOM (Binary Object Optimised Markup) format
// A compact binary serialization format with string interning.
//
// Performance: Faster than encoding/json for both encode and decode
// Size: 40-70% smaller than JSON depending on data patterns
package boom

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sort"
	"sync"
	"unicode/utf8"
)

// Encoder pool for reuse
var encoderPool = sync.Pool{
	New: func() interface{} {
		return NewEncoderWithOptions(DefaultOptions())
	},
}

// Decoder pool for reuse
var decoderPool = sync.Pool{
	New: func() interface{} {
		return NewDecoderWithOptions(DefaultOptions())
	},
}

// Format version constants
const (
	FormatVersion = 1
	// Flags is the byte-5 value for a Binary Object that does NOT use the
	// shared dictionary. Encode() writes FlagBinaryObjectDict instead whenever
	// the dictionary is enabled, so that byte 5 describes what the payload
	// actually contains.
	Flags = 0
)

// Magic bytes: "BOOM"
var magicBytes = []byte{0x42, 0x4F, 0x4F, 0x4D}

// Type markers
const (
	TypeNull    byte = 0x00
	TypeFalse   byte = 0x01
	TypeTrue    byte = 0x02
	TypeInt8    byte = 0x10
	TypeInt16   byte = 0x11
	TypeInt32   byte = 0x12
	TypeInt64   byte = 0x13
	TypeUint8   byte = 0x14
	TypeUint16  byte = 0x15
	TypeUint32  byte = 0x16
	TypeUint64  byte = 0x17
	TypeVarint  byte = 0x18
	TypeSvarint byte = 0x19
	TypeFloat32 byte = 0x20
	TypeFloat64 byte = 0x21
	TypeString  byte = 0x30
	TypeBinary  byte = 0x31
	TypeArray   byte = 0x40
	TypeObject  byte = 0x50
	TypeRef     byte = 0x60
	TypeDictRef byte = 0x61 // Dictionary reference (shared dictionary)
	TypeTable   byte = 0x70

	// Column-major table - all values of each column together for better compression
	TypeColumnar byte = 0x73
	// RLE (Run-Length Encoding) for constant columns - value stored once instead of N times
	TypeRLEConst byte = 0x74

	// Packed array types for efficient storage
	TypePackedInt8    byte = 0x80
	TypePackedInt16   byte = 0x81
	TypePackedInt32   byte = 0x82
	TypePackedFloat32 byte = 0x83
	TypePackedFloat64 byte = 0x84
	TypePackedBool    byte = 0x85
)

// BOOM header flag constants (byte 5 of the 6-byte header)
const (
	FlagBinaryObject byte = 0x00
	// FlagBinaryObjectDict is byte 5 under VERSION 0x01: a Binary Object whose
	// strings may use marker 0x61 DICT_REF into the shared 299-word dictionary
	// (IETF draft s3.3). It has the same numeric value as FlagTextLZ, which is
	// byte 5 under VERSION 0x02 - the pair (version, flag) identifies a format,
	// never the flag alone.
	FlagBinaryObjectDict byte = 0x01
	FlagTextLZ           byte = 0x01
	FlagTextStored       byte = 0x06 // stored/uncompressed text (encoder store guard; NOT 0x02 = Binary LZ)
	FlagHTMLBinary       byte = 0x10
	FlagCSSBinary        byte = 0x11
	FlagJSBinary         byte = 0x12
	FlagTextZlib         byte = 0x03
	FlagQuantumJSON      byte = 0x25
	FlagQuantumBOOM      byte = 0x26
	FlagStreamingLZ      byte = 0x81
)

// Common errors
var (
	ErrInvalidMagic     = errors.New("boom: invalid magic bytes")
	ErrInvalidVersion   = errors.New("boom: unsupported version")
	ErrBufferTooShort   = errors.New("boom: buffer too short")
	ErrUnknownType      = errors.New("boom: unknown type marker")
	ErrInvalidRef       = errors.New("boom: invalid string reference")
	ErrInvalidDictRef   = errors.New("boom: invalid dictionary reference")
	ErrMaxDepthReached  = errors.New("boom: maximum nesting depth exceeded")
	ErrStrictBinaryMode = errors.New("boom: strict binary mode requires BOOM binary format, received non-BOOM data")
	// ErrQuantumUnavailable is returned by Decode for Quantum-wrapped
	// documents (flags 0x25 / 0x26) when the package was built without the
	// `boom_quantum` build tag. See quantum_stub.go / quantum_enabled.go.
	ErrQuantumUnavailable = errors.New("boom: quantum support not built in; rebuild with -tags boom_quantum")
)

// QuantumSupported reports whether this build can decode Quantum-compressed
// BOOM documents (flags 0x25 / 0x26). It is false for the default build and
// true when built with `-tags boom_quantum`.
func QuantumSupported() bool { return quantumBuiltIn }

// BoomDictionaryV1 and dictionaryLookup are defined in dictionary.go
// (auto-generated from dictionary-v1.json)

// Options for encoder/decoder
type Options struct {
	MaxDepth             int
	EnableIntern         bool
	MaxStringLen         int
	MaxArrayLen          int
	ForCompression       bool // Use columnar encoding for uniform object arrays
	UseBuiltInDictionary bool // Use the built-in shared dictionary for string encoding
	StrictBinaryMode     bool // Only accept BOOM binary format (reject JSON/text)
	// OrderedObjects makes the decoder build *Object instead of
	// map[string]interface{}, preserving the key order on the wire. Off by
	// default so Decode keeps returning maps for existing callers; see
	// DecodeOrdered.
	OrderedObjects bool
}

// DefaultOptions returns sensible defaults
func DefaultOptions() Options {
	return Options{
		MaxDepth:             64,
		EnableIntern:         true,
		MaxStringLen:         16 * 1024 * 1024,
		MaxArrayLen:          1000000,
		UseBuiltInDictionary: true,
		StrictBinaryMode:     false,
	}
}

// Encoder encodes Go values to BOOM binary format
type Encoder struct {
	opts        Options
	buf         []byte
	stringTable map[string]int
	stringCount int
	depth       int
	// keyScratch holds one reusable key slice per nesting level, used to sort
	// the keys of a plain map without allocating on every object.
	keyScratch [][]string
}

// NewEncoder creates a new encoder with default options
func NewEncoder() *Encoder {
	return NewEncoderWithOptions(DefaultOptions())
}

// NewEncoderWithOptions creates a new encoder with custom options
func NewEncoderWithOptions(opts Options) *Encoder {
	return &Encoder{
		opts:        opts,
		buf:         make([]byte, 0, 4096),
		stringTable: make(map[string]int),
	}
}

// Encode encodes a value to BOOM binary format
// Performance: Returns buffer slice directly (no copy). Caller must copy if needed
// beyond the next Encode call.
func (e *Encoder) Encode(v interface{}) ([]byte, error) {
	e.buf = e.buf[:0]
	e.stringTable = make(map[string]int)
	e.stringCount = 0
	e.depth = 0

	// Write header. Byte 5 declares whether the shared dictionary is in use:
	// emitting 0x61 DICT_REF markers while declaring 0x00 is a spec violation
	// that only works because decoders are lenient about DICT_REF.
	e.buf = append(e.buf, magicBytes...)
	if e.opts.UseBuiltInDictionary {
		e.buf = append(e.buf, FormatVersion, FlagBinaryObjectDict)
	} else {
		e.buf = append(e.buf, FormatVersion, FlagBinaryObject)
	}

	// Encode value
	if err := e.encodeValue(v); err != nil {
		return nil, err
	}

	// Return buffer slice directly for performance (no copy)
	// Note: Caller must copy if needed beyond the next Encode call
	return e.buf, nil
}

func (e *Encoder) encodeValue(v interface{}) error {
	if v == nil {
		e.buf = append(e.buf, TypeNull)
		return nil
	}

	switch val := v.(type) {
	case bool:
		if val {
			e.buf = append(e.buf, TypeTrue)
		} else {
			e.buf = append(e.buf, TypeFalse)
		}

	case int:
		e.encodeInt(int64(val))
	case int8:
		e.buf = append(e.buf, TypeInt8, byte(val))
	case int16:
		e.buf = append(e.buf, TypeInt16)
		e.buf = binary.LittleEndian.AppendUint16(e.buf, uint16(val))
	case int32:
		e.buf = append(e.buf, TypeInt32)
		e.buf = binary.LittleEndian.AppendUint32(e.buf, uint32(val))
	case int64:
		e.encodeInt(val)

	case uint:
		e.encodeUint(uint64(val))
	case uint8:
		e.buf = append(e.buf, TypeUint8, val)
	case uint16:
		e.buf = append(e.buf, TypeUint16)
		e.buf = binary.LittleEndian.AppendUint16(e.buf, val)
	case uint32:
		e.buf = append(e.buf, TypeUint32)
		e.buf = binary.LittleEndian.AppendUint32(e.buf, val)
	case uint64:
		e.encodeUint(val)

	case float32:
		e.buf = append(e.buf, TypeFloat32)
		e.buf = binary.LittleEndian.AppendUint32(e.buf, math.Float32bits(val))
	case float64:
		e.buf = append(e.buf, TypeFloat64)
		e.buf = binary.LittleEndian.AppendUint64(e.buf, math.Float64bits(val))

	case string:
		e.encodeString(val)

	case []byte:
		e.buf = append(e.buf, TypeBinary)
		e.encodeVarint(uint64(len(val)))
		e.buf = append(e.buf, val...)

	case []interface{}:
		if err := e.encodeArray(val); err != nil {
			return err
		}

	case map[string]interface{}:
		if err := e.encodeMap(val); err != nil {
			return err
		}

	case *Object:
		if err := e.encodeObject(val); err != nil {
			return err
		}

	case Object:
		if err := e.encodeObject(&val); err != nil {
			return err
		}

	case []KeyValue:
		// OrderedObject from the LLM encoder. Ordered, but index-less, so it
		// is encoded straight through rather than joining the table path.
		if err := e.encodeKeyValues(val); err != nil {
			return err
		}

	default:
		return fmt.Errorf("boom: unsupported type %T", v)
	}

	return nil
}

func (e *Encoder) encodeInt(val int64) {
	if val >= -128 && val <= 127 {
		e.buf = append(e.buf, TypeInt8, byte(val))
	} else if val >= -32768 && val <= 32767 {
		e.buf = append(e.buf, TypeInt16)
		e.buf = binary.LittleEndian.AppendUint16(e.buf, uint16(val))
	} else if val >= -2147483648 && val <= 2147483647 {
		e.buf = append(e.buf, TypeInt32)
		e.buf = binary.LittleEndian.AppendUint32(e.buf, uint32(val))
	} else {
		e.buf = append(e.buf, TypeInt64)
		e.buf = binary.LittleEndian.AppendUint64(e.buf, uint64(val))
	}
}

func (e *Encoder) encodeUint(val uint64) {
	if val <= 255 {
		e.buf = append(e.buf, TypeUint8, byte(val))
	} else if val <= 65535 {
		e.buf = append(e.buf, TypeUint16)
		e.buf = binary.LittleEndian.AppendUint16(e.buf, uint16(val))
	} else if val <= 4294967295 {
		e.buf = append(e.buf, TypeUint32)
		e.buf = binary.LittleEndian.AppendUint32(e.buf, uint32(val))
	} else {
		e.buf = append(e.buf, TypeUint64)
		e.buf = binary.LittleEndian.AppendUint64(e.buf, val)
	}
}

func (e *Encoder) encodeVarint(val uint64) {
	for val >= 0x80 {
		e.buf = append(e.buf, byte(val)|0x80)
		val >>= 7
	}
	e.buf = append(e.buf, byte(val))
}

func (e *Encoder) encodeString(s string) {
	// Check built-in dictionary first (highest priority)
	if e.opts.UseBuiltInDictionary {
		if idx, ok := dictionaryLookup[s]; ok {
			e.buf = append(e.buf, TypeDictRef)
			e.encodeVarint(uint64(idx))
			return
		}
	}

	// Check if string is already interned locally
	if e.opts.EnableIntern {
		if idx, ok := e.stringTable[s]; ok {
			e.buf = append(e.buf, TypeRef)
			e.encodeVarint(uint64(idx))
			return
		}
		// Intern this string
		e.stringTable[s] = e.stringCount
		e.stringCount++
	}

	e.buf = append(e.buf, TypeString)
	e.encodeVarint(uint64(len(s)))
	e.buf = append(e.buf, s...)
}

func (e *Encoder) encodeArray(arr []interface{}) error {
	e.depth++
	if e.depth > e.opts.MaxDepth {
		return ErrMaxDepthReached
	}

	// Try tabular encoding for uniform object arrays (2+ elements)
	if len(arr) >= 2 {
		if keys := e.isUniformObjectArray(arr); keys != nil {
			// Use COLUMNAR encoding when ForCompression is enabled, otherwise use TABLE
			if e.opts.ForCompression {
				if err := e.encodeColumnar(arr, keys); err == nil {
					e.depth--
					return nil
				}
			} else {
				if err := e.encodeTable(arr, keys); err == nil {
					e.depth--
					return nil
				}
			}
		}
	}

	// Try PACKED array encoding for uniform primitive arrays (4+ elements)
	if len(arr) >= 4 {
		if packed := e.tryPackedArray(arr); packed != nil {
			e.buf = append(e.buf, packed...)
			e.depth--
			return nil
		}
	}

	e.buf = append(e.buf, TypeArray)
	e.encodeVarint(uint64(len(arr)))

	for _, item := range arr {
		if err := e.encodeValue(item); err != nil {
			return err
		}
	}

	e.depth--
	return nil
}

// isUniformObjectArray checks if all elements are objects with the same keys.
//
// Returns the column order taken from the FIRST row - its document order for an
// Object, sorted for a map - or nil when the array is not uniform. Row 0
// setting the column order is what the JS reference does (Object.keys(rows[0]));
// Go used to sort unconditionally, which put its table columns in a different
// order from every other implementation.
//
// Only key membership is compared across rows, not key order, again matching
// the JS reference.
func (e *Encoder) isUniformObjectArray(arr []interface{}) []string {
	if len(arr) < 2 {
		return nil
	}

	first, ok := asObjRef(arr[0])
	if !ok || first.len() == 0 {
		return nil
	}

	keys := first.orderedKeys()

	for i := 1; i < len(arr); i++ {
		obj, ok := asObjRef(arr[i])
		if !ok || obj.len() != first.len() {
			return nil
		}
		for _, k := range keys {
			if !obj.has(k) {
				return nil
			}
		}
	}

	return keys
}

// encodeTable encodes an array of uniform objects in columnar TABLE format
func (e *Encoder) encodeTable(arr []interface{}, keys []string) error {
	e.buf = append(e.buf, TypeTable)
	e.encodeVarint(uint64(len(arr)))  // Row count
	e.encodeVarint(uint64(len(keys))) // Column count

	// Encode column names (with interning)
	for _, key := range keys {
		e.encodeString(key)
	}

	// Analyze each column to determine optimal encoding
	colTypes := make([]byte, len(keys))
	for i, key := range keys {
		colTypes[i] = e.analyzeColumnType(arr, key)
	}

	// Write column type markers
	for _, ct := range colTypes {
		e.buf = append(e.buf, ct)
	}

	// Encode values row by row using packed format
	for _, item := range arr {
		obj, _ := asObjRef(item)
		for i, key := range keys {
			val := obj.get(key)
			switch colTypes[i] {
			case TypePackedBool:
				if val.(bool) {
					e.buf = append(e.buf, 1)
				} else {
					e.buf = append(e.buf, 0)
				}
			case TypePackedInt8:
				e.buf = append(e.buf, byte(int8(toInt64(val))))
			case TypePackedInt16:
				v := int16(toInt64(val))
				e.buf = append(e.buf, byte(v), byte(v>>8))
			case TypePackedInt32:
				v := int32(toInt64(val))
				e.buf = append(e.buf, byte(v), byte(v>>8), byte(v>>16), byte(v>>24))
			case TypePackedFloat64:
				bits := math.Float64bits(val.(float64))
				e.buf = append(e.buf,
					byte(bits), byte(bits>>8), byte(bits>>16), byte(bits>>24),
					byte(bits>>32), byte(bits>>40), byte(bits>>48), byte(bits>>56))
			case TypeString:
				e.encodeString(val.(string))
			default: // TypeArray - mixed types
				if err := e.encodeValue(val); err != nil {
					return err
				}
			}
		}
	}

	return nil
}

// columnInfo holds analysis data for a column
type columnInfo struct {
	colType       byte
	isConstant    bool
	constantValue interface{}
}

// encodeColumnar encodes an array of uniform objects in column-major COLUMNAR format
// This format stores all values of each column together for better compression
func (e *Encoder) encodeColumnar(arr []interface{}, keys []string) error {
	e.buf = append(e.buf, TypeColumnar)
	e.encodeVarint(uint64(len(arr)))  // Row count
	e.encodeVarint(uint64(len(keys))) // Column count

	// Column names - compact encoding (no type marker, just length + bytes)
	for _, key := range keys {
		e.encodeVarint(uint64(len(key)))
		e.buf = append(e.buf, key...)
	}

	// Analyze each column to determine optimal encoding and detect constant columns
	columnInfos := make([]columnInfo, len(keys))
	for i, key := range keys {
		columnInfos[i] = e.analyzeColumnForColumnar(arr, key)
	}

	// Write column type markers (RLE_CONST for constant columns)
	for _, ci := range columnInfos {
		if ci.isConstant {
			e.buf = append(e.buf, TypeRLEConst)
		} else {
			e.buf = append(e.buf, ci.colType)
		}
	}

	// COLUMN-MAJOR: Encode all values column by column
	for colIdx, key := range keys {
		ci := columnInfos[colIdx]

		// RLE for constant columns: encode value ONCE instead of N times
		if ci.isConstant {
			if err := e.encodeValue(ci.constantValue); err != nil {
				return err
			}
			continue
		}

		switch ci.colType {
		case TypePackedBool:
			// Bit-pack all booleans in this column
			for i := 0; i < len(arr); i += 8 {
				var b byte
				for j := 0; j < 8 && i+j < len(arr); j++ {
					obj, _ := asObjRef(arr[i+j])
					if obj.get(key).(bool) {
						b |= 1 << j
					}
				}
				e.buf = append(e.buf, b)
			}
		case TypePackedInt8:
			for _, item := range arr {
				obj, _ := asObjRef(item)
				e.buf = append(e.buf, byte(int8(toInt64(obj.get(key)))))
			}
		case TypePackedInt16:
			for _, item := range arr {
				obj, _ := asObjRef(item)
				v := int16(toInt64(obj.get(key)))
				e.buf = append(e.buf, byte(v), byte(v>>8))
			}
		case TypePackedInt32:
			for _, item := range arr {
				obj, _ := asObjRef(item)
				v := int32(toInt64(obj.get(key)))
				e.buf = append(e.buf, byte(v), byte(v>>8), byte(v>>16), byte(v>>24))
			}
		case TypePackedFloat64:
			for _, item := range arr {
				obj, _ := asObjRef(item)
				bits := math.Float64bits(obj.get(key).(float64))
				e.buf = append(e.buf,
					byte(bits), byte(bits>>8), byte(bits>>16), byte(bits>>24),
					byte(bits>>32), byte(bits>>40), byte(bits>>48), byte(bits>>56))
			}
		case TypeString:
			for _, item := range arr {
				obj, _ := asObjRef(item)
				e.encodeString(obj.get(key).(string))
			}
		default: // TypeArray - mixed types
			for _, item := range arr {
				obj, _ := asObjRef(item)
				if err := e.encodeValue(obj.get(key)); err != nil {
					return err
				}
			}
		}
	}

	return nil
}

// analyzeColumnForColumnar analyzes a column and returns column info with constant detection
func (e *Encoder) analyzeColumnForColumnar(arr []interface{}, key string) columnInfo {
	if len(arr) == 0 {
		return columnInfo{colType: TypeArray, isConstant: false}
	}

	// Get first value for constant check
	firstObj, _ := asObjRef(arr[0])
	firstVal := firstObj.get(key)
	isConstant := len(arr) > 1 // Only use RLE if more than 1 row

	allBool := true
	allInt8 := true
	allInt16 := true
	allInt32 := true
	allFloat := true
	allString := true

	for _, item := range arr {
		obj, _ := asObjRef(item)
		val := obj.get(key)

		// Check for constant
		if isConstant && !valuesEqual(val, firstVal) {
			isConstant = false
		}

		switch v := val.(type) {
		case bool:
			allInt8, allInt16, allInt32, allFloat, allString = false, false, false, false, false
		case string:
			allBool, allInt8, allInt16, allInt32, allFloat = false, false, false, false, false
		case float64:
			allBool, allString = false, false
			if v != float64(int64(v)) {
				// Not an integer
				allInt8, allInt16, allInt32 = false, false, false
			} else {
				n := int64(v)
				if n < -128 || n > 127 {
					allInt8 = false
				}
				if n < -32768 || n > 32767 {
					allInt16 = false
				}
				if n < -2147483648 || n > 2147483647 {
					allInt32 = false
				}
			}
		case int, int8, int16, int32, int64:
			allBool, allFloat, allString = false, false, false
			n := toInt64(v)
			if n < -128 || n > 127 {
				allInt8 = false
			}
			if n < -32768 || n > 32767 {
				allInt16 = false
			}
			if n < -2147483648 || n > 2147483647 {
				allInt32 = false
			}
		case uint, uint8, uint16, uint32, uint64:
			allBool, allFloat, allString = false, false, false
			n := toUint64(v)
			if n > 127 {
				allInt8 = false
			}
			if n > 32767 {
				allInt16 = false
			}
			if n > 2147483647 {
				allInt32 = false
			}
		default:
			// Mixed or complex type
			return columnInfo{colType: TypeArray, isConstant: isConstant, constantValue: firstVal}
		}
	}

	var colType byte
	if allBool {
		colType = TypePackedBool
	} else if allInt8 {
		colType = TypePackedInt8
	} else if allInt16 {
		colType = TypePackedInt16
	} else if allInt32 {
		colType = TypePackedInt32
	} else if allFloat {
		colType = TypePackedFloat64
	} else if allString {
		colType = TypeString
	} else {
		colType = TypeArray
	}

	return columnInfo{colType: colType, isConstant: isConstant, constantValue: firstVal}
}

// valuesEqual compares two values for equality (for constant column detection)
func valuesEqual(a, b interface{}) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}

	switch av := a.(type) {
	case bool:
		bv, ok := b.(bool)
		return ok && av == bv
	case string:
		bv, ok := b.(string)
		return ok && av == bv
	case float64:
		bv, ok := b.(float64)
		return ok && av == bv
	case int:
		return toInt64(a) == toInt64(b)
	case int8:
		return toInt64(a) == toInt64(b)
	case int16:
		return toInt64(a) == toInt64(b)
	case int32:
		return toInt64(a) == toInt64(b)
	case int64:
		return toInt64(a) == toInt64(b)
	case uint:
		return toUint64(a) == toUint64(b)
	case uint8:
		return toUint64(a) == toUint64(b)
	case uint16:
		return toUint64(a) == toUint64(b)
	case uint32:
		return toUint64(a) == toUint64(b)
	case uint64:
		return toUint64(a) == toUint64(b)
	default:
		// For complex types, use fmt.Sprintf comparison (simple approach)
		return fmt.Sprintf("%v", a) == fmt.Sprintf("%v", b)
	}
}

// analyzeColumnType determines the optimal encoding for a column
func (e *Encoder) analyzeColumnType(arr []interface{}, key string) byte {
	if len(arr) == 0 {
		return TypeArray
	}

	allBool := true
	allInt8 := true
	allInt16 := true
	allInt32 := true
	allFloat := true
	allString := true

	for _, item := range arr {
		obj, _ := asObjRef(item)
		val := obj.get(key)

		switch v := val.(type) {
		case bool:
			allInt8, allInt16, allInt32, allFloat, allString = false, false, false, false, false
		case string:
			allBool, allInt8, allInt16, allInt32, allFloat = false, false, false, false, false
		case float64:
			allBool, allString = false, false
			if v != float64(int64(v)) {
				// Not an integer
				allInt8, allInt16, allInt32 = false, false, false
			} else {
				n := int64(v)
				if n < -128 || n > 127 {
					allInt8 = false
				}
				if n < -32768 || n > 32767 {
					allInt16 = false
				}
				if n < -2147483648 || n > 2147483647 {
					allInt32 = false
				}
			}
		case int, int8, int16, int32, int64:
			allBool, allFloat, allString = false, false, false
			n := toInt64(v)
			if n < -128 || n > 127 {
				allInt8 = false
			}
			if n < -32768 || n > 32767 {
				allInt16 = false
			}
			if n < -2147483648 || n > 2147483647 {
				allInt32 = false
			}
		case uint, uint8, uint16, uint32, uint64:
			allBool, allFloat, allString = false, false, false
			n := toUint64(v)
			if n > 127 {
				allInt8 = false
			}
			if n > 32767 {
				allInt16 = false
			}
			if n > 2147483647 {
				allInt32 = false
			}
		default:
			// Mixed or complex type
			return TypeArray
		}
	}

	if allBool {
		return TypePackedBool
	}
	if allInt8 {
		return TypePackedInt8
	}
	if allInt16 {
		return TypePackedInt16
	}
	if allInt32 {
		return TypePackedInt32
	}
	if allFloat {
		return TypePackedFloat64
	}
	if allString {
		return TypeString
	}
	return TypeArray
}

// toInt64 converts various integer types to int64
func toInt64(v interface{}) int64 {
	switch n := v.(type) {
	case int:
		return int64(n)
	case int8:
		return int64(n)
	case int16:
		return int64(n)
	case int32:
		return int64(n)
	case int64:
		return n
	case float64:
		return int64(n)
	default:
		return 0
	}
}

// toUint64 converts various unsigned integer types to uint64
func toUint64(v interface{}) uint64 {
	switch n := v.(type) {
	case uint:
		return uint64(n)
	case uint8:
		return uint64(n)
	case uint16:
		return uint64(n)
	case uint32:
		return uint64(n)
	case uint64:
		return n
	default:
		return 0
	}
}

// tryPackedArray attempts to encode as a packed homogeneous array
func (e *Encoder) tryPackedArray(arr []interface{}) []byte {
	if len(arr) == 0 {
		return nil
	}

	// Check for all booleans
	allBool := true
	for _, v := range arr {
		if _, ok := v.(bool); !ok {
			allBool = false
			break
		}
	}
	if allBool {
		buf := make([]byte, 0, 2+len(arr)/8+1)
		buf = append(buf, TypePackedBool)
		buf = appendVarint(buf, uint64(len(arr)))
		for i := 0; i < len(arr); i += 8 {
			var b byte
			for j := 0; j < 8 && i+j < len(arr); j++ {
				if arr[i+j].(bool) {
					b |= 1 << j
				}
			}
			buf = append(buf, b)
		}
		return buf
	}

	// Check for all integers
	allInt8, allInt16, allInt32 := true, true, true
	allFloat64 := true
	// float32-exact tracking: lets f32-origin payloads (embeddings, sensor
	// data, GL buffers) pack at 4 B/elem losslessly instead of 8 B/elem.
	// NaN fails the round-trip compare (NaN != NaN) and denormals below the
	// float32 range round away, so both fall through to PACKED_FLOAT64.
	allFloat32 := true

	for _, v := range arr {
		switch n := v.(type) {
		case int:
			if n < -128 || n > 127 {
				allInt8 = false
			}
			if n < -32768 || n > 32767 {
				allInt16 = false
			}
			if n < -2147483648 || n > 2147483647 {
				allInt32 = false
			}
			allFloat64 = false
		case int64:
			if n < -128 || n > 127 {
				allInt8 = false
			}
			if n < -32768 || n > 32767 {
				allInt16 = false
			}
			if n < -2147483648 || n > 2147483647 {
				allInt32 = false
			}
			allFloat64 = false
		case float64:
			allInt8, allInt16, allInt32 = false, false, false
			if float64(float32(n)) != n {
				allFloat32 = false
			}
		default:
			return nil // Mixed or unsupported types
		}
	}

	if allInt8 {
		buf := make([]byte, 0, 2+len(arr))
		buf = append(buf, TypePackedInt8)
		buf = appendVarint(buf, uint64(len(arr)))
		for _, v := range arr {
			var n int64
			switch val := v.(type) {
			case int:
				n = int64(val)
			case int64:
				n = val
			}
			buf = append(buf, byte(n))
		}
		return buf
	}

	if allInt16 {
		buf := make([]byte, 0, 2+len(arr)*2)
		buf = append(buf, TypePackedInt16)
		buf = appendVarint(buf, uint64(len(arr)))
		for _, v := range arr {
			var n int64
			switch val := v.(type) {
			case int:
				n = int64(val)
			case int64:
				n = val
			}
			buf = binary.LittleEndian.AppendUint16(buf, uint16(n))
		}
		return buf
	}

	if allInt32 {
		buf := make([]byte, 0, 2+len(arr)*4)
		buf = append(buf, TypePackedInt32)
		buf = appendVarint(buf, uint64(len(arr)))
		for _, v := range arr {
			var n int64
			switch val := v.(type) {
			case int:
				n = int64(val)
			case int64:
				n = val
			}
			buf = binary.LittleEndian.AppendUint32(buf, uint32(n))
		}
		return buf
	}

	if allFloat64 && allFloat32 {
		// PACKED_FLOAT32 (lossless: every element round-trips through f32)
		buf := make([]byte, 0, 2+len(arr)*4)
		buf = append(buf, TypePackedFloat32)
		buf = appendVarint(buf, uint64(len(arr)))
		for _, v := range arr {
			f := v.(float64)
			buf = binary.LittleEndian.AppendUint32(buf, math.Float32bits(float32(f)))
		}
		return buf
	}

	if allFloat64 {
		buf := make([]byte, 0, 2+len(arr)*8)
		buf = append(buf, TypePackedFloat64)
		buf = appendVarint(buf, uint64(len(arr)))
		for _, v := range arr {
			f := v.(float64)
			buf = binary.LittleEndian.AppendUint64(buf, math.Float64bits(f))
		}
		return buf
	}

	return nil
}

// appendVarint appends a varint to buf
func appendVarint(buf []byte, val uint64) []byte {
	for val >= 0x80 {
		buf = append(buf, byte(val)|0x80)
		val >>= 7
	}
	return append(buf, byte(val))
}

// encodeObject writes an object in the key order the Object carries.
//
// This used to take a map[string]interface{} and range over it directly. Go
// randomises map iteration order, so the encoder emitted a different byte
// sequence on every run for the same input (20 encodes of small.json -> 20
// distinct md5s). Every caller now goes through an Object, whose order is the
// source document order.
func (e *Encoder) encodeObject(obj *Object) error {
	e.depth++
	if e.depth > e.opts.MaxDepth {
		return ErrMaxDepthReached
	}

	e.buf = append(e.buf, TypeObject)
	e.encodeVarint(uint64(obj.Len()))

	for i := 0; i < obj.Len(); i++ {
		key, val := obj.At(i)
		e.encodeString(key)
		if err := e.encodeValue(val); err != nil {
			return err
		}
	}

	e.depth--
	return nil
}

// encodeMap writes a plain Go map. A map carries no order, so its keys are
// SORTED: deterministic, but not the source document order. Parse with
// ParseJSON (or build a *Object) when the wire order has to match another
// implementation.
//
// It sorts into a scratch slice reused per nesting level rather than going
// through ObjectFromMap, whose key -> position index is pure overhead here: no
// one looks a key up while writing an object straight out.
func (e *Encoder) encodeMap(m map[string]interface{}) error {
	e.depth++
	if e.depth > e.opts.MaxDepth {
		return ErrMaxDepthReached
	}

	e.buf = append(e.buf, TypeObject)
	e.encodeVarint(uint64(len(m)))

	for len(e.keyScratch) <= e.depth {
		e.keyScratch = append(e.keyScratch, nil)
	}
	keys := e.keyScratch[e.depth][:0]
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	e.keyScratch[e.depth] = keys // keep the grown capacity for the next object

	for _, key := range keys {
		e.encodeString(key)
		if err := e.encodeValue(m[key]); err != nil {
			return err
		}
	}

	e.depth--
	return nil
}

// encodeKeyValues writes an OrderedObject ([]KeyValue) in its declared order.
// A repeated key is written once, taking the last value, so the result decodes
// to the same object JSON.parse would build.
func (e *Encoder) encodeKeyValues(kvs []KeyValue) error {
	obj := NewObjectSize(len(kvs))
	for _, kv := range kvs {
		obj.Set(kv.Key, kv.Value)
	}
	return e.encodeObject(obj)
}

// Decoder decodes BOOM binary to Go values
type Decoder struct {
	opts        Options
	buf         []byte
	pos         int
	stringTable []string
	depth       int
}

// NewDecoder creates a new decoder with default options
func NewDecoder() *Decoder {
	return NewDecoderWithOptions(DefaultOptions())
}

// NewDecoderWithOptions creates a new decoder with custom options
func NewDecoderWithOptions(opts Options) *Decoder {
	return &Decoder{
		opts:        opts,
		stringTable: make([]string, 0, 64), // Pre-allocate for common case
	}
}

// FlagDescription names a BOOM header flag byte (byte 5) for error messages.
func FlagDescription(flag byte) string {
	switch flag {
	case 0x00:
		return "Binary Object"
	case 0x01:
		return "Binary Object dictionary variant (version 0x01) / Text LZ (version 0x02)"
	case 0x03:
		return "Text Zlib (withdrawn)"
	case 0x04:
		return "Text stored"
	case 0x06:
		return "Stored Text"
	case 0x10:
		return "HTML Binary (deprecated)"
	case 0x11:
		return "CSS Binary (deprecated)"
	case 0x12:
		return "JS Binary (deprecated)"
	case 0x16:
		return "JSON LZ Turbo"
	case 0x25:
		return "Quantum JSON"
	case 0x26:
		return "Quantum BOOM Binary"
	case 0x81:
		return "Streaming Text LZ"
	default:
		return "unknown"
	}
}

// UnsupportedFlagError reports a BOOM header whose (version, flag) pair does not
// introduce a Binary Object value tree at offset 6. It names the flag, the
// version, what the flag means and what IS accepted, so a caller can never
// confuse "I cannot read this" with "the document was null".
type UnsupportedFlagError struct {
	Version byte
	Flag    byte
}

func (e *UnsupportedFlagError) Error() string {
	return fmt.Sprintf("boom: unsupported BOOM flag 0x%02x (version 0x%02x, %s) for the Binary Object "+
		"decoder: only flag 0x00 (and the 0x01 dictionary variant) carry a value tree",
		e.Flag, e.Version, FlagDescription(e.Flag))
}

// IsBinaryObjectHeader reports whether a 6-byte header introduces a Binary
// Object value tree at offset 6.
//
// Byte 5 is VERSION-QUALIFIED and 0x01 is genuinely ambiguous:
//
//	version 0x02 + 0x01 -> Text LZ (an rANS bitstream; NO value tree at offset 6)
//	version 0x01 + 0x01 -> Binary Object whose strings use 0x61 DICT_REF into
//	                       the shared 299-word dictionary (dictionary.go)
//
// Ruby (pure and C ext) sets that bit by DEFAULT, so ordinary Ruby output is
// "BOOM 01 01". Branching on byte 5 alone is a bug; so is ignoring it, which
// silently parses another format's bitstream as a value tree.
func IsBinaryObjectHeader(data []byte) bool {
	if len(data) < 6 {
		return false
	}
	return data[4] == FormatVersion && (data[5] == FlagBinaryObject || data[5] == FlagTextLZ)
}

// Decode decodes BOOM binary to a Go value
func (d *Decoder) Decode(data []byte) (interface{}, error) {
	if len(data) < 6 {
		return nil, ErrBufferTooShort
	}

	// Verify magic bytes
	if data[0] != 0x42 || data[1] != 0x4F || data[2] != 0x4F || data[3] != 0x4D {
		return nil, ErrInvalidMagic
	}

	// Check flag byte for Quantum compression (0x25 = Quantum JSON, 0x26 = Quantum BOOM Binary)
	flag := data[5]
	if flag == FlagQuantumJSON || flag == FlagQuantumBOOM {
		return d.decodeQuantum(data)
	}

	// Check for Text LZ rANS format (version 0x02, flag 0x01) or stored text
	// block (flag 0x06, encoder store guard) and delegate
	if data[4] == 0x02 && (flag == FlagTextLZ || flag == FlagTextStored) {
		text, err := TextDecode(data)
		if err != nil {
			return nil, err
		}
		return text, nil
	}

	// Flag 0x03 (Text Zlib) is WITHDRAWN. It was a temporary Zlib shortcut, is not
	// registered with IANA, and no other implementation of the sixteen accepts it.
	// Go used to delegate to TextDecodeZlib here and returned an EMPTY STRING with a
	// zero exit code - a silent misread of a flag that must never be honoured. Reject
	// it by name, like every other decoder does.
	if data[4] == 0x02 && flag == FlagTextZlib {
		return nil, fmt.Errorf("boom: flag 0x03 (Text Zlib) is withdrawn and not decodable; "+
			"it is unregistered and no implementation emits it (header version 0x%02x)", data[4])
	}

	// Check version
	if data[4] != FormatVersion {
		return nil, ErrInvalidVersion
	}

	// Byte 5 is version-qualified: at version 0x01 only flag 0x00 and the 0x01
	// dictionary variant introduce a value tree. Anything else (the deprecated
	// 0x10/0x11/0x12 Binary markers, Quantum, a corrupt byte) would be parsed
	// as values and could yield a bare null with no error - the failure a
	// caller cannot tell apart from a null document.
	if !IsBinaryObjectHeader(data) {
		return nil, &UnsupportedFlagError{Version: data[4], Flag: data[5]}
	}

	d.buf = data
	d.pos = 6
	// Reset string table but preserve capacity for performance
	if d.stringTable == nil {
		d.stringTable = make([]string, 0, 64)
	} else {
		d.stringTable = d.stringTable[:0]
	}
	d.depth = 0

	return d.decodeValue()
}

// QuantumJSONBytes returns the ORIGINAL JSON TEXT recovered from a flag-0x25
// (Quantum JSON) payload, byte for byte, without parsing it.
//
// Use this, never Decode-then-Marshal, whenever the goal is to reproduce the
// document a peer compressed. For flag 0x25 the decompressed bytes ALREADY ARE
// that document; round-tripping them through encoding/json is lossy in four
// separate ways, measured 2026-09-14 on one realistic object:
//
//	keys        {"b":..,"a":..}  re-emitted ALPHABETICALLY (map iteration + Marshal)
//	integers    12345678901234567890 -> 12345678901234567000  (float64, DATA LOSS)
//	HTML        <a href> &amp;   -> \u003ca href\u003e \u0026amp;  (SetEscapeHTML default)
//	floats      1.0              -> 1
//
// JS, Rust and C++ all emit the recovered text verbatim, so a Go CLI that
// re-marshalled was the odd one out AND silently corrupted large integers.
//
// Returns ErrQuantumUnavailable in a build without the `boom_quantum` tag, and
// an error for any flag other than 0x25 - a 0x26 payload's inner bytes are BOOM
// binary, not JSON, and must go through Decode.
func QuantumJSONBytes(data []byte) ([]byte, error) {
	if len(data) <= 6 {
		return nil, ErrBufferTooShort
	}
	if data[0] != 'B' || data[1] != 'O' || data[2] != 'O' || data[3] != 'M' {
		return nil, fmt.Errorf("boom: not a BOOM payload")
	}
	if data[5] != FlagQuantumJSON {
		return nil, fmt.Errorf("boom: QuantumJSONBytes needs flag 0x%02x (Quantum JSON), got 0x%02x",
			FlagQuantumJSON, data[5])
	}
	return quantumDecompress(data[6:])
}

// decodeQuantum handles BOOM payloads with Quantum compression (flags 0x25/0x26).
// It strips the 6-byte BOOM header and passes the remaining bytes to Quantum's Decompress.
// For flag 0x25 (Quantum JSON), the decompressed bytes are parsed as JSON.
// For flag 0x26 (Quantum BOOM Binary), the decompressed bytes are decoded as BOOM binary.
//
// It is a METHOD, not a free function, so the inner Binary Object decode inherits
// the caller's Options. As a free function it always took the map[string]interface{}
// path, so DecodeOrdered on a 0x26 document silently dropped the wire's key order and
// json.Marshal then re-emitted the document ALPHABETICALLY. Measured 2026-09-02
// against pact/conformance/fixtures/quantum_boom_binary.boom: Go was the only one of
// fifteen implementations whose 0x26 output differed from the other fourteen, while
// its output for the SAME payload unwrapped (binary_object_dict.boom) was correct -
// the two paths disagreed with each other. Key order is part of the wire contract.
func (d *Decoder) decodeQuantum(data []byte) (interface{}, error) {
	if len(data) <= 6 {
		return nil, ErrBufferTooShort
	}

	flag := data[5]

	// Strip the 6-byte BOOM header; remaining bytes are the Quantum payload
	quantumPayload := data[6:]

	// quantumDecompress is supplied by quantum_enabled.go (build tag
	// `boom_quantum`) or by quantum_stub.go (default build, returns
	// ErrQuantumUnavailable). The default build imports no Quantum source.
	decompressed, err := quantumDecompress(quantumPayload)
	if err != nil {
		return nil, fmt.Errorf("boom: quantum decompression failed: %w", err)
	}

	switch flag {
	case FlagQuantumJSON:
		// Decompressed data is JSON - parse it
		var result interface{}
		if err := json.Unmarshal(decompressed, &result); err != nil {
			return nil, fmt.Errorf("boom: quantum JSON parse failed: %w", err)
		}
		return result, nil

	case FlagQuantumBOOM:
		// VALIDATE THE RECOVERED PAYLOAD BEFORE DECODING IT. A 0x26 frame is a
		// CONTAINER: whoever produced it chose the inner bytes, so handing them
		// straight to Decode() lets a hostile producer pick what this decoder does
		// next - including handing it another 0x26.
		//
		// A fresh decoder per level means the depth budget resets every level, so
		// nesting was bounded by nothing but the host stack. Measured 2026-09-16:
		// a 1,723-byte payload nesting 200 wrappers decoded fine here, 20,000
		// wrappers in 90,177 bytes still decoded, and the same input crashed the
		// Java decoder with an uncaught StackOverflowError. Thirteen of sixteen
		// implementations already refused a nested 0x26 by name.
		//
		// Only (1,0x00) and the (1,0x01) dictionary variant carry a value tree, so
		// anything else - a nested 0x26, the withdrawn 0x03, or bytes carrying no
		// envelope at all - is refused by name, exactly as it would be at top level.
		if len(decompressed) < 6 || string(decompressed[0:4]) != "BOOM" {
			return nil, fmt.Errorf(
				"boom: Quantum BOOM Binary (1,0x26) wrapper recovered a payload that is not BOOM: "+
					"it carries no version/flag envelope")
		}
		innerVersion, innerFlag := decompressed[4], decompressed[5]
		if !(innerVersion == 0x01 && (innerFlag == FlagBinaryObject || innerFlag == FlagBinaryObjectDict)) {
			// Name the INNER pair: reporting 0x26 would describe the wrapper, which
			// was well-formed, and hide the payload, which was not.
			return nil, fmt.Errorf(
				"boom: Quantum BOOM Binary (1,0x26) wrapper recovered BOOM version 0x%02x flag 0x%02x, "+
					"which is not a Binary Object: only (1,0x00) and the (1,0x01) dictionary variant "+
					"carry a value tree inside a Quantum wrapper", innerVersion, innerFlag)
		}
		// Decode with a FRESH decoder that carries this one's options. Fresh because
		// the inner document has its own string-intern table; carrying the options is
		// what keeps OrderedObjects (and every future option) true through the wrapper.
		return NewDecoderWithOptions(d.opts).Decode(decompressed)

	default:
		return nil, fmt.Errorf("boom: unknown quantum flag 0x%02x", flag)
	}
}

func (d *Decoder) decodeValue() (interface{}, error) {
	if d.pos >= len(d.buf) {
		return nil, ErrBufferTooShort
	}

	typ := d.buf[d.pos]
	d.pos++

	switch typ {
	case TypeNull:
		return nil, nil
	case TypeFalse:
		return false, nil
	case TypeTrue:
		return true, nil

	case TypeInt8:
		if d.pos >= len(d.buf) {
			return nil, ErrBufferTooShort
		}
		v := int8(d.buf[d.pos])
		d.pos++
		return int64(v), nil

	case TypeInt16:
		if d.pos+2 > len(d.buf) {
			return nil, ErrBufferTooShort
		}
		v := int16(binary.LittleEndian.Uint16(d.buf[d.pos:]))
		d.pos += 2
		return int64(v), nil

	case TypeInt32:
		if d.pos+4 > len(d.buf) {
			return nil, ErrBufferTooShort
		}
		v := int32(binary.LittleEndian.Uint32(d.buf[d.pos:]))
		d.pos += 4
		return int64(v), nil

	case TypeInt64:
		if d.pos+8 > len(d.buf) {
			return nil, ErrBufferTooShort
		}
		v := int64(binary.LittleEndian.Uint64(d.buf[d.pos:]))
		d.pos += 8
		return v, nil

	case TypeUint8:
		if d.pos >= len(d.buf) {
			return nil, ErrBufferTooShort
		}
		v := d.buf[d.pos]
		d.pos++
		return uint64(v), nil

	case TypeUint16:
		if d.pos+2 > len(d.buf) {
			return nil, ErrBufferTooShort
		}
		v := binary.LittleEndian.Uint16(d.buf[d.pos:])
		d.pos += 2
		return uint64(v), nil

	case TypeUint32:
		if d.pos+4 > len(d.buf) {
			return nil, ErrBufferTooShort
		}
		v := binary.LittleEndian.Uint32(d.buf[d.pos:])
		d.pos += 4
		return uint64(v), nil

	case TypeUint64:
		if d.pos+8 > len(d.buf) {
			return nil, ErrBufferTooShort
		}
		v := binary.LittleEndian.Uint64(d.buf[d.pos:])
		d.pos += 8
		return v, nil

	case TypeVarint:
		v, err := d.decodeVarint()
		return int64(v), err

	case TypeSvarint:
		v, err := d.decodeVarint()
		if err != nil {
			return nil, err
		}
		// Zigzag decode
		return int64((v >> 1) ^ -(v & 1)), nil

	case TypeFloat32:
		if d.pos+4 > len(d.buf) {
			return nil, ErrBufferTooShort
		}
		v := binary.LittleEndian.Uint32(d.buf[d.pos:])
		d.pos += 4
		return float64(math.Float32frombits(v)), nil

	case TypeFloat64:
		if d.pos+8 > len(d.buf) {
			return nil, ErrBufferTooShort
		}
		v := binary.LittleEndian.Uint64(d.buf[d.pos:])
		d.pos += 8
		return math.Float64frombits(v), nil

	case TypeString:
		return d.decodeString()

	case TypeBinary:
		return d.decodeBinary()

	case TypeArray:
		return d.decodeArray()

	case TypeObject:
		return d.decodeObject()

	case TypeTable:
		return d.decodeTable()

	case TypeColumnar:
		return d.decodeColumnar()

	case TypeRef:
		idx, err := d.decodeVarint()
		if err != nil {
			return nil, err
		}
		if int(idx) >= len(d.stringTable) {
			return nil, ErrInvalidRef
		}
		return d.stringTable[idx], nil

	case TypeDictRef:
		idx, err := d.decodeVarint()
		if err != nil {
			return nil, err
		}
		if int(idx) >= len(BoomDictionaryV1) {
			return nil, ErrInvalidDictRef
		}
		return BoomDictionaryV1[idx], nil

	case TypePackedBool:
		return d.decodePackedBool()
	case TypePackedInt8:
		return d.decodePackedInt8()
	case TypePackedInt16:
		return d.decodePackedInt16()
	case TypePackedInt32:
		return d.decodePackedInt32()
	case TypePackedFloat32:
		return d.decodePackedFloat32()
	case TypePackedFloat64:
		return d.decodePackedFloat64()

	default:
		return nil, fmt.Errorf("%w: 0x%02x", ErrUnknownType, typ)
	}
}

func (d *Decoder) decodeVarint() (uint64, error) {
	var result uint64
	var shift uint

	for {
		if d.pos >= len(d.buf) {
			return 0, ErrBufferTooShort
		}
		b := d.buf[d.pos]
		d.pos++

		result |= uint64(b&0x7F) << shift
		if b < 0x80 {
			break
		}
		shift += 7
	}

	return result, nil
}

func (d *Decoder) decodeString() (string, error) {
	length, err := d.decodeVarint()
	if err != nil {
		return "", err
	}

	if d.pos+int(length) > len(d.buf) {
		return "", ErrBufferTooShort
	}

	s := string(d.buf[d.pos : d.pos+int(length)])
	d.pos += int(length)

	// Add to intern table
	d.stringTable = append(d.stringTable, s)

	return s, nil
}

func (d *Decoder) decodeBinary() ([]byte, error) {
	length, err := d.decodeVarint()
	if err != nil {
		return nil, err
	}

	if d.pos+int(length) > len(d.buf) {
		return nil, ErrBufferTooShort
	}

	data := make([]byte, length)
	copy(data, d.buf[d.pos:d.pos+int(length)])
	d.pos += int(length)

	return data, nil
}

func (d *Decoder) decodeArray() ([]interface{}, error) {
	d.depth++
	if d.depth > d.opts.MaxDepth {
		return nil, ErrMaxDepthReached
	}

	length, err := d.decodeVarint()
	if err != nil {
		return nil, err
	}

	arr := make([]interface{}, 0, length)
	for i := uint64(0); i < length; i++ {
		val, err := d.decodeValue()
		if err != nil {
			return nil, err
		}
		arr = append(arr, val)
	}

	d.depth--
	return arr, nil
}

func (d *Decoder) decodeObject() (interface{}, error) {
	d.depth++
	if d.depth > d.opts.MaxDepth {
		return nil, ErrMaxDepthReached
	}

	length, err := d.decodeVarint()
	if err != nil {
		return nil, err
	}

	obj := newObjBuilder(d.opts.OrderedObjects, int(length))
	for i := uint64(0); i < length; i++ {
		// Read key type
		if d.pos >= len(d.buf) {
			return nil, ErrBufferTooShort
		}
		keyType := d.buf[d.pos]
		d.pos++

		var key string
		switch keyType {
		case TypeString:
			k, err := d.decodeString()
			if err != nil {
				return nil, err
			}
			key = k
		case TypeRef:
			idx, err := d.decodeVarint()
			if err != nil {
				return nil, err
			}
			if int(idx) >= len(d.stringTable) {
				return nil, ErrInvalidRef
			}
			key = d.stringTable[idx]
		case TypeDictRef:
			idx, err := d.decodeVarint()
			if err != nil {
				return nil, err
			}
			if int(idx) >= len(BoomDictionaryV1) {
				return nil, ErrInvalidDictRef
			}
			key = BoomDictionaryV1[idx]
		default:
			return nil, fmt.Errorf("boom: invalid key type 0x%02x", keyType)
		}

		val, err := d.decodeValue()
		if err != nil {
			return nil, err
		}
		obj.set(key, val)
	}

	d.depth--
	return obj.value(), nil
}

// decodeTable decodes TABLE format (columnar encoding for arrays of uniform objects)
func (d *Decoder) decodeTable() (interface{}, error) {
	// Read number of rows
	numRows, err := d.decodeVarint()
	if err != nil {
		return nil, err
	}

	// Read number of columns
	numCols, err := d.decodeVarint()
	if err != nil {
		return nil, err
	}

	if numRows == 0 {
		return []interface{}{}, nil
	}

	// Read column names
	colNames := make([]string, numCols)
	for i := uint64(0); i < numCols; i++ {
		if d.pos >= len(d.buf) {
			return nil, ErrBufferTooShort
		}
		keyType := d.buf[d.pos]
		d.pos++

		switch keyType {
		case TypeString:
			name, err := d.decodeString()
			if err != nil {
				return nil, err
			}
			colNames[i] = name
		case TypeRef:
			idx, err := d.decodeVarint()
			if err != nil {
				return nil, err
			}
			if int(idx) >= len(d.stringTable) {
				return nil, ErrInvalidRef
			}
			colNames[i] = d.stringTable[idx]
		case TypeDictRef:
			idx, err := d.decodeVarint()
			if err != nil {
				return nil, err
			}
			if int(idx) >= len(BoomDictionaryV1) {
				return nil, ErrInvalidDictRef
			}
			colNames[i] = BoomDictionaryV1[idx]
		default:
			return nil, fmt.Errorf("boom: invalid column name type 0x%02x", keyType)
		}
	}

	// Read column type markers
	colTypes := make([]byte, numCols)
	if d.pos+int(numCols) > len(d.buf) {
		return nil, ErrBufferTooShort
	}
	for i := uint64(0); i < numCols; i++ {
		colTypes[i] = d.buf[d.pos]
		d.pos++
	}

	// Read values row by row
	result := make([]interface{}, numRows)
	for row := uint64(0); row < numRows; row++ {
		obj := newObjBuilder(d.opts.OrderedObjects, int(numCols))
		for col := uint64(0); col < numCols; col++ {
			var val interface{}
			switch colTypes[col] {
			case TypePackedBool:
				if d.pos >= len(d.buf) {
					return nil, ErrBufferTooShort
				}
				val = d.buf[d.pos] != 0
				d.pos++
			case TypePackedInt8:
				if d.pos >= len(d.buf) {
					return nil, ErrBufferTooShort
				}
				val = int64(int8(d.buf[d.pos]))
				d.pos++
			case TypePackedInt16:
				if d.pos+2 > len(d.buf) {
					return nil, ErrBufferTooShort
				}
				v := int16(binary.LittleEndian.Uint16(d.buf[d.pos:]))
				val = int64(v)
				d.pos += 2
			case TypePackedInt32:
				if d.pos+4 > len(d.buf) {
					return nil, ErrBufferTooShort
				}
				v := int32(binary.LittleEndian.Uint32(d.buf[d.pos:]))
				val = int64(v)
				d.pos += 4
			case TypePackedFloat64:
				if d.pos+8 > len(d.buf) {
					return nil, ErrBufferTooShort
				}
				bits := binary.LittleEndian.Uint64(d.buf[d.pos:])
				val = math.Float64frombits(bits)
				d.pos += 8
			case TypeString:
				s, err := d.decodeStringValue()
				if err != nil {
					return nil, err
				}
				val = s
			default: // TypeArray - mixed types
				v, err := d.decodeValue()
				if err != nil {
					return nil, err
				}
				val = v
			}
			obj.set(colNames[col], val)
		}
		result[row] = obj.value()
	}

	return result, nil
}

// decodeColumnar decodes column-major COLUMNAR format
// Data is stored column-by-column for better compression
func (d *Decoder) decodeColumnar() (interface{}, error) {
	// Read number of rows
	numRows, err := d.decodeVarint()
	if err != nil {
		return nil, err
	}

	// Read number of columns
	numCols, err := d.decodeVarint()
	if err != nil {
		return nil, err
	}

	if numRows == 0 {
		return []interface{}{}, nil
	}

	// Read column names - compact format (no type marker, just length + bytes)
	colNames := make([]string, numCols)
	for i := uint64(0); i < numCols; i++ {
		length, err := d.decodeVarint()
		if err != nil {
			return nil, err
		}
		if d.pos+int(length) > len(d.buf) {
			return nil, ErrBufferTooShort
		}
		colNames[i] = string(d.buf[d.pos : d.pos+int(length)])
		d.pos += int(length)
	}

	// Read column type markers
	colTypes := make([]byte, numCols)
	if d.pos+int(numCols) > len(d.buf) {
		return nil, ErrBufferTooShort
	}
	for i := uint64(0); i < numCols; i++ {
		colTypes[i] = d.buf[d.pos]
		d.pos++
	}

	// Initialize empty rows. rows[] keeps the typed builders so the cell loops
	// below do not re-assert on every write; result[] is filled from them once
	// every column has been read.
	rows := make([]objBuilder, numRows)
	for r := uint64(0); r < numRows; r++ {
		rows[r] = newObjBuilder(d.opts.OrderedObjects, int(numCols))
	}

	// COLUMN-MAJOR: Read all values for each column
	for col := uint64(0); col < numCols; col++ {
		colName := colNames[col]
		colType := colTypes[col]

		switch colType {
		case TypeRLEConst:
			// Constant column - single value replicated to all rows
			constValue, err := d.decodeValue()
			if err != nil {
				return nil, err
			}
			for r := uint64(0); r < numRows; r++ {
				rows[r].set(colName, constValue)
			}

		case TypePackedBool:
			// Bit-packed booleans
			for i := uint64(0); i < numRows; i += 8 {
				if d.pos >= len(d.buf) {
					return nil, ErrBufferTooShort
				}
				b := d.buf[d.pos]
				d.pos++
				for j := uint64(0); j < 8 && i+j < numRows; j++ {
					rows[i+j].set(colName, (b&(1<<j)) != 0)
				}
			}

		case TypePackedInt8:
			for r := uint64(0); r < numRows; r++ {
				if d.pos >= len(d.buf) {
					return nil, ErrBufferTooShort
				}
				rows[r].set(colName, int64(int8(d.buf[d.pos])))
				d.pos++
			}

		case TypePackedInt16:
			for r := uint64(0); r < numRows; r++ {
				if d.pos+2 > len(d.buf) {
					return nil, ErrBufferTooShort
				}
				v := int16(binary.LittleEndian.Uint16(d.buf[d.pos:]))
				rows[r].set(colName, int64(v))
				d.pos += 2
			}

		case TypePackedInt32:
			for r := uint64(0); r < numRows; r++ {
				if d.pos+4 > len(d.buf) {
					return nil, ErrBufferTooShort
				}
				v := int32(binary.LittleEndian.Uint32(d.buf[d.pos:]))
				rows[r].set(colName, int64(v))
				d.pos += 4
			}

		case TypePackedFloat64:
			for r := uint64(0); r < numRows; r++ {
				if d.pos+8 > len(d.buf) {
					return nil, ErrBufferTooShort
				}
				bits := binary.LittleEndian.Uint64(d.buf[d.pos:])
				rows[r].set(colName, math.Float64frombits(bits))
				d.pos += 8
			}

		case TypeString:
			for r := uint64(0); r < numRows; r++ {
				s, err := d.decodeStringValue()
				if err != nil {
					return nil, err
				}
				rows[r].set(colName, s)
			}

		default:
			// Mixed type - decode normally
			for r := uint64(0); r < numRows; r++ {
				v, err := d.decodeValue()
				if err != nil {
					return nil, err
				}
				rows[r].set(colName, v)
			}
		}
	}

	result := make([]interface{}, numRows)
	for r := uint64(0); r < numRows; r++ {
		result[r] = rows[r].value()
	}

	return result, nil
}

// decodeStringValue decodes a string with interning support
func (d *Decoder) decodeStringValue() (string, error) {
	if d.pos >= len(d.buf) {
		return "", ErrBufferTooShort
	}
	typ := d.buf[d.pos]
	d.pos++

	switch typ {
	case TypeString:
		return d.decodeString()
	case TypeRef:
		idx, err := d.decodeVarint()
		if err != nil {
			return "", err
		}
		if int(idx) >= len(d.stringTable) {
			return "", ErrInvalidRef
		}
		return d.stringTable[idx], nil
	case TypeDictRef:
		idx, err := d.decodeVarint()
		if err != nil {
			return "", err
		}
		if int(idx) >= len(BoomDictionaryV1) {
			return "", ErrInvalidDictRef
		}
		return BoomDictionaryV1[idx], nil
	default:
		return "", fmt.Errorf("boom: expected string, ref, or dict_ref, got 0x%02x", typ)
	}
}

// decodePackedBool decodes a packed boolean array
func (d *Decoder) decodePackedBool() (interface{}, error) {
	length, err := d.decodeVarint()
	if err != nil {
		return nil, err
	}

	result := make([]interface{}, length)
	byteLen := (int(length) + 7) / 8

	if d.pos+byteLen > len(d.buf) {
		return nil, ErrBufferTooShort
	}

	for i := uint64(0); i < length; i++ {
		byteIdx := int(i) / 8
		bitIdx := uint(i) % 8
		result[i] = (d.buf[d.pos+byteIdx] & (1 << bitIdx)) != 0
	}

	d.pos += byteLen
	return result, nil
}

// decodePackedInt8 decodes a packed int8 array
func (d *Decoder) decodePackedInt8() (interface{}, error) {
	length, err := d.decodeVarint()
	if err != nil {
		return nil, err
	}

	if d.pos+int(length) > len(d.buf) {
		return nil, ErrBufferTooShort
	}

	result := make([]interface{}, length)
	for i := uint64(0); i < length; i++ {
		result[i] = int64(int8(d.buf[d.pos]))
		d.pos++
	}

	return result, nil
}

// decodePackedInt16 decodes a packed int16 array
func (d *Decoder) decodePackedInt16() (interface{}, error) {
	length, err := d.decodeVarint()
	if err != nil {
		return nil, err
	}

	if d.pos+int(length)*2 > len(d.buf) {
		return nil, ErrBufferTooShort
	}

	result := make([]interface{}, length)
	for i := uint64(0); i < length; i++ {
		val := int16(binary.LittleEndian.Uint16(d.buf[d.pos:]))
		result[i] = int64(val)
		d.pos += 2
	}

	return result, nil
}

// decodePackedInt32 decodes a packed int32 array
func (d *Decoder) decodePackedInt32() (interface{}, error) {
	length, err := d.decodeVarint()
	if err != nil {
		return nil, err
	}

	if d.pos+int(length)*4 > len(d.buf) {
		return nil, ErrBufferTooShort
	}

	result := make([]interface{}, length)
	for i := uint64(0); i < length; i++ {
		val := int32(binary.LittleEndian.Uint32(d.buf[d.pos:]))
		result[i] = int64(val)
		d.pos += 4
	}

	return result, nil
}

// decodePackedFloat32 decodes a packed float32 array
func (d *Decoder) decodePackedFloat32() (interface{}, error) {
	length, err := d.decodeVarint()
	if err != nil {
		return nil, err
	}

	if d.pos+int(length)*4 > len(d.buf) {
		return nil, ErrBufferTooShort
	}

	result := make([]interface{}, length)
	for i := uint64(0); i < length; i++ {
		bits := binary.LittleEndian.Uint32(d.buf[d.pos:])
		result[i] = float64(math.Float32frombits(bits))
		d.pos += 4
	}

	return result, nil
}

// decodePackedFloat64 decodes a packed float64 array
func (d *Decoder) decodePackedFloat64() (interface{}, error) {
	length, err := d.decodeVarint()
	if err != nil {
		return nil, err
	}

	if d.pos+int(length)*8 > len(d.buf) {
		return nil, ErrBufferTooShort
	}

	result := make([]interface{}, length)
	for i := uint64(0); i < length; i++ {
		bits := binary.LittleEndian.Uint64(d.buf[d.pos:])
		result[i] = math.Float64frombits(bits)
		d.pos += 8
	}

	return result, nil
}

// Convenience functions

// Encode encodes a value to BOOM binary format
func Encode(v interface{}) ([]byte, error) {
	return NewEncoder().Encode(v)
}

// EncodeForCompression encodes a value to BOOM binary format optimized for HTTP compression.
// Uses COLUMNAR encoding for uniform object arrays with RLE for constant columns.
func EncodeForCompression(v interface{}) ([]byte, error) {
	opts := DefaultOptions()
	opts.ForCompression = true
	return NewEncoderWithOptions(opts).Encode(v)
}

// Decode decodes BOOM binary to a Go value. Objects come back as
// map[string]interface{}, so the key order on the wire is lost - use
// DecodeOrdered to keep it.
func Decode(data []byte) (interface{}, error) {
	return NewDecoder().Decode(data)
}

// DecodeOrdered decodes BOOM binary with objects as *Object, preserving the key
// order the encoder wrote. Re-encoding the result reproduces the original byte
// sequence; JSON written from it (json.Marshal understands *Object) keeps the
// document's key order instead of Go's alphabetical map order.
func DecodeOrdered(data []byte) (interface{}, error) {
	opts := DefaultOptions()
	opts.OrderedObjects = true
	return NewDecoderWithOptions(opts).Decode(data)
}

// IsValidBoom checks if data is valid BOOM binary
func IsValidBoom(data []byte) bool {
	if len(data) < 6 {
		return false
	}
	return data[0] == 0x42 && data[1] == 0x4F && data[2] == 0x4F && data[3] == 0x4D
}

// IsASCII checks if a string contains only ASCII characters
func IsASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] > 127 {
			return false
		}
	}
	return true
}

// StringByteLen returns the byte length of a UTF-8 string
func StringByteLen(s string) int {
	return utf8.RuneCountInString(s)
}
