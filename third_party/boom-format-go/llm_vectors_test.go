package boom

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
)

// PACT golden vectors for BOOM LLM Text produced by the JS reference encoder.
//
//	pact/llm-vectors/v1/<id>.llm   -- stringifyLLM(doc, {version: 1})
//	pact/llm-vectors/v1/<id>.json  -- the JSON it must decode back to
//	pact/llm-vectors/v2/<id>.llm   -- the v2 form (column mode etc.)
//
// Go implements BOOM LLM Text v1 (plus a $table column mode). The v2-only
// markers ($map / $class / $cls / $frame / positional class instances) are NOT
// implemented (tracked in #140) and MUST be rejected with an error naming the
// marker, never silently mis-parsed.
const llmVectorsRelDir = "../../pact/llm-vectors"

type llmVectorManifest struct {
	Vectors []struct {
		ID              string   `json:"id"`
		V2DiffersFromV1 bool     `json:"v2_differs_from_v1"`
		V2Markers       []string `json:"v2_markers"`
	} `json:"vectors"`
}

// llmVectorsDir returns the vectors directory, or "" when it is not present
// (the Go plugin is also built standalone from a source snapshot repo, where
// the pact/ tree does not exist).
func llmVectorsDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.Abs(llmVectorsRelDir)
	if err != nil {
		return ""
	}
	if _, err := os.Stat(filepath.Join(dir, "manifest.json")); err != nil {
		return ""
	}
	return dir
}

func loadLLMVectorManifest(t *testing.T, dir string) llmVectorManifest {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
	if err != nil {
		t.Fatalf("read manifest: %v", err)
	}
	var m llmVectorManifest
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("parse manifest: %v", err)
	}
	if len(m.Vectors) == 0 {
		t.Fatal("manifest lists no vectors")
	}
	return m
}

// normalizeJSON round-trips a decoded value through encoding/json so that the
// comparison is SEMANTIC: object key order is irrelevant, ints/floats/-0 all
// normalise to float64, and any Go-side nil-slice-vs-empty-slice mistake shows
// up (nil marshals to `null`, not `[]`).
func normalizeJSON(v interface{}) (interface{}, []byte, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, nil, err
	}
	var out interface{}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, raw, err
	}
	return out, raw, nil
}

// jsonDiff returns the first structural difference between two normalised
// values as a JSON-pointer-ish path, or "" when they are equal.
func jsonDiff(got, want interface{}, path string) string {
	if reflect.DeepEqual(got, want) {
		return ""
	}
	switch w := want.(type) {
	case map[string]interface{}:
		g, ok := got.(map[string]interface{})
		if !ok {
			return fmt.Sprintf("%s: got %T (%v), want object", path, got, abbrev(got))
		}
		keys := make([]string, 0, len(w))
		for k := range w {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			gv, present := g[k]
			if !present {
				return fmt.Sprintf("%s/%s: missing in got", path, k)
			}
			if d := jsonDiff(gv, w[k], path+"/"+k); d != "" {
				return d
			}
		}
		for k := range g {
			if _, present := w[k]; !present {
				return fmt.Sprintf("%s/%s: unexpected key in got", path, k)
			}
		}
	case []interface{}:
		g, ok := got.([]interface{})
		if !ok {
			return fmt.Sprintf("%s: got %T (%v), want array of %d", path, got, abbrev(got), len(w))
		}
		if len(g) != len(w) {
			return fmt.Sprintf("%s: got array len %d, want %d", path, len(g), len(w))
		}
		for i := range w {
			if d := jsonDiff(g[i], w[i], fmt.Sprintf("%s/%d", path, i)); d != "" {
				return d
			}
		}
	default:
		return fmt.Sprintf("%s: got %#v, want %#v", path, got, want)
	}
	return fmt.Sprintf("%s: values differ", path)
}

func abbrev(v interface{}) string {
	s := fmt.Sprintf("%v", v)
	if len(s) > 80 {
		return s[:80] + "..."
	}
	return s
}

// TestLLMVectorsDecodeReference decodes every v1 golden vector and compares it
// semantically against the committed .json.
func TestLLMVectorsDecodeReference(t *testing.T) {
	dir := llmVectorsDir(t)
	if dir == "" {
		t.Skip("pact/llm-vectors not present; skipping golden-vector sweep")
	}
	manifest := loadLLMVectorManifest(t, dir)

	for _, vec := range manifest.Vectors {
		vec := vec
		t.Run(vec.ID, func(t *testing.T) {
			llmPath := filepath.Join(dir, "v1", vec.ID+".llm")
			jsonPath := filepath.Join(dir, "v1", vec.ID+".json")
			llmText, err := os.ReadFile(llmPath)
			if err != nil {
				t.Fatalf("read %s: %v", llmPath, err)
			}
			wantRaw, err := os.ReadFile(jsonPath)
			if err != nil {
				t.Fatalf("read %s: %v", jsonPath, err)
			}
			var want interface{}
			if err := json.Unmarshal(wantRaw, &want); err != nil {
				t.Fatalf("parse %s: %v", jsonPath, err)
			}

			got, err := ParseLLM(string(llmText))
			if err != nil {
				t.Fatalf("ParseLLM(%s) error: %v", vec.ID, err)
			}
			gotNorm, gotRaw, err := normalizeJSON(got)
			if err != nil {
				t.Fatalf("marshal decoded %s: %v", vec.ID, err)
			}
			if d := jsonDiff(gotNorm, want, ""); d != "" {
				t.Fatalf("semantic mismatch for %s at %s\n  got JSON: %s", vec.ID, d, abbrev(string(gotRaw)))
			}

			// ParseLLM short-circuits to encoding/json when the document also
			// happens to be valid JSON, which would mask decoder bugs. Drive
			// the LLM decoder directly as well.
			direct, err := NewLLMDecoder().Decode(string(llmText))
			if err != nil {
				t.Fatalf("LLMDecoder.Decode(%s) error: %v", vec.ID, err)
			}
			directNorm, directRaw, err := normalizeJSON(direct)
			if err != nil {
				t.Fatalf("marshal directly-decoded %s: %v", vec.ID, err)
			}
			if d := jsonDiff(directNorm, want, ""); d != "" {
				t.Fatalf("LLMDecoder.Decode mismatch for %s at %s\n  got JSON: %s", vec.ID, d, abbrev(string(directRaw)))
			}
		})
	}
}

// TestLLMVectorsRoundTripOwnOutput checks ParseLLM(StringifyLLM(doc)) for every
// vector: decode the reference, re-encode with the Go v1 encoder, decode again,
// and compare semantically against the committed .json.
func TestLLMVectorsRoundTripOwnOutput(t *testing.T) {
	dir := llmVectorsDir(t)
	if dir == "" {
		t.Skip("pact/llm-vectors not present; skipping golden-vector sweep")
	}
	manifest := loadLLMVectorManifest(t, dir)

	for _, vec := range manifest.Vectors {
		vec := vec
		t.Run(vec.ID, func(t *testing.T) {
			llmText, err := os.ReadFile(filepath.Join(dir, "v1", vec.ID+".llm"))
			if err != nil {
				t.Fatalf("read vector: %v", err)
			}
			wantRaw, err := os.ReadFile(filepath.Join(dir, "v1", vec.ID+".json"))
			if err != nil {
				t.Fatalf("read expected json: %v", err)
			}
			var want interface{}
			if err := json.Unmarshal(wantRaw, &want); err != nil {
				t.Fatalf("parse expected json: %v", err)
			}

			doc, err := ParseLLM(string(llmText))
			if err != nil {
				t.Fatalf("ParseLLM(reference) error: %v", err)
			}

			encoded := StringifyLLM(doc, &LLMOptions{Compact: true, Version: 1})
			back, err := ParseLLM(encoded)
			if err != nil {
				t.Fatalf("ParseLLM(StringifyLLM(doc)) error: %v\n  encoded: %s", err, abbrev(encoded))
			}
			backNorm, _, err := normalizeJSON(back)
			if err != nil {
				t.Fatalf("marshal round-tripped value: %v", err)
			}
			if d := jsonDiff(backNorm, want, ""); d != "" {
				t.Fatalf("round-trip mismatch for %s at %s\n  encoded: %s", vec.ID, d, abbrev(encoded))
			}
		})
	}
}

// TestLLMVectorsRejectUnsupportedV2 asserts that v2 vectors carrying markers Go
// does not implement are rejected with an error that NAMES the marker, rather
// than silently mis-parsed into wrong data.
func TestLLMVectorsRejectUnsupportedV2(t *testing.T) {
	dir := llmVectorsDir(t)
	if dir == "" {
		t.Skip("pact/llm-vectors not present; skipping golden-vector sweep")
	}
	manifest := loadLLMVectorManifest(t, dir)

	// Markers Go DOES implement -- these must decode, not error.
	supported := map[string]bool{"$table": true, "$refs": true}

	checked := 0
	for _, vec := range manifest.Vectors {
		vec := vec
		if len(vec.V2Markers) == 0 {
			continue
		}
		unsupported := make([]string, 0, len(vec.V2Markers))
		for _, m := range vec.V2Markers {
			if !supported[m] {
				unsupported = append(unsupported, m)
			}
		}
		checked++
		t.Run(vec.ID, func(t *testing.T) {
			text, err := os.ReadFile(filepath.Join(dir, "v2", vec.ID+".llm"))
			if err != nil {
				t.Fatalf("read v2 vector: %v", err)
			}
			wantRaw, err := os.ReadFile(filepath.Join(dir, "v1", vec.ID+".json"))
			if err != nil {
				t.Fatalf("read expected json: %v", err)
			}
			var want interface{}
			if err := json.Unmarshal(wantRaw, &want); err != nil {
				t.Fatalf("parse expected json: %v", err)
			}

			got, err := ParseLLM(string(text))
			if len(unsupported) == 0 {
				// Only markers Go supports: must decode correctly.
				if err != nil {
					t.Fatalf("ParseLLM(v2 %s) error: %v", vec.ID, err)
				}
				gotNorm, _, mErr := normalizeJSON(got)
				if mErr != nil {
					t.Fatalf("marshal decoded: %v", mErr)
				}
				if d := jsonDiff(gotNorm, want, ""); d != "" {
					t.Fatalf("v2 %s decoded but mismatched at %s", vec.ID, d)
				}
				return
			}
			// Unsupported marker present: must be a NAMED error.
			if err == nil {
				t.Fatalf("ParseLLM(v2 %s) succeeded but %v is unsupported -- silent mis-parse", vec.ID, unsupported)
			}
			named := false
			for _, m := range unsupported {
				if strings.Contains(err.Error(), m) {
					named = true
				}
			}
			if !named {
				t.Fatalf("ParseLLM(v2 %s) error does not name any of %v: %v", vec.ID, unsupported, err)
			}
		})
	}
	if checked == 0 {
		t.Fatal("manifest declared no v2 markers; rejection sweep covered nothing")
	}
}

// TestLLMVectorFeatures pins the specific interop hazards the golden vectors
// were chosen for: multibyte BMP, astral-plane (surrogate-pair) code points,
// string escapes, empty containers and numeric edge cases.
func TestLLMVectorFeatures(t *testing.T) {
	dir := llmVectorsDir(t)
	if dir == "" {
		t.Skip("pact/llm-vectors not present; skipping golden-vector sweep")
	}

	decode := func(id string) map[string]interface{} {
		t.Helper()
		raw, err := os.ReadFile(filepath.Join(dir, "v1", id+".llm"))
		if err != nil {
			t.Fatalf("read %s: %v", id, err)
		}
		v, err := NewLLMDecoder().Decode(string(raw))
		if err != nil {
			t.Fatalf("decode %s: %v", id, err)
		}
		m, ok := v.(map[string]interface{})
		if !ok {
			t.Fatalf("%s: expected object at root, got %T", id, v)
		}
		return m
	}

	t.Run("multibyte-and-astral", func(t *testing.T) {
		m := decode("01-primitives")
		got, _ := m["unicode_string"].(string)
		const want = "Hello, 世界! 😀"
		if got != want {
			t.Fatalf("unicode_string = %q (% x), want %q", got, got, want)
		}
		if !strings.ContainsRune(got, '\U0001F600') {
			t.Fatalf("astral code point U+1F600 lost: %q", got)
		}
		if !strings.ContainsRune(got, '世') {
			t.Fatalf("multibyte BMP code point lost: %q", got)
		}
		// Re-encoding must preserve the bytes too (no byte-vs-rune slicing).
		back, err := ParseLLM(StringifyLLM(m, &LLMOptions{Compact: true, Version: 1}))
		if err != nil {
			t.Fatalf("round-trip: %v", err)
		}
		if s, _ := back.(map[string]interface{})["unicode_string"].(string); s != want {
			t.Fatalf("round-tripped unicode_string = %q, want %q", s, want)
		}
	})

	t.Run("astral-in-real-payloads", func(t *testing.T) {
		for id, want := range map[string]string{
			"12-gh-issue-astral":  "🎉",
			"17-gh-issue-astral2": "🤖",
		} {
			raw, err := os.ReadFile(filepath.Join(dir, "v1", id+".llm"))
			if err != nil {
				t.Fatalf("read %s: %v", id, err)
			}
			if !strings.Contains(string(raw), want) {
				t.Fatalf("fixture %s no longer contains %s", id, want)
			}
			v, err := NewLLMDecoder().Decode(string(raw))
			if err != nil {
				t.Fatalf("decode %s: %v", id, err)
			}
			out, err := json.Marshal(v)
			if err != nil {
				t.Fatalf("marshal %s: %v", id, err)
			}
			var buf interface{}
			if err := json.Unmarshal(out, &buf); err != nil {
				t.Fatalf("re-parse %s: %v", id, err)
			}
			// json.Marshal escapes non-ASCII as \uXXXX surrogate pairs; decode
			// back and look for the emoji in the resulting Go strings.
			if !strings.Contains(fmt.Sprintf("%v", buf), want) {
				t.Fatalf("%s: astral %s lost through decode", id, want)
			}
			if strings.ContainsRune(fmt.Sprintf("%v", buf), '�') {
				t.Fatalf("%s: U+FFFD replacement char present -- byte-sliced a rune", id)
			}
		}
	})

	t.Run("escapes-and-int-bounds", func(t *testing.T) {
		m := decode("02-escapes")
		for k, want := range map[string]string{
			"string_with_quotes":    `He said "hello"`,
			"string_with_backslash": `path\to\file`,
			"string_with_newline":   "line1\nline2",
			"string_with_tab":       "col1\tcol2",
		} {
			if got, _ := m[k].(string); got != want {
				t.Fatalf("%s = %q, want %q", k, got, want)
			}
		}
		for k, want := range map[string]int64{
			"max_int8": 127, "min_int8": -128,
			"max_int16": 32767, "min_int16": -32768,
			"max_int32": 2147483647, "min_int32": -2147483648,
		} {
			got, err := llmVectorInt64(m[k])
			if err != nil {
				t.Fatalf("%s: %v (value %#v)", k, err, m[k])
			}
			if got != want {
				t.Fatalf("%s = %d, want %d", k, got, want)
			}
		}
	})

	t.Run("edge-cases", func(t *testing.T) {
		raw, err := os.ReadFile(filepath.Join(dir, "v1", "09-edge-cases.llm"))
		if err != nil {
			t.Fatalf("read: %v", err)
		}
		v, err := NewLLMDecoder().Decode(string(raw))
		if err != nil {
			t.Fatalf("decode: %v", err)
		}
		arr, ok := v.([]interface{})
		if !ok || len(arr) != 6 {
			t.Fatalf("expected 6-element array, got %T len %d", v, len(arr))
		}

		empties, _ := arr[1].(map[string]interface{})
		ea, ok := empties["emptyArray"].([]interface{})
		if !ok || ea == nil || len(ea) != 0 {
			t.Fatalf("emptyArray = %#v, want non-nil empty []interface{}", empties["emptyArray"])
		}
		eo, ok := empties["emptyObject"].(map[string]interface{})
		if !ok || eo == nil || len(eo) != 0 {
			t.Fatalf("emptyObject = %#v, want non-nil empty map", empties["emptyObject"])
		}
		// A nil slice would marshal to `null`; assert the JSON text itself.
		out, err := json.Marshal(empties["emptyArray"])
		if err != nil || string(out) != "[]" {
			t.Fatalf("json.Marshal(emptyArray) = %s (err %v), want []", out, err)
		}

		nums, _ := arr[4].(map[string]interface{})
		negZero, err := llmVectorInt64(nums["negativeZero"])
		if err != nil || negZero != 0 {
			t.Fatalf("negativeZero = %#v (err %v), want 0", nums["negativeZero"], err)
		}
		maxSafe, err := llmVectorInt64(nums["maxSafeInt"])
		if err != nil || maxSafe != 9007199254740991 {
			t.Fatalf("maxSafeInt = %#v (err %v), want 9007199254740991", nums["maxSafeInt"], err)
		}
		minSafe, err := llmVectorInt64(nums["minSafeInt"])
		if err != nil || minSafe != -9007199254740991 {
			t.Fatalf("minSafeInt = %#v (err %v), want -9007199254740991", nums["minSafeInt"], err)
		}
	})
}

// llmVectorInt64 coerces the numeric shapes the LLM decoder can produce (int, int64,
// float64) into an int64, rejecting anything lossy.
func llmVectorInt64(v interface{}) (int64, error) {
	switch n := v.(type) {
	case int:
		return int64(n), nil
	case int64:
		return n, nil
	case float64:
		if n != float64(int64(n)) {
			return 0, fmt.Errorf("float64 %v is not integral", n)
		}
		return int64(n), nil
	default:
		return 0, fmt.Errorf("not a number: %T", v)
	}
}
