// BOOM LLM Text Format
// Token-efficient text format for LLM context windows
// https://github.com/t0mtaylor/boom-format

package boom

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"unicode"
)

// KeyValue is a single ordered key/value pair used by OrderedObject.
//
// v2/v2.1 column-mode detection requires preserving insertion order of object
// keys (Go's map iteration order is non-deterministic). Use OrderedObject when
// encoding values where key order matters for column-mode detection.
type KeyValue struct {
	Key   string
	Value interface{}
}

// OrderedObject is an ordered list of key/value pairs, used as an alternative
// to map[string]interface{} when key order must be preserved (v2 column mode,
// v2.1 lenient column mode).
type OrderedObject = []KeyValue

// LLMOptions configures LLM text encoding
type LLMOptions struct {
	// FullInterning interns all strings regardless of frequency
	FullInterning bool
	// Compact uses compact format without extra spaces
	Compact bool
	// Version selects the format version. 1 = legacy per-row objects,
	// 2 = v2 column mode + v2.1 lenient column mode (auto-pick the
	// smallest output). Default: 2.
	Version int
}

// DefaultLLMOptions returns default LLM encoding options
func DefaultLLMOptions() *LLMOptions {
	return &LLMOptions{
		FullInterning: false,
		Compact:       true,
		Version:       2,
	}
}

// TokenComparison holds comparison results between JSON and LLM text
type TokenComparison struct {
	JSON          string
	BoomLLM       string
	JSONChars     int
	BoomLLMChars  int
	Savings       string
	CharReduction string
}

// FormatComparison holds comparison results across all formats
type FormatComparison struct {
	JSON               string
	BoomBinary         []byte
	BoomLLM            string
	JSONBytes          int
	JSONChars          int
	BoomBinaryBytes    int
	BoomLLMChars       int
	BinaryReduction    string
	LLMReduction       string
	CombinedEfficiency string
}

// LLMEncoder encodes values to BOOM LLM text format
type LLMEncoder struct {
	options        *LLMOptions
	stringTable    map[string]int
	stringList     []string
	refsList       []string
	lenientEnabled bool
}

// NewLLMEncoder creates a new LLM text encoder
func NewLLMEncoder(options *LLMOptions) *LLMEncoder {
	if options == nil {
		options = DefaultLLMOptions()
	}
	// Backward-compat: zero-value LLMOptions had Version=0; treat as v2.
	if options.Version == 0 {
		options.Version = 2
	}
	return &LLMEncoder{
		options:     options,
		stringTable: make(map[string]int),
		stringList:  nil,
	}
}

// Encode encodes a value to LLM text format.
// When Version >= 2, runs strict v2; if any sub-array is lenient-eligible but
// not strict-eligible, runs a second lenient pass and picks the shorter.
func (e *LLMEncoder) Encode(value interface{}) string {
	// *Object (from ParseJSON / DecodeOrdered) carries exactly the ordering
	// OrderedObject does, so fold it into that shape once and let the whole
	// v2/v2.1 column path work unchanged.
	value, _ = orderedObjectsToKeyValues(value)

	if e.options.Version < 2 {
		return e.encodePass(value, false)
	}

	strict := e.encodePass(value, false)
	if !e.hasLenientCandidate(value) {
		return strict
	}
	lenient := e.encodePass(value, true)
	if len(lenient) < len(strict) {
		return lenient
	}
	return strict
}

// hasLenientCandidate returns true when any nested array would benefit from
// v2.1 lenient column mode (i.e. is detectLenientArray-eligible but NOT
// strict-uniform).
func (e *LLMEncoder) hasLenientCandidate(value interface{}) bool {
	if value == nil {
		return false
	}
	switch v := value.(type) {
	case bool, int, int8, int16, int32, int64,
		uint, uint8, uint16, uint32, uint64,
		float32, float64, string, []byte:
		return false
	case []interface{}:
		if isUniformArrayOfObjectsV2(v) {
			for _, item := range v {
				if e.hasLenientCandidate(item) {
					return true
				}
			}
			return false
		}
		_, _, ok := detectLenientArray(v)
		if ok {
			return true
		}
		for _, item := range v {
			if e.hasLenientCandidate(item) {
				return true
			}
		}
		return false
	case map[string]interface{}:
		for _, val := range v {
			if e.hasLenientCandidate(val) {
				return true
			}
		}
		return false
	case OrderedObject:
		for _, kv := range v {
			if e.hasLenientCandidate(kv.Value) {
				return true
			}
		}
		return false
	}
	return false
}

// encodePass runs one full encode (strict or lenient).
func (e *LLMEncoder) encodePass(value interface{}, lenient bool) string {
	// Reset state
	e.stringTable = make(map[string]int)
	e.stringList = nil
	e.refsList = nil
	e.lenientEnabled = lenient

	// First pass: count string occurrences
	stringCounts := make(map[string]int)
	e.countStrings(value, stringCounts)

	// Build string table - only intern strings that appear 2+ times
	// Single-occurrence strings are NOT interned (table overhead not worth it)
	var interned []string
	for str, count := range stringCounts {
		if count >= 2 || e.options.FullInterning {
			interned = append(interned, str)
		}
	}

	// Sort by frequency (most used first = shorter refs).
	// Tie-break alphabetically so output is deterministic across runs.
	sort.Slice(interned, func(i, j int) bool {
		ci, cj := stringCounts[interned[i]], stringCounts[interned[j]]
		if ci != cj {
			return ci > cj
		}
		return interned[i] < interned[j]
	})

	// Build lookup table
	e.stringList = interned
	for i, s := range interned {
		e.stringTable[s] = i
	}

	// Encode body (may push into refsList for v2.1 overflow)
	body := e.encodeValue(value)

	// Build output
	var sb strings.Builder
	if len(e.stringList) > 0 {
		sb.WriteString("$[")
		for i, s := range e.stringList {
			if i > 0 {
				sb.WriteString(",")
			}
			sb.WriteString(e.escapeString(s))
		}
		sb.WriteString("]\n")
	}
	if len(e.refsList) > 0 {
		sb.WriteString("$refs:[")
		for i, s := range e.refsList {
			if i > 0 {
				sb.WriteString(",")
			}
			sb.WriteString(s)
		}
		sb.WriteString("]\n")
	}
	sb.WriteString(body)
	return sb.String()
}

func (e *LLMEncoder) countStrings(value interface{}, counts map[string]int) {
	if value == nil {
		return
	}

	switch v := value.(type) {
	case string:
		counts[v]++
	case []interface{}:
		// v2 column mode: keys appear ONCE in the header (skip per-row counting)
		if e.options.Version >= 2 && isUniformArrayOfObjectsV2(v) {
			for _, row := range v {
				rowKVs := objectKeyValues(row)
				for _, kv := range rowKVs {
					if s, ok := kv.Value.(string); ok {
						counts[s]++
					}
				}
			}
			return
		}
		// v2.1 lenient column mode
		if e.options.Version >= 2 && e.lenientEnabled {
			keys, matches, ok := detectLenientArray(v)
			if ok {
				for i, row := range v {
					if matches[i] {
						rowMap := objectAsMap(row)
						for _, k := range keys {
							rv, present := rowMap[k]
							if !present {
								continue
							}
							switch rvt := rv.(type) {
							case string:
								counts[rvt]++
							case []interface{}, map[string]interface{}, OrderedObject:
								e.countStrings(rvt, counts)
							}
						}
					} else {
						e.countStrings(row, counts)
					}
				}
				return
			}
		}
		for _, item := range v {
			e.countStrings(item, counts)
		}
	case map[string]interface{}:
		for key, val := range v {
			counts[key]++
			e.countStrings(val, counts)
		}
	case OrderedObject:
		for _, kv := range v {
			counts[kv.Key]++
			e.countStrings(kv.Value, counts)
		}
	}
}

func (e *LLMEncoder) encodeValue(value interface{}) string {
	if value == nil {
		return "N"
	}

	switch v := value.(type) {
	case bool:
		if v {
			return "T"
		}
		return "F"

	case int:
		return strconv.Itoa(v)
	case int8:
		return strconv.FormatInt(int64(v), 10)
	case int16:
		return strconv.FormatInt(int64(v), 10)
	case int32:
		return strconv.FormatInt(int64(v), 10)
	case int64:
		return strconv.FormatInt(v, 10)
	case uint:
		return strconv.FormatUint(uint64(v), 10)
	case uint8:
		return strconv.FormatUint(uint64(v), 10)
	case uint16:
		return strconv.FormatUint(uint64(v), 10)
	case uint32:
		return strconv.FormatUint(uint64(v), 10)
	case uint64:
		return strconv.FormatUint(v, 10)

	case float32:
		f := float64(v)
		if math.IsNaN(f) || math.IsInf(f, 0) {
			return "N"
		}
		return strconv.FormatFloat(f, 'g', -1, 32)
	case float64:
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return "N"
		}
		return strconv.FormatFloat(v, 'g', -1, 64)

	case string:
		return e.encodeString(v)

	case []byte:
		return e.encodeBinary(v)

	case []interface{}:
		return e.encodeArray(v)

	case map[string]interface{}:
		return e.encodeObject(v)

	case OrderedObject:
		return e.encodeOrderedObject(v)

	default:
		// Try JSON marshal for other types
		data, err := json.Marshal(v)
		if err != nil {
			return "N"
		}
		return string(data)
	}
}

func (e *LLMEncoder) encodeString(value string) string {
	if ref, ok := e.stringTable[value]; ok {
		return fmt.Sprintf("$%d", ref)
	}
	return e.escapeString(value)
}

func (e *LLMEncoder) escapeString(value string) string {
	// Always quote strings for cross-language compatibility with JavaScript
	escaped := strings.ReplaceAll(value, "\\", "\\\\")
	escaped = strings.ReplaceAll(escaped, "\"", "\\\"")
	escaped = strings.ReplaceAll(escaped, "\n", "\\n")
	escaped = strings.ReplaceAll(escaped, "\r", "\\r")
	escaped = strings.ReplaceAll(escaped, "\t", "\\t")
	return fmt.Sprintf("\"%s\"", escaped)
}

func (e *LLMEncoder) encodeBinary(value []byte) string {
	encoded := base64.StdEncoding.EncodeToString(value)
	return fmt.Sprintf("b64\"%s\"", encoded)
}

func (e *LLMEncoder) encodeArray(value []interface{}) string {
	// v2 column mode
	if e.options.Version >= 2 && isUniformArrayOfObjectsV2(value) {
		return e.encodeColumnTable(value)
	}
	// v2.1 lenient column mode
	if e.options.Version >= 2 && e.lenientEnabled {
		keys, matches, ok := detectLenientArray(value)
		if ok {
			return e.encodeLenientColumnTable(value, keys, matches)
		}
	}
	var items []string
	for _, item := range value {
		items = append(items, e.encodeValue(item))
	}
	if e.options.Compact {
		return "[" + strings.Join(items, ",") + "]"
	}
	return "[ " + strings.Join(items, ", ") + " ]"
}

// encodeColumnTable emits a v2 strict column-mode table:
//
//	$table[col1,col2,...](N)
//	v1,v2,...
//	...\n
func (e *LLMEncoder) encodeColumnTable(rows []interface{}) string {
	keys := objectKeys(rows[0])
	header := make([]string, len(keys))
	for i, k := range keys {
		header[i] = e.encodeColumnName(k)
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "$table[%s](%d)\n", strings.Join(header, ","), len(rows))
	for _, row := range rows {
		rowMap := objectAsMap(row)
		cells := make([]string, len(keys))
		for i, k := range keys {
			cells[i] = e.encodeCell(rowMap[k])
		}
		sb.WriteString(strings.Join(cells, ","))
		sb.WriteByte('\n')
	}
	return sb.String()
}

// encodeLenientColumnTable emits a v2.1 lenient column-mode table:
//
//	$table![col1,col2,...](N)
//	<rows... overflow rows are emitted as `!$rN`>
func (e *LLMEncoder) encodeLenientColumnTable(rows []interface{}, keys []string, matches []bool) string {
	header := make([]string, len(keys))
	for i, k := range keys {
		header[i] = e.encodeColumnName(k)
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "$table![%s](%d)\n", strings.Join(header, ","), len(rows))
	for i, row := range rows {
		if !matches[i] {
			// Overflow row: stash full v1 object in refs, emit !$rN.
			idx := len(e.refsList)
			prev := e.lenientEnabled
			e.lenientEnabled = false
			encoded := e.encodeValue(row)
			e.lenientEnabled = prev
			e.refsList = append(e.refsList, encoded)
			fmt.Fprintf(&sb, "!$r%d\n", idx)
			continue
		}
		rowMap := objectAsMap(row)
		cells := make([]string, len(keys))
		for j, k := range keys {
			rv, present := rowMap[k]
			if !present {
				cells[j] = "N"
				continue
			}
			cells[j] = e.encodeLenientCell(rv)
		}
		sb.WriteString(strings.Join(cells, ","))
		sb.WriteByte('\n')
	}
	return sb.String()
}

// encodeColumnName returns the bare name if safe, otherwise JSON-quoted.
func (e *LLMEncoder) encodeColumnName(name string) string {
	if isBareSafe(name) {
		return name
	}
	return e.escapeString(name)
}

// encodeCell encodes a single cell of a strict v2 row.
func (e *LLMEncoder) encodeCell(v interface{}) string {
	if v == nil {
		return "N"
	}
	switch t := v.(type) {
	case bool:
		if t {
			return "T"
		}
		return "F"
	case int, int8, int16, int32, int64,
		uint, uint8, uint16, uint32, uint64:
		return e.encodeValue(v)
	case float32:
		f := float64(t)
		if math.IsNaN(f) || math.IsInf(f, 0) {
			return "N"
		}
		return strconv.FormatFloat(f, 'g', -1, 32)
	case float64:
		if math.IsNaN(t) || math.IsInf(t, 0) {
			return "N"
		}
		return strconv.FormatFloat(t, 'g', -1, 64)
	case string:
		if ref, ok := e.stringTable[t]; ok {
			return fmt.Sprintf("$%d", ref)
		}
		if isBareSafe(t) && !isReservedBare(t) {
			return t
		}
		return e.escapeString(t)
	}
	// Should not reach here because isUniformArrayOfObjectsV2 rejects
	// non-scalar cells; keep encodeValue as a safe fallback.
	return e.encodeValue(v)
}

// encodeLenientCell encodes a single cell in a v2.1 lenient row. Non-scalars
// go into $refs as $rN.
func (e *LLMEncoder) encodeLenientCell(v interface{}) string {
	if v == nil {
		return "N"
	}
	switch t := v.(type) {
	case bool:
		if t {
			return "T"
		}
		return "F"
	case int, int8, int16, int32, int64,
		uint, uint8, uint16, uint32, uint64:
		return e.encodeValue(v)
	case float32:
		f := float64(t)
		if math.IsNaN(f) || math.IsInf(f, 0) {
			return "N"
		}
		return strconv.FormatFloat(f, 'g', -1, 32)
	case float64:
		if math.IsNaN(t) || math.IsInf(t, 0) {
			return "N"
		}
		return strconv.FormatFloat(t, 'g', -1, 64)
	case string:
		if ref, ok := e.stringTable[t]; ok {
			return fmt.Sprintf("$%d", ref)
		}
		if isBareSafe(t) && !isReservedBare(t) {
			return t
		}
		return e.escapeString(t)
	}
	// Non-scalar (list / object / binary) → push to refs
	return e.pushRef(v)
}

// pushRef stashes the given value (encoded as v1, no lenient nesting) into
// the refs table and returns the `$rN` cell.
func (e *LLMEncoder) pushRef(value interface{}) string {
	idx := len(e.refsList)
	prev := e.lenientEnabled
	e.lenientEnabled = false
	encoded := e.encodeValue(value)
	e.lenientEnabled = prev
	e.refsList = append(e.refsList, encoded)
	return fmt.Sprintf("$r%d", idx)
}

func (e *LLMEncoder) encodeObject(value map[string]interface{}) string {
	// Sort keys for deterministic output (Go maps have non-stable iteration order).
	keys := make([]string, 0, len(value))
	for k := range value {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	pairs := make([]string, 0, len(keys))
	for _, key := range keys {
		encodedKey := e.encodeString(key)
		encodedVal := e.encodeValue(value[key])
		pairs = append(pairs, fmt.Sprintf("%s:%s", encodedKey, encodedVal))
	}
	if e.options.Compact {
		return "{" + strings.Join(pairs, ",") + "}"
	}
	return "{ " + strings.Join(pairs, ", ") + " }"
}

func (e *LLMEncoder) encodeOrderedObject(value OrderedObject) string {
	pairs := make([]string, 0, len(value))
	for _, kv := range value {
		encodedKey := e.encodeString(kv.Key)
		encodedVal := e.encodeValue(kv.Value)
		pairs = append(pairs, fmt.Sprintf("%s:%s", encodedKey, encodedVal))
	}
	if e.options.Compact {
		return "{" + strings.Join(pairs, ",") + "}"
	}
	return "{ " + strings.Join(pairs, ", ") + " }"
}

// ---- v2 / v2.1 detectors and helpers ----

// isScalarCell checks whether v is a permitted scalar value for a v2 cell
// (string / number / bool / null).
func isScalarCell(v interface{}) bool {
	if v == nil {
		return true
	}
	switch v.(type) {
	case bool, string,
		int, int8, int16, int32, int64,
		uint, uint8, uint16, uint32, uint64,
		float32, float64:
		return true
	}
	return false
}

// objectKeys returns the ordered key slice of an object value. For
// OrderedObject the natural order is preserved; for map[string]interface{}
// the keys are returned sorted (so that uniformity comparison is stable).
// Returns nil if v is not an object.
func objectKeys(v interface{}) []string {
	switch t := v.(type) {
	case OrderedObject:
		keys := make([]string, len(t))
		for i, kv := range t {
			keys[i] = kv.Key
		}
		return keys
	case map[string]interface{}:
		keys := make([]string, 0, len(t))
		for k := range t {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		return keys
	}
	return nil
}

// objectAsMap returns a map view of an object value (handles both
// map[string]interface{} and OrderedObject). Returns nil if v isn't an object.
func objectAsMap(v interface{}) map[string]interface{} {
	switch t := v.(type) {
	case map[string]interface{}:
		return t
	case OrderedObject:
		m := make(map[string]interface{}, len(t))
		for _, kv := range t {
			m[kv.Key] = kv.Value
		}
		return m
	}
	return nil
}

// objectKeyValues returns the ordered KV slice. Used when counting strings
// inside a column-mode table — we need both keys and values per row.
func objectKeyValues(v interface{}) []KeyValue {
	switch t := v.(type) {
	case OrderedObject:
		return t
	case map[string]interface{}:
		keys := make([]string, 0, len(t))
		for k := range t {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		out := make([]KeyValue, len(keys))
		for i, k := range keys {
			out[i] = KeyValue{Key: k, Value: t[k]}
		}
		return out
	}
	return nil
}

// isObjectValue reports whether v is a plain object (map or OrderedObject),
// rejecting nil, arrays, and []byte.
func isObjectValue(v interface{}) bool {
	if v == nil {
		return false
	}
	switch v.(type) {
	case map[string]interface{}, OrderedObject:
		return true
	}
	return false
}

// keysEqual returns true iff a and b are identical key slices (same length,
// same elements, same order).
func keysEqual(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// isUniformArrayOfObjectsV2 implements the v2 strict-uniform detector.
//
// Returns true iff:
//   - arr length >= 3
//   - every element is an object (map or OrderedObject)
//   - all elements share IDENTICAL key set in IDENTICAL order
//   - every cell is scalar (string/number/bool/null)
//
// For map[string]interface{} elements, "order" is normalized to sorted-keys
// order — uniformity always holds when key sets match. For OrderedObject
// elements, real insertion order is required.
func isUniformArrayOfObjectsV2(arr []interface{}) bool {
	if len(arr) < 3 {
		return false
	}
	if !isObjectValue(arr[0]) {
		return false
	}
	keys := objectKeys(arr[0])
	if len(keys) == 0 {
		return false
	}
	firstMap := objectAsMap(arr[0])
	for _, k := range keys {
		if !isScalarCell(firstMap[k]) {
			return false
		}
	}
	for i := 1; i < len(arr); i++ {
		if !isObjectValue(arr[i]) {
			return false
		}
		rowKeys := objectKeys(arr[i])
		if !keysEqual(rowKeys, keys) {
			return false
		}
		rowMap := objectAsMap(arr[i])
		for _, k := range keys {
			if !isScalarCell(rowMap[k]) {
				return false
			}
		}
	}
	return true
}

// detectLenientArray implements the v2.1 lenient-array detector.
//
// Criteria:
//   - arr length >= 3
//   - every element is an object
//   - a single key-order signature covers >= 90% of rows
//   - the majority shape is non-empty
//
// Returns (majorityKeys, matches, true) on success.
func detectLenientArray(arr []interface{}) ([]string, []bool, bool) {
	if len(arr) < 3 {
		return nil, nil, false
	}
	for _, el := range arr {
		if !isObjectValue(el) {
			return nil, nil, false
		}
	}
	sigCounts := map[string]int{}
	sigKeys := map[string][]string{}
	rowSigs := make([]string, len(arr))
	for i, row := range arr {
		ks := objectKeys(row)
		// Use JSON-encoded slice as the signature so order is significant.
		sigBytes, _ := json.Marshal(ks)
		sig := string(sigBytes)
		rowSigs[i] = sig
		sigCounts[sig]++
		if _, ok := sigKeys[sig]; !ok {
			sigKeys[sig] = ks
		}
	}

	bestSig := ""
	bestCount := 0
	bestKeyCount := 0
	// Walk in deterministic sig order so ties are broken consistently.
	allSigs := make([]string, 0, len(sigCounts))
	for s := range sigCounts {
		allSigs = append(allSigs, s)
	}
	sort.Strings(allSigs)
	for _, sig := range allSigs {
		count := sigCounts[sig]
		kc := len(sigKeys[sig])
		if count > bestCount || (count == bestCount && kc > bestKeyCount) {
			bestSig = sig
			bestCount = count
			bestKeyCount = kc
		}
	}
	if bestSig == "" {
		return nil, nil, false
	}
	majorityKeys := sigKeys[bestSig]
	if len(majorityKeys) == 0 {
		return nil, nil, false
	}
	if float64(bestCount)/float64(len(arr)) < 0.9 {
		return nil, nil, false
	}
	matches := make([]bool, len(arr))
	for i, s := range rowSigs {
		matches[i] = s == bestSig
	}
	return majorityKeys, matches, true
}

// isBareSafe is the v2 bare-safety check for column names AND cell strings.
//
// Bare is safe iff:
//   - non-empty
//   - does not contain ',' '\n' '\r' '"'
//   - does not start with '$' 'T' 'F' 'N' '"' '{' '[' '-' or a digit
func isBareSafe(s string) bool {
	if s == "" {
		return false
	}
	first := s[0]
	switch first {
	case '$', 'T', 'F', 'N', '"', '{', '[', '-':
		return false
	}
	if first >= '0' && first <= '9' {
		return false
	}
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case ',', '\n', '\r', '"':
			return false
		}
	}
	return true
}

func isReservedBare(s string) bool {
	return s == "T" || s == "F" || s == "N"
}

// LLMDecoder decodes BOOM LLM text format to values
type LLMDecoder struct {
	stringTable []string
	refsTable   []interface{}
	pos         int
	text        string
}

// NewLLMDecoder creates a new LLM text decoder
func NewLLMDecoder() *LLMDecoder {
	return &LLMDecoder{}
}

// Decode decodes LLM text to a value
func (d *LLMDecoder) Decode(text string) (interface{}, error) {
	d.text = strings.TrimSpace(text)
	d.pos = 0
	d.stringTable = nil
	d.refsTable = nil

	// Check for string table
	if strings.HasPrefix(d.text, "$[") {
		if err := d.parseStringTable(); err != nil {
			return nil, err
		}
		d.skipWhitespace()
	}

	// v2.1: optional $refs:[...] section
	if strings.HasPrefix(d.text[d.pos:], "$refs:[") {
		if err := d.parseRefsTable(); err != nil {
			return nil, err
		}
		d.skipWhitespace()
	}

	return d.parseValue()
}

func (d *LLMDecoder) parseStringTable() error {
	d.pos += 2 // Skip "$["
	d.stringTable = nil

	for d.pos < len(d.text) {
		d.skipWhitespace()
		if d.peek() == ']' {
			d.pos++
			break
		}

		str, err := d.parseStringOrRef()
		if err != nil {
			return err
		}
		if s, ok := str.(string); ok {
			d.stringTable = append(d.stringTable, s)
		}

		d.skipWhitespace()
		if d.peek() == ',' {
			d.pos++
		}
	}
	return nil
}

// parseRefsTable parses the `$refs:[<v1val0>,<v1val1>,...]` section.
func (d *LLMDecoder) parseRefsTable() error {
	d.pos += 7 // skip '$refs:['
	d.refsTable = nil
	d.skipWhitespace()
	if d.peek() == ']' {
		d.pos++
		return nil
	}
	for {
		d.skipWhitespace()
		val, err := d.parseValue()
		if err != nil {
			return err
		}
		d.refsTable = append(d.refsTable, val)
		d.skipWhitespace()
		if d.peek() == ']' {
			d.pos++
			return nil
		}
		if d.peek() == ',' {
			d.pos++
			continue
		}
		return fmt.Errorf("malformed $refs table at position %d: expected ',' or ']'", d.pos)
	}
}

func (d *LLMDecoder) parseValue() (interface{}, error) {
	d.skipWhitespace()

	if d.pos >= len(d.text) {
		return nil, nil
	}

	ch := d.peek()

	// v2.1 lenient column-mode: $table![...](N)
	if ch == '$' && strings.HasPrefix(d.text[d.pos:], "$table!") {
		return d.parseColumnTable(true)
	}
	// v2 column-mode: $table[...](N)
	if ch == '$' && strings.HasPrefix(d.text[d.pos:], "$table") {
		return d.parseColumnTable(false)
	}

	// v2.1 refs reference $rN
	if ch == '$' && d.pos+2 < len(d.text) && d.text[d.pos+1] == 'r' && isDigitByte(d.text[d.pos+2]) {
		return d.parseRefReference()
	}

	// String reference $N
	if ch == '$' && d.pos+1 < len(d.text) && unicode.IsDigit(rune(d.text[d.pos+1])) {
		return d.parseRef()
	}

	// Compact primitives
	if ch == 'T' {
		d.pos++
		return true, nil
	}
	if ch == 'F' {
		d.pos++
		return false, nil
	}
	if ch == 'N' {
		d.pos++
		return nil, nil
	}

	// Standard values
	if ch == '"' {
		return d.parseQuotedString()
	}
	if ch == '[' {
		return d.parseArray()
	}
	if ch == '{' {
		return d.parseObject()
	}
	if ch == '-' || unicode.IsDigit(rune(ch)) {
		return d.parseNumber()
	}

	// Binary data
	if strings.HasPrefix(d.text[d.pos:], "b64\"") {
		return d.parseBinary()
	}

	// Any other `$`-prefixed token is a BOOM LLM v2 construct this decoder does
	// not implement ($map / $frame / $class / $cls / positional `$A(...)`
	// class instances). Refuse loudly and NAME the marker -- falling through to
	// parseIdentifier would silently turn `$map[...]` into the string "$map"
	// and drop the rest of the document.
	if ch == '$' {
		return nil, d.unsupportedMarkerError()
	}

	// Unquoted identifier
	return d.parseIdentifier()
}

// markerToken reads the `$`-prefixed token starting at d.pos WITHOUT consuming
// it, e.g. "$map", "$class", "$A".
func (d *LLMDecoder) markerToken() string {
	end := d.pos
	for end < len(d.text) {
		c := d.text[end]
		if c == '[' || c == ']' || c == '{' || c == '}' || c == '(' || c == ')' ||
			c == ',' || c == ':' || c == '"' || c == '!' || c == '\n' || c == '\r' ||
			c == ' ' || c == '\t' {
			break
		}
		end++
	}
	if end == d.pos {
		end = d.pos + 1
	}
	if end > len(d.text) {
		end = len(d.text)
	}
	return d.text[d.pos:end]
}

// unsupportedMarkerError reports an unimplemented v2 marker by name.
func (d *LLMDecoder) unsupportedMarkerError() error {
	return fmt.Errorf(
		"BoomLLMFormatError: unsupported BOOM LLM v2 marker %q at position %d "+
			"(the Go implementation supports v1 plus $table column mode; "+
			"$map / $frame / $class / $cls / positional class instances are not implemented)",
		d.markerToken(), d.pos)
}

func (d *LLMDecoder) parseRef() (string, error) {
	d.pos++ // Skip "$"
	start := d.pos
	for d.pos < len(d.text) && unicode.IsDigit(rune(d.text[d.pos])) {
		d.pos++
	}
	index, err := strconv.Atoi(d.text[start:d.pos])
	if err != nil {
		return "", err
	}
	if index >= len(d.stringTable) {
		return "", fmt.Errorf("invalid string reference: $%d", index)
	}
	return d.stringTable[index], nil
}

// parseRefReference parses `$rN` and returns the matching value from the
// refs table.
func (d *LLMDecoder) parseRefReference() (interface{}, error) {
	d.pos += 2 // skip '$r'
	start := d.pos
	for d.pos < len(d.text) && unicode.IsDigit(rune(d.text[d.pos])) {
		d.pos++
	}
	idx, err := strconv.Atoi(d.text[start:d.pos])
	if err != nil {
		return nil, err
	}
	if idx >= len(d.refsTable) {
		return nil, fmt.Errorf("BoomLLMFormatError: ref $r%d out of range (refs table has %d entries)", idx, len(d.refsTable))
	}
	return d.refsTable[idx], nil
}

func (d *LLMDecoder) parseQuotedString() (string, error) {
	d.pos++ // Skip opening quote
	var result strings.Builder
	for d.pos < len(d.text) {
		ch := d.text[d.pos]
		if ch == '"' {
			d.pos++
			break
		}
		if ch == '\\' {
			d.pos++
			if d.pos < len(d.text) {
				escapeCh := d.text[d.pos]
				switch escapeCh {
				case 'n':
					result.WriteByte('\n')
				case 'r':
					result.WriteByte('\r')
				case 't':
					result.WriteByte('\t')
				default:
					result.WriteByte(escapeCh)
				}
				d.pos++
			}
		} else {
			result.WriteByte(ch)
			d.pos++
		}
	}
	return result.String(), nil
}

func (d *LLMDecoder) parseIdentifier() (string, error) {
	start := d.pos
	for d.pos < len(d.text) {
		ch := d.text[d.pos]
		if ch == '[' || ch == ']' || ch == '{' || ch == '}' || ch == ',' || ch == ':' || ch == '"' || unicode.IsSpace(rune(ch)) {
			break
		}
		d.pos++
	}
	return d.text[start:d.pos], nil
}

func (d *LLMDecoder) parseNumber() (interface{}, error) {
	start := d.pos
	hasDot := false
	hasExp := false

	if d.peek() == '-' {
		d.pos++
	}

	for d.pos < len(d.text) {
		ch := d.text[d.pos]
		if unicode.IsDigit(rune(ch)) {
			d.pos++
		} else if ch == '.' && !hasDot {
			hasDot = true
			d.pos++
		} else if (ch == 'e' || ch == 'E') && !hasExp {
			hasExp = true
			d.pos++
			if d.pos < len(d.text) && (d.text[d.pos] == '+' || d.text[d.pos] == '-') {
				d.pos++
			}
		} else {
			break
		}
	}

	numStr := d.text[start:d.pos]

	// Check for bigint suffix
	if strings.HasSuffix(numStr, "n") {
		return strconv.ParseInt(numStr[:len(numStr)-1], 10, 64)
	}

	if hasDot || hasExp {
		return strconv.ParseFloat(numStr, 64)
	}
	return strconv.Atoi(numStr)
}

func (d *LLMDecoder) parseArray() ([]interface{}, error) {
	d.pos++ // Skip "["
	// MUST be a non-nil empty slice: a nil []interface{} marshals to `null`,
	// so `[]` would decode back as null instead of an empty array.
	result := []interface{}{}

	for d.pos < len(d.text) {
		d.skipWhitespace()
		if d.peek() == ']' {
			d.pos++
			break
		}

		value, err := d.parseValue()
		if err != nil {
			return nil, err
		}
		result = append(result, value)

		d.skipWhitespace()
		if d.peek() == ',' {
			d.pos++
		}
	}

	return result, nil
}

func (d *LLMDecoder) parseObject() (map[string]interface{}, error) {
	d.pos++ // Skip "{"
	result := make(map[string]interface{})

	for d.pos < len(d.text) {
		d.skipWhitespace()
		if d.peek() == '}' {
			d.pos++
			break
		}

		key, err := d.parseStringOrRef()
		if err != nil {
			return nil, err
		}
		keyStr, ok := key.(string)
		if !ok {
			return nil, fmt.Errorf("expected string key")
		}

		d.skipWhitespace()
		if d.peek() == ':' {
			d.pos++
		}

		d.skipWhitespace()
		value, err := d.parseValue()
		if err != nil {
			return nil, err
		}

		result[keyStr] = value

		d.skipWhitespace()
		if d.peek() == ',' {
			d.pos++
		}
	}

	return result, nil
}

func (d *LLMDecoder) parseStringOrRef() (interface{}, error) {
	d.skipWhitespace()
	ch := d.peek()

	if ch == '$' && d.pos+1 < len(d.text) && unicode.IsDigit(rune(d.text[d.pos+1])) {
		return d.parseRef()
	}
	if ch == '$' {
		// A `$`-prefixed non-ref where a key/string is expected is a v2
		// construct (e.g. `$cls[A:...]` header) -- name it rather than
		// returning it as the literal string "$cls".
		return nil, d.unsupportedMarkerError()
	}
	if ch == '"' {
		return d.parseQuotedString()
	}
	return d.parseIdentifier()
}

func (d *LLMDecoder) parseBinary() ([]byte, error) {
	d.pos += 4 // Skip 'b64"'
	start := d.pos
	for d.pos < len(d.text) && d.text[d.pos] != '"' {
		d.pos++
	}
	encoded := d.text[start:d.pos]
	d.pos++ // Skip closing quote
	return base64.StdEncoding.DecodeString(encoded)
}

// parseColumnTable parses a v2 strict (`$table[...](N)`) or v2.1 lenient
// (`$table![...](N)`) column-mode table and returns the resulting array of
// objects.
func (d *LLMDecoder) parseColumnTable(lenient bool) ([]interface{}, error) {
	// Consume '$table' (6 chars) plus optional '!' (lenient marker)
	d.pos += 6
	if lenient {
		if d.peek() != '!' {
			return nil, fmt.Errorf("expected '!' at position %d for lenient $table", d.pos)
		}
		d.pos++
	}
	if d.peek() != '[' {
		return nil, fmt.Errorf("malformed $table header at position %d: expected '['", d.pos)
	}
	d.pos++

	columns := make([]string, 0)
	d.skipInlineWS()
	if d.peek() == ']' {
		d.pos++
	} else {
		for {
			d.skipInlineWS()
			ch := d.peek()
			var name string
			if ch == '"' {
				s, err := d.parseQuotedString()
				if err != nil {
					return nil, err
				}
				name = s
			} else {
				start := d.pos
				for d.pos < len(d.text) {
					c := d.text[d.pos]
					if c == ',' || c == ']' || c == '\n' || c == '\r' {
						break
					}
					d.pos++
				}
				name = strings.TrimSpace(d.text[start:d.pos])
				if name == "" {
					return nil, fmt.Errorf("malformed $table header at position %d: empty column name", d.pos)
				}
			}
			columns = append(columns, name)
			d.skipInlineWS()
			ch = d.peek()
			if ch == ',' {
				d.pos++
				continue
			}
			if ch == ']' {
				d.pos++
				break
			}
			return nil, fmt.Errorf("malformed $table header at position %d: expected ',' or ']'", d.pos)
		}
	}

	if d.peek() != '(' {
		return nil, fmt.Errorf("malformed $table header at position %d: expected '(' for row count", d.pos)
	}
	d.pos++

	start := d.pos
	for d.pos < len(d.text) && unicode.IsDigit(rune(d.text[d.pos])) {
		d.pos++
	}
	if start == d.pos {
		return nil, fmt.Errorf("malformed $table header at position %d: expected row count", d.pos)
	}
	rowCount, err := strconv.Atoi(d.text[start:d.pos])
	if err != nil {
		return nil, err
	}
	if d.peek() != ')' {
		return nil, fmt.Errorf("malformed $table header at position %d: expected ')'", d.pos)
	}
	d.pos++

	// Consume trailing spaces/tabs and a single newline.
	for d.peek() == ' ' || d.peek() == '\t' {
		d.pos++
	}
	if d.peek() == '\r' {
		d.pos++
	}
	if d.peek() == '\n' {
		d.pos++
	}

	rows := make([]interface{}, 0, rowCount)
	for r := 0; r < rowCount; r++ {
		if d.pos >= len(d.text) {
			return nil, fmt.Errorf("BoomLLMFormatError: expected %d rows, got %d", rowCount, r)
		}
		// Lenient overflow row `!$rN`
		if lenient && d.peek() == '!' && d.pos+2 < len(d.text) && d.text[d.pos+1] == '$' && d.text[d.pos+2] == 'r' {
			d.pos++ // skip '!'
			rowVal, err := d.parseRefReference()
			if err != nil {
				return nil, err
			}
			rowMap, ok := rowVal.(map[string]interface{})
			if !ok {
				return nil, fmt.Errorf("BoomLLMFormatError: overflow row ref must be a plain object")
			}
			rows = append(rows, rowMap)
		} else {
			row, err := d.parseRow(columns)
			if err != nil {
				return nil, err
			}
			rows = append(rows, row)
		}
		if d.peek() == '\r' {
			d.pos++
		}
		if d.peek() == '\n' {
			d.pos++
		}
	}
	return rows, nil
}

// parseRow consumes N comma-separated cells until newline/EOF.
func (d *LLMDecoder) parseRow(columns []string) (map[string]interface{}, error) {
	obj := make(map[string]interface{}, len(columns))
	n := len(columns)
	for i := 0; i < n; i++ {
		if i > 0 {
			if d.peek() != ',' {
				return nil, fmt.Errorf("BoomLLMFormatError: row has %d cells, expected %d", i, n)
			}
			d.pos++
		}
		val, err := d.parseCell()
		if err != nil {
			return nil, err
		}
		obj[columns[i]] = val
	}
	if d.peek() == ',' {
		return nil, fmt.Errorf("BoomLLMFormatError: row has more than %d cells", n)
	}
	return obj, nil
}

// parseCell parses a single cell value (terminates at ',' / newline / EOF).
func (d *LLMDecoder) parseCell() (interface{}, error) {
	for d.peek() == ' ' || d.peek() == '\t' {
		d.pos++
	}
	if d.pos >= len(d.text) {
		return "", nil
	}
	ch := d.peek()
	if ch == ',' || ch == '\n' || ch == '\r' {
		return "", nil
	}
	if ch == '"' {
		return d.parseQuotedString()
	}
	if ch == '$' {
		// v2.1 $rN or v1 $N
		if d.pos+2 < len(d.text) && d.text[d.pos+1] == 'r' && isDigitByte(d.text[d.pos+2]) {
			return d.parseRefReference()
		}
		if d.pos+1 < len(d.text) && isDigitByte(d.text[d.pos+1]) {
			return d.parseRef()
		}
		// e.g. a v2.6/v2.7 inline `$map[...]` / `$A(...)` cell.
		return nil, d.unsupportedMarkerError()
	}
	if ch == '-' || unicode.IsDigit(rune(ch)) {
		return d.parseNumber()
	}
	if ch == 'T' || ch == 'F' || ch == 'N' {
		var nxt byte
		if d.pos+1 < len(d.text) {
			nxt = d.text[d.pos+1]
		}
		if nxt == 0 || nxt == ',' || nxt == '\n' || nxt == '\r' {
			d.pos++
			switch ch {
			case 'T':
				return true, nil
			case 'F':
				return false, nil
			default:
				return nil, nil
			}
		}
		// Otherwise fall through to bare-string
	}
	// Bare string
	start := d.pos
	for d.pos < len(d.text) {
		c := d.text[d.pos]
		if c == ',' || c == '\n' || c == '\r' {
			break
		}
		d.pos++
	}
	end := d.pos
	for end > start && (d.text[end-1] == ' ' || d.text[end-1] == '\t') {
		end--
	}
	return d.text[start:end], nil
}

// skipInlineWS skips spaces/tabs (NOT newlines).
func (d *LLMDecoder) skipInlineWS() {
	for d.pos < len(d.text) {
		ch := d.text[d.pos]
		if ch == ' ' || ch == '\t' {
			d.pos++
			continue
		}
		break
	}
}

func (d *LLMDecoder) peek() byte {
	if d.pos >= len(d.text) {
		return 0
	}
	return d.text[d.pos]
}

func (d *LLMDecoder) skipWhitespace() {
	for d.pos < len(d.text) && unicode.IsSpace(rune(d.text[d.pos])) {
		d.pos++
	}
}

func isDigitByte(b byte) bool {
	return b >= '0' && b <= '9'
}

// StringifyLLM converts a value to BOOM LLM text format.
//
// Defaults to v2 (column mode + lenient column mode auto-pick). Pass options
// with Version=1 to force legacy v1 per-row encoding.
func StringifyLLM(value interface{}, options *LLMOptions) string {
	return NewLLMEncoder(options).Encode(value)
}

// EncodeV2 is a convenience helper that always encodes at v2 (with v2.1
// lenient auto-pick).
func EncodeV2(value interface{}) string {
	return StringifyLLM(value, &LLMOptions{Compact: true, Version: 2})
}

// EncodeV1 is a convenience helper that forces legacy v1 per-row encoding.
func EncodeV1(value interface{}) string {
	return StringifyLLM(value, &LLMOptions{Compact: true, Version: 1})
}

// ParseLLM parses BOOM LLM text format to a value
func ParseLLM(text string) (interface{}, error) {
	text = strings.TrimSpace(text)

	// Try standard JSON first for compatibility
	if !strings.HasPrefix(text, "$[") && (strings.HasPrefix(text, "{") || strings.HasPrefix(text, "[")) {
		var result interface{}
		if err := json.Unmarshal([]byte(text), &result); err == nil {
			return result, nil
		}
	}

	return NewLLMDecoder().Decode(text)
}

// CompareLLMTokens compares character counts between JSON and BOOM LLM text
func CompareLLMTokens(value interface{}) (*TokenComparison, error) {
	jsonBytes, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	jsonStr := string(jsonBytes)
	boomLLM := StringifyLLM(value, nil)

	jsonChars := len(jsonStr)
	boomLLMChars := len(boomLLM)

	reduction := 0.0
	if jsonChars > 0 {
		reduction = (1 - float64(boomLLMChars)/float64(jsonChars)) * 100
	}

	return &TokenComparison{
		JSON:          jsonStr,
		BoomLLM:       boomLLM,
		JSONChars:     jsonChars,
		BoomLLMChars:  boomLLMChars,
		Savings:       fmt.Sprintf("%.1f%% fewer characters", reduction),
		CharReduction: fmt.Sprintf("%.1f%%", reduction),
	}, nil
}

// BoomToLLM converts BOOM binary directly to BOOM LLM text format
func BoomToLLM(buffer []byte, options *LLMOptions) (string, error) {
	value, err := Decode(buffer)
	if err != nil {
		return "", err
	}
	return StringifyLLM(value, options), nil
}

// CompareAllFormats compares sizes across JSON, BOOM Binary, and BOOM LLM Text
func CompareAllFormats(value interface{}) (*FormatComparison, error) {
	jsonBytes, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	jsonStr := string(jsonBytes)

	boomBinary, err := Encode(value)
	if err != nil {
		return nil, err
	}

	boomLLM := StringifyLLM(value, nil)

	jsonBytesLen := len(jsonBytes)
	jsonChars := len(jsonStr)
	boomBinaryBytes := len(boomBinary)
	boomLLMChars := len(boomLLM)

	binaryReduction := 0.0
	if jsonBytesLen > 0 {
		binaryReduction = (1 - float64(boomBinaryBytes)/float64(jsonBytesLen)) * 100
	}

	llmReduction := 0.0
	if jsonChars > 0 {
		llmReduction = (1 - float64(boomLLMChars)/float64(jsonChars)) * 100
	}

	return &FormatComparison{
		JSON:               jsonStr,
		BoomBinary:         boomBinary,
		BoomLLM:            boomLLM,
		JSONBytes:          jsonBytesLen,
		JSONChars:          jsonChars,
		BoomBinaryBytes:    boomBinaryBytes,
		BoomLLMChars:       boomLLMChars,
		BinaryReduction:    fmt.Sprintf("%.1f%%", binaryReduction),
		LLMReduction:       fmt.Sprintf("%.1f%%", llmReduction),
		CombinedEfficiency: fmt.Sprintf("%.1f%% transport + %.1f%% tokens", binaryReduction, llmReduction),
	}, nil
}
