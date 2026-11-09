// BOOM LLM Text Format Tests

package boom

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fixturePath resolves a pact fixture relative to the repo root. Go tests
// run from the package directory so we walk up to find pact/fixtures.
func fixturePath(t *testing.T, name string) string {
	t.Helper()
	// Walk up looking for "pact/fixtures/<name>".
	dir, err := os.Getwd()
	if err != nil {
		t.Fatalf("Getwd: %v", err)
	}
	for i := 0; i < 8; i++ {
		candidate := filepath.Join(dir, "pact", "fixtures", name)
		if _, err := os.Stat(candidate); err == nil {
			return candidate
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	t.Fatalf("fixture %q not found", name)
	return ""
}

func loadFixture(t *testing.T, name string) interface{} {
	t.Helper()
	data, err := os.ReadFile(fixturePath(t, name))
	if err != nil {
		t.Fatalf("read fixture %s: %v", name, err)
	}
	var v interface{}
	if err := json.Unmarshal(data, &v); err != nil {
		t.Fatalf("parse fixture %s: %v", name, err)
	}
	return v
}

// jsonEqual compares two values via canonical JSON encoding.
func jsonEqual(a, b interface{}) bool {
	ab, err := json.Marshal(a)
	if err != nil {
		return false
	}
	bb, err := json.Marshal(b)
	if err != nil {
		return false
	}
	return string(ab) == string(bb)
}

func TestStringifyLLMPrimitives(t *testing.T) {
	tests := []struct {
		name     string
		input    interface{}
		expected string
	}{
		{"null", nil, "N"},
		{"true", true, "T"},
		{"false", false, "F"},
		{"int", 42, "42"},
		{"negative int", -123, "-123"},
		{"float", 3.14, "3.14"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := StringifyLLM(tt.input, nil)
			if result != tt.expected {
				t.Errorf("StringifyLLM(%v) = %q, want %q", tt.input, result, tt.expected)
			}
		})
	}
}

func TestStringifyLLMStrings(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		contains string
	}{
		// All strings are always quoted for cross-language compatibility
		{"simple", "hello", `"hello"`},
		{"empty", "", `""`},
		{"number-like", "123", `"123"`},
		{"keyword", "true", `"true"`},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := StringifyLLM(tt.input, nil)
			if result != tt.contains {
				t.Errorf("StringifyLLM(%q) = %q, want %q", tt.input, result, tt.contains)
			}
		})
	}
}

func TestStringifyLLMArray(t *testing.T) {
	input := []interface{}{1, 2, 3}
	result := StringifyLLM(input, nil)
	expected := "[1,2,3]"
	if result != expected {
		t.Errorf("StringifyLLM(%v) = %q, want %q", input, result, expected)
	}
}

func TestStringifyLLMStringInterning(t *testing.T) {
	input := []interface{}{
		map[string]interface{}{"name": "Alice", "role": "admin"},
		map[string]interface{}{"name": "Bob", "role": "user"},
	}
	result := StringifyLLM(input, nil)

	// Should have a string table
	if len(result) < 2 || result[0:2] != "$[" {
		t.Errorf("Expected string table, got: %s", result)
	}

	// Should have references
	if !containsSubstring(result, "$0") && !containsSubstring(result, "$1") {
		t.Errorf("Expected string references, got: %s", result)
	}
}

func TestParseLLMPrimitives(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		expected interface{}
	}{
		{"null", "N", nil},
		{"true", "T", true},
		{"false", "F", false},
		{"int", "42", 42},
		{"negative int", "-123", -123},
		{"float", "3.14", 3.14},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result, err := ParseLLM(tt.input)
			if err != nil {
				t.Errorf("ParseLLM(%q) error: %v", tt.input, err)
				return
			}
			if result != tt.expected {
				t.Errorf("ParseLLM(%q) = %v, want %v", tt.input, result, tt.expected)
			}
		})
	}
}

func TestParseLLMWithStringTable(t *testing.T) {
	input := "$[name,value]\n{$0:$1}"
	result, err := ParseLLM(input)
	if err != nil {
		t.Errorf("ParseLLM error: %v", err)
		return
	}

	expected := map[string]interface{}{"name": "value"}
	resultMap, ok := result.(map[string]interface{})
	if !ok {
		t.Errorf("Expected map, got %T", result)
		return
	}

	if resultMap["name"] != expected["name"] {
		t.Errorf("ParseLLM = %v, want %v", result, expected)
	}
}

func TestParseLLMJSONCompatibility(t *testing.T) {
	input := `{"name":"Alice","age":30}`
	result, err := ParseLLM(input)
	if err != nil {
		t.Errorf("ParseLLM error: %v", err)
		return
	}

	resultMap, ok := result.(map[string]interface{})
	if !ok {
		t.Errorf("Expected map, got %T", result)
		return
	}

	if resultMap["name"] != "Alice" {
		t.Errorf("Expected name=Alice, got %v", resultMap["name"])
	}
}

func TestRoundtrip(t *testing.T) {
	tests := []struct {
		name  string
		input interface{}
	}{
		{"null", nil},
		{"bool true", true},
		{"bool false", false},
		{"int", 42},
		{"float", 3.14},
		{"string", "hello"},
		{"array", []interface{}{1, 2, 3}},
		{"object", map[string]interface{}{"a": 1, "b": 2}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			llmText := StringifyLLM(tt.input, nil)
			result, err := ParseLLM(llmText)
			if err != nil {
				t.Errorf("Roundtrip error: %v", err)
				return
			}

			// Deep compare using JSON
			inputJSON, _ := json.Marshal(tt.input)
			resultJSON, _ := json.Marshal(result)

			if string(inputJSON) != string(resultJSON) {
				t.Errorf("Roundtrip failed: input=%s, result=%s, llm=%s",
					inputJSON, resultJSON, llmText)
			}
		})
	}
}

func TestRoundtripComplex(t *testing.T) {
	input := map[string]interface{}{
		"users": []interface{}{
			map[string]interface{}{"name": "Alice", "role": "admin", "active": true},
			map[string]interface{}{"name": "Bob", "role": "user", "active": false},
		},
		"metadata": map[string]interface{}{
			"count":   2,
			"version": "1.0",
		},
	}

	llmText := StringifyLLM(input, nil)
	result, err := ParseLLM(llmText)
	if err != nil {
		t.Errorf("Roundtrip error: %v", err)
		return
	}

	// Deep compare using JSON
	inputJSON, _ := json.Marshal(input)
	resultJSON, _ := json.Marshal(result)

	if string(inputJSON) != string(resultJSON) {
		t.Errorf("Roundtrip failed")
	}
}

func TestCompareLLMTokens(t *testing.T) {
	input := []interface{}{
		map[string]interface{}{"name": "Alice", "role": "admin"},
		map[string]interface{}{"name": "Bob", "role": "user"},
	}

	result, err := CompareLLMTokens(input)
	if err != nil {
		t.Errorf("CompareLLMTokens error: %v", err)
		return
	}

	if result.JSON == "" {
		t.Error("Expected JSON output")
	}
	if result.BoomLLM == "" {
		t.Error("Expected BoomLLM output")
	}
	if result.JSONChars <= 0 {
		t.Error("Expected positive JSONChars")
	}
	if result.BoomLLMChars <= 0 {
		t.Error("Expected positive BoomLLMChars")
	}
}

func TestBoomToLLM(t *testing.T) {
	input := map[string]interface{}{"name": "Alice", "age": float64(30)}

	binary, err := Encode(input)
	if err != nil {
		t.Errorf("Encode error: %v", err)
		return
	}

	llmText, err := BoomToLLM(binary, nil)
	if err != nil {
		t.Errorf("BoomToLLM error: %v", err)
		return
	}

	// Parse the LLM text and verify
	parsed, err := ParseLLM(llmText)
	if err != nil {
		t.Errorf("ParseLLM error: %v", err)
		return
	}

	parsedMap, ok := parsed.(map[string]interface{})
	if !ok {
		t.Errorf("Expected map, got %T", parsed)
		return
	}

	if parsedMap["name"] != "Alice" {
		t.Errorf("Expected name=Alice, got %v", parsedMap["name"])
	}
}

func TestCompareAllFormats(t *testing.T) {
	input := []interface{}{
		map[string]interface{}{"name": "Alice", "role": "admin"},
		map[string]interface{}{"name": "Bob", "role": "user"},
	}

	result, err := CompareAllFormats(input)
	if err != nil {
		t.Errorf("CompareAllFormats error: %v", err)
		return
	}

	if result.JSONBytes <= 0 {
		t.Error("Expected positive JSONBytes")
	}
	if result.BoomBinaryBytes <= 0 {
		t.Error("Expected positive BoomBinaryBytes")
	}
	if result.BoomLLMChars <= 0 {
		t.Error("Expected positive BoomLLMChars")
	}

	// Binary should be smaller than JSON for repetitive data
	if result.BoomBinaryBytes >= result.JSONBytes {
		t.Logf("Warning: Binary not smaller than JSON (%d >= %d)",
			result.BoomBinaryBytes, result.JSONBytes)
	}
}

func TestLLMOptionsFullInterning(t *testing.T) {
	input := map[string]interface{}{"a": "b"}
	options := &LLMOptions{FullInterning: true, Compact: true}

	result := StringifyLLM(input, options)

	// With full interning, even single-occurrence strings should be in table
	if len(result) < 2 || result[0:2] != "$[" {
		t.Logf("With full interning: %s", result)
	}
}

func TestLLMOptionsCompact(t *testing.T) {
	input := []interface{}{1, 2, 3}

	compact := StringifyLLM(input, &LLMOptions{Compact: true})
	spaced := StringifyLLM(input, &LLMOptions{Compact: false})

	if compact != "[1,2,3]" {
		t.Errorf("Compact format wrong: %s", compact)
	}
	if !containsSubstring(spaced, " ") {
		t.Errorf("Spaced format should have spaces: %s", spaced)
	}
}

func TestEdgeCaseEmptyString(t *testing.T) {
	input := ""
	llmText := StringifyLLM(input, nil)
	result, err := ParseLLM(llmText)
	if err != nil {
		t.Errorf("Error: %v", err)
		return
	}
	if result != "" {
		t.Errorf("Expected empty string, got %v", result)
	}
}

func TestEdgeCaseEmptyArray(t *testing.T) {
	input := []interface{}{}
	llmText := StringifyLLM(input, nil)
	result, err := ParseLLM(llmText)
	if err != nil {
		t.Errorf("Error: %v", err)
		return
	}
	arr, ok := result.([]interface{})
	if !ok || len(arr) != 0 {
		t.Errorf("Expected empty array, got %v", result)
	}
}

func TestEdgeCaseEmptyObject(t *testing.T) {
	input := map[string]interface{}{}
	llmText := StringifyLLM(input, nil)
	result, err := ParseLLM(llmText)
	if err != nil {
		t.Errorf("Error: %v", err)
		return
	}
	obj, ok := result.(map[string]interface{})
	if !ok || len(obj) != 0 {
		t.Errorf("Expected empty object, got %v", result)
	}
}

func containsSubstring(s, substr string) bool {
	return len(s) >= len(substr) && (s == substr || len(substr) == 0 ||
		(len(s) > 0 && containsSubstringHelper(s, substr)))
}

func containsSubstringHelper(s, substr string) bool {
	for i := 0; i <= len(s)-len(substr); i++ {
		if s[i:i+len(substr)] == substr {
			return true
		}
	}
	return false
}

// ---------------------------------------------------------------------------
// v2 / v2.1 tests
// ---------------------------------------------------------------------------

func TestIsBareSafe(t *testing.T) {
	tests := []struct {
		s    string
		want bool
	}{
		{"", false},
		{"name", true},
		{"foo_bar", true},
		{"hello world", true}, // space is allowed
		{"a,b", false},        // comma forbidden
		{"a\nb", false},       // newline forbidden
		{`a"b`, false},        // quote forbidden
		{"$foo", false},       // leading $
		{"Tea", false},        // leading T (would collide with True keyword)
		{"123", false},        // leading digit
		{"-foo", false},       // leading dash
		{"[foo", false},
	}
	for _, tt := range tests {
		if got := isBareSafe(tt.s); got != tt.want {
			t.Errorf("isBareSafe(%q) = %v, want %v", tt.s, got, tt.want)
		}
	}
}

func TestIsUniformArrayOfObjectsV2(t *testing.T) {
	cases := []struct {
		name  string
		input []interface{}
		want  bool
	}{
		{
			"too short",
			[]interface{}{
				map[string]interface{}{"a": 1},
				map[string]interface{}{"a": 2},
			},
			false,
		},
		{
			"strict uniform",
			[]interface{}{
				map[string]interface{}{"id": 1, "name": "Alice"},
				map[string]interface{}{"id": 2, "name": "Bob"},
				map[string]interface{}{"id": 3, "name": "Carol"},
			},
			true,
		},
		{
			"mixed cell types per column allowed",
			[]interface{}{
				map[string]interface{}{"id": 1, "name": "Alice"},
				map[string]interface{}{"id": 2, "name": nil},
				map[string]interface{}{"id": 3, "name": "Carol"},
			},
			true,
		},
		{
			"differing key sets",
			[]interface{}{
				map[string]interface{}{"id": 1, "name": "Alice"},
				map[string]interface{}{"id": 2, "email": "x@y.z"},
				map[string]interface{}{"id": 3, "name": "Carol"},
			},
			false,
		},
		{
			"non-scalar cell rejects",
			[]interface{}{
				map[string]interface{}{"id": 1, "tags": []interface{}{"a"}},
				map[string]interface{}{"id": 2, "tags": []interface{}{"b"}},
				map[string]interface{}{"id": 3, "tags": []interface{}{"c"}},
			},
			false,
		},
		{
			"empty keys",
			[]interface{}{
				map[string]interface{}{},
				map[string]interface{}{},
				map[string]interface{}{},
			},
			false,
		},
		{
			"ordered objects preserve order",
			[]interface{}{
				OrderedObject{{"id", 1}, {"name", "A"}},
				OrderedObject{{"id", 2}, {"name", "B"}},
				OrderedObject{{"id", 3}, {"name", "C"}},
			},
			true,
		},
		{
			"ordered objects different order",
			[]interface{}{
				OrderedObject{{"id", 1}, {"name", "A"}},
				OrderedObject{{"name", "B"}, {"id", 2}},
				OrderedObject{{"id", 3}, {"name", "C"}},
			},
			false,
		},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			if got := isUniformArrayOfObjectsV2(tt.input); got != tt.want {
				t.Errorf("isUniformArrayOfObjectsV2 = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestDetectLenientArray(t *testing.T) {
	t.Run("strictly uniform also lenient-eligible", func(t *testing.T) {
		arr := []interface{}{
			map[string]interface{}{"a": 1, "b": 2},
			map[string]interface{}{"a": 3, "b": 4},
			map[string]interface{}{"a": 5, "b": 6},
		}
		keys, matches, ok := detectLenientArray(arr)
		if !ok {
			t.Fatal("expected lenient ok")
		}
		if !keysEqual(keys, []string{"a", "b"}) {
			t.Errorf("keys = %v", keys)
		}
		for _, m := range matches {
			if !m {
				t.Error("all matches expected true")
			}
		}
	})

	t.Run("90% majority shape, one overflow", func(t *testing.T) {
		// 10 rows: 9 of one shape, 1 of another → 90% coverage.
		arr := make([]interface{}, 0, 10)
		for i := 0; i < 9; i++ {
			arr = append(arr, map[string]interface{}{"a": i, "b": "x"})
		}
		arr = append(arr, map[string]interface{}{"a": 99, "b": "x", "extra": "yes"})
		keys, matches, ok := detectLenientArray(arr)
		if !ok {
			t.Fatal("expected lenient ok")
		}
		if !keysEqual(keys, []string{"a", "b"}) {
			t.Errorf("keys = %v", keys)
		}
		falses := 0
		for _, m := range matches {
			if !m {
				falses++
			}
		}
		if falses != 1 {
			t.Errorf("expected 1 overflow, got %d", falses)
		}
	})

	t.Run("below threshold", func(t *testing.T) {
		// 5 of A, 3 of B → majority is 5/8 = 62.5% (below 90%)
		arr := []interface{}{}
		for i := 0; i < 5; i++ {
			arr = append(arr, map[string]interface{}{"a": i})
		}
		for i := 0; i < 3; i++ {
			arr = append(arr, map[string]interface{}{"b": i})
		}
		_, _, ok := detectLenientArray(arr)
		if ok {
			t.Error("expected NOT ok (below 90%)")
		}
	})

	t.Run("rejects non-objects", func(t *testing.T) {
		arr := []interface{}{
			map[string]interface{}{"a": 1},
			"hello",
			map[string]interface{}{"a": 3},
		}
		_, _, ok := detectLenientArray(arr)
		if ok {
			t.Error("expected NOT ok (non-object)")
		}
	})
}

func TestEncodeColumnTableV2(t *testing.T) {
	input := []interface{}{
		OrderedObject{{"id", 1}, {"name", "Alice"}, {"role", "admin"}},
		OrderedObject{{"id", 2}, {"name", "Bob"}, {"role", "user"}},
		OrderedObject{{"id", 3}, {"name", "Carol"}, {"role", "user"}},
	}
	out := EncodeV2(input)
	if !strings.Contains(out, "$table[id,name,role](3)") {
		t.Errorf("expected $table header, got: %s", out)
	}
	// "user" appears twice → should be interned.
	if !strings.Contains(out, "$[") {
		t.Errorf("expected string table for repeated 'user', got: %s", out)
	}
	// Should NOT have key reps per row (key strings shouldn't be in the table since they appear ONCE in header).
	if strings.Contains(out, `"name"`) || strings.Contains(out, `"role"`) {
		t.Errorf("keys should be bare in header, got: %s", out)
	}
}

func TestEncodeLenientColumnTableV2Point1(t *testing.T) {
	// 9 rows of {a,b}, 1 overflow with extra key → triggers lenient.
	input := []interface{}{
		OrderedObject{{"a", 1}, {"b", "x"}},
		OrderedObject{{"a", 2}, {"b", "x"}},
		OrderedObject{{"a", 3}, {"b", "x"}},
		OrderedObject{{"a", 4}, {"b", "x"}},
		OrderedObject{{"a", 5}, {"b", "x"}},
		OrderedObject{{"a", 6}, {"b", "x"}},
		OrderedObject{{"a", 7}, {"b", "x"}},
		OrderedObject{{"a", 8}, {"b", "x"}},
		OrderedObject{{"a", 9}, {"b", "x"}},
		OrderedObject{{"a", 99}, {"b", "x"}, {"extra", "yes"}},
	}
	out := EncodeV2(input)
	if !strings.Contains(out, "$table![a,b](10)") {
		t.Errorf("expected lenient $table! header, got: %s", out)
	}
	// Overflow row marker
	if !strings.Contains(out, "!$r0") {
		t.Errorf("expected overflow !$r0 marker, got: %s", out)
	}
	// Refs section
	if !strings.Contains(out, "$refs:[") {
		t.Errorf("expected $refs section, got: %s", out)
	}
}

func TestParseColumnTableStrict(t *testing.T) {
	text := "$table[id,name](3)\n1,Alice\n2,Bob\n3,Carol\n"
	v, err := ParseLLM(text)
	if err != nil {
		t.Fatalf("ParseLLM error: %v", err)
	}
	arr, ok := v.([]interface{})
	if !ok || len(arr) != 3 {
		t.Fatalf("expected 3-element array, got %T %v", v, v)
	}
	first := arr[0].(map[string]interface{})
	if first["id"].(int) != 1 || first["name"].(string) != "Alice" {
		t.Errorf("row 0 wrong: %v", first)
	}
}

func TestParseColumnTableLenient(t *testing.T) {
	text := "$refs:[{\"a\":99,\"b\":\"x\",\"extra\":\"yes\"}]\n$table![a,b](3)\n1,x\n2,x\n!$r0\n"
	v, err := ParseLLM(text)
	if err != nil {
		t.Fatalf("ParseLLM error: %v", err)
	}
	arr, ok := v.([]interface{})
	if !ok || len(arr) != 3 {
		t.Fatalf("expected 3 rows, got %T %v", v, v)
	}
	overflow := arr[2].(map[string]interface{})
	if overflow["extra"] != "yes" {
		t.Errorf("overflow row missing 'extra': %v", overflow)
	}
}

func TestRoundtripColumnModeV2(t *testing.T) {
	input := []interface{}{
		OrderedObject{{"id", 1}, {"name", "Alice"}, {"role", "admin"}},
		OrderedObject{{"id", 2}, {"name", "Bob"}, {"role", "user"}},
		OrderedObject{{"id", 3}, {"name", "Carol"}, {"role", "user"}},
		OrderedObject{{"id", 4}, {"name", "Dave"}, {"role", "user"}},
	}
	encoded := EncodeV2(input)
	decoded, err := ParseLLM(encoded)
	if err != nil {
		t.Fatalf("ParseLLM: %v", err)
	}
	// Compare as plain JSON (decoder returns map[string]interface{})
	want := []interface{}{
		map[string]interface{}{"id": 1, "name": "Alice", "role": "admin"},
		map[string]interface{}{"id": 2, "name": "Bob", "role": "user"},
		map[string]interface{}{"id": 3, "name": "Carol", "role": "user"},
		map[string]interface{}{"id": 4, "name": "Dave", "role": "user"},
	}
	if !jsonEqual(decoded, want) {
		t.Errorf("roundtrip mismatch:\n  encoded: %s\n  decoded: %v\n  want:    %v", encoded, decoded, want)
	}
}

func TestRoundtripLenientV2Point1(t *testing.T) {
	input := []interface{}{
		OrderedObject{{"a", 1}, {"b", "x"}},
		OrderedObject{{"a", 2}, {"b", "x"}},
		OrderedObject{{"a", 3}, {"b", "x"}},
		OrderedObject{{"a", 4}, {"b", "x"}},
		OrderedObject{{"a", 5}, {"b", "x"}},
		OrderedObject{{"a", 6}, {"b", "x"}},
		OrderedObject{{"a", 7}, {"b", "x"}},
		OrderedObject{{"a", 8}, {"b", "x"}},
		OrderedObject{{"a", 9}, {"b", "x"}},
		OrderedObject{{"a", 99}, {"b", "x"}, {"extra", "yes"}},
	}
	encoded := EncodeV2(input)
	decoded, err := ParseLLM(encoded)
	if err != nil {
		t.Fatalf("ParseLLM: %v", err)
	}
	want := []interface{}{
		map[string]interface{}{"a": 1, "b": "x"},
		map[string]interface{}{"a": 2, "b": "x"},
		map[string]interface{}{"a": 3, "b": "x"},
		map[string]interface{}{"a": 4, "b": "x"},
		map[string]interface{}{"a": 5, "b": "x"},
		map[string]interface{}{"a": 6, "b": "x"},
		map[string]interface{}{"a": 7, "b": "x"},
		map[string]interface{}{"a": 8, "b": "x"},
		map[string]interface{}{"a": 9, "b": "x"},
		map[string]interface{}{"a": 99, "b": "x", "extra": "yes"},
	}
	if !jsonEqual(decoded, want) {
		t.Errorf("lenient roundtrip mismatch:\n  encoded: %s\n  decoded: %v", encoded, decoded)
	}
}

func TestColumnNameQuotedWhenUnsafe(t *testing.T) {
	input := []interface{}{
		OrderedObject{{"a,b", 1}, {"c", 2}},
		OrderedObject{{"a,b", 3}, {"c", 4}},
		OrderedObject{{"a,b", 5}, {"c", 6}},
	}
	out := EncodeV2(input)
	if !strings.Contains(out, `"a,b"`) {
		t.Errorf("expected quoted column name, got: %s", out)
	}
	decoded, err := ParseLLM(out)
	if err != nil {
		t.Fatalf("ParseLLM: %v", err)
	}
	arr := decoded.([]interface{})
	if len(arr) != 3 {
		t.Errorf("expected 3 rows, got %d", len(arr))
	}
	row0 := arr[0].(map[string]interface{})
	if row0["a,b"] == nil {
		t.Errorf("expected key 'a,b' in row, got %v", row0)
	}
}

func TestStringCellQuotedWhenUnsafe(t *testing.T) {
	input := []interface{}{
		OrderedObject{{"name", "Alice, the great"}, {"id", 1}},
		OrderedObject{{"name", "Bob"}, {"id", 2}},
		OrderedObject{{"name", "Carol"}, {"id", 3}},
	}
	out := EncodeV2(input)
	if !strings.Contains(out, `"Alice, the great"`) {
		t.Errorf("expected quoted unsafe string, got: %s", out)
	}
	decoded, err := ParseLLM(out)
	if err != nil {
		t.Fatalf("ParseLLM: %v", err)
	}
	arr := decoded.([]interface{})
	if arr[0].(map[string]interface{})["name"] != "Alice, the great" {
		t.Errorf("string cell not preserved: %v", arr[0])
	}
}

func TestNullAndBoolCells(t *testing.T) {
	input := []interface{}{
		OrderedObject{{"id", 1}, {"active", true}, {"note", nil}},
		OrderedObject{{"id", 2}, {"active", false}, {"note", "hi"}},
		OrderedObject{{"id", 3}, {"active", true}, {"note", nil}},
	}
	out := EncodeV2(input)
	decoded, err := ParseLLM(out)
	if err != nil {
		t.Fatalf("ParseLLM: %v", err)
	}
	want := []interface{}{
		map[string]interface{}{"id": 1, "active": true, "note": nil},
		map[string]interface{}{"id": 2, "active": false, "note": "hi"},
		map[string]interface{}{"id": 3, "active": true, "note": nil},
	}
	if !jsonEqual(decoded, want) {
		t.Errorf("null/bool roundtrip mismatch:\n  out: %s\n  decoded: %v", out, decoded)
	}
}

func TestV2VsV1SizeComparisonTabular(t *testing.T) {
	// Use real tabular fixture from pact/fixtures/. Tabular is BOOM's optimal
	// case so v2 column mode should be strictly smaller than v1.
	value := loadFixture(t, "tabular.json")
	v1 := EncodeV1(value)
	v2 := EncodeV2(value)
	if len(v2) >= len(v1) {
		t.Errorf("v2 (%d) should be smaller than v1 (%d) on tabular.json", len(v2), len(v1))
	}
	t.Logf("tabular.json: v1=%d chars  v2=%d chars  saved=%.1f%%",
		len(v1), len(v2), 100*(1-float64(len(v2))/float64(len(v1))))
	// v2 must roundtrip correctly.
	decoded, err := ParseLLM(v2)
	if err != nil {
		t.Fatalf("ParseLLM v2: %v", err)
	}
	if !jsonEqual(decoded, value) {
		t.Error("tabular.json v2 roundtrip mismatch")
	}
}

func TestV2RoundtripMediumFixture(t *testing.T) {
	value := loadFixture(t, "medium.json")
	encoded := EncodeV2(value)
	decoded, err := ParseLLM(encoded)
	if err != nil {
		t.Fatalf("ParseLLM: %v", err)
	}
	if !jsonEqual(decoded, value) {
		// Don't dump full encoded output; just point at the mismatch.
		t.Error("medium.json v2 roundtrip mismatch")
	}
	v1 := EncodeV1(value)
	t.Logf("medium.json: v1=%d chars  v2=%d chars  saved=%.1f%%",
		len(v1), len(encoded), 100*(1-float64(len(encoded))/float64(len(v1))))
}

func TestV2BackwardCompatibleWithV1Output(t *testing.T) {
	// v1 output should still parse correctly via ParseLLM.
	value := []interface{}{
		map[string]interface{}{"id": 1, "name": "Alice"},
		map[string]interface{}{"id": 2, "name": "Bob"},
	}
	v1 := EncodeV1(value)
	if strings.Contains(v1, "$table") {
		t.Errorf("v1 output must not contain $table, got: %s", v1)
	}
	decoded, err := ParseLLM(v1)
	if err != nil {
		t.Fatalf("ParseLLM v1 output: %v", err)
	}
	if !jsonEqual(decoded, value) {
		t.Errorf("v1 roundtrip failed: %v vs %v", decoded, value)
	}
}

func TestV2OptionsBackwardCompat(t *testing.T) {
	// LLMOptions with zero Version field (legacy callers) should default to v2.
	input := []interface{}{
		map[string]interface{}{"a": 1, "b": "x"},
		map[string]interface{}{"a": 2, "b": "y"},
		map[string]interface{}{"a": 3, "b": "z"},
	}
	// Old-style options struct with no Version field set
	opts := &LLMOptions{Compact: true}
	out := StringifyLLM(input, opts)
	if !strings.Contains(out, "$table") {
		t.Errorf("zero-Version LLMOptions should default to v2 ($table), got: %s", out)
	}
}

func TestV2ColumnKeysAreNotInStringTable(t *testing.T) {
	// Strict v2 should NOT pollute the string table with column keys
	// (they appear once in the header).
	input := []interface{}{
		OrderedObject{{"longkeyname", 1}, {"another", "x"}},
		OrderedObject{{"longkeyname", 2}, {"another", "y"}},
		OrderedObject{{"longkeyname", 3}, {"another", "z"}},
	}
	out := EncodeV2(input)
	// String table line (if any) must not start with "longkeyname".
	if strings.Contains(out, `$["longkeyname"`) || strings.Contains(out, `$["another"`) {
		t.Errorf("column keys leaked into string table: %s", out)
	}
}

func TestV2NestedLenientInsideObject(t *testing.T) {
	// Nested inside an outer object — encoder must still detect column mode.
	input := map[string]interface{}{
		"users": []interface{}{
			OrderedObject{{"id", 1}, {"role", "admin"}},
			OrderedObject{{"id", 2}, {"role", "user"}},
			OrderedObject{{"id", 3}, {"role", "user"}},
			OrderedObject{{"id", 4}, {"role", "user"}},
		},
		"count": 4,
	}
	out := EncodeV2(input)
	if !strings.Contains(out, "$table[id,role](4)") {
		t.Errorf("expected nested $table inside outer object, got: %s", out)
	}
	decoded, err := ParseLLM(out)
	if err != nil {
		t.Fatalf("ParseLLM: %v", err)
	}
	dm := decoded.(map[string]interface{})
	users, ok := dm["users"].([]interface{})
	if !ok || len(users) != 4 {
		t.Errorf("expected 4 users, got %v", dm["users"])
	}
}

func TestV2LenientThresholdNotMet(t *testing.T) {
	// 5/8 = 62.5% majority → below 90% threshold → falls back to v1 array.
	input := []interface{}{
		map[string]interface{}{"a": 1, "b": 1},
		map[string]interface{}{"a": 2, "b": 2},
		map[string]interface{}{"a": 3, "b": 3},
		map[string]interface{}{"a": 4, "b": 4},
		map[string]interface{}{"a": 5, "b": 5},
		map[string]interface{}{"x": 1, "y": 2},
		map[string]interface{}{"x": 3, "y": 4},
		map[string]interface{}{"x": 5, "y": 6},
	}
	out := EncodeV2(input)
	if strings.Contains(out, "$table") {
		t.Errorf("expected v1 fallback (no $table), got: %s", out)
	}
	decoded, err := ParseLLM(out)
	if err != nil {
		t.Fatalf("ParseLLM: %v", err)
	}
	if !jsonEqual(decoded, input) {
		t.Error("threshold-fallback roundtrip mismatch")
	}
}

func TestV2EmptyArrayAndShortArray(t *testing.T) {
	// length < 3 must NOT emit $table.
	short := []interface{}{
		map[string]interface{}{"a": 1},
		map[string]interface{}{"a": 2},
	}
	out := EncodeV2(short)
	if strings.Contains(out, "$table") {
		t.Errorf("short array should NOT produce $table, got: %s", out)
	}
}

func TestV2MixedScalarTypesAllowed(t *testing.T) {
	// v2 spec: column may mix scalar types (int + string + null).
	input := []interface{}{
		OrderedObject{{"k", 1}, {"v", "alpha"}},
		OrderedObject{{"k", 2}, {"v", nil}},
		OrderedObject{{"k", 3}, {"v", "gamma"}},
	}
	out := EncodeV2(input)
	if !strings.Contains(out, "$table[k,v](3)") {
		t.Errorf("expected $table for mixed-scalar column, got: %s", out)
	}
	decoded, err := ParseLLM(out)
	if err != nil {
		t.Fatalf("ParseLLM: %v", err)
	}
	want := []interface{}{
		map[string]interface{}{"k": 1, "v": "alpha"},
		map[string]interface{}{"k": 2, "v": nil},
		map[string]interface{}{"k": 3, "v": "gamma"},
	}
	if !jsonEqual(decoded, want) {
		t.Errorf("mixed-scalar mismatch: %v", decoded)
	}
}

func TestV2OrderedObjectEncode(t *testing.T) {
	// OrderedObject encodes a single object preserving insertion order.
	input := OrderedObject{
		{"first", 1}, {"second", 2}, {"third", 3},
	}
	out := EncodeV2(input)
	// Should NOT use $table (single object isn't an array).
	if strings.Contains(out, "$table") {
		t.Errorf("single object should not become $table, got: %s", out)
	}
	// Order of pairs should match insertion order.
	idxFirst := strings.Index(out, "first")
	idxSecond := strings.Index(out, "second")
	idxThird := strings.Index(out, "third")
	if idxFirst < 0 || idxSecond < 0 || idxThird < 0 {
		t.Fatalf("missing keys in: %s", out)
	}
	if !(idxFirst < idxSecond && idxSecond < idxThird) {
		t.Errorf("OrderedObject did not preserve insertion order: %s", out)
	}
}
