package quantum

import (
	"encoding/binary"
	"fmt"
	"sort"
)

// BWTEncode performs BWT via suffix array sort + MTF encode.
// Output format: [4-byte LE primaryIndex][MTF data]
func BWTEncode(input []byte) []byte {
	if len(input) == 0 {
		return nil
	}

	bwtData, primaryIndex := bwtTransform(input)
	mtfData := mtfEncode(bwtData)

	output := make([]byte, 4+len(mtfData))
	binary.LittleEndian.PutUint32(output[0:4], uint32(primaryIndex))
	copy(output[4:], mtfData)
	return output
}

// BWTDecode reads 4-byte LE primaryIndex, MTF decodes, then BWT inverse via LF-mapping.
func BWTDecode(encoded []byte) ([]byte, error) {
	if len(encoded) < 4 {
		return nil, wrapErr(ErrInvalidData, "BWT+MTF data too small for primary_index")
	}

	primaryIndex := int32(binary.LittleEndian.Uint32(encoded[0:4]))
	mtfData := encoded[4:]
	// bwtMaxBlock (registry `amplification`): the longest BWT block any reference encoder emits.
	// A longer block is refused HERE, before the O(n) MTF and LF tables are built.
	if len(mtfData) > zstdBwtMaxBlock {
		return nil, wrapErr(ErrInvalidData, fmt.Sprintf("BWT block %d B exceeds bwtMaxBlock %d B (the largest any encoder emits) - refusing before building its tables (amplification bound)", len(mtfData), zstdBwtMaxBlock))
	}
	if primaryIndex < 0 || int(primaryIndex) >= max(1, len(mtfData)) {
		return nil, wrapErr(ErrInvalidData, "BWT primary_index outside the block")
	}
	bwtData := mtfDecode(mtfData)
	return bwtInverseTransform(bwtData, primaryIndex), nil
}

// bwtTransform performs the forward BWT: sort circular rotations, extract last column.
func bwtTransform(data []byte) ([]byte, int32) {
	n := len(data)
	if n == 0 {
		return nil, 0
	}

	// Build suffix array indices
	sa := make([]int, n)
	for i := range sa {
		sa[i] = i
	}

	// Sort circular rotations using O(n^2) comparison
	sort.Slice(sa, func(a, b int) bool {
		ia, ib := sa[a], sa[b]
		for k := 0; k < n; k++ {
			ca := data[(ia+k)%n]
			cb := data[(ib+k)%n]
			if ca != cb {
				return ca < cb
			}
		}
		return false
	})

	// Extract BWT (last column of sorted rotations)
	bwt := make([]byte, n)
	var primaryIndex int32 = -1

	for i, pos := range sa {
		if pos == 0 {
			primaryIndex = int32(i)
			bwt[i] = data[n-1]
		} else {
			bwt[i] = data[pos-1]
		}
	}

	return bwt, primaryIndex
}

// bwtInverseTransform performs inverse BWT using LF-mapping.
func bwtInverseTransform(bwt []byte, primaryIndex int32) []byte {
	n := len(bwt)
	if n == 0 {
		return nil
	}

	// Count character occurrences
	var count [256]int32
	for _, c := range bwt {
		count[c]++
	}

	// Compute cumulative counts
	var cumsum [256]int32
	var sum int32
	for i := 0; i < 256; i++ {
		cumsum[i] = sum
		sum += count[i]
	}

	// Build LF mapping
	lf := make([]int32, n)
	current := cumsum // copy
	for i, c := range bwt {
		lf[i] = current[c]
		current[c]++
	}

	// Reconstruct original by following LF mapping backwards
	result := make([]byte, n)
	pos := primaryIndex
	for i := int32(n) - 1; i >= 0; i-- {
		result[i] = bwt[pos]
		pos = lf[pos]
	}

	return result
}

// mtfEncode performs Move-to-Front encoding.
func mtfEncode(data []byte) []byte {
	// Initialize symbol list 0..255
	symbols := make([]byte, 256)
	for i := range symbols {
		symbols[i] = byte(i)
	}

	result := make([]byte, len(data))
	for i, b := range data {
		// Find position of byte in symbol list
		pos := 0
		for pos < 256 {
			if symbols[pos] == b {
				break
			}
			pos++
		}
		result[i] = byte(pos)

		// Move to front
		if pos > 0 {
			val := symbols[pos]
			copy(symbols[1:pos+1], symbols[0:pos])
			symbols[0] = val
		}
	}

	return result
}

// mtfDecode performs Move-to-Front decoding.
func mtfDecode(data []byte) []byte {
	// Initialize symbol list 0..255
	symbols := make([]byte, 256)
	for i := range symbols {
		symbols[i] = byte(i)
	}

	result := make([]byte, len(data))
	for i, position := range data {
		pos := int(position)
		b := symbols[pos]
		result[i] = b

		// Move to front
		if pos > 0 {
			copy(symbols[1:pos+1], symbols[0:pos])
			symbols[0] = b
		}
	}

	return result
}
