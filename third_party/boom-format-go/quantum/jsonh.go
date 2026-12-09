package quantum

// JSONH: JSON Header compression using 0xFE marker byte replacements.
// Replaces common JSON key patterns with 2-byte tokens.

const jsonhMarker byte = 0xFE

// jsonhPattern holds a key ID and the byte pattern it replaces.
type jsonhPattern struct {
	id      byte
	pattern []byte
}

// The 10 JSONH replacement patterns, in order.
var jsonhPatterns = []jsonhPattern{
	{0x01, []byte(`"id":`)},
	{0x02, []byte(`"name":`)},
	{0x03, []byte(`"type":`)},
	{0x04, []byte(`"value":`)},
	{0x05, []byte(`"data":`)},
	{0x06, []byte(`"status":`)},
	{0x07, []byte(`"message":`)},
	{0x08, []byte(`"error":`)},
	{0x09, []byte(`"created_at":`)},
	{0x0A, []byte(`"updated_at":`)},
}

// JSONHPack replaces common JSON keys with 0xFE + key_id tokens.
func JSONHPack(input []byte) []byte {
	result := make([]byte, len(input))
	copy(result, input)

	for _, p := range jsonhPatterns {
		replacement := []byte{jsonhMarker, p.id}
		result = replaceAllBytes(result, p.pattern, replacement)
	}

	return result
}

// JSONHUnpack restores 0xFE + key_id tokens back to JSON keys.
// Only processes IDs 0x01-0x0A (skips ML dict tokens 0x80+).
func JSONHUnpack(input []byte) []byte {
	result := make([]byte, 0, len(input)*2)
	i := 0

	for i < len(input) {
		if input[i] == jsonhMarker && i+1 < len(input) {
			keyID := input[i+1]
			if pat := findJSONHPattern(keyID); pat != nil {
				result = append(result, pat...)
				i += 2
				continue
			}
		}
		result = append(result, input[i])
		i++
	}

	return result
}

// jsonhUnpackBounded is JSONHUnpack with the decompression-amplification bound: the exact
// output size is computed FIRST (each 0xFE+id token expands to at most `"updated_at":`, 13
// bytes, ~6.5x), refused if it exceeds budget, and only then is the output built. A hostile
// frame of all 0xFE 0x0A would otherwise expand 6.5x with no ceiling.
func jsonhUnpackBounded(input []byte, budget uint64) ([]byte, error) {
	var produced uint64
	for i := 0; i < len(input); {
		if input[i] == jsonhMarker && i+1 < len(input) {
			if pat := findJSONHPattern(input[i+1]); pat != nil {
				produced += uint64(len(pat))
				i += 2
				continue
			}
		}
		produced++
		i++
	}
	if produced > budget {
		return nil, transformAmplificationErr("JSONH unpack", produced, budget)
	}
	return JSONHUnpack(input), nil
}

// findJSONHPattern returns the pattern bytes for a given key ID, or nil if not found.
func findJSONHPattern(keyID byte) []byte {
	for _, p := range jsonhPatterns {
		if p.id == keyID {
			return p.pattern
		}
	}
	return nil
}

// replaceAllBytes replaces all occurrences of old with new_ in data.
// This performs in-place style replacement, building a new slice.
func replaceAllBytes(data, old, new_ []byte) []byte {
	if len(old) == 0 {
		return data
	}

	result := make([]byte, 0, len(data))
	i := 0
	for i <= len(data)-len(old) {
		if bytesEqual(data[i:i+len(old)], old) {
			result = append(result, new_...)
			i += len(old)
		} else {
			result = append(result, data[i])
			i++
		}
	}
	// Append remaining bytes that are shorter than the pattern
	result = append(result, data[i:]...)
	return result
}

// bytesEqual compares two byte slices for equality.
func bytesEqual(a, b []byte) bool {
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
