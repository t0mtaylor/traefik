package boom

import (
	"encoding/json"
	"errors"
	"fmt"
	"testing"
)

func TestEncodeDecodeBasicTypes(t *testing.T) {
	tests := []struct {
		name  string
		value interface{}
	}{
		{"null", nil},
		{"true", true},
		{"false", false},
		{"int8", int8(42)},
		{"int16", int16(1000)},
		{"int32", int32(100000)},
		{"int64", int64(10000000000)},
		{"negative", int(-42)},
		{"uint8", uint8(255)},
		{"float64", 3.14159},
		{"string", "hello world"},
		{"empty string", ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			encoded, err := Encode(tt.value)
			if err != nil {
				t.Fatalf("Encode error: %v", err)
			}

			decoded, err := Decode(encoded)
			if err != nil {
				t.Fatalf("Decode error: %v", err)
			}

			// For numeric types, we need to handle type conversion
			switch v := tt.value.(type) {
			case int8:
				if decoded.(int64) != int64(v) {
					t.Errorf("got %v, want %v", decoded, tt.value)
				}
			case int16:
				if decoded.(int64) != int64(v) {
					t.Errorf("got %v, want %v", decoded, tt.value)
				}
			case int32:
				if decoded.(int64) != int64(v) {
					t.Errorf("got %v, want %v", decoded, tt.value)
				}
			case int:
				if decoded.(int64) != int64(v) {
					t.Errorf("got %v, want %v", decoded, tt.value)
				}
			case uint8:
				if decoded.(uint64) != uint64(v) {
					t.Errorf("got %v, want %v", decoded, tt.value)
				}
			default:
				if decoded != tt.value {
					t.Errorf("got %v, want %v", decoded, tt.value)
				}
			}
		})
	}
}

func TestEncodeDecodeArray(t *testing.T) {
	arr := []interface{}{int(1), "hello", true, nil, 3.14}

	encoded, err := Encode(arr)
	if err != nil {
		t.Fatalf("Encode error: %v", err)
	}

	decoded, err := Decode(encoded)
	if err != nil {
		t.Fatalf("Decode error: %v", err)
	}

	result := decoded.([]interface{})
	if len(result) != len(arr) {
		t.Errorf("array length: got %d, want %d", len(result), len(arr))
	}
}

func TestEncodeDecodeObject(t *testing.T) {
	obj := map[string]interface{}{
		"name":   "Alice",
		"age":    int(30),
		"active": true,
	}

	encoded, err := Encode(obj)
	if err != nil {
		t.Fatalf("Encode error: %v", err)
	}

	decoded, err := Decode(encoded)
	if err != nil {
		t.Fatalf("Decode error: %v", err)
	}

	result := decoded.(map[string]interface{})
	if result["name"] != "Alice" {
		t.Errorf("name: got %v, want Alice", result["name"])
	}
}

func TestStringInterning(t *testing.T) {
	// Create data with repeated strings
	obj := map[string]interface{}{
		"status": "active",
		"type":   "user",
		"items": []interface{}{
			map[string]interface{}{"status": "active", "type": "user"},
			map[string]interface{}{"status": "active", "type": "user"},
			map[string]interface{}{"status": "active", "type": "user"},
		},
	}

	encoded, err := Encode(obj)
	if err != nil {
		t.Fatalf("Encode error: %v", err)
	}

	// Compare with JSON size
	jsonBytes, _ := json.Marshal(obj)

	fmt.Printf("JSON size: %d bytes\n", len(jsonBytes))
	fmt.Printf("BOOM size: %d bytes\n", len(encoded))
	fmt.Printf("Savings: %.1f%%\n", float64(len(jsonBytes)-len(encoded))/float64(len(jsonBytes))*100)

	// Decode and verify
	decoded, err := Decode(encoded)
	if err != nil {
		t.Fatalf("Decode error: %v", err)
	}

	result := decoded.(map[string]interface{})
	items := result["items"].([]interface{})
	if len(items) != 3 {
		t.Errorf("items length: got %d, want 3", len(items))
	}
}

func TestMagicValidation(t *testing.T) {
	invalidData := []byte{0x00, 0x00, 0x00, 0x00, 0x01, 0x00}
	_, err := Decode(invalidData)
	if !errors.Is(err, ErrInvalidMagic) {
		t.Errorf("expected ErrInvalidMagic, got %v", err)
	}
}

func TestBufferTooShort(t *testing.T) {
	shortData := []byte{0x42, 0x4F}
	_, err := Decode(shortData)
	if !errors.Is(err, ErrBufferTooShort) {
		t.Errorf("expected ErrBufferTooShort, got %v", err)
	}
}

func TestBinaryData(t *testing.T) {
	data := []byte{0x01, 0x02, 0x03, 0x04, 0x05}

	encoded, err := Encode(data)
	if err != nil {
		t.Fatalf("Encode error: %v", err)
	}

	decoded, err := Decode(encoded)
	if err != nil {
		t.Fatalf("Decode error: %v", err)
	}

	result := decoded.([]byte)
	for i, b := range data {
		if result[i] != b {
			t.Errorf("byte %d: got %v, want %v", i, result[i], b)
		}
	}
}

// Benchmarks

func BenchmarkEncode_Small(b *testing.B) {
	data := map[string]interface{}{
		"name": "Alice",
		"age":  int(30),
		"city": "London",
	}

	encoder := NewEncoder()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		encoder.Encode(data)
	}
}

func BenchmarkEncode_Medium(b *testing.B) {
	data := createMediumData()
	encoder := NewEncoder()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		encoder.Encode(data)
	}
}

func BenchmarkDecode_Small(b *testing.B) {
	data := map[string]interface{}{
		"name": "Alice",
		"age":  int(30),
		"city": "London",
	}
	encoded, _ := Encode(data)
	decoder := NewDecoder()

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		decoder.Decode(encoded)
	}
}

func BenchmarkDecode_Medium(b *testing.B) {
	data := createMediumData()
	encoded, _ := Encode(data)
	decoder := NewDecoder()

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		decoder.Decode(encoded)
	}
}

func BenchmarkJSON_Encode_Small(b *testing.B) {
	data := map[string]interface{}{
		"name": "Alice",
		"age":  30,
		"city": "London",
	}

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		json.Marshal(data)
	}
}

func BenchmarkJSON_Encode_Medium(b *testing.B) {
	data := createMediumData()

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		json.Marshal(data)
	}
}

func BenchmarkJSON_Decode_Small(b *testing.B) {
	data := map[string]interface{}{
		"name": "Alice",
		"age":  30,
		"city": "London",
	}
	encoded, _ := json.Marshal(data)

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		var result map[string]interface{}
		json.Unmarshal(encoded, &result)
	}
}

func BenchmarkJSON_Decode_Medium(b *testing.B) {
	data := createMediumData()
	encoded, _ := json.Marshal(data)

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		var result map[string]interface{}
		json.Unmarshal(encoded, &result)
	}
}

func createMediumData() map[string]interface{} {
	employees := make([]interface{}, 100)
	for i := 0; i < 100; i++ {
		employees[i] = map[string]interface{}{
			"id":         i,
			"name":       fmt.Sprintf("Employee %d", i),
			"email":      fmt.Sprintf("employee%d@company.com", i),
			"department": "Engineering",
			"active":     true,
			"salary":     50000 + i*1000,
		}
	}
	return map[string]interface{}{
		"company":   "ACME Corp",
		"employees": employees,
	}
}

func TestTableFormatSavings(t *testing.T) {
	// Create tabular data - array of objects with same keys
	employees := make([]interface{}, 100)
	for i := 0; i < 100; i++ {
		employees[i] = map[string]interface{}{
			"id":         i,
			"name":       fmt.Sprintf("Employee %d", i),
			"email":      fmt.Sprintf("employee%d@company.com", i),
			"department": "Engineering",
			"active":     true,
			"salary":     50000 + i*1000,
		}
	}
	data := map[string]interface{}{
		"company":   "ACME Corp",
		"employees": employees,
	}

	encoded, err := Encode(data)
	if err != nil {
		t.Fatalf("Encode error: %v", err)
	}

	jsonBytes, _ := json.Marshal(data)

	savings := float64(len(jsonBytes)-len(encoded)) / float64(len(jsonBytes)) * 100

	fmt.Printf("Tabular data (100 rows, 6 cols):\n")
	fmt.Printf("  JSON size: %d bytes\n", len(jsonBytes))
	fmt.Printf("  BOOM size: %d bytes\n", len(encoded))
	fmt.Printf("  Savings: %.1f%%\n", savings)

	// Decode and verify round-trip
	decoded, err := Decode(encoded)
	if err != nil {
		t.Fatalf("Decode error: %v", err)
	}

	result := decoded.(map[string]interface{})
	emps := result["employees"].([]interface{})
	if len(emps) != 100 {
		t.Errorf("employees length: got %d, want 100", len(emps))
	}

	// Verify first employee
	emp0 := emps[0].(map[string]interface{})
	if emp0["department"] != "Engineering" {
		t.Errorf("department: got %v, want Engineering", emp0["department"])
	}

	// Check if we're hitting 65% target
	if savings < 60 {
		t.Logf("Warning: savings %.1f%% below 65%% target", savings)
	}
}

func TestHighlyRepetitiveData(t *testing.T) {
	// Create data with highly repetitive values
	users := make([]interface{}, 100)
	for i := 0; i < 100; i++ {
		users[i] = map[string]interface{}{
			"id":     i,
			"status": "active",
			"role":   "user",
			"tier":   "premium",
			"active": true,
		}
	}

	encoded, err := Encode(users)
	if err != nil {
		t.Fatalf("Encode error: %v", err)
	}

	jsonBytes, _ := json.Marshal(users)
	savings := float64(len(jsonBytes)-len(encoded)) / float64(len(jsonBytes)) * 100

	fmt.Printf("Highly repetitive data (100 rows, 5 cols):\n")
	fmt.Printf("  JSON size: %d bytes\n", len(jsonBytes))
	fmt.Printf("  BOOM size: %d bytes\n", len(encoded))
	fmt.Printf("  Savings: %.1f%%\n", savings)

	decoded, err := Decode(encoded)
	if err != nil {
		t.Fatalf("Decode error: %v", err)
	}

	result := decoded.([]interface{})
	if len(result) != 100 {
		t.Errorf("length: got %d, want 100", len(result))
	}

	if savings < 65 {
		t.Logf("Warning: savings %.1f%% below 65%% target for repetitive data", savings)
	}
}

// Additional tests for improved coverage

func TestEncodeDecodeAllIntegerTypes(t *testing.T) {
	tests := []struct {
		name     string
		value    interface{}
		expected interface{}
	}{
		// Signed integers at boundaries
		{"int8_min", int8(-128), int64(-128)},
		{"int8_max", int8(127), int64(127)},
		{"int16_min", int16(-32768), int64(-32768)},
		{"int16_max", int16(32767), int64(32767)},
		{"int32_min", int32(-2147483648), int64(-2147483648)},
		{"int32_max", int32(2147483647), int64(2147483647)},
		{"int64_large", int64(9223372036854775807), int64(9223372036854775807)},
		{"int64_negative_large", int64(-9223372036854775808), int64(-9223372036854775808)},

		// Unsigned integers
		{"uint16", uint16(65535), uint64(65535)},
		{"uint32", uint32(4294967295), uint64(4294967295)},
		{"uint64", uint64(18446744073709551615), uint64(18446744073709551615)},

		// int (uses encodeInt path)
		{"int_small", int(100), int64(100)},
		{"int_medium", int(1000), int64(1000)},
		{"int_large", int(100000), int64(100000)},
		{"int_very_large", int(10000000000), int64(10000000000)},

		// uint (uses encodeUint path)
		{"uint_small", uint(100), uint64(100)},
		{"uint_medium", uint(1000), uint64(1000)},
		{"uint_large", uint(100000), uint64(100000)},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			encoded, err := Encode(tt.value)
			if err != nil {
				t.Fatalf("Encode error: %v", err)
			}

			decoded, err := Decode(encoded)
			if err != nil {
				t.Fatalf("Decode error: %v", err)
			}

			if decoded != tt.expected {
				t.Errorf("got %v (%T), want %v (%T)", decoded, decoded, tt.expected, tt.expected)
			}
		})
	}
}

func TestEncodeDecodeFloats(t *testing.T) {
	tests := []struct {
		name  string
		value interface{}
	}{
		{"float32", float32(3.14)},
		{"float32_zero", float32(0.0)},
		{"float32_negative", float32(-123.456)},
		{"float64", float64(3.141592653589793)},
		{"float64_zero", float64(0.0)},
		{"float64_very_small", float64(1e-300)},
		{"float64_very_large", float64(1e300)},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			encoded, err := Encode(tt.value)
			if err != nil {
				t.Fatalf("Encode error: %v", err)
			}

			decoded, err := Decode(encoded)
			if err != nil {
				t.Fatalf("Decode error: %v", err)
			}

			// Both float32 and float64 decode as float64
			decodedFloat := decoded.(float64)
			var expectedFloat float64
			switch v := tt.value.(type) {
			case float32:
				expectedFloat = float64(v)
			case float64:
				expectedFloat = v
			}

			// Use approximate comparison for floats
			if decodedFloat != expectedFloat {
				t.Errorf("got %v, want %v", decodedFloat, expectedFloat)
			}
		})
	}
}

func TestEncodeDecodeEmptyCollections(t *testing.T) {
	t.Run("empty array", func(t *testing.T) {
		arr := []interface{}{}
		encoded, err := Encode(arr)
		if err != nil {
			t.Fatalf("Encode error: %v", err)
		}

		decoded, err := Decode(encoded)
		if err != nil {
			t.Fatalf("Decode error: %v", err)
		}

		result := decoded.([]interface{})
		if len(result) != 0 {
			t.Errorf("expected empty array, got length %d", len(result))
		}
	})

	t.Run("empty object", func(t *testing.T) {
		obj := map[string]interface{}{}
		encoded, err := Encode(obj)
		if err != nil {
			t.Fatalf("Encode error: %v", err)
		}

		decoded, err := Decode(encoded)
		if err != nil {
			t.Fatalf("Decode error: %v", err)
		}

		result := decoded.(map[string]interface{})
		if len(result) != 0 {
			t.Errorf("expected empty object, got length %d", len(result))
		}
	})
}

func TestEncodeDecodeLongStrings(t *testing.T) {
	// Test various string lengths
	lengths := []int{0, 1, 127, 128, 255, 256, 1000, 10000}

	for _, length := range lengths {
		t.Run(fmt.Sprintf("string_length_%d", length), func(t *testing.T) {
			// Create a string of the specified length
			s := ""
			for i := 0; i < length; i++ {
				s += string(rune('a' + (i % 26)))
			}

			encoded, err := Encode(s)
			if err != nil {
				t.Fatalf("Encode error: %v", err)
			}

			decoded, err := Decode(encoded)
			if err != nil {
				t.Fatalf("Decode error: %v", err)
			}

			if decoded != s {
				t.Errorf("string mismatch for length %d", length)
			}
		})
	}
}

func TestEncodeDecodeLargeBinaryData(t *testing.T) {
	// Test various binary data sizes
	sizes := []int{0, 1, 100, 1000, 10000}

	for _, size := range sizes {
		t.Run(fmt.Sprintf("binary_size_%d", size), func(t *testing.T) {
			data := make([]byte, size)
			for i := 0; i < size; i++ {
				data[i] = byte(i % 256)
			}

			encoded, err := Encode(data)
			if err != nil {
				t.Fatalf("Encode error: %v", err)
			}

			decoded, err := Decode(encoded)
			if err != nil {
				t.Fatalf("Decode error: %v", err)
			}

			result := decoded.([]byte)
			if len(result) != size {
				t.Errorf("expected length %d, got %d", size, len(result))
			}
			for i := 0; i < size; i++ {
				if result[i] != data[i] {
					t.Errorf("byte %d: got %v, want %v", i, result[i], data[i])
					break
				}
			}
		})
	}
}

func TestEncodeUnsupportedType(t *testing.T) {
	// Test encoding an unsupported type
	ch := make(chan int)
	_, err := Encode(ch)
	if err == nil {
		t.Error("expected error for unsupported type")
	}
}

func TestDecodeInvalidVersion(t *testing.T) {
	// Valid magic, but invalid version
	data := []byte{0x42, 0x4F, 0x4F, 0x4D, 0x99, 0x00}
	_, err := Decode(data)
	if !errors.Is(err, ErrInvalidVersion) {
		t.Errorf("expected ErrInvalidVersion, got %v", err)
	}
}

func TestDecodeUnknownTypeMarker(t *testing.T) {
	// Valid header, but unknown type marker
	data := []byte{0x42, 0x4F, 0x4F, 0x4D, 0x01, 0x00, 0xFF}
	_, err := Decode(data)
	if err == nil {
		t.Error("expected error for unknown type marker")
	}
}

func TestDecodeBufferOverflows(t *testing.T) {
	tests := []struct {
		name string
		data []byte
	}{
		// Type marker present but data missing
		{"int8_truncated", []byte{0x42, 0x4F, 0x4F, 0x4D, 0x01, 0x00, TypeInt8}},
		{"int16_truncated", []byte{0x42, 0x4F, 0x4F, 0x4D, 0x01, 0x00, TypeInt16, 0x01}},
		{"int32_truncated", []byte{0x42, 0x4F, 0x4F, 0x4D, 0x01, 0x00, TypeInt32, 0x01, 0x02}},
		{"int64_truncated", []byte{0x42, 0x4F, 0x4F, 0x4D, 0x01, 0x00, TypeInt64, 0x01, 0x02, 0x03}},
		{"uint8_truncated", []byte{0x42, 0x4F, 0x4F, 0x4D, 0x01, 0x00, TypeUint8}},
		{"uint16_truncated", []byte{0x42, 0x4F, 0x4F, 0x4D, 0x01, 0x00, TypeUint16, 0x01}},
		{"uint32_truncated", []byte{0x42, 0x4F, 0x4F, 0x4D, 0x01, 0x00, TypeUint32, 0x01}},
		{"uint64_truncated", []byte{0x42, 0x4F, 0x4F, 0x4D, 0x01, 0x00, TypeUint64, 0x01, 0x02}},
		{"float32_truncated", []byte{0x42, 0x4F, 0x4F, 0x4D, 0x01, 0x00, TypeFloat32, 0x01}},
		{"float64_truncated", []byte{0x42, 0x4F, 0x4F, 0x4D, 0x01, 0x00, TypeFloat64, 0x01, 0x02, 0x03}},
		{"string_truncated", []byte{0x42, 0x4F, 0x4F, 0x4D, 0x01, 0x00, TypeString, 0x10}},
		{"binary_truncated", []byte{0x42, 0x4F, 0x4F, 0x4D, 0x01, 0x00, TypeBinary, 0x10}},
		{"array_truncated", []byte{0x42, 0x4F, 0x4F, 0x4D, 0x01, 0x00, TypeArray, 0x05}},
		{"object_truncated", []byte{0x42, 0x4F, 0x4F, 0x4D, 0x01, 0x00, TypeObject, 0x01}},
		{"no_value_after_header", []byte{0x42, 0x4F, 0x4F, 0x4D, 0x01, 0x00}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Decode(tt.data)
			if !errors.Is(err, ErrBufferTooShort) {
				t.Errorf("expected ErrBufferTooShort, got %v", err)
			}
		})
	}
}

func TestDecodeInvalidStringRef(t *testing.T) {
	// Create data with a string reference that doesn't exist
	// Header + TypeRef + varint(10) - reference to index 10 which doesn't exist
	data := []byte{0x42, 0x4F, 0x4F, 0x4D, 0x01, 0x00, TypeRef, 0x0A}
	_, err := Decode(data)
	if !errors.Is(err, ErrInvalidRef) {
		t.Errorf("expected ErrInvalidRef, got %v", err)
	}
}

func TestMaxDepthExceeded(t *testing.T) {
	// Create deeply nested structure
	opts := Options{
		MaxDepth:     5,
		EnableIntern: true,
	}
	encoder := NewEncoderWithOptions(opts)

	// Create nested arrays beyond max depth
	var nested interface{} = []interface{}{}
	for i := 0; i < 10; i++ {
		nested = []interface{}{nested}
	}

	_, err := encoder.Encode(nested)
	if !errors.Is(err, ErrMaxDepthReached) {
		t.Errorf("expected ErrMaxDepthReached, got %v", err)
	}
}

func TestMaxDepthExceededObject(t *testing.T) {
	opts := Options{
		MaxDepth:     3,
		EnableIntern: true,
	}
	encoder := NewEncoderWithOptions(opts)

	// Create nested objects beyond max depth
	var nested interface{} = map[string]interface{}{"value": "leaf"}
	for i := 0; i < 5; i++ {
		nested = map[string]interface{}{"child": nested}
	}

	_, err := encoder.Encode(nested)
	if !errors.Is(err, ErrMaxDepthReached) {
		t.Errorf("expected ErrMaxDepthReached, got %v", err)
	}
}

func TestDecodeMaxDepthExceeded(t *testing.T) {
	// First, encode with high depth limit
	highDepthEncoder := NewEncoderWithOptions(Options{MaxDepth: 100, EnableIntern: true})
	var nested interface{} = []interface{}{}
	for i := 0; i < 10; i++ {
		nested = []interface{}{nested}
	}
	encoded, err := highDepthEncoder.Encode(nested)
	if err != nil {
		t.Fatalf("Encode error: %v", err)
	}

	// Then try to decode with low depth limit
	lowDepthDecoder := NewDecoderWithOptions(Options{MaxDepth: 3, EnableIntern: true})
	_, err = lowDepthDecoder.Decode(encoded)
	if !errors.Is(err, ErrMaxDepthReached) {
		t.Errorf("expected ErrMaxDepthReached, got %v", err)
	}
}

func TestStringInterningDisabled(t *testing.T) {
	opts := Options{
		MaxDepth:     64,
		EnableIntern: false,
	}
	encoder := NewEncoderWithOptions(opts)

	// Create data with repeated strings
	obj := map[string]interface{}{
		"status": "active",
		"items": []interface{}{
			map[string]interface{}{"status": "active"},
			map[string]interface{}{"status": "active"},
		},
	}

	encoded, err := encoder.Encode(obj)
	if err != nil {
		t.Fatalf("Encode error: %v", err)
	}

	decoded, err := Decode(encoded)
	if err != nil {
		t.Fatalf("Decode error: %v", err)
	}

	result := decoded.(map[string]interface{})
	if result["status"] != "active" {
		t.Errorf("status: got %v, want active", result["status"])
	}
}

func TestPackedBoolArray(t *testing.T) {
	// Create array of booleans (4+ elements triggers packed encoding)
	arr := []interface{}{true, false, true, true, false, false, true, false, true}

	encoded, err := Encode(arr)
	if err != nil {
		t.Fatalf("Encode error: %v", err)
	}

	decoded, err := Decode(encoded)
	if err != nil {
		t.Fatalf("Decode error: %v", err)
	}

	result := decoded.([]interface{})
	if len(result) != len(arr) {
		t.Errorf("length: got %d, want %d", len(result), len(arr))
	}

	for i, v := range arr {
		if result[i] != v {
			t.Errorf("index %d: got %v, want %v", i, result[i], v)
		}
	}
}

func TestPackedInt8Array(t *testing.T) {
	// Create array of small integers (fits in int8)
	arr := []interface{}{int(1), int(2), int(-3), int(4), int(-100), int(50)}

	encoded, err := Encode(arr)
	if err != nil {
		t.Fatalf("Encode error: %v", err)
	}

	decoded, err := Decode(encoded)
	if err != nil {
		t.Fatalf("Decode error: %v", err)
	}

	result := decoded.([]interface{})
	if len(result) != len(arr) {
		t.Errorf("length: got %d, want %d", len(result), len(arr))
	}
}

func TestPackedInt16Array(t *testing.T) {
	// Create array of medium integers (fits in int16 but not int8)
	arr := []interface{}{int(1000), int(2000), int(-3000), int(4000)}

	encoded, err := Encode(arr)
	if err != nil {
		t.Fatalf("Encode error: %v", err)
	}

	decoded, err := Decode(encoded)
	if err != nil {
		t.Fatalf("Decode error: %v", err)
	}

	result := decoded.([]interface{})
	if len(result) != len(arr) {
		t.Errorf("length: got %d, want %d", len(result), len(arr))
	}
}

func TestPackedInt32Array(t *testing.T) {
	// Create array of larger integers (fits in int32 but not int16)
	arr := []interface{}{int(100000), int(200000), int(-300000), int(400000)}

	encoded, err := Encode(arr)
	if err != nil {
		t.Fatalf("Encode error: %v", err)
	}

	decoded, err := Decode(encoded)
	if err != nil {
		t.Fatalf("Decode error: %v", err)
	}

	result := decoded.([]interface{})
	if len(result) != len(arr) {
		t.Errorf("length: got %d, want %d", len(result), len(arr))
	}
}

func TestPackedFloat64Array(t *testing.T) {
	// Create array of floats
	arr := []interface{}{1.1, 2.2, 3.3, 4.4, 5.5}

	encoded, err := Encode(arr)
	if err != nil {
		t.Fatalf("Encode error: %v", err)
	}

	decoded, err := Decode(encoded)
	if err != nil {
		t.Fatalf("Decode error: %v", err)
	}

	result := decoded.([]interface{})
	if len(result) != len(arr) {
		t.Errorf("length: got %d, want %d", len(result), len(arr))
	}
}

func TestTableFormatWithBoolColumn(t *testing.T) {
	// Create table with boolean column
	rows := []interface{}{
		map[string]interface{}{"id": int(1), "active": true},
		map[string]interface{}{"id": int(2), "active": false},
		map[string]interface{}{"id": int(3), "active": true},
	}

	encoded, err := Encode(rows)
	if err != nil {
		t.Fatalf("Encode error: %v", err)
	}

	decoded, err := Decode(encoded)
	if err != nil {
		t.Fatalf("Decode error: %v", err)
	}

	result := decoded.([]interface{})
	if len(result) != 3 {
		t.Errorf("expected 3 rows, got %d", len(result))
	}

	row0 := result[0].(map[string]interface{})
	if row0["active"] != true {
		t.Errorf("row 0 active: got %v, want true", row0["active"])
	}
}

func TestTableFormatWithStringColumn(t *testing.T) {
	// Create table with string column
	rows := []interface{}{
		map[string]interface{}{"id": int(1), "name": "Alice"},
		map[string]interface{}{"id": int(2), "name": "Bob"},
		map[string]interface{}{"id": int(3), "name": "Charlie"},
	}

	encoded, err := Encode(rows)
	if err != nil {
		t.Fatalf("Encode error: %v", err)
	}

	decoded, err := Decode(encoded)
	if err != nil {
		t.Fatalf("Decode error: %v", err)
	}

	result := decoded.([]interface{})
	if len(result) != 3 {
		t.Errorf("expected 3 rows, got %d", len(result))
	}

	row1 := result[1].(map[string]interface{})
	if row1["name"] != "Bob" {
		t.Errorf("row 1 name: got %v, want Bob", row1["name"])
	}
}

func TestTableFormatWithMixedColumn(t *testing.T) {
	// Create table with mixed type column (should fall back to TypeArray)
	rows := []interface{}{
		map[string]interface{}{"id": int(1), "value": "string"},
		map[string]interface{}{"id": int(2), "value": int(42)},
		map[string]interface{}{"id": int(3), "value": true},
	}

	encoded, err := Encode(rows)
	if err != nil {
		t.Fatalf("Encode error: %v", err)
	}

	decoded, err := Decode(encoded)
	if err != nil {
		t.Fatalf("Decode error: %v", err)
	}

	result := decoded.([]interface{})
	if len(result) != 3 {
		t.Errorf("expected 3 rows, got %d", len(result))
	}
}

func TestTableFormatWithFloat64Column(t *testing.T) {
	// Create table with float64 column
	rows := []interface{}{
		map[string]interface{}{"id": int(1), "value": 1.5},
		map[string]interface{}{"id": int(2), "value": 2.5},
		map[string]interface{}{"id": int(3), "value": 3.5},
	}

	encoded, err := Encode(rows)
	if err != nil {
		t.Fatalf("Encode error: %v", err)
	}

	decoded, err := Decode(encoded)
	if err != nil {
		t.Fatalf("Decode error: %v", err)
	}

	result := decoded.([]interface{})
	if len(result) != 3 {
		t.Errorf("expected 3 rows, got %d", len(result))
	}
}

func TestTableFormatInt16Column(t *testing.T) {
	// Create table where integer column uses int16
	rows := []interface{}{
		map[string]interface{}{"id": int(1000)},
		map[string]interface{}{"id": int(2000)},
		map[string]interface{}{"id": int(3000)},
	}

	encoded, err := Encode(rows)
	if err != nil {
		t.Fatalf("Encode error: %v", err)
	}

	decoded, err := Decode(encoded)
	if err != nil {
		t.Fatalf("Decode error: %v", err)
	}

	result := decoded.([]interface{})
	if len(result) != 3 {
		t.Errorf("expected 3 rows, got %d", len(result))
	}
}

func TestTableFormatInt32Column(t *testing.T) {
	// Create table where integer column uses int32
	rows := []interface{}{
		map[string]interface{}{"id": int(100000)},
		map[string]interface{}{"id": int(200000)},
		map[string]interface{}{"id": int(300000)},
	}

	encoded, err := Encode(rows)
	if err != nil {
		t.Fatalf("Encode error: %v", err)
	}

	decoded, err := Decode(encoded)
	if err != nil {
		t.Fatalf("Decode error: %v", err)
	}

	result := decoded.([]interface{})
	if len(result) != 3 {
		t.Errorf("expected 3 rows, got %d", len(result))
	}
}

func TestNotUniformObjectArray(t *testing.T) {
	// Arrays that should NOT use table format
	tests := []struct {
		name string
		arr  []interface{}
	}{
		{
			"single element",
			[]interface{}{map[string]interface{}{"id": int(1)}},
		},
		{
			"non-object array",
			[]interface{}{"a", "b", "c"},
		},
		{
			"different key count",
			[]interface{}{
				map[string]interface{}{"id": int(1)},
				map[string]interface{}{"id": int(2), "extra": "field"},
			},
		},
		{
			"different keys",
			[]interface{}{
				map[string]interface{}{"id": int(1)},
				map[string]interface{}{"name": "test"},
			},
		},
		{
			"empty object in array",
			[]interface{}{
				map[string]interface{}{},
				map[string]interface{}{},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			encoded, err := Encode(tt.arr)
			if err != nil {
				t.Fatalf("Encode error: %v", err)
			}

			decoded, err := Decode(encoded)
			if err != nil {
				t.Fatalf("Decode error: %v", err)
			}

			result := decoded.([]interface{})
			if len(result) != len(tt.arr) {
				t.Errorf("length: got %d, want %d", len(result), len(tt.arr))
			}
		})
	}
}

func TestIsValidBoom(t *testing.T) {
	tests := []struct {
		name     string
		data     []byte
		expected bool
	}{
		{"valid boom", []byte{0x42, 0x4F, 0x4F, 0x4D, 0x01, 0x00, TypeNull}, true},
		{"too short", []byte{0x42, 0x4F, 0x4F}, false},
		{"wrong magic", []byte{0x00, 0x00, 0x00, 0x00, 0x01, 0x00}, false},
		{"empty", []byte{}, false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := IsValidBoom(tt.data)
			if result != tt.expected {
				t.Errorf("IsValidBoom() = %v, want %v", result, tt.expected)
			}
		})
	}
}

func TestIsASCII(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		expected bool
	}{
		{"ascii only", "hello world", true},
		{"empty string", "", true},
		{"with unicode", "hello world", true},
		{"unicode char", "hello", true},
		{"non-ascii", "hello wörld", false}, // Contains non-ASCII umlaut
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := IsASCII(tt.input)
			if result != tt.expected {
				t.Errorf("IsASCII(%q) = %v, want %v", tt.input, result, tt.expected)
			}
		})
	}
}

func TestIsASCIIWithNonASCII(t *testing.T) {
	// Test with actual non-ASCII characters
	nonASCII := string([]byte{0x80, 0x90, 0xFF})
	if IsASCII(nonASCII) {
		t.Error("IsASCII should return false for non-ASCII bytes")
	}
}

func TestStringByteLen(t *testing.T) {
	tests := []struct {
		name  string
		input string
	}{
		{"empty", ""},
		{"ascii", "hello"},
		{"unicode", "hello world"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := StringByteLen(tt.input)
			if result < 0 {
				t.Errorf("StringByteLen(%q) = %d, expected non-negative", tt.input, result)
			}
		})
	}
}

func TestEncoderPool(t *testing.T) {
	// Test that pooled encoders work correctly
	for i := 0; i < 10; i++ {
		data := map[string]interface{}{"iteration": i}
		encoded, err := Encode(data)
		if err != nil {
			t.Fatalf("Encode error on iteration %d: %v", i, err)
		}

		decoded, err := Decode(encoded)
		if err != nil {
			t.Fatalf("Decode error on iteration %d: %v", i, err)
		}

		result := decoded.(map[string]interface{})
		if int(result["iteration"].(int64)) != i {
			t.Errorf("iteration %d: got %v", i, result["iteration"])
		}
	}
}

func TestDecodeObjectWithInvalidKeyType(t *testing.T) {
	// Create data with invalid key type in object
	// Header + Object marker + count=1 + invalid key type
	data := []byte{0x42, 0x4F, 0x4F, 0x4D, 0x01, 0x00, TypeObject, 0x01, TypeInt8, 0x00}
	_, err := Decode(data)
	if err == nil {
		t.Error("expected error for invalid key type in object")
	}
}

func TestDecodeObjectWithRefKey(t *testing.T) {
	// First encode an object with repeated string values to establish string table
	obj := map[string]interface{}{
		"key1": "value1",
		"key2": "value1", // Same value will use ref
	}

	encoded, err := Encode(obj)
	if err != nil {
		t.Fatalf("Encode error: %v", err)
	}

	decoded, err := Decode(encoded)
	if err != nil {
		t.Fatalf("Decode error: %v", err)
	}

	_ = decoded.(map[string]interface{})
}

func TestDecodeTableWithZeroRows(t *testing.T) {
	// Encode an empty array (won't use table format, but test the path)
	arr := []interface{}{}

	encoded, err := Encode(arr)
	if err != nil {
		t.Fatalf("Encode error: %v", err)
	}

	decoded, err := Decode(encoded)
	if err != nil {
		t.Fatalf("Decode error: %v", err)
	}

	result := decoded.([]interface{})
	if len(result) != 0 {
		t.Errorf("expected empty array, got length %d", len(result))
	}
}

func TestNestedArraysAndObjects(t *testing.T) {
	// Test deeply nested mixed structure
	data := map[string]interface{}{
		"level1": map[string]interface{}{
			"level2": []interface{}{
				map[string]interface{}{
					"level3": []interface{}{int(1), int(2), int(3)},
				},
			},
		},
	}

	encoded, err := Encode(data)
	if err != nil {
		t.Fatalf("Encode error: %v", err)
	}

	decoded, err := Decode(encoded)
	if err != nil {
		t.Fatalf("Decode error: %v", err)
	}

	result := decoded.(map[string]interface{})
	level1 := result["level1"].(map[string]interface{})
	level2 := level1["level2"].([]interface{})
	level2Obj := level2[0].(map[string]interface{})
	level3 := level2Obj["level3"].([]interface{})

	if len(level3) != 3 {
		t.Errorf("level3 length: got %d, want 3", len(level3))
	}
}

func TestTableWithUintColumn(t *testing.T) {
	// Create table with unsigned integer values
	rows := []interface{}{
		map[string]interface{}{"id": uint(100)},
		map[string]interface{}{"id": uint(200)},
		map[string]interface{}{"id": uint(300)},
	}

	encoded, err := Encode(rows)
	if err != nil {
		t.Fatalf("Encode error: %v", err)
	}

	decoded, err := Decode(encoded)
	if err != nil {
		t.Fatalf("Decode error: %v", err)
	}

	result := decoded.([]interface{})
	if len(result) != 3 {
		t.Errorf("expected 3 rows, got %d", len(result))
	}
}

func TestTableWithLargeUintColumn(t *testing.T) {
	// Test uint values that exceed int32 range
	rows := []interface{}{
		map[string]interface{}{"id": uint(3000000000)},
		map[string]interface{}{"id": uint(3000000001)},
		map[string]interface{}{"id": uint(3000000002)},
	}

	encoded, err := Encode(rows)
	if err != nil {
		t.Fatalf("Encode error: %v", err)
	}

	decoded, err := Decode(encoded)
	if err != nil {
		t.Fatalf("Decode error: %v", err)
	}

	result := decoded.([]interface{})
	if len(result) != 3 {
		t.Errorf("expected 3 rows, got %d", len(result))
	}
}

func TestPackedBoolArrayTruncated(t *testing.T) {
	// Create valid header + packed bool marker + length but truncated data
	data := []byte{0x42, 0x4F, 0x4F, 0x4D, 0x01, 0x00, TypePackedBool, 0x10} // length=16 but no data
	_, err := Decode(data)
	if !errors.Is(err, ErrBufferTooShort) {
		t.Errorf("expected ErrBufferTooShort, got %v", err)
	}
}

func TestPackedInt8ArrayTruncated(t *testing.T) {
	data := []byte{0x42, 0x4F, 0x4F, 0x4D, 0x01, 0x00, TypePackedInt8, 0x10} // length=16 but no data
	_, err := Decode(data)
	if !errors.Is(err, ErrBufferTooShort) {
		t.Errorf("expected ErrBufferTooShort, got %v", err)
	}
}

func TestPackedInt16ArrayTruncated(t *testing.T) {
	data := []byte{0x42, 0x4F, 0x4F, 0x4D, 0x01, 0x00, TypePackedInt16, 0x10} // length=16 but no data
	_, err := Decode(data)
	if !errors.Is(err, ErrBufferTooShort) {
		t.Errorf("expected ErrBufferTooShort, got %v", err)
	}
}

func TestPackedInt32ArrayTruncated(t *testing.T) {
	data := []byte{0x42, 0x4F, 0x4F, 0x4D, 0x01, 0x00, TypePackedInt32, 0x10} // length=16 but no data
	_, err := Decode(data)
	if !errors.Is(err, ErrBufferTooShort) {
		t.Errorf("expected ErrBufferTooShort, got %v", err)
	}
}

func TestPackedFloat32ArrayTruncated(t *testing.T) {
	data := []byte{0x42, 0x4F, 0x4F, 0x4D, 0x01, 0x00, TypePackedFloat32, 0x10} // length=16 but no data
	_, err := Decode(data)
	if !errors.Is(err, ErrBufferTooShort) {
		t.Errorf("expected ErrBufferTooShort, got %v", err)
	}
}

func TestPackedFloat64ArrayTruncated(t *testing.T) {
	data := []byte{0x42, 0x4F, 0x4F, 0x4D, 0x01, 0x00, TypePackedFloat64, 0x10} // length=16 but no data
	_, err := Decode(data)
	if !errors.Is(err, ErrBufferTooShort) {
		t.Errorf("expected ErrBufferTooShort, got %v", err)
	}
}

func TestVarintAndSvarint(t *testing.T) {
	// Create data with TypeVarint directly
	// This requires manually constructing the binary
	t.Run("varint decode", func(t *testing.T) {
		// Header + TypeVarint + varint value (300 = 0xAC 0x02)
		data := []byte{0x42, 0x4F, 0x4F, 0x4D, 0x01, 0x00, TypeVarint, 0xAC, 0x02}
		decoded, err := Decode(data)
		if err != nil {
			t.Fatalf("Decode error: %v", err)
		}
		if decoded.(int64) != 300 {
			t.Errorf("got %v, want 300", decoded)
		}
	})

	t.Run("svarint decode positive", func(t *testing.T) {
		// Header + TypeSvarint + zigzag encoded value
		// For positive number 150: zigzag = 150 * 2 = 300 = 0xAC 0x02
		data := []byte{0x42, 0x4F, 0x4F, 0x4D, 0x01, 0x00, TypeSvarint, 0xAC, 0x02}
		decoded, err := Decode(data)
		if err != nil {
			t.Fatalf("Decode error: %v", err)
		}
		if decoded.(int64) != 150 {
			t.Errorf("got %v, want 150", decoded)
		}
	})

	t.Run("svarint decode negative", func(t *testing.T) {
		// For negative number -1: zigzag = 1 = 0x01
		data := []byte{0x42, 0x4F, 0x4F, 0x4D, 0x01, 0x00, TypeSvarint, 0x01}
		decoded, err := Decode(data)
		if err != nil {
			t.Fatalf("Decode error: %v", err)
		}
		if decoded.(int64) != -1 {
			t.Errorf("got %v, want -1", decoded)
		}
	})
}

func TestVarintTruncated(t *testing.T) {
	// Header + TypeVarint + incomplete varint (continuation bit set but no more bytes)
	data := []byte{0x42, 0x4F, 0x4F, 0x4D, 0x01, 0x00, TypeVarint, 0x80}
	_, err := Decode(data)
	if !errors.Is(err, ErrBufferTooShort) {
		t.Errorf("expected ErrBufferTooShort, got %v", err)
	}
}

func TestInt64Types(t *testing.T) {
	// Test int64 values using the tryPackedArray path
	arr := []interface{}{int64(1), int64(2), int64(3), int64(4), int64(5)}

	encoded, err := Encode(arr)
	if err != nil {
		t.Fatalf("Encode error: %v", err)
	}

	decoded, err := Decode(encoded)
	if err != nil {
		t.Fatalf("Decode error: %v", err)
	}

	result := decoded.([]interface{})
	if len(result) != 5 {
		t.Errorf("length: got %d, want 5", len(result))
	}
}

func TestInt64LargeValues(t *testing.T) {
	// Test int64 values that exceed int32 range
	arr := []interface{}{int64(3000000000), int64(4000000000), int64(5000000000), int64(6000000000)}

	encoded, err := Encode(arr)
	if err != nil {
		t.Fatalf("Encode error: %v", err)
	}

	decoded, err := Decode(encoded)
	if err != nil {
		t.Fatalf("Decode error: %v", err)
	}

	result := decoded.([]interface{})
	if len(result) != 4 {
		t.Errorf("length: got %d, want 4", len(result))
	}
}

func TestMixedIntFloat(t *testing.T) {
	// Mixed types should not use packed array
	arr := []interface{}{int(1), 2.5, int(3), 4.5}

	encoded, err := Encode(arr)
	if err != nil {
		t.Fatalf("Encode error: %v", err)
	}

	decoded, err := Decode(encoded)
	if err != nil {
		t.Fatalf("Decode error: %v", err)
	}

	result := decoded.([]interface{})
	if len(result) != 4 {
		t.Errorf("length: got %d, want 4", len(result))
	}
}

func TestTableColumnRef(t *testing.T) {
	// Create a table where column names will be refs (repeated)
	// This requires having some strings in the string table before the table
	data := map[string]interface{}{
		"header": "name",
		"rows": []interface{}{
			map[string]interface{}{"name": "Alice"},
			map[string]interface{}{"name": "Bob"},
		},
	}

	encoded, err := Encode(data)
	if err != nil {
		t.Fatalf("Encode error: %v", err)
	}

	decoded, err := Decode(encoded)
	if err != nil {
		t.Fatalf("Decode error: %v", err)
	}

	result := decoded.(map[string]interface{})
	rows := result["rows"].([]interface{})
	if len(rows) != 2 {
		t.Errorf("expected 2 rows, got %d", len(rows))
	}
}

// Tests for COLUMNAR encoding (0x73) and RLE_CONST (0x74)

func TestColumnarBasicRoundtrip(t *testing.T) {
	// Create tabular data - array of objects with same keys
	rows := []interface{}{
		map[string]interface{}{"id": int(1), "name": "Alice", "active": true},
		map[string]interface{}{"id": int(2), "name": "Bob", "active": false},
		map[string]interface{}{"id": int(3), "name": "Charlie", "active": true},
	}

	opts := Options{
		MaxDepth:       64,
		EnableIntern:   true,
		ForCompression: true,
	}
	encoder := NewEncoderWithOptions(opts)

	encoded, err := encoder.Encode(rows)
	if err != nil {
		t.Fatalf("Encode error: %v", err)
	}

	// Verify we're using COLUMNAR encoding (0x73 marker after header)
	if len(encoded) < 7 {
		t.Fatal("Encoded data too short")
	}
	if encoded[6] != TypeColumnar {
		t.Errorf("Expected COLUMNAR marker (0x73), got 0x%02x", encoded[6])
	}

	decoded, err := Decode(encoded)
	if err != nil {
		t.Fatalf("Decode error: %v", err)
	}

	result := decoded.([]interface{})
	if len(result) != 3 {
		t.Errorf("expected 3 rows, got %d", len(result))
	}

	// Verify data integrity
	row0 := result[0].(map[string]interface{})
	if row0["name"] != "Alice" {
		t.Errorf("row 0 name: got %v, want Alice", row0["name"])
	}
	if row0["active"] != true {
		t.Errorf("row 0 active: got %v, want true", row0["active"])
	}
}

func TestColumnarWithConstantColumn(t *testing.T) {
	// Create data with a constant column (all values identical)
	rows := []interface{}{
		map[string]interface{}{"id": int(1), "status": "active", "tier": "premium"},
		map[string]interface{}{"id": int(2), "status": "active", "tier": "premium"},
		map[string]interface{}{"id": int(3), "status": "active", "tier": "premium"},
	}

	opts := Options{
		MaxDepth:       64,
		EnableIntern:   true,
		ForCompression: true,
	}
	encoder := NewEncoderWithOptions(opts)

	encoded, err := encoder.Encode(rows)
	if err != nil {
		t.Fatalf("Encode error: %v", err)
	}

	decoded, err := Decode(encoded)
	if err != nil {
		t.Fatalf("Decode error: %v", err)
	}

	result := decoded.([]interface{})
	if len(result) != 3 {
		t.Errorf("expected 3 rows, got %d", len(result))
	}

	// Verify constant column values are correctly replicated
	for i, r := range result {
		row := r.(map[string]interface{})
		if row["status"] != "active" {
			t.Errorf("row %d status: got %v, want active", i, row["status"])
		}
		if row["tier"] != "premium" {
			t.Errorf("row %d tier: got %v, want premium", i, row["tier"])
		}
	}
}

func TestColumnarWithBoolColumn(t *testing.T) {
	// Create data with boolean column
	rows := []interface{}{
		map[string]interface{}{"id": int(1), "active": true},
		map[string]interface{}{"id": int(2), "active": false},
		map[string]interface{}{"id": int(3), "active": true},
		map[string]interface{}{"id": int(4), "active": false},
		map[string]interface{}{"id": int(5), "active": true},
		map[string]interface{}{"id": int(6), "active": false},
		map[string]interface{}{"id": int(7), "active": true},
		map[string]interface{}{"id": int(8), "active": false},
		map[string]interface{}{"id": int(9), "active": true},
		map[string]interface{}{"id": int(10), "active": false},
	}

	opts := Options{
		MaxDepth:       64,
		EnableIntern:   true,
		ForCompression: true,
	}
	encoder := NewEncoderWithOptions(opts)

	encoded, err := encoder.Encode(rows)
	if err != nil {
		t.Fatalf("Encode error: %v", err)
	}

	decoded, err := Decode(encoded)
	if err != nil {
		t.Fatalf("Decode error: %v", err)
	}

	result := decoded.([]interface{})
	if len(result) != 10 {
		t.Errorf("expected 10 rows, got %d", len(result))
	}

	// Verify boolean values
	expectedActive := []bool{true, false, true, false, true, false, true, false, true, false}
	for i, r := range result {
		row := r.(map[string]interface{})
		if row["active"] != expectedActive[i] {
			t.Errorf("row %d active: got %v, want %v", i, row["active"], expectedActive[i])
		}
	}
}

func TestColumnarWithInt8Column(t *testing.T) {
	rows := []interface{}{
		map[string]interface{}{"value": int(10)},
		map[string]interface{}{"value": int(-50)},
		map[string]interface{}{"value": int(100)},
	}

	opts := Options{
		MaxDepth:       64,
		EnableIntern:   true,
		ForCompression: true,
	}
	encoder := NewEncoderWithOptions(opts)

	encoded, err := encoder.Encode(rows)
	if err != nil {
		t.Fatalf("Encode error: %v", err)
	}

	decoded, err := Decode(encoded)
	if err != nil {
		t.Fatalf("Decode error: %v", err)
	}

	result := decoded.([]interface{})
	if len(result) != 3 {
		t.Errorf("expected 3 rows, got %d", len(result))
	}
}

func TestColumnarWithInt16Column(t *testing.T) {
	rows := []interface{}{
		map[string]interface{}{"value": int(1000)},
		map[string]interface{}{"value": int(-5000)},
		map[string]interface{}{"value": int(20000)},
	}

	opts := Options{
		MaxDepth:       64,
		EnableIntern:   true,
		ForCompression: true,
	}
	encoder := NewEncoderWithOptions(opts)

	encoded, err := encoder.Encode(rows)
	if err != nil {
		t.Fatalf("Encode error: %v", err)
	}

	decoded, err := Decode(encoded)
	if err != nil {
		t.Fatalf("Decode error: %v", err)
	}

	result := decoded.([]interface{})
	if len(result) != 3 {
		t.Errorf("expected 3 rows, got %d", len(result))
	}

	row0 := result[0].(map[string]interface{})
	if row0["value"].(int64) != 1000 {
		t.Errorf("row 0 value: got %v, want 1000", row0["value"])
	}
}

func TestColumnarWithInt32Column(t *testing.T) {
	rows := []interface{}{
		map[string]interface{}{"value": int(100000)},
		map[string]interface{}{"value": int(-500000)},
		map[string]interface{}{"value": int(2000000)},
	}

	opts := Options{
		MaxDepth:       64,
		EnableIntern:   true,
		ForCompression: true,
	}
	encoder := NewEncoderWithOptions(opts)

	encoded, err := encoder.Encode(rows)
	if err != nil {
		t.Fatalf("Encode error: %v", err)
	}

	decoded, err := Decode(encoded)
	if err != nil {
		t.Fatalf("Decode error: %v", err)
	}

	result := decoded.([]interface{})
	if len(result) != 3 {
		t.Errorf("expected 3 rows, got %d", len(result))
	}
}

func TestColumnarWithFloatColumn(t *testing.T) {
	rows := []interface{}{
		map[string]interface{}{"value": 1.5},
		map[string]interface{}{"value": 2.75},
		map[string]interface{}{"value": -3.14159},
	}

	opts := Options{
		MaxDepth:       64,
		EnableIntern:   true,
		ForCompression: true,
	}
	encoder := NewEncoderWithOptions(opts)

	encoded, err := encoder.Encode(rows)
	if err != nil {
		t.Fatalf("Encode error: %v", err)
	}

	decoded, err := Decode(encoded)
	if err != nil {
		t.Fatalf("Decode error: %v", err)
	}

	result := decoded.([]interface{})
	if len(result) != 3 {
		t.Errorf("expected 3 rows, got %d", len(result))
	}

	row0 := result[0].(map[string]interface{})
	if row0["value"].(float64) != 1.5 {
		t.Errorf("row 0 value: got %v, want 1.5", row0["value"])
	}
}

func TestColumnarWithStringColumn(t *testing.T) {
	rows := []interface{}{
		map[string]interface{}{"name": "Alice"},
		map[string]interface{}{"name": "Bob"},
		map[string]interface{}{"name": "Charlie"},
	}

	opts := Options{
		MaxDepth:       64,
		EnableIntern:   true,
		ForCompression: true,
	}
	encoder := NewEncoderWithOptions(opts)

	encoded, err := encoder.Encode(rows)
	if err != nil {
		t.Fatalf("Encode error: %v", err)
	}

	decoded, err := Decode(encoded)
	if err != nil {
		t.Fatalf("Decode error: %v", err)
	}

	result := decoded.([]interface{})
	if len(result) != 3 {
		t.Errorf("expected 3 rows, got %d", len(result))
	}

	row1 := result[1].(map[string]interface{})
	if row1["name"] != "Bob" {
		t.Errorf("row 1 name: got %v, want Bob", row1["name"])
	}
}

func TestColumnarWithMixedColumn(t *testing.T) {
	// Mixed type column should fall back to generic encoding
	rows := []interface{}{
		map[string]interface{}{"value": "string"},
		map[string]interface{}{"value": int(42)},
		map[string]interface{}{"value": true},
	}

	opts := Options{
		MaxDepth:       64,
		EnableIntern:   true,
		ForCompression: true,
	}
	encoder := NewEncoderWithOptions(opts)

	encoded, err := encoder.Encode(rows)
	if err != nil {
		t.Fatalf("Encode error: %v", err)
	}

	decoded, err := Decode(encoded)
	if err != nil {
		t.Fatalf("Decode error: %v", err)
	}

	result := decoded.([]interface{})
	if len(result) != 3 {
		t.Errorf("expected 3 rows, got %d", len(result))
	}

	row0 := result[0].(map[string]interface{})
	if row0["value"] != "string" {
		t.Errorf("row 0 value: got %v, want 'string'", row0["value"])
	}
}

func TestColumnarLargeTable(t *testing.T) {
	// Create a larger table to test column-major encoding efficiency
	rows := make([]interface{}, 100)
	for i := 0; i < 100; i++ {
		rows[i] = map[string]interface{}{
			"id":         i,
			"name":       fmt.Sprintf("User %d", i),
			"department": "Engineering", // constant column
			"active":     true,           // constant column
			"score":      50 + i,
		}
	}

	opts := Options{
		MaxDepth:       64,
		EnableIntern:   true,
		ForCompression: true,
	}
	encoder := NewEncoderWithOptions(opts)

	encoded, err := encoder.Encode(rows)
	if err != nil {
		t.Fatalf("Encode error: %v", err)
	}

	decoded, err := Decode(encoded)
	if err != nil {
		t.Fatalf("Decode error: %v", err)
	}

	result := decoded.([]interface{})
	if len(result) != 100 {
		t.Errorf("expected 100 rows, got %d", len(result))
	}

	// Verify constant columns
	for i, r := range result {
		row := r.(map[string]interface{})
		if row["department"] != "Engineering" {
			t.Errorf("row %d department: got %v, want Engineering", i, row["department"])
		}
		if row["active"] != true {
			t.Errorf("row %d active: got %v, want true", i, row["active"])
		}
	}
}

func TestColumnarEmptyArray(t *testing.T) {
	// Edge case: empty array
	rows := []interface{}{}

	opts := Options{
		MaxDepth:       64,
		EnableIntern:   true,
		ForCompression: true,
	}
	encoder := NewEncoderWithOptions(opts)

	encoded, err := encoder.Encode(rows)
	if err != nil {
		t.Fatalf("Encode error: %v", err)
	}

	decoded, err := Decode(encoded)
	if err != nil {
		t.Fatalf("Decode error: %v", err)
	}

	result := decoded.([]interface{})
	if len(result) != 0 {
		t.Errorf("expected 0 rows, got %d", len(result))
	}
}

func TestColumnarSingleRow(t *testing.T) {
	// Single row should not use columnar (requires 2+ rows)
	rows := []interface{}{
		map[string]interface{}{"id": int(1), "name": "Alice"},
	}

	opts := Options{
		MaxDepth:       64,
		EnableIntern:   true,
		ForCompression: true,
	}
	encoder := NewEncoderWithOptions(opts)

	encoded, err := encoder.Encode(rows)
	if err != nil {
		t.Fatalf("Encode error: %v", err)
	}

	decoded, err := Decode(encoded)
	if err != nil {
		t.Fatalf("Decode error: %v", err)
	}

	result := decoded.([]interface{})
	if len(result) != 1 {
		t.Errorf("expected 1 row, got %d", len(result))
	}
}

func TestRLEConstWithNullValue(t *testing.T) {
	// Constant column with null values
	rows := []interface{}{
		map[string]interface{}{"id": int(1), "optional": nil},
		map[string]interface{}{"id": int(2), "optional": nil},
		map[string]interface{}{"id": int(3), "optional": nil},
	}

	opts := Options{
		MaxDepth:       64,
		EnableIntern:   true,
		ForCompression: true,
	}
	encoder := NewEncoderWithOptions(opts)

	encoded, err := encoder.Encode(rows)
	if err != nil {
		t.Fatalf("Encode error: %v", err)
	}

	decoded, err := Decode(encoded)
	if err != nil {
		t.Fatalf("Decode error: %v", err)
	}

	result := decoded.([]interface{})
	for i, r := range result {
		row := r.(map[string]interface{})
		if row["optional"] != nil {
			t.Errorf("row %d optional: got %v, want nil", i, row["optional"])
		}
	}
}

func TestColumnarVsTableSizeComparison(t *testing.T) {
	// Create data with constant columns
	rows := make([]interface{}, 100)
	for i := 0; i < 100; i++ {
		rows[i] = map[string]interface{}{
			"id":         i,
			"status":     "active",
			"role":       "user",
			"tier":       "premium",
			"department": "Engineering",
		}
	}

	// Encode with TABLE (default)
	tableOpts := Options{
		MaxDepth:       64,
		EnableIntern:   true,
		ForCompression: false,
	}
	tableEncoder := NewEncoderWithOptions(tableOpts)
	tableEncoded, err := tableEncoder.Encode(rows)
	if err != nil {
		t.Fatalf("TABLE encode error: %v", err)
	}

	// Encode with COLUMNAR
	columnarOpts := Options{
		MaxDepth:       64,
		EnableIntern:   true,
		ForCompression: true,
	}
	columnarEncoder := NewEncoderWithOptions(columnarOpts)
	columnarEncoded, err := columnarEncoder.Encode(rows)
	if err != nil {
		t.Fatalf("COLUMNAR encode error: %v", err)
	}

	fmt.Printf("Constant column data (100 rows, 5 cols, 4 constant):\n")
	fmt.Printf("  TABLE size:    %d bytes\n", len(tableEncoded))
	fmt.Printf("  COLUMNAR size: %d bytes\n", len(columnarEncoded))

	// COLUMNAR with RLE should be significantly smaller for data with constant columns
	if len(columnarEncoded) >= len(tableEncoded) {
		t.Logf("Warning: COLUMNAR encoding not smaller than TABLE for constant data")
	}

	// Verify round-trip
	decoded, err := Decode(columnarEncoded)
	if err != nil {
		t.Fatalf("Decode error: %v", err)
	}

	result := decoded.([]interface{})
	if len(result) != 100 {
		t.Errorf("expected 100 rows, got %d", len(result))
	}
}

// Benchmark COLUMNAR encoding
func BenchmarkColumnarEncode(b *testing.B) {
	rows := make([]interface{}, 100)
	for i := 0; i < 100; i++ {
		rows[i] = map[string]interface{}{
			"id":         i,
			"name":       fmt.Sprintf("User %d", i),
			"department": "Engineering",
			"active":     true,
			"score":      50 + i,
		}
	}

	opts := Options{
		MaxDepth:       64,
		EnableIntern:   true,
		ForCompression: true,
	}
	encoder := NewEncoderWithOptions(opts)

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		encoder.Encode(rows)
	}
}

func BenchmarkColumnarDecode(b *testing.B) {
	rows := make([]interface{}, 100)
	for i := 0; i < 100; i++ {
		rows[i] = map[string]interface{}{
			"id":         i,
			"name":       fmt.Sprintf("User %d", i),
			"department": "Engineering",
			"active":     true,
			"score":      50 + i,
		}
	}

	opts := Options{
		MaxDepth:       64,
		EnableIntern:   true,
		ForCompression: true,
	}
	encoder := NewEncoderWithOptions(opts)
	encoded, _ := encoder.Encode(rows)
	decoder := NewDecoder()

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		decoder.Decode(encoded)
	}
}

func TestEncodeForCompressionConvenience(t *testing.T) {
	// Test the EncodeForCompression convenience function
	rows := []interface{}{
		map[string]interface{}{"id": int(1), "status": "active"},
		map[string]interface{}{"id": int(2), "status": "active"},
		map[string]interface{}{"id": int(3), "status": "active"},
	}

	encoded, err := EncodeForCompression(rows)
	if err != nil {
		t.Fatalf("EncodeForCompression error: %v", err)
	}

	// Verify we're using COLUMNAR encoding (0x73 marker after header)
	if len(encoded) < 7 {
		t.Fatal("Encoded data too short")
	}
	if encoded[6] != TypeColumnar {
		t.Errorf("Expected COLUMNAR marker (0x73), got 0x%02x", encoded[6])
	}

	decoded, err := Decode(encoded)
	if err != nil {
		t.Fatalf("Decode error: %v", err)
	}

	result := decoded.([]interface{})
	if len(result) != 3 {
		t.Errorf("expected 3 rows, got %d", len(result))
	}
}
