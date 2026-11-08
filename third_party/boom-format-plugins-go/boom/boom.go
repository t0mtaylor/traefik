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

	"github.com/t0mtaylor/boom-format/plugins/go/boom/quantum"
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
	Flags         = 0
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
	FlagBinaryObject    byte = 0x00
	FlagTextLZ          byte = 0x01
	FlagTextStored      byte = 0x06 // stored/uncompressed text (encoder store guard; NOT 0x02 = Binary LZ)
	FlagHTMLBinary      byte = 0x10
	FlagCSSBinary       byte = 0x11
	FlagJSBinary        byte = 0x12
	FlagTextZlib        byte = 0x03
	FlagQuantumJSON     byte = 0x25
	FlagQuantumBOOM     byte = 0x26
	FlagStreamingLZ     byte = 0x81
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
)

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

	// Write header
	e.buf = append(e.buf, magicBytes...)
	e.buf = append(e.buf, FormatVersion, Flags)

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
		if err := e.encodeObject(val); err != nil {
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

// isUniformObjectArray checks if all elements are objects with the same keys
// Returns sorted keys if uniform, nil otherwise
func (e *Encoder) isUniformObjectArray(arr []interface{}) []string {
	if len(arr) < 2 {
		return nil
	}

	first, ok := arr[0].(map[string]interface{})
	if !ok || len(first) == 0 {
		return nil
	}

	keys := make([]string, 0, len(first))
	for k := range first {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	for i := 1; i < len(arr); i++ {
		obj, ok := arr[i].(map[string]interface{})
		if !ok || len(obj) != len(first) {
			return nil
		}
		for _, k := range keys {
			if _, exists := obj[k]; !exists {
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
		obj := item.(map[string]interface{})
		for i, key := range keys {
			val := obj[key]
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
					obj := arr[i+j].(map[string]interface{})
					if obj[key].(bool) {
						b |= 1 << j
					}
				}
				e.buf = append(e.buf, b)
			}
		case TypePackedInt8:
			for _, item := range arr {
				obj := item.(map[string]interface{})
				e.buf = append(e.buf, byte(int8(toInt64(obj[key]))))
			}
		case TypePackedInt16:
			for _, item := range arr {
				obj := item.(map[string]interface{})
				v := int16(toInt64(obj[key]))
				e.buf = append(e.buf, byte(v), byte(v>>8))
			}
		case TypePackedInt32:
			for _, item := range arr {
				obj := item.(map[string]interface{})
				v := int32(toInt64(obj[key]))
				e.buf = append(e.buf, byte(v), byte(v>>8), byte(v>>16), byte(v>>24))
			}
		case TypePackedFloat64:
			for _, item := range arr {
				obj := item.(map[string]interface{})
				bits := math.Float64bits(obj[key].(float64))
				e.buf = append(e.buf,
					byte(bits), byte(bits>>8), byte(bits>>16), byte(bits>>24),
					byte(bits>>32), byte(bits>>40), byte(bits>>48), byte(bits>>56))
			}
		case TypeString:
			for _, item := range arr {
				obj := item.(map[string]interface{})
				e.encodeString(obj[key].(string))
			}
		default: // TypeArray - mixed types
			for _, item := range arr {
				obj := item.(map[string]interface{})
				if err := e.encodeValue(obj[key]); err != nil {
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
	firstObj := arr[0].(map[string]interface{})
	firstVal := firstObj[key]
	isConstant := len(arr) > 1 // Only use RLE if more than 1 row

	allBool := true
	allInt8 := true
	allInt16 := true
	allInt32 := true
	allFloat := true
	allString := true

	for _, item := range arr {
		obj := item.(map[string]interface{})
		val := obj[key]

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
		obj := item.(map[string]interface{})
		val := obj[key]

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

func (e *Encoder) encodeObject(obj map[string]interface{}) error {
	e.depth++
	if e.depth > e.opts.MaxDepth {
		return ErrMaxDepthReached
	}

	e.buf = append(e.buf, TypeObject)
	e.encodeVarint(uint64(len(obj)))

	for key, val := range obj {
		e.encodeString(key)
		if err := e.encodeValue(val); err != nil {
			return err
		}
	}

	e.depth--
	return nil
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
		return decodeQuantum(data)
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

	// Check for Text Zlib format (version 0x02, flag 0x03) and delegate
	if data[4] == 0x02 && flag == FlagTextZlib {
		text, err := TextDecodeZlib(data)
		if err != nil {
			return nil, err
		}
		return text, nil
	}

	// Check version
	if data[4] != FormatVersion {
		return nil, ErrInvalidVersion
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

// decodeQuantum handles BOOM payloads with Quantum compression (flags 0x25/0x26).
// It strips the 6-byte BOOM header and passes the remaining bytes to Quantum's Decompress.
// For flag 0x25 (Quantum JSON), the decompressed bytes are parsed as JSON.
// For flag 0x26 (Quantum BOOM Binary), the decompressed bytes are decoded as BOOM binary.
func decodeQuantum(data []byte) (interface{}, error) {
	if len(data) <= 6 {
		return nil, ErrBufferTooShort
	}

	flag := data[5]

	// Strip the 6-byte BOOM header; remaining bytes are the Quantum payload
	quantumPayload := data[6:]

	decompressed, err := quantum.Decompress(quantumPayload)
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
		// Decompressed data is BOOM binary - decode recursively
		return Decode(decompressed)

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

func (d *Decoder) decodeObject() (map[string]interface{}, error) {
	d.depth++
	if d.depth > d.opts.MaxDepth {
		return nil, ErrMaxDepthReached
	}

	length, err := d.decodeVarint()
	if err != nil {
		return nil, err
	}

	obj := make(map[string]interface{}, length)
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
		obj[key] = val
	}

	d.depth--
	return obj, nil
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
		obj := make(map[string]interface{}, numCols)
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
			obj[colNames[col]] = val
		}
		result[row] = obj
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

	// Initialize empty rows
	result := make([]interface{}, numRows)
	for r := uint64(0); r < numRows; r++ {
		result[r] = make(map[string]interface{}, numCols)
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
				result[r].(map[string]interface{})[colName] = constValue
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
					result[i+j].(map[string]interface{})[colName] = (b & (1 << j)) != 0
				}
			}

		case TypePackedInt8:
			for r := uint64(0); r < numRows; r++ {
				if d.pos >= len(d.buf) {
					return nil, ErrBufferTooShort
				}
				result[r].(map[string]interface{})[colName] = int64(int8(d.buf[d.pos]))
				d.pos++
			}

		case TypePackedInt16:
			for r := uint64(0); r < numRows; r++ {
				if d.pos+2 > len(d.buf) {
					return nil, ErrBufferTooShort
				}
				v := int16(binary.LittleEndian.Uint16(d.buf[d.pos:]))
				result[r].(map[string]interface{})[colName] = int64(v)
				d.pos += 2
			}

		case TypePackedInt32:
			for r := uint64(0); r < numRows; r++ {
				if d.pos+4 > len(d.buf) {
					return nil, ErrBufferTooShort
				}
				v := int32(binary.LittleEndian.Uint32(d.buf[d.pos:]))
				result[r].(map[string]interface{})[colName] = int64(v)
				d.pos += 4
			}

		case TypePackedFloat64:
			for r := uint64(0); r < numRows; r++ {
				if d.pos+8 > len(d.buf) {
					return nil, ErrBufferTooShort
				}
				bits := binary.LittleEndian.Uint64(d.buf[d.pos:])
				result[r].(map[string]interface{})[colName] = math.Float64frombits(bits)
				d.pos += 8
			}

		case TypeString:
			for r := uint64(0); r < numRows; r++ {
				s, err := d.decodeStringValue()
				if err != nil {
					return nil, err
				}
				result[r].(map[string]interface{})[colName] = s
			}

		default:
			// Mixed type - decode normally
			for r := uint64(0); r < numRows; r++ {
				v, err := d.decodeValue()
				if err != nil {
					return nil, err
				}
				result[r].(map[string]interface{})[colName] = v
			}
		}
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

// Decode decodes BOOM binary to a Go value
func Decode(data []byte) (interface{}, error) {
	return NewDecoder().Decode(data)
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
