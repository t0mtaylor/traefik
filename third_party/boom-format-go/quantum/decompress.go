package quantum

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/klauspost/compress/zstd"
)

// Decompress decompresses V3 compressed data back to raw bytes.
func Decompress(compressed []byte) ([]byte, error) {
	header, err := ParseHeader(compressed)
	if err != nil {
		return nil, err
	}
	// Strategies 0x03 (columnar - the C++ decoder inverted it as a delta-encoded integer array)
	// and 0x0a (ultra_tiny - the C++ ACTX / bahn / quantum_lz / ppm5 coders) have inverses only
	// C++ implements. Returning them as identity was a silent misread, so they are refused BY
	// NAME at the header, before anything is decompressed (fleet decision, registry
	// reservedRefused; pact/quantum-vectors m31 / ma1 expect reject).
	if header.Strategy == StrategyColumnar || header.Strategy == StrategyUltraTiny {
		return nil, wrapErr(ErrUnsupportedStrategy, fmt.Sprintf(
			"Unsupported Quantum strategy 0x%02x - this decoder does not invert it; "+
				"refusing rather than returning it as identity", header.Strategy))
	}

	compressedData := compressed[header.DataOffset:]

	// Input-tied budget for the WHOLE decode, incl. the post-ZSTD transforms. The ZSTD
	// stage bounds its own output (zstdDecodeBounded), but a transform that follows it -
	// HTMLPatternRestore expands a 1-byte control code to up to 53 bytes, JSONHUnpack ~6.5x
	// - can turn a budget-sized intermediate into many times the budget. Every transform
	// below charges its output against this same ceiling (min(256 MiB, 1024 x compressed))
	// BEFORE allocating, two-pass like libboom_lz. The frame is `compressed`, not the inner
	// `compressedData`, so the bound is tied to the bytes that actually arrived.
	budget := zstdBudget(len(compressed))

	// IntArrayPack (compressor 0x05, extra 0xAA): ZSTD-compressed integer array packing
	if header.Compressor == CompressorIntArrayPack && header.ExtraByte != nil && *header.ExtraByte == 0xAA {
		decompressed, err := zstdDecompressPlain(compressedData)
		if err != nil {
			return nil, err
		}
		result, err := decodeIntArrayPack(decompressed)
		if err != nil {
			return nil, err
		}
		return []byte(result), nil
	}

	// ENGINE #19: ZSTD + html_pattern_dedup (compressor 0x03)
	// Handle before standard ZSTD path since it needs HTMLPatternRestore
	// instead of reversePreprocess.
	if header.Compressor == CompressorZSTDHtmlpp {
		dictIndex := 0
		if header.ExtraByte != nil {
			dictIndex = int(*header.ExtraByte) // full byte, no masking
		}
		dictData, err := LoadDomainDict(dictIndex)
		if err != nil {
			return nil, err
		}
		decompressed, err := zstdDecompressWithDict(compressedData, dictData)
		if err != nil {
			return nil, err
		}
		return htmlPatternRestoreBounded(decompressed, budget)
	}

	// Step 1: ZSTD decompression (with optional dictionary)
	preprocessed, err := zstdDecompress(compressedData, header)
	if err != nil {
		return nil, err
	}

	// Step 2: Reverse preprocessing based on strategy marker
	return reversePreprocess(preprocessed, header, budget)
}

// transformAmplificationErr reports a transform whose EXACT output size, computed before any
// allocation, breaches the input-tied budget (CLAUDE.md DECOMPRESSION-AMPLIFICATION rule).
func transformAmplificationErr(transform string, produced, budget uint64) error {
	return wrapErr(ErrInvalidData, fmt.Sprintf(
		"%s would produce %d bytes, past the decompression-amplification bound %d (min(%d, %d x compressed bytes)); "+
			"refusing a decompression bomb", transform, produced, budget, zstdAmpHardCap, zstdAmpK))
}

// zstdDecompress handles ZSTD decompression, including dictionary variants.
func zstdDecompress(data []byte, header *Header) ([]byte, error) {
	if header.Compressor != CompressorZSTD {
		return nil, wrapErr(ErrUnsupportedCompressor, "only ZSTD is supported")
	}

	switch header.Strategy {
	case StrategyArchetypeDict:
		dictIndex := 0
		if header.ExtraByte != nil {
			dictIndex = int(*header.ExtraByte & 0x0F) // Low 4 bits = dict index, high bits = preprocessing flags
		}
		dictData, err := LoadArchetypeDict(dictIndex)
		if err != nil {
			return nil, err
		}
		return zstdDecompressWithDict(data, dictData)

	case StrategyDomainDict:
		extra := byte(0)
		if header.ExtraByte != nil {
			extra = *header.ExtraByte
		}
		dictIndex := int(extra & 0x7F)
		dictData, err := LoadDomainDict(dictIndex)
		if err != nil {
			return nil, err
		}
		return zstdDecompressWithDict(data, dictData)

	case StrategyPatternDict:
		if len(header.EmbeddedDict) > 0 {
			// The embedded dictionary is RAW CONTENT, not a framed ZSTD
			// dictionary: strategy 0x0E writes a 4-byte little-endian size and
			// then the bytes themselves, with no 0xEC30A437 magic and no dictID.
			// zstd.WithDecoderDicts parses its argument as a framed dictionary
			// and rejects raw content with "magic number mismatch", so this path
			// MUST use the raw-prefix option. The dictionaries behind 0x0B and
			// 0x0C are framed and keep WithDecoderDicts above.
			return zstdDecompressWithRawDict(data, header.EmbeddedDict)
		}
		return zstdDecompressPlain(data)

	default:
		return zstdDecompressPlain(data)
	}
}

// Decompression-amplification bound (CLAUDE.md DECOMPRESSION-AMPLIFICATION rule): the ZSTD
// stage may produce at most min(zstdAmpHardCap, zstdAmpK * compressed bytes), and may declare a
// sliding window no larger than that same budget (floored). Both are charged BEFORE anything is
// allocated - a declared Frame_Content_Size or window above the bound is refused from the header
// alone, and a frame WITHOUT a declared size is stopped by the streaming output count, which
// before 2026-11-16 grew without limit: a 16.5 KB payload (nofcs_512m.qbin) inflated to 512 MiB
// and allocated 3.1 GiB.
//
// The three constants are GENERATED (registry `amplification`, MEASURED: K = the next power
// of two >= 4x the largest real winning-frame ratio).
//
// Window cap FLOOR: the sliding-window buffer is allocated per frame, so a tiny frame
// that merely DECLARES a huge window is memory amplification even when its output is
// bounded. The cap is max(budget, this floor). The floor is zstd's structural maximum
// window WITHOUT --long mode, 8 MiB (windowLog 23), which is the largest a frame from our
// encoder levels (21/22, no long mode) can declare - so no legitimate frame is refused.
// The real vectors declare far less (max 95,436 B, single-segment, across all 21), but a
// windowed high-level frame may carry up to 8 MiB; past that is refused. Replaces the old
// fixed 256 MiB cap, which let an 11-byte frame drive a 256 MiB window allocation.
const (
	// <generated:quantum-amplification> DO NOT EDIT - scripts/generate-quantum-markers.mjs writes this from docs/plans/quantum-marker-registry.json `amplification` (MEASURED).
	zstdAmpHardCap  = 268435456
	zstdAmpK        = 16384
	zstdWindowFloor = 8388608
	zstdBwtMaxBlock = 5000000
	zstdFcsRequired = true
	// </generated:quantum-amplification>
)

func zstdBudget(compressed int) uint64 {
	b := uint64(compressed) * zstdAmpK
	if b > zstdAmpHardCap {
		b = zstdAmpHardCap
	}
	return b
}

// zstdWindowCap is the largest sliding window this frame may declare: its own output budget,
// but never below the measured encoder floor so legitimate small frames are not refused.
func zstdWindowCap(budget uint64) uint64 {
	if budget < zstdWindowFloor {
		return zstdWindowFloor
	}
	return budget
}

func zstdAmplificationErr(detail string, budget uint64, compressed int) error {
	return wrapErr(ErrZstd, fmt.Sprintf(
		"%s exceeds the decompression-amplification bound %d bytes (min(%d, %d x %d compressed bytes)); "+
			"refusing a decompression bomb", detail, budget, zstdAmpHardCap, zstdAmpK, compressed))
}

// zstdDecodeBounded inflates under the input-tied budget. opts carry the dictionary.
//
// OUTPUT is bounded by STREAMING the decode and counting bytes, not by WithDecoderMaxMemory:
// that option clamps the sliding WINDOW to the same value, and a legitimate frame's
// encoder-chosen window can exceed this frame's tight per-input budget (the transform-bomb
// vector hit "window size exceeded" instead of the amplification error). WINDOW memory is
// bounded separately: the DECLARED window is read from the header and refused if it exceeds
// max(budget, floor) BEFORE the decoder is built, and WithDecoderMaxWindow enforces the same
// cap as defence in depth, so a tiny frame declaring a 256 MiB window cannot drive a 256 MiB
// window allocation (the fixed-256-MiB cap this replaced allowed exactly that).
func zstdDecodeBounded(data []byte, opts ...zstd.DOption) ([]byte, error) {
	budget := zstdBudget(len(data))
	if budget == 0 {
		return nil, wrapErr(ErrInvalidData, "empty ZSTD payload")
	}
	windowCap := zstdWindowCap(budget)
	// A declared Frame_Content_Size above the budget, or a declared WINDOW above the window
	// cap, is refused from the header before any decoder is built - a few bytes declaring
	// gigabytes of output, or a huge window, never reaches an allocation.
	var h zstd.Header
	if err := h.Decode(data); err == nil {
		if h.HasFCS && h.FrameContentSize > budget {
			return nil, zstdAmplificationErr(fmt.Sprintf("declared Frame_Content_Size %d", h.FrameContentSize), budget, len(data))
		}
		win := h.WindowSize
		if win == 0 && h.HasFCS { // single-segment frames have no window field; window == FCS
			win = h.FrameContentSize
		}
		if win > windowCap {
			return nil, zstdAmplificationErr(fmt.Sprintf("declared window size %d", win), windowCap, len(data))
		}
		// fcsRequired (registry `amplification`, ZSTD frames only): every fleet encoder writes
		// FCS (measured 2026-11-16), so a frame without one is refused here, AFTER the window
		// check, before the streaming decode could run up to the 256 MiB hard cap (nofcs_512m).
		if zstdFcsRequired && !h.HasFCS {
			return nil, zstdAmplificationErr("ZSTD frame with no Frame_Content_Size (fcsRequired)", budget, len(data))
		}
	}
	base := []zstd.DOption{
		zstd.WithDecoderConcurrency(1),
		zstd.WithDecoderMaxWindow(windowCap),
		zstd.WithDecoderLowmem(true),
	}
	reader, err := zstd.NewReader(bytes.NewReader(data), append(base, opts...)...)
	if err != nil {
		return nil, wrapErr(ErrZstd, err.Error())
	}
	defer reader.Close()
	// Read at most budget+1 bytes: the +1 distinguishes "fits exactly" from "overran". Nothing
	// the frame declares sizes this buffer - it grows with produced output and stops at the cap.
	out := make([]byte, 0, 64<<10)
	buf := make([]byte, 64<<10)
	var total uint64
	for {
		n, rerr := reader.Read(buf)
		if n > 0 {
			total += uint64(n)
			if total > budget {
				return nil, zstdAmplificationErr("decoded output", budget, len(data))
			}
			out = append(out, buf[:n]...)
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return nil, wrapErr(ErrZstd, rerr.Error())
		}
	}
	return out, nil
}

// zstdDecompressPlain decompresses without a dictionary.
func zstdDecompressPlain(data []byte) ([]byte, error) { return zstdDecodeBounded(data) }

// zstdDecompressWithRawDict decompresses against RAW dictionary content - bytes
// used verbatim as a prefix, with no framed-dictionary header. Strategy 0x0E is
// the only strategy that carries one, embedded in its own header.
func zstdDecompressWithRawDict(data []byte, dictData []byte) ([]byte, error) {
	return zstdDecodeBounded(data, zstd.WithDecoderDictRaw(0, dictData))
}

// zstdDecompressWithDict decompresses using a framed ZSTD dictionary (one that
// carries the 0xEC30A437 magic and a dictID). Raw prefix content belongs in
// zstdDecompressWithRawDict, which is not interchangeable with this.
func zstdDecompressWithDict(data []byte, dictData []byte) ([]byte, error) {
	return zstdDecodeBounded(data, zstd.WithDecoderDicts(dictData))
}

// decodeIntArrayPack decodes an IntArrayPack binary payload into a JSON integer array string.
// Wire format: [4B magic "IAP1"][1B width][4B count LE][8B base LE int64][1B sep_style][N*width B packed LE ints]
func decodeIntArrayPack(data []byte) (string, error) {
	if len(data) < 18 {
		return "", wrapErr(ErrInvalidData, "IntArrayPack data too small")
	}

	// Check magic
	if string(data[0:4]) != "IAP1" {
		return "", wrapErr(ErrInvalidData, "IntArrayPack missing IAP1 magic")
	}

	width := int(data[4])
	if width != 1 && width != 2 && width != 4 {
		return "", wrapErr(ErrInvalidData, fmt.Sprintf("IntArrayPack invalid width: %d", width))
	}

	count := int(binary.LittleEndian.Uint32(data[5:9]))
	base := int64(binary.LittleEndian.Uint64(data[9:17]))
	sepStyle := data[17]

	headerSize := 18
	expectedSize := headerSize + count*width
	if len(data) < expectedSize {
		return "", wrapErr(ErrInvalidData, "IntArrayPack truncated packed data")
	}

	sep := ","
	if sepStyle == 1 {
		sep = ",\n"
	}

	var sb strings.Builder
	sb.WriteByte('[')
	packed := data[headerSize:]
	for i := 0; i < count; i++ {
		if i > 0 {
			sb.WriteString(sep)
		}
		offset := i * width
		var val int64
		switch width {
		case 1:
			val = base + int64(packed[offset])
		case 2:
			val = base + int64(binary.LittleEndian.Uint16(packed[offset:offset+2]))
		case 4:
			val = base + int64(binary.LittleEndian.Uint32(packed[offset:offset+4]))
		}
		sb.WriteString(strconv.FormatInt(val, 10))
	}
	sb.WriteByte(']')
	return sb.String(), nil
}

// reversePreprocess reverses the preprocessing applied during compression. Every expanding
// transform is charged against `budget` (the input-tied amplification ceiling) before it
// allocates, two-pass like libboom_lz's quantum_inverse.hpp.
func reversePreprocess(preprocessed []byte, header *Header, budget uint64) ([]byte, error) {
	strategy := header.Strategy
	extra := byte(0)
	if header.ExtraByte != nil {
		extra = *header.ExtraByte
	}

	// Strategy 0x0C with BWT flag (bit 7 set): reverse BWT+MTF first
	if strategy == StrategyDomainDict && (extra&0x80) != 0 {
		return BWTDecode(preprocessed)
	}

	// Strategy 0x0D: the extra byte is an engine SUB-MARKER and the reference dispatches on
	// specific values whose inverses differ (docs/plans/quantum-marker-registry.json
	// strategies.0x0d.engineSubMarkers): 0x30/0x31 Re-Pair (+ interning), 0x40 RDCE, 0x50
	// HT02. This port implements none of them; returning the ZSTD output as identity - what
	// it did until 2026-11-16 - silently corrupts every one. Recognised engines are refused
	// as unsupported; anything else as unrecognised ($default + contract.unknownMarker).
	if strategy == StrategyEngine {
		switch extra {
		case 0x30, 0x31, 0x40, 0x50:
			return nil, wrapErr(ErrUnsupportedStrategy, fmt.Sprintf(
				"engine sub-marker 0x%02x (strategy 0x0d) is not implemented by the pure-Go Quantum decoder; "+
					"refusing rather than passing the engine payload through as identity", extra))
		default:
			return nil, wrapErr(ErrUnsupportedStrategy, fmt.Sprintf(
				"Unrecognised engine sub-marker 0x%02x (strategy 0x0d); refusing rather than passing it through as identity", extra))
		}
	}

	// Strategy 0x0F: BWT+MTF
	if strategy == StrategyBWTMTF {
		decoded, err := BWTDecode(preprocessed)
		if err != nil {
			return nil, err
		}

		// sub-strategy 0x02 means source was JSONH, need to unpack
		if extra == 0x02 {
			return jsonhUnpackBounded(decoded, budget)
		}
		// sub-strategy 0x05 = raw source
		return decoded, nil
	}

	// Standard preprocessing reversal - an ALLOWLIST mirroring the reference decoder's
	// reversePreprocess (docs/plans/quantum-marker-registry.json decodeCapability). Every
	// strategy nibble is either inverted or IDENTITY BY NAME; anything else is refused. Before
	// 2026-11-16 the `default` returned a copy, so 0x08 / 0x09 (value interning, which this
	// port had no inverse for) and archetype preproc 0x40 came back as their interned bytes - a
	// silent misread, exit 0. TestStrategyDispatchMatchesRegistry pins this set to the registry.
	switch strategy {
	case StrategyColumnarJSONH, StrategyJSONH:
		return jsonhUnpackBounded(preprocessed, budget)

	case StrategyURLDedup:
		return urlRestoreBounded(preprocessed, budget)

	case StrategySchema:
		// 0x07: URL dedup + JSONH combined - reverse in opposite order
		unpacked, err := jsonhUnpackBounded(preprocessed, budget)
		if err != nil {
			return nil, err
		}
		return urlRestoreBounded(unpacked, budget)

	case StrategyValueDedup:
		// 0x08: value interning, standalone.
		return valueInterningDecodeBounded(preprocessed, budget)

	case StrategyNullStripped:
		// 0x09: JSONH then value interning on encode - reverse value interning FIRST.
		vi, err := valueInterningDecodeBounded(preprocessed, budget)
		if err != nil {
			return nil, err
		}
		return jsonhUnpackBounded(vi, budget)

	case StrategyArchetypeDict:
		// extra_byte bits 4-7 = preprocessing flag (bits 0-3 = dict index). The encoder emits
		// 0x00 (none), 0x10 jsonh, 0x20 url_dedup, 0x30 compact, 0x40 value interning
		// (quantum_v3_compressor archetype extra_byte). Unassigned flags are refused.
		switch preprocFlag := extra & 0xF0; preprocFlag {
		case 0x00, 0x30: // none / compact: the decompressed bytes ARE the output
			return identityCopy(preprocessed), nil
		case 0x10:
			return jsonhUnpackBounded(preprocessed, budget)
		case 0x20:
			return urlRestoreBounded(preprocessed, budget)
		case 0x40:
			return valueInterningDecodeBounded(preprocessed, budget)
		default:
			return nil, wrapErr(ErrUnsupportedStrategy, fmt.Sprintf(
				"archetype-dict (strategy 0x0b) preprocessing flag 0x%02x is unassigned; "+
					"refusing rather than passing it through as identity", preprocFlag))
		}

	// IDENTITY by name: the decompressed bytes are the output (no preprocessing to invert).
	// 0x03 and 0x0a are NOT here: they are refused at the header in Decompress.
	// 0x0C (non-BWT) and 0x0E are dictionary strategies inverted entirely by the ZSTD stage.
	case 0x00, StrategyCompact, StrategyRaw, StrategyDomainDict, StrategyPatternDict:
		return identityCopy(preprocessed), nil

	default:
		return nil, wrapErr(ErrUnsupportedStrategy, fmt.Sprintf(
			"strategy 0x%02x has no inverse in the pure-Go Quantum decoder; "+
				"refusing rather than passing it through as identity", strategy))
	}
}

func identityCopy(b []byte) []byte {
	out := make([]byte, len(b))
	copy(out, b)
	return out
}
