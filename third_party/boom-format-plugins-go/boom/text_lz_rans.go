// Package boom - Text LZ rANS compression producing flag 0x01 output.
//
// This is a faithful port of byte-lz-v2.ts — the REAL BOOM Text LZ encoder
// using rANS (Asymmetric Numeral Systems) entropy coding with:
//   - Hash chain LZ match finding (up to 128KB window)
//   - Rep distances (rep0/rep1/rep2) for cheap recent-offset matches
//   - Joint TAG encoding (109 symbols)
//   - 2-context / 8-context literal coding
//   - Quality-based parsing: Greedy (Q1-2), Lazy-1 (Q3-4), Lazy-2 (Q5-8)
//   - Multiple block formats, picks smallest
//
// Wire format: BOOM header (6 bytes) + varint original size + compressed block.
// The block is decodable by the JavaScript textDecode(), Rust, and C++ decoders.
package boom

import (
	"errors"
	"fmt"
	"math"
)

// =========================================================================
// CONSTANTS
// =========================================================================

const (
	minMatch    = 4
	maxMatch    = 258
	windowSize  = 131072 // 128KB
	hashBits    = 16
	hashSize    = 1 << hashBits
	hashMask    = hashSize - 1
	hashChainSz = 96
	fastBytes   = 128

	numRepDists = 3
	numLenCodes = 27

	// Joint TAG codes
	tagLit               = 0
	tagMatchRep0Base     = 1  // 1-27
	tagMatchRep1Base     = 28 // 28-54
	tagMatchRep2Base     = 55 // 55-81
	tagMatchExplicitBase = 82 // 82-108
	numTags              = 1 + numLenCodes*4 // 109

	// Context thresholds
	ctxMinBlockSize    = 8192
	ctxMinLiteralCount = 1024
	ctx8MinBlockSize    = 16384
	ctx8MinLiteralCount = 2048
	numContexts         = 8

	// rANS constants
	ransL         = 1 << 23
	ransScaleBits = 12
	ransScale     = 1 << ransScaleBits

	// Simple tag format
	simpleTagLit       = 0
	simpleTagMatchBase = 1
	simpleNumTags      = 1 + numLenCodes // 28
)

// =========================================================================
// LENGTH CODES
// =========================================================================

type codeEntry struct {
	min, max, code, extra int
}

var lenCodes = []codeEntry{
	{4, 4, 0, 0}, {5, 5, 1, 0}, {6, 6, 2, 0}, {7, 7, 3, 0},
	{8, 8, 4, 0}, {9, 9, 5, 0}, {10, 10, 6, 0}, {11, 12, 7, 1},
	{13, 14, 8, 1}, {15, 16, 9, 1}, {17, 18, 10, 1}, {19, 22, 11, 2},
	{23, 26, 12, 2}, {27, 30, 13, 2}, {31, 34, 14, 2}, {35, 42, 15, 3},
	{43, 50, 16, 3}, {51, 58, 17, 3}, {59, 66, 18, 3}, {67, 82, 19, 4},
	{83, 98, 20, 4}, {99, 114, 21, 4}, {115, 130, 22, 4}, {131, 162, 23, 5},
	{163, 194, 24, 5}, {195, 226, 25, 5}, {227, 258, 26, 5},
}

// =========================================================================
// DISTANCE CODES (for explicit distances)
// =========================================================================

var distCodes = []codeEntry{
	{1, 1, 0, 0}, {2, 2, 1, 0}, {3, 4, 2, 1}, {5, 8, 3, 2},
	{9, 16, 4, 3}, {17, 32, 5, 4}, {33, 64, 6, 5}, {65, 128, 7, 6},
	{129, 256, 8, 7}, {257, 512, 9, 8}, {513, 1024, 10, 9},
	{1025, 2048, 11, 10}, {2049, 4096, 12, 11}, {4097, 8192, 13, 12},
	{8193, 16384, 14, 13}, {16385, 32768, 15, 14}, {32769, 65536, 16, 15},
	{65537, 131072, 17, 16}, {131073, 262144, 18, 17}, {262145, 524288, 19, 18},
	{524289, 1048576, 20, 19}, {1048577, 2097152, 21, 20},
}

var numDistCodes = len(distCodes)

// V1-compatible distance codes (no rep, 32KB max)
var v1DistCodes = []codeEntry{
	{1, 1, 0, 0}, {2, 2, 1, 0}, {3, 4, 2, 1}, {5, 8, 3, 2},
	{9, 16, 4, 3}, {17, 32, 5, 4}, {33, 64, 6, 5}, {65, 128, 7, 6},
	{129, 256, 8, 7}, {257, 512, 9, 8}, {513, 1024, 10, 9},
	{1025, 2048, 11, 10}, {2049, 4096, 12, 11}, {4097, 8192, 13, 12},
	{8193, 16384, 14, 13}, {16385, 32768, 15, 14},
}

var v1NumDistCodes = len(v1DistCodes)

// Simple distance codes (includes rep0/rep1/rep2 + explicit)
type simpleDistEntry struct {
	min, max, code, extra int
	isRep                 bool
}

var simpleDistCodes = []simpleDistEntry{
	{0, 0, 0, 0, true},  // rep0
	{0, 0, 1, 0, true},  // rep1
	{0, 0, 2, 0, true},  // rep2
	{1, 1, 3, 0, false}, {2, 2, 4, 0, false}, {3, 4, 5, 1, false},
	{5, 8, 6, 2, false}, {9, 16, 7, 3, false}, {17, 32, 8, 4, false},
	{33, 64, 9, 5, false}, {65, 128, 10, 6, false}, {129, 256, 11, 7, false},
	{257, 512, 12, 8, false}, {513, 1024, 13, 9, false},
	{1025, 2048, 14, 10, false}, {2049, 4096, 15, 11, false},
	{4097, 8192, 16, 12, false}, {8193, 16384, 17, 13, false},
	{16385, 32768, 18, 14, false}, {32769, 65536, 19, 15, false},
	{65537, 131072, 20, 16, false},
}

var simpleNumDistCodes = len(simpleDistCodes)

// =========================================================================
// PRE-COMPUTED LOOKUP TABLES
// =========================================================================

type codeLookup struct {
	code, extra, extraBits int
}

var lenCodeLookup [maxMatch + 1]codeLookup
var distCodeLookup [65537]codeLookup // 0..65536

// isIdentLookup: 1 if byte is alphanumeric, underscore, or hyphen
var isIdentLookup [256]byte

// litContext8Lookup for 8-context literal prediction
var litContext8Lookup [256]byte

func init() {
	// Build length code lookup
	for l := minMatch; l <= maxMatch; l++ {
		for _, e := range lenCodes {
			if l >= e.min && l <= e.max {
				lenCodeLookup[l] = codeLookup{e.code, l - e.min, e.extra}
				break
			}
		}
	}

	// Build distance code lookup (1..65536)
	for d := 1; d <= 65536; d++ {
		for _, e := range distCodes {
			if d >= e.min && d <= e.max {
				distCodeLookup[d] = codeLookup{e.code, d - e.min, e.extra}
				break
			}
		}
	}

	// Build isIdent lookup
	for i := 0; i < 256; i++ {
		if (i >= 0x61 && i <= 0x7A) || // a-z
			(i >= 0x41 && i <= 0x5A) || // A-Z
			(i >= 0x30 && i <= 0x39) || // 0-9
			i == 0x5F || // _
			i == 0x2D { // -
			isIdentLookup[i] = 1
		}
	}

	// Build 8-context lookup
	for i := 0; i < 256; i++ {
		switch {
		case i >= 0x61 && i <= 0x7A:
			litContext8Lookup[i] = 0 // a-z
		case i >= 0x41 && i <= 0x5A:
			litContext8Lookup[i] = 1 // A-Z
		case i >= 0x30 && i <= 0x39:
			litContext8Lookup[i] = 2 // 0-9
		case i == 0x20 || i == 0x09 || i == 0x0A || i == 0x0D:
			litContext8Lookup[i] = 3 // whitespace
		case i == 0x7B || i == 0x7D || i == 0x5B || i == 0x5D ||
			i == 0x28 || i == 0x29 || i == 0x3B || i == 0x3A || i == 0x2C:
			litContext8Lookup[i] = 4 // structural
		case i == 0x2B || i == 0x2D || i == 0x2A || i == 0x2F ||
			i == 0x3D || i == 0x21 || i == 0x3C || i == 0x3E ||
			i == 0x26 || i == 0x7C || i == 0x25 || i == 0x5E ||
			i == 0x7E || i == 0x40 || i == 0x23 || i == 0x24:
			litContext8Lookup[i] = 5 // operators
		case i == 0x22 || i == 0x27:
			litContext8Lookup[i] = 6 // quotes
		default:
			litContext8Lookup[i] = 7 // other
		}
	}
}

func getLenCode(length int) codeLookup {
	if length >= minMatch && length <= maxMatch {
		return lenCodeLookup[length]
	}
	last := lenCodes[len(lenCodes)-1]
	return codeLookup{last.code, last.max - last.min, last.extra}
}

func getDistCode(distance int) codeLookup {
	if distance > 0 && distance <= 65536 {
		return distCodeLookup[distance]
	}
	for _, e := range distCodes {
		if distance >= e.min && distance <= e.max {
			return codeLookup{e.code, distance - e.min, e.extra}
		}
	}
	last := distCodes[len(distCodes)-1]
	return codeLookup{last.code, last.max - last.min, last.extra}
}

func getV1DistCode(distance int) codeLookup {
	for _, e := range v1DistCodes {
		if distance >= e.min && distance <= e.max {
			return codeLookup{e.code, distance - e.min, e.extra}
		}
	}
	last := v1DistCodes[len(v1DistCodes)-1]
	return codeLookup{last.code, last.max - last.min, last.extra}
}

func getSimpleDistCode(distance int, repIdx int) codeLookup {
	if repIdx >= 0 && repIdx < 3 {
		return codeLookup{repIdx, 0, 0}
	}
	for _, e := range simpleDistCodes {
		if !e.isRep && distance >= e.min && distance <= e.max {
			return codeLookup{e.code, distance - e.min, e.extra}
		}
	}
	last := simpleDistCodes[len(simpleDistCodes)-1]
	return codeLookup{last.code, last.max - last.min, last.extra}
}

func getJointTag(repIdx, lenCode int) int {
	switch {
	case repIdx == 0:
		return tagMatchRep0Base + lenCode
	case repIdx == 1:
		return tagMatchRep1Base + lenCode
	case repIdx == 2:
		return tagMatchRep2Base + lenCode
	default:
		return tagMatchExplicitBase + lenCode
	}
}

func getLitContext(prevByte byte) int {
	if isIdentLookup[prevByte] == 1 {
		return 0
	}
	return 1
}

func getLitContext8(prevByte byte) int {
	return int(litContext8Lookup[prevByte])
}

// =========================================================================
// HASH AND MATCH HELPERS
// =========================================================================

func hash4(data []byte, pos int) int {
	if pos+4 > len(data) {
		return 0
	}
	h := int(data[pos])
	h = ((h << 5) ^ int(data[pos+1])) & hashMask
	h = ((h << 5) ^ int(data[pos+2])) & hashMask
	h = ((h << 5) ^ int(data[pos+3])) & hashMask
	return h
}

func matchLen(data []byte, pos1, pos2, maxLen int) int {
	limit := maxLen
	rem := len(data) - pos1
	if r2 := len(data) - pos2; r2 < rem {
		rem = r2
	}
	if rem < limit {
		limit = rem
	}
	l := 0
	for l < limit && data[pos1+l] == data[pos2+l] {
		l++
	}
	return l
}

func estimateMatchCost(length, distance, repIdx int) int {
	li := getLenCode(length)
	cost := 6 + li.extraBits
	if repIdx < 0 {
		di := getDistCode(distance)
		cost += 4 + di.extraBits
	}
	return cost
}

// =========================================================================
// LZ TOKENS
// =========================================================================

type lzToken struct {
	isLit    bool
	litByte  byte
	prevByte byte // for literal context
	length   int
	distance int
	repIdx   int // -1 for explicit
}

type matchCandidate struct {
	length, distance, repIdx int
}

// =========================================================================
// MATCH FINDER
// =========================================================================

func findBestMatch(data []byte, pos int, hashHead, hashPrev []int32,
	repDists [3]int, win, chainLen int) *matchCandidate {

	if pos+minMatch > len(data) {
		return nil
	}

	minPos := pos - win
	if minPos < 0 {
		minPos = 0
	}
	bestLen := minMatch - 1
	bestDist := 0
	bestRepIdx := -1
	bestCost := math.MaxFloat64

	// Check rep distances first
	checkRep := func(r, idx int) {
		if r > 0 && pos >= r {
			l := matchLen(data, pos-r, pos, maxMatch)
			if l >= minMatch {
				c := float64(estimateMatchCost(l, r, idx)) / float64(l)
				if l > bestLen || (l == bestLen && c < bestCost) {
					bestLen = l
					bestDist = r
					bestRepIdx = idx
					bestCost = c
				}
			}
		}
	}

	checkRep(repDists[0], 0)
	if repDists[1] != repDists[0] {
		checkRep(repDists[1], 1)
	}
	if repDists[2] != repDists[0] && repDists[2] != repDists[1] {
		checkRep(repDists[2], 2)
	}

	// Search hash chain
	h := hash4(data, pos)
	mp := int(hashHead[h])
	cl := 0
	for mp >= minPos && cl < chainLen {
		if mp < pos {
			dist := pos - mp
			if data[mp] == data[pos] && data[mp+minMatch-1] == data[pos+minMatch-1] {
				l := matchLen(data, mp, pos, maxMatch)
				if l >= minMatch {
					c := float64(estimateMatchCost(l, dist, -1)) / float64(l)
					if l > bestLen || (l == bestLen && c < bestCost) {
						bestLen = l
						bestDist = dist
						bestRepIdx = -1
						bestCost = c
					}
				}
			}
		}
		mp = int(hashPrev[mp])
		cl++
	}

	if bestLen >= minMatch {
		return &matchCandidate{bestLen, bestDist, bestRepIdx}
	}
	return nil
}

// =========================================================================
// LAZY-2 TOKENIZER (Quality 5-8)
// =========================================================================

func lzTokenizeLazy2(data []byte, win, chainLenArg int) []lzToken {
	if len(data) == 0 {
		return nil
	}
	tokens := make([]lzToken, 0, len(data)/4)
	hashHead := make([]int32, hashSize)
	for i := range hashHead {
		hashHead[i] = -1
	}
	hashPrev := make([]int32, len(data))

	repDists := [3]int{1, 1, 1}
	pos := 0
	var prevByte byte

	updateHash := func(p int) {
		if p+4 <= len(data) {
			h := hash4(data, p)
			hashPrev[p] = hashHead[h]
			hashHead[h] = int32(p)
		}
	}

	updateRepDists := func(m *matchCandidate) {
		if m.repIdx == -1 {
			repDists[2] = repDists[1]
			repDists[1] = repDists[0]
			repDists[0] = m.distance
		} else if m.repIdx > 0 {
			used := repDists[m.repIdx]
			for i := m.repIdx; i > 0; i-- {
				repDists[i] = repDists[i-1]
			}
			repDists[0] = used
		}
	}

	for pos < len(data) {
		updateHash(pos)

		match0 := findBestMatch(data, pos, hashHead, hashPrev, repDists, win, chainLenArg)
		if match0 == nil {
			tokens = append(tokens, lzToken{isLit: true, litByte: data[pos], prevByte: prevByte})
			prevByte = data[pos]
			pos++
			continue
		}

		// Lazy-1: check pos+1
		if pos+1 < len(data) && pos+5 <= len(data) {
			updateHash(pos + 1)
			match1 := findBestMatch(data, pos+1, hashHead, hashPrev, repDists, win, chainLenArg)
			if match1 != nil && match1.length > match0.length+1 {
				tokens = append(tokens, lzToken{isLit: true, litByte: data[pos], prevByte: prevByte})
				prevByte = data[pos]
				pos++
				continue
			}

			// Lazy-2: check pos+2
			if pos+2 < len(data) && pos+6 <= len(data) {
				updateHash(pos + 2)
				match2 := findBestMatch(data, pos+2, hashHead, hashPrev, repDists, win, chainLenArg)
				if match2 != nil && match2.length > match0.length+2 {
					tokens = append(tokens, lzToken{isLit: true, litByte: data[pos], prevByte: prevByte})
					prevByte = data[pos]
					pos++
					continue
				}
			}
		}

		// Emit match
		tokens = append(tokens, lzToken{
			isLit: false, length: match0.length,
			distance: match0.distance, repIdx: match0.repIdx,
		})
		updateRepDists(match0)

		// Update hash for skipped positions
		for i := 1; i < match0.length && pos+i+4 <= len(data); i++ {
			updateHash(pos + i)
		}
		prevByte = data[pos+match0.length-1]
		pos += match0.length
	}
	return tokens
}

// =========================================================================
// GREEDY TOKENIZER (Quality 1-2)
// =========================================================================

func lzTokenizeGreedy(data []byte, win, chainLenArg, fb int) []lzToken {
	if len(data) == 0 {
		return nil
	}
	tokens := make([]lzToken, 0, len(data)/4)
	hashHead := make([]int32, hashSize)
	for i := range hashHead {
		hashHead[i] = -1
	}
	hashPrev := make([]int32, len(data))

	repDists := [3]int{1, 1, 1}
	pos := 0
	var prevByte byte

	for pos < len(data) {
		if pos+4 <= len(data) {
			h := hash4(data, pos)
			hashPrev[pos] = hashHead[h]
			hashHead[h] = int32(pos)
		}

		bestLen := 0
		bestDist := 0
		bestRepIdx := -1

		minPos := pos - win
		if minPos < 0 {
			minPos = 0
		}

		// Check reps
		for ri := 0; ri < 3 && bestLen < fb; ri++ {
			r := repDists[ri]
			if r > 0 && pos >= r {
				l := matchLen(data, pos-r, pos, maxMatch)
				if l >= minMatch && l > bestLen {
					bestLen = l
					bestDist = r
					bestRepIdx = ri
				}
			}
		}

		// Hash chain search
		if bestLen < fb && pos+minMatch <= len(data) {
			h := hash4(data, pos)
			mp := int(hashHead[h])
			cl := 0
			for mp >= minPos && cl < chainLenArg {
				if mp != pos {
					dist := pos - mp
					if data[mp] == data[pos] && data[mp+minMatch-1] == data[pos+minMatch-1] {
						l := matchLen(data, mp, pos, maxMatch)
						if l >= minMatch && l > bestLen {
							bestLen = l
							bestDist = dist
							bestRepIdx = -1
							if l >= fb {
								break
							}
						}
					}
				}
				mp = int(hashPrev[mp])
				cl++
			}
		}

		if bestLen < minMatch {
			tokens = append(tokens, lzToken{isLit: true, litByte: data[pos], prevByte: prevByte})
			prevByte = data[pos]
			pos++
			continue
		}

		tokens = append(tokens, lzToken{
			isLit: false, length: bestLen,
			distance: bestDist, repIdx: bestRepIdx,
		})

		if bestRepIdx == -1 {
			repDists[2] = repDists[1]
			repDists[1] = repDists[0]
			repDists[0] = bestDist
		} else if bestRepIdx > 0 {
			used := repDists[bestRepIdx]
			for i := bestRepIdx; i > 0; i-- {
				repDists[i] = repDists[i-1]
			}
			repDists[0] = used
		}

		skipEnd := bestLen
		if skipEnd > 4 {
			skipEnd = 4
		}
		for i := 1; i < skipEnd && pos+i+4 <= len(data); i++ {
			h := hash4(data, pos+i)
			hashPrev[pos+i] = hashHead[h]
			hashHead[h] = int32(pos + i)
		}
		prevByte = data[pos+bestLen-1]
		pos += bestLen
	}
	return tokens
}

// =========================================================================
// LAZY-1 TOKENIZER (Quality 3-4)
// =========================================================================

func lzTokenizeLazy1(data []byte, win, chainLenArg, fb int) []lzToken {
	if len(data) == 0 {
		return nil
	}
	tokens := make([]lzToken, 0, len(data)/4)
	hashHead := make([]int32, hashSize)
	for i := range hashHead {
		hashHead[i] = -1
	}
	hashPrev := make([]int32, len(data))

	repDists := [3]int{1, 1, 1}
	pos := 0
	var prevByte byte

	updateHash := func(p int) {
		if p+4 <= len(data) {
			h := hash4(data, p)
			hashPrev[p] = hashHead[h]
			hashHead[h] = int32(p)
		}
	}

	updateRepDists := func(dist, repIdx int) {
		if repIdx == -1 {
			repDists[2] = repDists[1]
			repDists[1] = repDists[0]
			repDists[0] = dist
		} else if repIdx > 0 {
			used := repDists[repIdx]
			for i := repIdx; i > 0; i-- {
				repDists[i] = repDists[i-1]
			}
			repDists[0] = used
		}
	}

	for pos < len(data) {
		updateHash(pos)

		match0 := findBestMatch(data, pos, hashHead, hashPrev, repDists, win, chainLenArg)
		if match0 == nil {
			tokens = append(tokens, lzToken{isLit: true, litByte: data[pos], prevByte: prevByte})
			prevByte = data[pos]
			pos++
			continue
		}

		// Fast exit for long matches
		if match0.length >= fb {
			tokens = append(tokens, lzToken{
				isLit: false, length: match0.length,
				distance: match0.distance, repIdx: match0.repIdx,
			})
			updateRepDists(match0.distance, match0.repIdx)
			skipEnd := match0.length
			if skipEnd > 8 {
				skipEnd = 8
			}
			for i := 1; i < skipEnd && pos+i+4 <= len(data); i++ {
				updateHash(pos + i)
			}
			prevByte = data[pos+match0.length-1]
			pos += match0.length
			continue
		}

		// Lazy-1: check pos+1
		if pos+1 < len(data) && pos+5 <= len(data) {
			updateHash(pos + 1)
			match1 := findBestMatch(data, pos+1, hashHead, hashPrev, repDists, win, chainLenArg)
			if match1 != nil && match1.length > match0.length+1 {
				tokens = append(tokens, lzToken{isLit: true, litByte: data[pos], prevByte: prevByte})
				prevByte = data[pos]
				pos++
				continue
			}
		}

		tokens = append(tokens, lzToken{
			isLit: false, length: match0.length,
			distance: match0.distance, repIdx: match0.repIdx,
		})
		updateRepDists(match0.distance, match0.repIdx)
		for i := 1; i < match0.length && pos+i+4 <= len(data); i++ {
			updateHash(pos + i)
		}
		prevByte = data[pos+match0.length-1]
		pos += match0.length
	}
	return tokens
}

// =========================================================================
// rANS FREQUENCY TABLE
// =========================================================================

type freqTable struct {
	freqs    []uint16
	cumFreqs []uint32
	total    int
}

func buildFreqTable(counts []int, smooth int) *freqTable {
	n := len(counts)
	freqs := make([]uint16, n)
	total := 0
	for i := 0; i < n; i++ {
		v := counts[i] + smooth
		freqs[i] = uint16(v)
		total += v
	}

	scaledTotal := 0
	for i := 0; i < n; i++ {
		f := int(freqs[i]) * ransScale / total
		if f < 1 {
			f = 1
		}
		freqs[i] = uint16(f)
		scaledTotal += f
	}

	for scaledTotal > ransScale {
		maxIdx := 0
		for i := 1; i < n; i++ {
			if freqs[i] > freqs[maxIdx] {
				maxIdx = i
			}
		}
		freqs[maxIdx]--
		scaledTotal--
	}
	for scaledTotal < ransScale {
		minIdx := 0
		for i := 1; i < n; i++ {
			if freqs[i] < freqs[minIdx] {
				minIdx = i
			}
		}
		freqs[minIdx]++
		scaledTotal++
	}

	cumFreqs := make([]uint32, n+1)
	cumFreqs[0] = 0
	for i := 0; i < n; i++ {
		cumFreqs[i+1] = cumFreqs[i] + uint32(freqs[i])
	}

	return &freqTable{freqs: freqs, cumFreqs: cumFreqs, total: ransScale}
}

func serializeFreqTable(freqs []uint16) []byte {
	b := make([]byte, len(freqs)*2)
	for i, f := range freqs {
		b[i*2] = byte(f)
		b[i*2+1] = byte(f >> 8)
	}
	return b
}

func deserializeFreqTableGo(data []byte, numSymbols int) *freqTable {
	freqs := make([]uint16, numSymbols)
	for i := 0; i < numSymbols; i++ {
		freqs[i] = uint16(data[i*2]) | (uint16(data[i*2+1]) << 8)
	}
	cumFreqs := make([]uint32, numSymbols+1)
	cum := uint32(0)
	for i := 0; i < numSymbols; i++ {
		cumFreqs[i] = cum
		cum += uint32(freqs[i])
	}
	cumFreqs[numSymbols] = cum
	return &freqTable{freqs: freqs, cumFreqs: cumFreqs, total: int(cum)}
}

// =========================================================================
// rANS ENCODER
// =========================================================================

type ransEncoder struct {
	state  uint32
	output []byte
}

func newRANSEncoder(est int) *ransEncoder {
	if est < 1024 {
		est = 1024
	}
	return &ransEncoder{
		state:  uint32(ransL),
		output: make([]byte, 0, est),
	}
}

func (e *ransEncoder) encode(symbol int, table *freqTable) {
	freq := uint32(table.freqs[symbol])
	cumFreq := table.cumFreqs[symbol]
	_ = cumFreq

	// Normalize: output bytes while state >= maxState
	maxState := (uint32(ransL) >> uint32(ransScaleBits) << 8) * freq
	for e.state >= maxState {
		e.output = append(e.output, byte(e.state))
		e.state >>= 8
	}

	// rANS encode: state = (state / freq) * total + cumFreq + (state % freq)
	q := e.state / freq
	r := e.state - q*freq
	e.state = q*uint32(table.total) + table.cumFreqs[symbol] + r
}

func (e *ransEncoder) finish() []byte {
	// Output final state as 4 bytes LE
	e.output = append(e.output,
		byte(e.state),
		byte(e.state>>8),
		byte(e.state>>16),
		byte(e.state>>24),
	)
	return e.output
}

// =========================================================================
// rANS DECODER
// =========================================================================

type ransDecoder struct {
	state uint32
	data  []byte
	pos   int
}

func newRANSDecoder(data []byte) *ransDecoder {
	p := len(data) - 4
	state := uint32(data[p]) |
		uint32(data[p+1])<<8 |
		uint32(data[p+2])<<16 |
		uint32(data[p+3])<<24
	return &ransDecoder{state: state, data: data, pos: p}
}

func (d *ransDecoder) decode(table *freqTable) int {
	slot := d.state & (ransScale - 1)

	// Binary search for symbol
	lo, hi := 0, len(table.cumFreqs)-2
	for lo < hi {
		mid := (lo + hi + 1) >> 1
		if table.cumFreqs[mid] <= slot {
			lo = mid
		} else {
			hi = mid - 1
		}
	}
	symbol := lo

	freq := uint32(table.freqs[symbol])
	cumFreq := table.cumFreqs[symbol]

	// Update state
	d.state = freq*(d.state>>ransScaleBits) + slot - cumFreq

	// Renormalize
	for d.state < ransL && d.pos >= 1 {
		d.pos--
		d.state = (d.state << 8) + uint32(d.data[d.pos])
	}

	return symbol
}

// =========================================================================
// BIT PACKER / READER
// =========================================================================

type bitPacker struct {
	buf     []byte
	bits    uint32
	numBits int
}

func newBitPacker() *bitPacker {
	return &bitPacker{buf: make([]byte, 0, 256)}
}

func (p *bitPacker) write(value, numBits int) {
	p.bits |= uint32(value) << uint(p.numBits)
	p.numBits += numBits
	for p.numBits >= 8 {
		p.buf = append(p.buf, byte(p.bits))
		p.bits >>= 8
		p.numBits -= 8
	}
}

func (p *bitPacker) finish() []byte {
	if p.numBits > 0 {
		p.buf = append(p.buf, byte(p.bits))
	}
	return p.buf
}

type bitReader struct {
	data    []byte
	bytePos int
	bitPos  int
}

func newBitReader(data []byte) *bitReader {
	return &bitReader{data: data}
}

func (r *bitReader) readBits(numBits int) int {
	result := 0
	bitsRead := 0
	for bitsRead < numBits {
		if r.bytePos >= len(r.data) {
			return result // best effort
		}
		b := int(r.data[r.bytePos])
		avail := 8 - r.bitPos
		toRead := numBits - bitsRead
		if toRead > avail {
			toRead = avail
		}
		mask := (1 << toRead) - 1
		v := (b >> r.bitPos) & mask
		result |= v << bitsRead
		bitsRead += toRead
		r.bitPos += toRead
		if r.bitPos >= 8 {
			r.bytePos++
			r.bitPos = 0
		}
	}
	return result
}

// =========================================================================
// VARINT HELPERS
// =========================================================================

func appendVarintLZ(buf []byte, v int) []byte {
	for v >= 0x80 {
		buf = append(buf, byte(v&0x7F)|0x80)
		v >>= 7
	}
	buf = append(buf, byte(v))
	return buf
}

func readVarintFrom(data []byte, pos *int) int {
	result := 0
	shift := 0
	for *pos < len(data) {
		b := data[*pos]
		*pos++
		result |= int(b&0x7F) << shift
		if b&0x80 == 0 {
			break
		}
		shift += 7
	}
	return result
}

// =========================================================================
// EXTRA BITS COLLECTOR
// =========================================================================

type extraBit struct {
	value, bits int
}

// =========================================================================
// BLOCK ENCODER - V1 COMPATIBLE (marker 8)
// =========================================================================

type encodedBlock struct {
	tagTableBytes  []byte
	litTableBytes  []byte
	distTableBytes []byte
	tagsEncoded    []byte
	litsEncoded    []byte
	distsEncoded   []byte
	extraBitsData  []byte
}

func encodeBlockV1Compat(tokens []lzToken) *encodedBlock {
	tagCounts := make([]int, simpleNumTags)
	litCounts := make([]int, 256)
	distCounts := make([]int, v1NumDistCodes)

	var tags []int
	var lits []int
	var dists []int
	var extras []extraBit

	for _, tok := range tokens {
		if tok.isLit {
			tags = append(tags, simpleTagLit)
			tagCounts[simpleTagLit]++
			lits = append(lits, int(tok.litByte))
			litCounts[tok.litByte]++
		} else {
			li := getLenCode(tok.length)
			tag := simpleTagMatchBase + li.code
			tags = append(tags, tag)
			tagCounts[tag]++

			if li.extraBits > 0 {
				extras = append(extras, extraBit{li.extra, li.extraBits})
			}

			clampedDist := tok.distance
			if clampedDist > 32768 {
				clampedDist = 32768
			}
			di := getV1DistCode(clampedDist)
			dists = append(dists, di.code)
			distCounts[di.code]++
			if di.extraBits > 0 {
				extras = append(extras, extraBit{di.extra, di.extraBits})
			}
		}
	}

	tagTable := buildFreqTable(tagCounts, 1)
	litTable := buildFreqTable(litCounts, 1)
	distTable := buildFreqTable(distCounts, 1)

	tagEnc := newRANSEncoder(len(tags))
	for i := len(tags) - 1; i >= 0; i-- {
		tagEnc.encode(tags[i], tagTable)
	}

	litEnc := newRANSEncoder(len(lits))
	for i := len(lits) - 1; i >= 0; i-- {
		litEnc.encode(lits[i], litTable)
	}

	distEnc := newRANSEncoder(len(dists))
	for i := len(dists) - 1; i >= 0; i-- {
		distEnc.encode(dists[i], distTable)
	}

	bp := newBitPacker()
	for _, e := range extras {
		bp.write(e.value, e.bits)
	}

	return &encodedBlock{
		tagTableBytes:  serializeFreqTable(tagTable.freqs),
		litTableBytes:  serializeFreqTable(litTable.freqs),
		distTableBytes: serializeFreqTable(distTable.freqs),
		tagsEncoded:    tagEnc.finish(),
		litsEncoded:    litEnc.finish(),
		distsEncoded:   distEnc.finish(),
		extraBitsData:  bp.finish(),
	}
}

func packV1CompatBlock(dataLen int, tokens []lzToken, block *encodedBlock) []byte {
	numLits, numMatches := 0, 0
	for _, t := range tokens {
		if t.isLit {
			numLits++
		} else {
			numMatches++
		}
	}

	header := []byte{8} // marker 8
	header = appendVarintLZ(header, dataLen)
	header = appendVarintLZ(header, len(tokens))
	header = appendVarintLZ(header, numLits)
	header = appendVarintLZ(header, numMatches)
	header = appendVarintLZ(header, len(block.tagsEncoded))
	header = appendVarintLZ(header, len(block.litsEncoded))
	header = appendVarintLZ(header, len(block.distsEncoded))
	header = appendVarintLZ(header, len(block.extraBitsData))

	totalSize := len(header) +
		len(block.tagTableBytes) + len(block.litTableBytes) + len(block.distTableBytes) +
		len(block.tagsEncoded) + len(block.litsEncoded) + len(block.distsEncoded) +
		len(block.extraBitsData)

	result := make([]byte, 0, totalSize)
	result = append(result, header...)
	result = append(result, block.tagTableBytes...)
	result = append(result, block.litTableBytes...)
	result = append(result, block.distTableBytes...)
	result = append(result, block.tagsEncoded...)
	result = append(result, block.litsEncoded...)
	result = append(result, block.distsEncoded...)
	result = append(result, block.extraBitsData...)
	return result
}

// =========================================================================
// V1 COMPAT 2-CONTEXT (marker 9)
// =========================================================================

type encodedBlock2Ctx struct {
	tagTableBytes   []byte
	litTableBytes0  []byte
	litTableBytes1  []byte
	distTableBytes  []byte
	tagsEncoded     []byte
	litsEncoded0    []byte
	litsEncoded1    []byte
	distsEncoded    []byte
	extraBitsData   []byte
	litCount0       int
	litCount1       int
}

func encodeBlockV1Compat2Ctx(tokens []lzToken) *encodedBlock2Ctx {
	tagCounts := make([]int, simpleNumTags)
	litCounts0 := make([]int, 256)
	litCounts1 := make([]int, 256)
	distCounts := make([]int, v1NumDistCodes)

	var tags []int
	var lits0, lits1, dists []int
	var extras []extraBit

	for _, tok := range tokens {
		if tok.isLit {
			tags = append(tags, simpleTagLit)
			tagCounts[simpleTagLit]++
			ctx := getLitContext(tok.prevByte)
			if ctx == 0 {
				lits0 = append(lits0, int(tok.litByte))
				litCounts0[tok.litByte]++
			} else {
				lits1 = append(lits1, int(tok.litByte))
				litCounts1[tok.litByte]++
			}
		} else {
			li := getLenCode(tok.length)
			tag := simpleTagMatchBase + li.code
			tags = append(tags, tag)
			tagCounts[tag]++
			if li.extraBits > 0 {
				extras = append(extras, extraBit{li.extra, li.extraBits})
			}
			clampedDist := tok.distance
			if clampedDist > 32768 {
				clampedDist = 32768
			}
			di := getV1DistCode(clampedDist)
			dists = append(dists, di.code)
			distCounts[di.code]++
			if di.extraBits > 0 {
				extras = append(extras, extraBit{di.extra, di.extraBits})
			}
		}
	}

	tagTable := buildFreqTable(tagCounts, 1)
	litTable0 := buildFreqTable(litCounts0, 1)
	litTable1 := buildFreqTable(litCounts1, 1)
	distTable := buildFreqTable(distCounts, 1)

	tagEnc := newRANSEncoder(len(tags))
	for i := len(tags) - 1; i >= 0; i-- {
		tagEnc.encode(tags[i], tagTable)
	}
	litEnc0 := newRANSEncoder(len(lits0))
	for i := len(lits0) - 1; i >= 0; i-- {
		litEnc0.encode(lits0[i], litTable0)
	}
	litEnc1 := newRANSEncoder(len(lits1))
	for i := len(lits1) - 1; i >= 0; i-- {
		litEnc1.encode(lits1[i], litTable1)
	}
	distEnc := newRANSEncoder(len(dists))
	for i := len(dists) - 1; i >= 0; i-- {
		distEnc.encode(dists[i], distTable)
	}

	bp := newBitPacker()
	for _, e := range extras {
		bp.write(e.value, e.bits)
	}

	return &encodedBlock2Ctx{
		tagTableBytes:  serializeFreqTable(tagTable.freqs),
		litTableBytes0: serializeFreqTable(litTable0.freqs),
		litTableBytes1: serializeFreqTable(litTable1.freqs),
		distTableBytes: serializeFreqTable(distTable.freqs),
		tagsEncoded:    tagEnc.finish(),
		litsEncoded0:   litEnc0.finish(),
		litsEncoded1:   litEnc1.finish(),
		distsEncoded:   distEnc.finish(),
		extraBitsData:  bp.finish(),
		litCount0:      len(lits0),
		litCount1:      len(lits1),
	}
}

func packV1Compat2CtxBlock(dataLen int, tokens []lzToken, block *encodedBlock2Ctx) []byte {
	numLits, numMatches := 0, 0
	for _, t := range tokens {
		if t.isLit {
			numLits++
		} else {
			numMatches++
		}
	}

	header := []byte{9} // marker 9
	header = appendVarintLZ(header, dataLen)
	header = appendVarintLZ(header, len(tokens))
	header = appendVarintLZ(header, numLits)
	header = appendVarintLZ(header, numMatches)
	header = appendVarintLZ(header, block.litCount0)
	header = appendVarintLZ(header, block.litCount1)
	header = appendVarintLZ(header, len(block.tagsEncoded))
	header = appendVarintLZ(header, len(block.litsEncoded0))
	header = appendVarintLZ(header, len(block.litsEncoded1))
	header = appendVarintLZ(header, len(block.distsEncoded))
	header = appendVarintLZ(header, len(block.extraBitsData))

	result := make([]byte, 0, len(header)+
		len(block.tagTableBytes)+len(block.litTableBytes0)+len(block.litTableBytes1)+
		len(block.distTableBytes)+len(block.tagsEncoded)+
		len(block.litsEncoded0)+len(block.litsEncoded1)+
		len(block.distsEncoded)+len(block.extraBitsData))

	result = append(result, header...)
	result = append(result, block.tagTableBytes...)
	result = append(result, block.litTableBytes0...)
	result = append(result, block.litTableBytes1...)
	result = append(result, block.distTableBytes...)
	result = append(result, block.tagsEncoded...)
	result = append(result, block.litsEncoded0...)
	result = append(result, block.litsEncoded1...)
	result = append(result, block.distsEncoded...)
	result = append(result, block.extraBitsData...)
	return result
}

// =========================================================================
// SIMPLE BLOCK ENCODER (marker 6) - separate tag+dist with rep
// =========================================================================

func encodeBlockSimple(tokens []lzToken) *encodedBlock {
	tagCounts := make([]int, simpleNumTags)
	litCounts := make([]int, 256)
	distCounts := make([]int, simpleNumDistCodes)

	var tags, lits, dists []int
	var extras []extraBit

	for _, tok := range tokens {
		if tok.isLit {
			tags = append(tags, simpleTagLit)
			tagCounts[simpleTagLit]++
			lits = append(lits, int(tok.litByte))
			litCounts[tok.litByte]++
		} else {
			li := getLenCode(tok.length)
			tag := simpleTagMatchBase + li.code
			tags = append(tags, tag)
			tagCounts[tag]++
			if li.extraBits > 0 {
				extras = append(extras, extraBit{li.extra, li.extraBits})
			}
			di := getSimpleDistCode(tok.distance, tok.repIdx)
			dists = append(dists, di.code)
			distCounts[di.code]++
			if di.extraBits > 0 {
				extras = append(extras, extraBit{di.extra, di.extraBits})
			}
		}
	}

	tagTable := buildFreqTable(tagCounts, 1)
	litTable := buildFreqTable(litCounts, 1)
	distTable := buildFreqTable(distCounts, 1)

	tagEnc := newRANSEncoder(len(tags))
	for i := len(tags) - 1; i >= 0; i-- {
		tagEnc.encode(tags[i], tagTable)
	}
	litEnc := newRANSEncoder(len(lits))
	for i := len(lits) - 1; i >= 0; i-- {
		litEnc.encode(lits[i], litTable)
	}
	distEnc := newRANSEncoder(len(dists))
	for i := len(dists) - 1; i >= 0; i-- {
		distEnc.encode(dists[i], distTable)
	}

	bp := newBitPacker()
	for _, e := range extras {
		bp.write(e.value, e.bits)
	}

	return &encodedBlock{
		tagTableBytes:  serializeFreqTable(tagTable.freqs),
		litTableBytes:  serializeFreqTable(litTable.freqs),
		distTableBytes: serializeFreqTable(distTable.freqs),
		tagsEncoded:    tagEnc.finish(),
		litsEncoded:    litEnc.finish(),
		distsEncoded:   distEnc.finish(),
		extraBitsData:  bp.finish(),
	}
}

func packSimpleBlock(dataLen int, tokens []lzToken, block *encodedBlock) []byte {
	numLits, numMatches := 0, 0
	for _, t := range tokens {
		if t.isLit {
			numLits++
		} else {
			numMatches++
		}
	}

	header := []byte{6} // marker 6
	header = appendVarintLZ(header, dataLen)
	header = appendVarintLZ(header, len(tokens))
	header = appendVarintLZ(header, numLits)
	header = appendVarintLZ(header, numMatches)
	header = appendVarintLZ(header, len(block.tagsEncoded))
	header = appendVarintLZ(header, len(block.litsEncoded))
	header = appendVarintLZ(header, len(block.distsEncoded))
	header = appendVarintLZ(header, len(block.extraBitsData))

	result := make([]byte, 0, len(header)+
		len(block.tagTableBytes)+len(block.litTableBytes)+len(block.distTableBytes)+
		len(block.tagsEncoded)+len(block.litsEncoded)+len(block.distsEncoded)+
		len(block.extraBitsData))

	result = append(result, header...)
	result = append(result, block.tagTableBytes...)
	result = append(result, block.litTableBytes...)
	result = append(result, block.distTableBytes...)
	result = append(result, block.tagsEncoded...)
	result = append(result, block.litsEncoded...)
	result = append(result, block.distsEncoded...)
	result = append(result, block.extraBitsData...)
	return result
}

// =========================================================================
// JOINT TAG ENCODER - NO CONTEXT (marker 4)
// =========================================================================

func encodeBlockNoCtx(tokens []lzToken) *encodedBlock {
	tagCounts := make([]int, numTags)
	litCounts := make([]int, 256)
	distCounts := make([]int, numDistCodes)

	var tags, lits, dists []int
	var extras []extraBit

	for _, tok := range tokens {
		if tok.isLit {
			tags = append(tags, tagLit)
			tagCounts[tagLit]++
			lits = append(lits, int(tok.litByte))
			litCounts[tok.litByte]++
		} else {
			li := getLenCode(tok.length)
			jt := getJointTag(tok.repIdx, li.code)
			tags = append(tags, jt)
			tagCounts[jt]++
			if li.extraBits > 0 {
				extras = append(extras, extraBit{li.extra, li.extraBits})
			}
			if tok.repIdx < 0 {
				di := getDistCode(tok.distance)
				dists = append(dists, di.code)
				distCounts[di.code]++
				if di.extraBits > 0 {
					extras = append(extras, extraBit{di.extra, di.extraBits})
				}
			}
		}
	}

	tagTable := buildFreqTable(tagCounts, 1)
	litTable := buildFreqTable(litCounts, 1)
	distTable := buildFreqTable(distCounts, 1)

	tagEnc := newRANSEncoder(len(tags))
	for i := len(tags) - 1; i >= 0; i-- {
		tagEnc.encode(tags[i], tagTable)
	}
	litEnc := newRANSEncoder(len(lits))
	for i := len(lits) - 1; i >= 0; i-- {
		litEnc.encode(lits[i], litTable)
	}
	distEnc := newRANSEncoder(len(dists))
	for i := len(dists) - 1; i >= 0; i-- {
		distEnc.encode(dists[i], distTable)
	}

	bp := newBitPacker()
	for _, e := range extras {
		bp.write(e.value, e.bits)
	}

	return &encodedBlock{
		tagTableBytes:  serializeFreqTable(tagTable.freqs),
		litTableBytes:  serializeFreqTable(litTable.freqs),
		distTableBytes: serializeFreqTable(distTable.freqs),
		tagsEncoded:    tagEnc.finish(),
		litsEncoded:    litEnc.finish(),
		distsEncoded:   distEnc.finish(),
		extraBitsData:  bp.finish(),
	}
}

func packNoCtxBlock(dataLen int, tokens []lzToken, block *encodedBlock) []byte {
	numLits, numMatches := 0, 0
	for _, t := range tokens {
		if t.isLit {
			numLits++
		} else {
			numMatches++
		}
	}

	header := []byte{4} // marker 4
	header = appendVarintLZ(header, dataLen)
	header = appendVarintLZ(header, len(tokens))
	header = appendVarintLZ(header, numLits)
	header = appendVarintLZ(header, numMatches)
	header = appendVarintLZ(header, len(block.tagsEncoded))
	header = appendVarintLZ(header, len(block.litsEncoded))
	header = appendVarintLZ(header, len(block.distsEncoded))
	header = appendVarintLZ(header, len(block.extraBitsData))

	result := make([]byte, 0, len(header)+
		len(block.tagTableBytes)+len(block.litTableBytes)+len(block.distTableBytes)+
		len(block.tagsEncoded)+len(block.litsEncoded)+len(block.distsEncoded)+
		len(block.extraBitsData))

	result = append(result, header...)
	result = append(result, block.tagTableBytes...)
	result = append(result, block.litTableBytes...)
	result = append(result, block.distTableBytes...)
	result = append(result, block.tagsEncoded...)
	result = append(result, block.litsEncoded...)
	result = append(result, block.distsEncoded...)
	result = append(result, block.extraBitsData...)
	return result
}

// =========================================================================
// JOINT TAG 2-CONTEXT (marker 5)
// =========================================================================

func encodeBlockJoint2Ctx(tokens []lzToken) *encodedBlock2Ctx {
	tagCounts := make([]int, numTags)
	litCounts0 := make([]int, 256)
	litCounts1 := make([]int, 256)
	distCounts := make([]int, numDistCodes)

	var tags, lits0, lits1, dists []int
	var extras []extraBit

	for _, tok := range tokens {
		if tok.isLit {
			tags = append(tags, tagLit)
			tagCounts[tagLit]++
			ctx := getLitContext(tok.prevByte)
			if ctx == 0 {
				lits0 = append(lits0, int(tok.litByte))
				litCounts0[tok.litByte]++
			} else {
				lits1 = append(lits1, int(tok.litByte))
				litCounts1[tok.litByte]++
			}
		} else {
			li := getLenCode(tok.length)
			jt := getJointTag(tok.repIdx, li.code)
			tags = append(tags, jt)
			tagCounts[jt]++
			if li.extraBits > 0 {
				extras = append(extras, extraBit{li.extra, li.extraBits})
			}
			if tok.repIdx < 0 {
				di := getDistCode(tok.distance)
				dists = append(dists, di.code)
				distCounts[di.code]++
				if di.extraBits > 0 {
					extras = append(extras, extraBit{di.extra, di.extraBits})
				}
			}
		}
	}

	tagTable := buildFreqTable(tagCounts, 1)
	litTable0 := buildFreqTable(litCounts0, 1)
	litTable1 := buildFreqTable(litCounts1, 1)
	distTable := buildFreqTable(distCounts, 1)

	tagEnc := newRANSEncoder(len(tags))
	for i := len(tags) - 1; i >= 0; i-- {
		tagEnc.encode(tags[i], tagTable)
	}
	litEnc0 := newRANSEncoder(len(lits0))
	for i := len(lits0) - 1; i >= 0; i-- {
		litEnc0.encode(lits0[i], litTable0)
	}
	litEnc1 := newRANSEncoder(len(lits1))
	for i := len(lits1) - 1; i >= 0; i-- {
		litEnc1.encode(lits1[i], litTable1)
	}
	distEnc := newRANSEncoder(len(dists))
	for i := len(dists) - 1; i >= 0; i-- {
		distEnc.encode(dists[i], distTable)
	}

	bp := newBitPacker()
	for _, e := range extras {
		bp.write(e.value, e.bits)
	}

	return &encodedBlock2Ctx{
		tagTableBytes:  serializeFreqTable(tagTable.freqs),
		litTableBytes0: serializeFreqTable(litTable0.freqs),
		litTableBytes1: serializeFreqTable(litTable1.freqs),
		distTableBytes: serializeFreqTable(distTable.freqs),
		tagsEncoded:    tagEnc.finish(),
		litsEncoded0:   litEnc0.finish(),
		litsEncoded1:   litEnc1.finish(),
		distsEncoded:   distEnc.finish(),
		extraBitsData:  bp.finish(),
		litCount0:      len(lits0),
		litCount1:      len(lits1),
	}
}

func packJoint2CtxBlock(dataLen int, tokens []lzToken, block *encodedBlock2Ctx) []byte {
	numLits, numMatches := 0, 0
	for _, t := range tokens {
		if t.isLit {
			numLits++
		} else {
			numMatches++
		}
	}

	header := []byte{5} // marker 5
	header = appendVarintLZ(header, dataLen)
	header = appendVarintLZ(header, len(tokens))
	header = appendVarintLZ(header, numLits)
	header = appendVarintLZ(header, numMatches)
	header = appendVarintLZ(header, block.litCount0)
	header = appendVarintLZ(header, block.litCount1)
	header = appendVarintLZ(header, len(block.tagsEncoded))
	header = appendVarintLZ(header, len(block.litsEncoded0))
	header = appendVarintLZ(header, len(block.litsEncoded1))
	header = appendVarintLZ(header, len(block.distsEncoded))
	header = appendVarintLZ(header, len(block.extraBitsData))

	result := make([]byte, 0, len(header)+
		len(block.tagTableBytes)+len(block.litTableBytes0)+len(block.litTableBytes1)+
		len(block.distTableBytes)+len(block.tagsEncoded)+
		len(block.litsEncoded0)+len(block.litsEncoded1)+
		len(block.distsEncoded)+len(block.extraBitsData))

	result = append(result, header...)
	result = append(result, block.tagTableBytes...)
	result = append(result, block.litTableBytes0...)
	result = append(result, block.litTableBytes1...)
	result = append(result, block.distTableBytes...)
	result = append(result, block.tagsEncoded...)
	result = append(result, block.litsEncoded0...)
	result = append(result, block.litsEncoded1...)
	result = append(result, block.distsEncoded...)
	result = append(result, block.extraBitsData...)
	return result
}

// =========================================================================
// JOINT TAG 8-CONTEXT (marker 11)
// =========================================================================

type encodedBlock8Ctx struct {
	tagTableBytes  []byte
	litTableBytes  [numContexts][]byte
	distTableBytes []byte
	tagsEncoded    []byte
	litsEncoded    [numContexts][]byte
	distsEncoded   []byte
	extraBitsData  []byte
	litCounts      [numContexts]int
}

func encodeBlock8CtxJoint(tokens []lzToken) *encodedBlock8Ctx {
	tagCounts := make([]int, numTags)
	var litCounts [numContexts][]int
	for c := 0; c < numContexts; c++ {
		litCounts[c] = make([]int, 256)
	}
	distCounts := make([]int, numDistCodes)

	var tags []int
	var lits [numContexts][]int
	var dists []int
	var extras []extraBit

	for _, tok := range tokens {
		if tok.isLit {
			tags = append(tags, tagLit)
			tagCounts[tagLit]++
			ctx := getLitContext8(tok.prevByte)
			lits[ctx] = append(lits[ctx], int(tok.litByte))
			litCounts[ctx][tok.litByte]++
		} else {
			li := getLenCode(tok.length)
			jt := getJointTag(tok.repIdx, li.code)
			tags = append(tags, jt)
			tagCounts[jt]++
			if li.extraBits > 0 {
				extras = append(extras, extraBit{li.extra, li.extraBits})
			}
			if tok.repIdx < 0 {
				di := getDistCode(tok.distance)
				dists = append(dists, di.code)
				distCounts[di.code]++
				if di.extraBits > 0 {
					extras = append(extras, extraBit{di.extra, di.extraBits})
				}
			}
		}
	}

	tagTable := buildFreqTable(tagCounts, 1)
	var litTables [numContexts]*freqTable
	for c := 0; c < numContexts; c++ {
		litTables[c] = buildFreqTable(litCounts[c], 1)
	}
	distTable := buildFreqTable(distCounts, 1)

	tagEnc := newRANSEncoder(len(tags))
	for i := len(tags) - 1; i >= 0; i-- {
		tagEnc.encode(tags[i], tagTable)
	}

	var litEncs [numContexts][]byte
	for c := 0; c < numContexts; c++ {
		enc := newRANSEncoder(len(lits[c]))
		for i := len(lits[c]) - 1; i >= 0; i-- {
			enc.encode(lits[c][i], litTables[c])
		}
		litEncs[c] = enc.finish()
	}

	distEnc := newRANSEncoder(len(dists))
	for i := len(dists) - 1; i >= 0; i-- {
		distEnc.encode(dists[i], distTable)
	}

	bp := newBitPacker()
	for _, e := range extras {
		bp.write(e.value, e.bits)
	}

	result := &encodedBlock8Ctx{
		tagTableBytes:  serializeFreqTable(tagTable.freqs),
		distTableBytes: serializeFreqTable(distTable.freqs),
		tagsEncoded:    tagEnc.finish(),
		distsEncoded:   distEnc.finish(),
		extraBitsData:  bp.finish(),
	}
	for c := 0; c < numContexts; c++ {
		result.litTableBytes[c] = serializeFreqTable(litTables[c].freqs)
		result.litsEncoded[c] = litEncs[c]
		result.litCounts[c] = len(lits[c])
	}
	return result
}

func pack8CtxBlock(dataLen int, tokens []lzToken, block *encodedBlock8Ctx) []byte {
	numLits, numMatches := 0, 0
	for _, t := range tokens {
		if t.isLit {
			numLits++
		} else {
			numMatches++
		}
	}

	header := []byte{11} // marker 11
	header = appendVarintLZ(header, dataLen)
	header = appendVarintLZ(header, len(tokens))
	header = appendVarintLZ(header, numLits)
	header = appendVarintLZ(header, numMatches)
	for c := 0; c < numContexts; c++ {
		header = appendVarintLZ(header, block.litCounts[c])
	}
	header = appendVarintLZ(header, len(block.tagsEncoded))
	for c := 0; c < numContexts; c++ {
		header = appendVarintLZ(header, len(block.litsEncoded[c]))
	}
	header = appendVarintLZ(header, len(block.distsEncoded))
	header = appendVarintLZ(header, len(block.extraBitsData))

	result := append([]byte(nil), header...)
	result = append(result, block.tagTableBytes...)
	for c := 0; c < numContexts; c++ {
		result = append(result, block.litTableBytes[c]...)
	}
	result = append(result, block.distTableBytes...)
	result = append(result, block.tagsEncoded...)
	for c := 0; c < numContexts; c++ {
		result = append(result, block.litsEncoded[c]...)
	}
	result = append(result, block.distsEncoded...)
	result = append(result, block.extraBitsData...)
	return result
}

// =========================================================================
// SIMPLE 2-CONTEXT (marker 7)
// =========================================================================

func encodeBlockSimple2Ctx(tokens []lzToken) *encodedBlock2Ctx {
	tagCounts := make([]int, simpleNumTags)
	litCounts0 := make([]int, 256)
	litCounts1 := make([]int, 256)
	distCounts := make([]int, simpleNumDistCodes)

	var tags, lits0, lits1, dists []int
	var extras []extraBit

	for _, tok := range tokens {
		if tok.isLit {
			tags = append(tags, simpleTagLit)
			tagCounts[simpleTagLit]++
			ctx := getLitContext(tok.prevByte)
			if ctx == 0 {
				lits0 = append(lits0, int(tok.litByte))
				litCounts0[tok.litByte]++
			} else {
				lits1 = append(lits1, int(tok.litByte))
				litCounts1[tok.litByte]++
			}
		} else {
			li := getLenCode(tok.length)
			tag := simpleTagMatchBase + li.code
			tags = append(tags, tag)
			tagCounts[tag]++
			if li.extraBits > 0 {
				extras = append(extras, extraBit{li.extra, li.extraBits})
			}
			di := getSimpleDistCode(tok.distance, tok.repIdx)
			dists = append(dists, di.code)
			distCounts[di.code]++
			if di.extraBits > 0 {
				extras = append(extras, extraBit{di.extra, di.extraBits})
			}
		}
	}

	tagTable := buildFreqTable(tagCounts, 1)
	litTable0 := buildFreqTable(litCounts0, 1)
	litTable1 := buildFreqTable(litCounts1, 1)
	distTable := buildFreqTable(distCounts, 1)

	tagEnc := newRANSEncoder(len(tags))
	for i := len(tags) - 1; i >= 0; i-- {
		tagEnc.encode(tags[i], tagTable)
	}
	litEnc0 := newRANSEncoder(len(lits0))
	for i := len(lits0) - 1; i >= 0; i-- {
		litEnc0.encode(lits0[i], litTable0)
	}
	litEnc1 := newRANSEncoder(len(lits1))
	for i := len(lits1) - 1; i >= 0; i-- {
		litEnc1.encode(lits1[i], litTable1)
	}
	distEnc := newRANSEncoder(len(dists))
	for i := len(dists) - 1; i >= 0; i-- {
		distEnc.encode(dists[i], distTable)
	}

	bp := newBitPacker()
	for _, e := range extras {
		bp.write(e.value, e.bits)
	}

	return &encodedBlock2Ctx{
		tagTableBytes:  serializeFreqTable(tagTable.freqs),
		litTableBytes0: serializeFreqTable(litTable0.freqs),
		litTableBytes1: serializeFreqTable(litTable1.freqs),
		distTableBytes: serializeFreqTable(distTable.freqs),
		tagsEncoded:    tagEnc.finish(),
		litsEncoded0:   litEnc0.finish(),
		litsEncoded1:   litEnc1.finish(),
		distsEncoded:   distEnc.finish(),
		extraBitsData:  bp.finish(),
		litCount0:      len(lits0),
		litCount1:      len(lits1),
	}
}

func packSimple2CtxBlock(dataLen int, tokens []lzToken, block *encodedBlock2Ctx) []byte {
	numLits, numMatches := 0, 0
	for _, t := range tokens {
		if t.isLit {
			numLits++
		} else {
			numMatches++
		}
	}

	header := []byte{7} // marker 7
	header = appendVarintLZ(header, dataLen)
	header = appendVarintLZ(header, len(tokens))
	header = appendVarintLZ(header, numLits)
	header = appendVarintLZ(header, numMatches)
	header = appendVarintLZ(header, block.litCount0)
	header = appendVarintLZ(header, block.litCount1)
	header = appendVarintLZ(header, len(block.tagsEncoded))
	header = appendVarintLZ(header, len(block.litsEncoded0))
	header = appendVarintLZ(header, len(block.litsEncoded1))
	header = appendVarintLZ(header, len(block.distsEncoded))
	header = appendVarintLZ(header, len(block.extraBitsData))

	result := append([]byte(nil), header...)
	result = append(result, block.tagTableBytes...)
	result = append(result, block.litTableBytes0...)
	result = append(result, block.litTableBytes1...)
	result = append(result, block.distTableBytes...)
	result = append(result, block.tagsEncoded...)
	result = append(result, block.litsEncoded0...)
	result = append(result, block.litsEncoded1...)
	result = append(result, block.distsEncoded...)
	result = append(result, block.extraBitsData...)
	return result
}

// =========================================================================
// QUALITY CONFIG
// =========================================================================

type qualityConfig struct {
	level        int
	parser       string // "greedy", "lazy1", "lazy2"
	windowSize   int
	hashChainLen int
	contextMode  string // "none", "2ctx", "8ctx"
	fastBytes    int
}

func getQualityConfigGo(level int) qualityConfig {
	if level < 1 {
		level = 1
	}
	if level > 11 {
		level = 11
	}
	switch level {
	case 1:
		return qualityConfig{1, "greedy", 16384, 4, "none", 32}
	case 2:
		return qualityConfig{2, "greedy", 16384, 8, "none", 48}
	case 3:
		return qualityConfig{3, "lazy1", 32768, 16, "none", 64}
	case 4:
		return qualityConfig{4, "lazy1", 32768, 24, "none", 80}
	case 5:
		return qualityConfig{5, "lazy2", 65536, 32, "none", 96}
	case 6:
		return qualityConfig{6, "lazy2", 65536, 48, "2ctx", 112}
	case 7:
		return qualityConfig{7, "lazy2", 131072, 64, "2ctx", 128}
	case 8:
		return qualityConfig{8, "lazy2", 131072, 96, "8ctx", 128}
	default: // 9-11 use lazy2 in Go (no optimal DP yet)
		return qualityConfig{level, "lazy2", 131072, 96, "8ctx", 128}
	}
}

// =========================================================================
// MAIN ENCODER
// =========================================================================

func byteLZEncodeWithQualityGo(data []byte, quality int) []byte {
	if len(data) == 0 {
		return []byte{0}
	}
	if len(data) < 64 {
		result := make([]byte, len(data)+2)
		result[0] = 1
		result[1] = byte(len(data))
		copy(result[2:], data)
		return result
	}

	cfg := getQualityConfigGo(quality)

	// Tokenize
	var tokens []lzToken
	switch cfg.parser {
	case "greedy":
		tokens = lzTokenizeGreedy(data, cfg.windowSize, cfg.hashChainLen, cfg.fastBytes)
	case "lazy1":
		tokens = lzTokenizeLazy1(data, cfg.windowSize, cfg.hashChainLen, cfg.fastBytes)
	default:
		tokens = lzTokenizeLazy2(data, cfg.windowSize, cfg.hashChainLen)
	}

	// Count stats
	numLits := 0
	numRepMatches := 0
	for _, t := range tokens {
		if t.isLit {
			numLits++
		} else if t.repIdx >= 0 {
			numRepMatches++
		}
	}
	numMatches := len(tokens) - numLits
	repRatio := 0.0
	if numMatches > 0 {
		repRatio = float64(numRepMatches) / float64(numMatches)
	}

	// Start with V1Compat baseline
	baseBlock := encodeBlockV1Compat(tokens)
	best := packV1CompatBlock(len(data), tokens, baseBlock)

	tryBetter := func(encoded []byte) {
		if len(encoded) < len(best) {
			best = encoded
		}
	}

	// V1Compat 2-context
	if len(data) >= ctxMinBlockSize && numLits >= ctxMinLiteralCount {
		b2 := encodeBlockV1Compat2Ctx(tokens)
		tryBetter(packV1Compat2CtxBlock(len(data), tokens, b2))
	}

	// Simple with rep distances
	if repRatio > 0.10 {
		bs := encodeBlockSimple(tokens)
		tryBetter(packSimpleBlock(len(data), tokens, bs))

		if len(data) >= ctxMinBlockSize && numLits >= ctxMinLiteralCount {
			bs2 := encodeBlockSimple2Ctx(tokens)
			tryBetter(packSimple2CtxBlock(len(data), tokens, bs2))
		}
	}

	// Joint-tag encoders for larger files
	if len(data) >= 32768 && repRatio > 0.15 {
		bn := encodeBlockNoCtx(tokens)
		tryBetter(packNoCtxBlock(len(data), tokens, bn))

		if numLits >= ctxMinLiteralCount {
			b2c := encodeBlockJoint2Ctx(tokens)
			tryBetter(packJoint2CtxBlock(len(data), tokens, b2c))
		}

		if len(data) >= ctx8MinBlockSize && numLits >= ctx8MinLiteralCount {
			b8 := encodeBlock8CtxJoint(tokens)
			tryBetter(pack8CtxBlock(len(data), tokens, b8))
		}
	}

	// Check if compression helped
	rawOverhead := 2
	if len(data) >= 128 {
		rawOverhead = 3
	}
	if len(data) >= 16384 {
		rawOverhead = 4
	}
	if len(best) >= len(data)+rawOverhead {
		result := make([]byte, 0, len(data)+rawOverhead)
		result = append(result, 1) // raw marker
		v := len(data)
		for v >= 0x80 {
			result = append(result, byte(v&0x7F)|0x80)
			v >>= 7
		}
		result = append(result, byte(v))
		result = append(result, data...)
		return result
	}

	return best
}

// =========================================================================
// DECODER
// =========================================================================

func byteLZDecodeInternal(data []byte, originalSize int) ([]byte, error) {
	if len(data) == 0 {
		return nil, errors.New("boom: empty LZ data")
	}

	marker := data[0]

	if marker == 0 {
		return []byte{}, nil
	}

	if marker == 1 {
		// Raw storage
		pos := 1
		length := 0
		shift := uint(0)
		for pos < len(data) {
			b := data[pos]
			pos++
			length |= int(b&0x7F) << shift
			if b&0x80 == 0 {
				break
			}
			shift += 7
		}
		if pos+length > len(data) {
			return nil, errors.New("boom: raw data truncated")
		}
		return append([]byte(nil), data[pos:pos+length]...), nil
	}

	switch marker {
	case 4:
		return decodeLZNoCtxGo(data, originalSize)
	case 5:
		return decodeLZ2CtxGo(data, originalSize)
	case 6:
		return decodeLZSimpleGo(data, originalSize)
	case 7:
		return decodeLZSimple2CtxGo(data, originalSize)
	case 8:
		return decodeLZV1CompatGo(data, originalSize)
	case 9:
		return decodeLZV1Compat2CtxGo(data, originalSize)
	case 11:
		return decodeLZ8CtxGo(data, originalSize)
	}

	return nil, fmt.Errorf("boom: unsupported LZ marker %d", marker)
}

// =========================================================================
// V1 COMPAT DECODER (marker 8)
// =========================================================================

func decodeLZV1CompatGo(data []byte, originalSize int) ([]byte, error) {
	pos := 1
	_ = readVarintFrom(data, &pos) // dataLen
	tokenCount := readVarintFrom(data, &pos)
	numLits := readVarintFrom(data, &pos)
	_ = readVarintFrom(data, &pos) // numMatches

	tagsEncodedLen := readVarintFrom(data, &pos)
	litsEncodedLen := readVarintFrom(data, &pos)
	distsEncodedLen := readVarintFrom(data, &pos)
	extraBitsLen := readVarintFrom(data, &pos)

	tagTable := deserializeFreqTableGo(data[pos:], simpleNumTags)
	pos += simpleNumTags * 2
	litTable := deserializeFreqTableGo(data[pos:], 256)
	pos += 256 * 2
	distTable := deserializeFreqTableGo(data[pos:], v1NumDistCodes)
	pos += v1NumDistCodes * 2

	tagsEncoded := data[pos : pos+tagsEncodedLen]
	pos += tagsEncodedLen
	litsEncoded := data[pos : pos+litsEncodedLen]
	pos += litsEncodedLen
	distsEncoded := data[pos : pos+distsEncodedLen]
	pos += distsEncodedLen
	extraBits := data[pos : pos+extraBitsLen]

	tagDec := newRANSDecoder(tagsEncoded)
	litDec := newRANSDecoder(litsEncoded)
	distDec := newRANSDecoder(distsEncoded)
	extraReader := newBitReader(extraBits)

	tags := make([]int, tokenCount)
	for i := 0; i < tokenCount; i++ {
		tags[i] = tagDec.decode(tagTable)
	}
	lits := make([]int, numLits)
	for i := 0; i < numLits; i++ {
		lits[i] = litDec.decode(litTable)
	}

	return reconstructV1Compat(tags, lits, distDec, distTable, extraReader, originalSize)
}

func reconstructV1Compat(tags, lits []int, distDec *ransDecoder, distTable *freqTable,
	extraReader *bitReader, originalSize int) ([]byte, error) {

	output := make([]byte, originalSize)
	outPos := 0
	litIdx := 0

	for _, tag := range tags {
		if tag == simpleTagLit {
			if litIdx >= len(lits) {
				return nil, errors.New("boom: literal overflow")
			}
			output[outPos] = byte(lits[litIdx])
			outPos++
			litIdx++
		} else {
			lenCode := tag - simpleTagMatchBase
			length := decodeLenFromCode(extraReader, lenCode)
			distCode := distDec.decode(distTable)
			distance := decodeV1Dist(extraReader, distCode)

			if distance > outPos {
				return nil, fmt.Errorf("boom: invalid distance %d > %d", distance, outPos)
			}
			srcPos := outPos - distance
			for i := 0; i < length; i++ {
				output[outPos] = output[srcPos+(i%distance)]
				outPos++
			}
		}
	}
	return output, nil
}

func decodeLenFromCode(reader *bitReader, lenCode int) int {
	if lenCode < 0 || lenCode >= numLenCodes {
		return minMatch
	}
	entry := lenCodes[lenCode]
	if entry.extra > 0 {
		return entry.min + reader.readBits(entry.extra)
	}
	return entry.min
}

func decodeV1Dist(reader *bitReader, code int) int {
	if code < 0 || code >= v1NumDistCodes {
		return 1
	}
	entry := v1DistCodes[code]
	if entry.extra > 0 {
		return entry.min + reader.readBits(entry.extra)
	}
	return entry.min
}

// =========================================================================
// V1 COMPAT 2-CTX DECODER (marker 9)
// =========================================================================

func decodeLZV1Compat2CtxGo(data []byte, originalSize int) ([]byte, error) {
	pos := 1
	_ = readVarintFrom(data, &pos) // dataLen
	tokenCount := readVarintFrom(data, &pos)
	_ = readVarintFrom(data, &pos) // numLits
	_ = readVarintFrom(data, &pos) // numMatches
	numLits0 := readVarintFrom(data, &pos)
	numLits1 := readVarintFrom(data, &pos)

	tagsEncodedLen := readVarintFrom(data, &pos)
	lits0EncodedLen := readVarintFrom(data, &pos)
	lits1EncodedLen := readVarintFrom(data, &pos)
	distsEncodedLen := readVarintFrom(data, &pos)
	extraBitsLen := readVarintFrom(data, &pos)

	// Marker 9 uses SIMPLE_NUM_TAGS (28) and V1_NUM_DIST_CODES (16)
	// matching the V1Compat2Ctx encoder format
	tagTable := deserializeFreqTableGo(data[pos:], simpleNumTags)
	pos += simpleNumTags * 2
	litTable0 := deserializeFreqTableGo(data[pos:], 256)
	pos += 256 * 2
	litTable1 := deserializeFreqTableGo(data[pos:], 256)
	pos += 256 * 2
	distTable := deserializeFreqTableGo(data[pos:], v1NumDistCodes)
	pos += v1NumDistCodes * 2

	tagsEncoded := data[pos : pos+tagsEncodedLen]
	pos += tagsEncodedLen
	lits0Encoded := data[pos : pos+lits0EncodedLen]
	pos += lits0EncodedLen
	lits1Encoded := data[pos : pos+lits1EncodedLen]
	pos += lits1EncodedLen
	distsEncoded := data[pos : pos+distsEncodedLen]
	pos += distsEncodedLen
	extraBits := data[pos : pos+extraBitsLen]

	tagDec := newRANSDecoder(tagsEncoded)
	lit0Dec := newRANSDecoder(lits0Encoded)
	lit1Dec := newRANSDecoder(lits1Encoded)
	distDec := newRANSDecoder(distsEncoded)
	extraReader := newBitReader(extraBits)

	tags := make([]int, tokenCount)
	for i := 0; i < tokenCount; i++ {
		tags[i] = tagDec.decode(tagTable)
	}
	lits0 := make([]int, numLits0)
	for i := 0; i < numLits0; i++ {
		lits0[i] = lit0Dec.decode(litTable0)
	}
	lits1 := make([]int, numLits1)
	for i := 0; i < numLits1; i++ {
		lits1[i] = lit1Dec.decode(litTable1)
	}

	return reconstructV1Compat2Ctx(tags, lits0, lits1, distDec, distTable, extraReader, originalSize)
}

func reconstructV1Compat2Ctx(tags []int, lits0, lits1 []int, distDec *ransDecoder,
	distTable *freqTable, extraReader *bitReader, originalSize int) ([]byte, error) {

	output := make([]byte, originalSize)
	outPos := 0
	lit0Idx, lit1Idx := 0, 0
	var prevByte byte

	for _, tag := range tags {
		if tag == simpleTagLit {
			ctx := 0
			if isIdentLookup[prevByte] != 1 {
				ctx = 1
			}
			var b byte
			if ctx == 0 {
				b = byte(lits0[lit0Idx])
				lit0Idx++
			} else {
				b = byte(lits1[lit1Idx])
				lit1Idx++
			}
			output[outPos] = b
			outPos++
			prevByte = b
		} else {
			lenCode := tag - simpleTagMatchBase
			length := decodeLenFromCode(extraReader, lenCode)
			distCode := distDec.decode(distTable)
			distance := decodeV1Dist(extraReader, distCode)

			if distance > outPos {
				return nil, fmt.Errorf("boom: invalid distance %d > %d", distance, outPos)
			}
			srcPos := outPos - distance
			for i := 0; i < length; i++ {
				b := output[srcPos+(i%distance)]
				output[outPos] = b
				outPos++
				prevByte = b
			}
		}
	}
	return output, nil
}

// =========================================================================
// JOINT TAG RECONSTRUCTION (no-context, 2-context, 8-context)
// =========================================================================

func reconstructJointNoCtx(tags, lits []int, distDec *ransDecoder, distTable *freqTable,
	extraReader *bitReader, originalSize int) ([]byte, error) {

	output := make([]byte, originalSize)
	outPos := 0
	litIdx := 0
	repDists := [3]int{1, 1, 1}

	for _, tag := range tags {
		if tag == tagLit {
			output[outPos] = byte(lits[litIdx])
			outPos++
			litIdx++
		} else {
			lenCode, repIdx := decodeJointTag(tag)
			length := decodeLenFromCode(extraReader, lenCode)

			var distance int
			if repIdx < 0 {
				distance = decodeDistRANS(distDec, distTable, extraReader)
				repDists[2] = repDists[1]
				repDists[1] = repDists[0]
				repDists[0] = distance
			} else {
				distance = repDists[repIdx]
				if repIdx > 0 {
					used := repDists[repIdx]
					for i := repIdx; i > 0; i-- {
						repDists[i] = repDists[i-1]
					}
					repDists[0] = used
				}
			}

			if distance > outPos {
				return nil, fmt.Errorf("boom: invalid distance %d > %d", distance, outPos)
			}
			srcPos := outPos - distance
			for i := 0; i < length; i++ {
				output[outPos] = output[srcPos+(i%distance)]
				outPos++
			}
		}
	}
	return output, nil
}

func reconstructJoint2Ctx(tags []int, lits0, lits1 []int, distDec *ransDecoder,
	distTable *freqTable, extraReader *bitReader, originalSize int) ([]byte, error) {

	output := make([]byte, originalSize)
	outPos := 0
	lit0Idx, lit1Idx := 0, 0
	repDists := [3]int{1, 1, 1}
	var prevByte byte

	for _, tag := range tags {
		if tag == tagLit {
			ctx := 0
			if isIdentLookup[prevByte] != 1 {
				ctx = 1
			}
			var b byte
			if ctx == 0 {
				b = byte(lits0[lit0Idx])
				lit0Idx++
			} else {
				b = byte(lits1[lit1Idx])
				lit1Idx++
			}
			output[outPos] = b
			outPos++
			prevByte = b
		} else {
			lenCode, repIdx := decodeJointTag(tag)
			length := decodeLenFromCode(extraReader, lenCode)

			var distance int
			if repIdx < 0 {
				distance = decodeDistRANS(distDec, distTable, extraReader)
				repDists[2] = repDists[1]
				repDists[1] = repDists[0]
				repDists[0] = distance
			} else {
				distance = repDists[repIdx]
				if repIdx > 0 {
					used := repDists[repIdx]
					for i := repIdx; i > 0; i-- {
						repDists[i] = repDists[i-1]
					}
					repDists[0] = used
				}
			}

			if distance > outPos {
				return nil, fmt.Errorf("boom: invalid distance %d > %d", distance, outPos)
			}
			srcPos := outPos - distance
			for i := 0; i < length; i++ {
				b := output[srcPos+(i%distance)]
				output[outPos] = b
				outPos++
				prevByte = b
			}
		}
	}
	return output, nil
}

func reconstructJoint8Ctx(tags []int, lits [numContexts][]int, distDec *ransDecoder,
	distTable *freqTable, extraReader *bitReader, originalSize int) ([]byte, error) {

	output := make([]byte, originalSize)
	outPos := 0
	var litIdxs [numContexts]int
	repDists := [3]int{1, 1, 1}
	var prevByte byte

	for _, tag := range tags {
		if tag == tagLit {
			ctx := getLitContext8(prevByte)
			b := byte(lits[ctx][litIdxs[ctx]])
			litIdxs[ctx]++
			output[outPos] = b
			outPos++
			prevByte = b
		} else {
			lenCode, repIdx := decodeJointTag(tag)
			length := decodeLenFromCode(extraReader, lenCode)

			var distance int
			if repIdx < 0 {
				distance = decodeDistRANS(distDec, distTable, extraReader)
				repDists[2] = repDists[1]
				repDists[1] = repDists[0]
				repDists[0] = distance
			} else {
				distance = repDists[repIdx]
				if repIdx > 0 {
					used := repDists[repIdx]
					for i := repIdx; i > 0; i-- {
						repDists[i] = repDists[i-1]
					}
					repDists[0] = used
				}
			}

			if distance > outPos {
				return nil, fmt.Errorf("boom: invalid distance %d > %d", distance, outPos)
			}
			srcPos := outPos - distance
			for i := 0; i < length; i++ {
				b := output[srcPos+(i%distance)]
				output[outPos] = b
				outPos++
				prevByte = b
			}
		}
	}
	return output, nil
}

// =========================================================================
// SIMPLE FORMAT DECODERS (markers 6, 7)
// =========================================================================

func decodeLZSimpleGo(data []byte, originalSize int) ([]byte, error) {
	pos := 1
	_ = readVarintFrom(data, &pos) // dataLen
	tokenCount := readVarintFrom(data, &pos)
	numLits := readVarintFrom(data, &pos)
	_ = readVarintFrom(data, &pos) // numMatches

	tagsEncodedLen := readVarintFrom(data, &pos)
	litsEncodedLen := readVarintFrom(data, &pos)
	distsEncodedLen := readVarintFrom(data, &pos)
	extraBitsLen := readVarintFrom(data, &pos)

	tagTable := deserializeFreqTableGo(data[pos:], simpleNumTags)
	pos += simpleNumTags * 2
	litTable := deserializeFreqTableGo(data[pos:], 256)
	pos += 256 * 2
	distTable := deserializeFreqTableGo(data[pos:], simpleNumDistCodes)
	pos += simpleNumDistCodes * 2

	tagsEncoded := data[pos : pos+tagsEncodedLen]
	pos += tagsEncodedLen
	litsEncoded := data[pos : pos+litsEncodedLen]
	pos += litsEncodedLen
	distsEncoded := data[pos : pos+distsEncodedLen]
	pos += distsEncodedLen
	extraBits := data[pos : pos+extraBitsLen]

	tagDec := newRANSDecoder(tagsEncoded)
	litDec := newRANSDecoder(litsEncoded)
	distDec := newRANSDecoder(distsEncoded)
	extraReader := newBitReader(extraBits)

	tags := make([]int, tokenCount)
	for i := 0; i < tokenCount; i++ {
		tags[i] = tagDec.decode(tagTable)
	}
	lits := make([]int, numLits)
	for i := 0; i < numLits; i++ {
		lits[i] = litDec.decode(litTable)
	}

	return reconstructSimple(tags, lits, distDec, distTable, extraReader, originalSize)
}

func reconstructSimple(tags, lits []int, distDec *ransDecoder, distTable *freqTable,
	extraReader *bitReader, originalSize int) ([]byte, error) {

	output := make([]byte, originalSize)
	outPos := 0
	litIdx := 0
	repDists := [3]int{1, 1, 1}

	for _, tag := range tags {
		if tag == simpleTagLit {
			output[outPos] = byte(lits[litIdx])
			outPos++
			litIdx++
		} else {
			lenCode := tag - simpleTagMatchBase
			length := decodeLenFromCode(extraReader, lenCode)

			distCode := distDec.decode(distTable)
			var distance int

			if distCode < 3 {
				// Rep distance
				repIdx := distCode
				distance = repDists[repIdx]
				if repIdx > 0 {
					used := repDists[repIdx]
					for i := repIdx; i > 0; i-- {
						repDists[i] = repDists[i-1]
					}
					repDists[0] = used
				}
			} else {
				// Explicit - find matching entry
				entry := simpleDistCodes[distCode]
				if entry.extra > 0 {
					distance = entry.min + extraReader.readBits(entry.extra)
				} else {
					distance = entry.min
				}
				repDists[2] = repDists[1]
				repDists[1] = repDists[0]
				repDists[0] = distance
			}

			if distance > outPos || distance == 0 {
				return nil, fmt.Errorf("boom: invalid distance %d at pos %d", distance, outPos)
			}
			srcPos := outPos - distance
			for i := 0; i < length; i++ {
				output[outPos] = output[srcPos+(i%distance)]
				outPos++
			}
		}
	}
	return output, nil
}

func decodeLZSimple2CtxGo(data []byte, originalSize int) ([]byte, error) {
	pos := 1
	_ = readVarintFrom(data, &pos) // dataLen
	tokenCount := readVarintFrom(data, &pos)
	_ = readVarintFrom(data, &pos) // numLits
	_ = readVarintFrom(data, &pos) // numMatches
	numLits0 := readVarintFrom(data, &pos)
	numLits1 := readVarintFrom(data, &pos)

	tagsEncodedLen := readVarintFrom(data, &pos)
	lits0EncodedLen := readVarintFrom(data, &pos)
	lits1EncodedLen := readVarintFrom(data, &pos)
	distsEncodedLen := readVarintFrom(data, &pos)
	extraBitsLen := readVarintFrom(data, &pos)

	tagTable := deserializeFreqTableGo(data[pos:], simpleNumTags)
	pos += simpleNumTags * 2
	litTable0 := deserializeFreqTableGo(data[pos:], 256)
	pos += 256 * 2
	litTable1 := deserializeFreqTableGo(data[pos:], 256)
	pos += 256 * 2
	distTable := deserializeFreqTableGo(data[pos:], simpleNumDistCodes)
	pos += simpleNumDistCodes * 2

	tagsEncoded := data[pos : pos+tagsEncodedLen]
	pos += tagsEncodedLen
	lits0Encoded := data[pos : pos+lits0EncodedLen]
	pos += lits0EncodedLen
	lits1Encoded := data[pos : pos+lits1EncodedLen]
	pos += lits1EncodedLen
	distsEncoded := data[pos : pos+distsEncodedLen]
	pos += distsEncodedLen
	extraBits := data[pos : pos+extraBitsLen]

	tagDec := newRANSDecoder(tagsEncoded)
	lit0Dec := newRANSDecoder(lits0Encoded)
	lit1Dec := newRANSDecoder(lits1Encoded)
	distDec := newRANSDecoder(distsEncoded)
	extraReader := newBitReader(extraBits)

	tags := make([]int, tokenCount)
	for i := 0; i < tokenCount; i++ {
		tags[i] = tagDec.decode(tagTable)
	}
	lits0 := make([]int, numLits0)
	for i := 0; i < numLits0; i++ {
		lits0[i] = lit0Dec.decode(litTable0)
	}
	lits1 := make([]int, numLits1)
	for i := 0; i < numLits1; i++ {
		lits1[i] = lit1Dec.decode(litTable1)
	}

	return reconstructSimple2Ctx(tags, lits0, lits1, distDec, distTable, extraReader, originalSize)
}

func reconstructSimple2Ctx(tags []int, lits0, lits1 []int, distDec *ransDecoder,
	distTable *freqTable, extraReader *bitReader, originalSize int) ([]byte, error) {

	output := make([]byte, originalSize)
	outPos := 0
	lit0Idx, lit1Idx := 0, 0
	repDists := [3]int{1, 1, 1}
	var prevByte byte

	for _, tag := range tags {
		if tag == simpleTagLit {
			ctx := 0
			if isIdentLookup[prevByte] != 1 {
				ctx = 1
			}
			var b byte
			if ctx == 0 {
				b = byte(lits0[lit0Idx])
				lit0Idx++
			} else {
				b = byte(lits1[lit1Idx])
				lit1Idx++
			}
			output[outPos] = b
			outPos++
			prevByte = b
		} else {
			lenCode := tag - simpleTagMatchBase
			length := decodeLenFromCode(extraReader, lenCode)

			distCode := distDec.decode(distTable)
			var distance int

			if distCode < 3 {
				repIdx := distCode
				distance = repDists[repIdx]
				if repIdx > 0 {
					used := repDists[repIdx]
					for i := repIdx; i > 0; i-- {
						repDists[i] = repDists[i-1]
					}
					repDists[0] = used
				}
			} else {
				entry := simpleDistCodes[distCode]
				if entry.extra > 0 {
					distance = entry.min + extraReader.readBits(entry.extra)
				} else {
					distance = entry.min
				}
				repDists[2] = repDists[1]
				repDists[1] = repDists[0]
				repDists[0] = distance
			}

			if distance > outPos || distance == 0 {
				return nil, fmt.Errorf("boom: invalid distance %d at pos %d", distance, outPos)
			}
			srcPos := outPos - distance
			for i := 0; i < length; i++ {
				b := output[srcPos+(i%distance)]
				output[outPos] = b
				outPos++
				prevByte = b
			}
		}
	}
	return output, nil
}

// =========================================================================
// NO-CTX DECODER (marker 4)
// =========================================================================

func decodeLZNoCtxGo(data []byte, originalSize int) ([]byte, error) {
	pos := 1
	_ = readVarintFrom(data, &pos)
	tokenCount := readVarintFrom(data, &pos)
	numLits := readVarintFrom(data, &pos)
	_ = readVarintFrom(data, &pos)

	tagsEncodedLen := readVarintFrom(data, &pos)
	litsEncodedLen := readVarintFrom(data, &pos)
	distsEncodedLen := readVarintFrom(data, &pos)
	extraBitsLen := readVarintFrom(data, &pos)

	tagTable := deserializeFreqTableGo(data[pos:], numTags)
	pos += numTags * 2
	litTable := deserializeFreqTableGo(data[pos:], 256)
	pos += 256 * 2
	distTable := deserializeFreqTableGo(data[pos:], numDistCodes)
	pos += numDistCodes * 2

	tagsEncoded := data[pos : pos+tagsEncodedLen]
	pos += tagsEncodedLen
	litsEncoded := data[pos : pos+litsEncodedLen]
	pos += litsEncodedLen
	distsEncoded := data[pos : pos+distsEncodedLen]
	pos += distsEncodedLen
	extraBits := data[pos : pos+extraBitsLen]

	tagDec := newRANSDecoder(tagsEncoded)
	litDec := newRANSDecoder(litsEncoded)
	distDec := newRANSDecoder(distsEncoded)
	extraReader := newBitReader(extraBits)

	tags := make([]int, tokenCount)
	for i := 0; i < tokenCount; i++ {
		tags[i] = tagDec.decode(tagTable)
	}
	lits := make([]int, numLits)
	for i := 0; i < numLits; i++ {
		lits[i] = litDec.decode(litTable)
	}

	return reconstructJointNoCtx(tags, lits, distDec, distTable, extraReader, originalSize)
}

// =========================================================================
// 2-CTX DECODER (marker 5)
// =========================================================================

func decodeLZ2CtxGo(data []byte, originalSize int) ([]byte, error) {
	pos := 1
	_ = readVarintFrom(data, &pos)
	tokenCount := readVarintFrom(data, &pos)
	_ = readVarintFrom(data, &pos)
	_ = readVarintFrom(data, &pos)
	numLits0 := readVarintFrom(data, &pos)
	numLits1 := readVarintFrom(data, &pos)

	tagsEncodedLen := readVarintFrom(data, &pos)
	lits0EncodedLen := readVarintFrom(data, &pos)
	lits1EncodedLen := readVarintFrom(data, &pos)
	distsEncodedLen := readVarintFrom(data, &pos)
	extraBitsLen := readVarintFrom(data, &pos)

	tagTable := deserializeFreqTableGo(data[pos:], numTags)
	pos += numTags * 2
	litTable0 := deserializeFreqTableGo(data[pos:], 256)
	pos += 256 * 2
	litTable1 := deserializeFreqTableGo(data[pos:], 256)
	pos += 256 * 2
	distTable := deserializeFreqTableGo(data[pos:], numDistCodes)
	pos += numDistCodes * 2

	tagsEncoded := data[pos : pos+tagsEncodedLen]
	pos += tagsEncodedLen
	lits0Encoded := data[pos : pos+lits0EncodedLen]
	pos += lits0EncodedLen
	lits1Encoded := data[pos : pos+lits1EncodedLen]
	pos += lits1EncodedLen
	distsEncoded := data[pos : pos+distsEncodedLen]
	pos += distsEncodedLen
	extraBits := data[pos : pos+extraBitsLen]

	tagDec := newRANSDecoder(tagsEncoded)
	lit0Dec := newRANSDecoder(lits0Encoded)
	lit1Dec := newRANSDecoder(lits1Encoded)
	distDec := newRANSDecoder(distsEncoded)
	extraReader := newBitReader(extraBits)

	tags := make([]int, tokenCount)
	for i := 0; i < tokenCount; i++ {
		tags[i] = tagDec.decode(tagTable)
	}
	lits0 := make([]int, numLits0)
	for i := 0; i < numLits0; i++ {
		lits0[i] = lit0Dec.decode(litTable0)
	}
	lits1 := make([]int, numLits1)
	for i := 0; i < numLits1; i++ {
		lits1[i] = lit1Dec.decode(litTable1)
	}

	return reconstructJoint2Ctx(tags, lits0, lits1, distDec, distTable, extraReader, originalSize)
}

// =========================================================================
// 8-CTX DECODER (marker 11)
// =========================================================================

func decodeLZ8CtxGo(data []byte, originalSize int) ([]byte, error) {
	pos := 1
	_ = readVarintFrom(data, &pos)
	tokenCount := readVarintFrom(data, &pos)
	_ = readVarintFrom(data, &pos)
	_ = readVarintFrom(data, &pos)

	var litCounts [numContexts]int
	for c := 0; c < numContexts; c++ {
		litCounts[c] = readVarintFrom(data, &pos)
	}

	tagsEncodedLen := readVarintFrom(data, &pos)
	var litsEncodedLens [numContexts]int
	for c := 0; c < numContexts; c++ {
		litsEncodedLens[c] = readVarintFrom(data, &pos)
	}
	distsEncodedLen := readVarintFrom(data, &pos)
	extraBitsLen := readVarintFrom(data, &pos)

	tagTable := deserializeFreqTableGo(data[pos:], numTags)
	pos += numTags * 2

	var litTables [numContexts]*freqTable
	for c := 0; c < numContexts; c++ {
		litTables[c] = deserializeFreqTableGo(data[pos:], 256)
		pos += 256 * 2
	}

	distTable := deserializeFreqTableGo(data[pos:], numDistCodes)
	pos += numDistCodes * 2

	tagsEncoded := data[pos : pos+tagsEncodedLen]
	pos += tagsEncodedLen

	var litsEncoded [numContexts][]byte
	for c := 0; c < numContexts; c++ {
		litsEncoded[c] = data[pos : pos+litsEncodedLens[c]]
		pos += litsEncodedLens[c]
	}

	distsEncoded := data[pos : pos+distsEncodedLen]
	pos += distsEncodedLen
	extraBits := data[pos : pos+extraBitsLen]

	tagDec := newRANSDecoder(tagsEncoded)
	var litDecs [numContexts]*ransDecoder
	for c := 0; c < numContexts; c++ {
		litDecs[c] = newRANSDecoder(litsEncoded[c])
	}
	distDec := newRANSDecoder(distsEncoded)
	extraReader := newBitReader(extraBits)

	tags := make([]int, tokenCount)
	for i := 0; i < tokenCount; i++ {
		tags[i] = tagDec.decode(tagTable)
	}

	var lits [numContexts][]int
	for c := 0; c < numContexts; c++ {
		lits[c] = make([]int, litCounts[c])
		for i := 0; i < litCounts[c]; i++ {
			lits[c][i] = litDecs[c].decode(litTables[c])
		}
	}

	return reconstructJoint8Ctx(tags, lits, distDec, distTable, extraReader, originalSize)
}

// =========================================================================
// SHARED DECODER HELPERS
// =========================================================================

func decodeJointTag(tag int) (lenCode, repIdx int) {
	if tag >= tagMatchExplicitBase {
		return tag - tagMatchExplicitBase, -1
	}
	if tag >= tagMatchRep2Base {
		return tag - tagMatchRep2Base, 2
	}
	if tag >= tagMatchRep1Base {
		return tag - tagMatchRep1Base, 1
	}
	return tag - tagMatchRep0Base, 0
}

func decodeDistRANS(distDec *ransDecoder, distTable *freqTable, reader *bitReader) int {
	distCode := distDec.decode(distTable)
	if distCode >= numDistCodes {
		return 1
	}
	entry := distCodes[distCode]
	if entry.extra > 0 {
		return entry.min + reader.readBits(entry.extra)
	}
	return entry.min
}

// =========================================================================
// PUBLIC API: TextEncode / TextDecode with BOOM header (flag 0x01)
// =========================================================================

// TextEncode compresses text content using BOOM rANS Text LZ compression
// (version 0x02, flag 0x01). Quality must be 1-11 (clamped to 6 if out of range).
func TextEncode(text string, quality int) ([]byte, error) {
	if quality < 1 || quality > 11 {
		quality = 6
	}

	input := []byte(text)
	if len(input) == 0 {
		return []byte{0x42, 0x4F, 0x4F, 0x4D, 0x02, 0x01, 0x00}, nil
	}

	compressed := byteLZEncodeWithQualityGo(input, quality)

	// Encode original size as varint
	var sizeBytes []byte
	size := len(input)
	for size > 0x7F {
		sizeBytes = append(sizeBytes, byte(size&0x7F)|0x80)
		size >>= 7
	}
	sizeBytes = append(sizeBytes, byte(size))

	// Build result: BOOM header + varint size + compressed
	result := make([]byte, 0, 6+len(sizeBytes)+len(compressed))
	result = append(result, 0x42, 0x4F, 0x4F, 0x4D) // "BOOM"
	result = append(result, 0x02)                     // version 2
	result = append(result, FlagTextLZ)               // flag 0x01
	result = append(result, sizeBytes...)
	result = append(result, compressed...)
	return result, nil
}

// TextDecode decompresses BOOM rANS Text LZ data (version 0x02, flag 0x01) or a
// stored/uncompressed text block (flag 0x06 — the encoder store guard emitted when
// the LZ stream would expand past the raw input; payload is the raw bytes verbatim).
func TextDecode(data []byte) (string, error) {
	if len(data) < 7 {
		return "", ErrBufferTooShort
	}

	if data[0] != 0x42 || data[1] != 0x4F || data[2] != 0x4F || data[3] != 0x4D {
		return "", ErrInvalidMagic
	}
	if data[4] != 0x02 {
		return "", ErrInvalidVersion
	}
	flag := data[5]
	if flag != FlagTextLZ && flag != FlagTextStored {
		return "", fmt.Errorf("boom: not Text LZ format (flag=0x%02x)", flag)
	}

	// Read original size varint
	pos := 6
	originalSize := 0
	shift := uint(0)
	for pos < len(data) {
		b := data[pos]
		pos++
		originalSize |= int(b&0x7F) << shift
		if b&0x80 == 0 {
			break
		}
		shift += 7
	}

	if originalSize == 0 {
		return "", nil
	}

	// Stored block: payload is the raw bytes verbatim
	if flag == FlagTextStored {
		if pos+originalSize > len(data) {
			return "", ErrBufferTooShort
		}
		return string(data[pos : pos+originalSize]), nil
	}

	decoded, err := byteLZDecodeInternal(data[pos:], originalSize)
	if err != nil {
		return "", err
	}
	return string(decoded), nil
}

