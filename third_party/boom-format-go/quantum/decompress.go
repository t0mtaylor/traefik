package quantum

import (
	"encoding/binary"
	"fmt"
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

	compressedData := compressed[header.DataOffset:]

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
		return HTMLPatternRestore(decompressed), nil
	}

	// Step 1: ZSTD decompression (with optional dictionary)
	preprocessed, err := zstdDecompress(compressedData, header)
	if err != nil {
		return nil, err
	}

	// Step 2: Reverse preprocessing based on strategy marker
	return reversePreprocess(preprocessed, header)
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
			return zstdDecompressWithDict(data, header.EmbeddedDict)
		}
		return zstdDecompressPlain(data)

	default:
		return zstdDecompressPlain(data)
	}
}

// zstdDecompressPlain decompresses without a dictionary.
func zstdDecompressPlain(data []byte) ([]byte, error) {
	decoder, err := zstd.NewReader(nil, zstd.WithDecoderConcurrency(1))
	if err != nil {
		return nil, wrapErr(ErrZstd, err.Error())
	}
	defer decoder.Close()

	result, err := decoder.DecodeAll(data, nil)
	if err != nil {
		return nil, wrapErr(ErrZstd, err.Error())
	}
	return result, nil
}

// zstdDecompressWithDict decompresses using a ZSTD dictionary.
func zstdDecompressWithDict(data []byte, dictData []byte) ([]byte, error) {
	decoder, err := zstd.NewReader(nil,
		zstd.WithDecoderConcurrency(1),
		zstd.WithDecoderDicts(dictData),
	)
	if err != nil {
		return nil, wrapErr(ErrZstd, err.Error())
	}
	defer decoder.Close()

	result, err := decoder.DecodeAll(data, nil)
	if err != nil {
		return nil, wrapErr(ErrZstd, err.Error())
	}
	return result, nil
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

// reversePreprocess reverses the preprocessing applied during compression.
func reversePreprocess(preprocessed []byte, header *Header) ([]byte, error) {
	strategy := header.Strategy
	extra := byte(0)
	if header.ExtraByte != nil {
		extra = *header.ExtraByte
	}

	// Strategy 0x0C with BWT flag (bit 7 set): reverse BWT+MTF first
	if strategy == StrategyDomainDict && (extra&0x80) != 0 {
		return BWTDecode(preprocessed)
	}

	// Strategy 0x0D: engine preprocessing - return as-is
	if strategy == StrategyEngine {
		result := make([]byte, len(preprocessed))
		copy(result, preprocessed)
		return result, nil
	}

	// Strategy 0x0F: BWT+MTF
	if strategy == StrategyBWTMTF {
		decoded, err := BWTDecode(preprocessed)
		if err != nil {
			return nil, err
		}

		// sub-strategy 0x02 means source was JSONH, need to unpack
		if extra == 0x02 {
			return JSONHUnpack(decoded), nil
		}
		// sub-strategy 0x05 = raw source
		return decoded, nil
	}

	// Standard preprocessing reversal
	switch strategy {
	case StrategyColumnarJSONH, StrategyJSONH:
		return JSONHUnpack(preprocessed), nil

	case StrategyURLDedup:
		text := string(preprocessed)
		return []byte(URLRestore(text)), nil

	case StrategySchema:
		// 0x07: URL dedup + JSONH combined - reverse in opposite order
		unpacked := JSONHUnpack(preprocessed)
		text := string(unpacked)
		return []byte(URLRestore(text)), nil

	case StrategyArchetypeDict:
		// extra_byte high nibble = preprocessing flags
		preprocFlag := extra & 0xF0
		if preprocFlag == 0x10 {
			return JSONHUnpack(preprocessed), nil
		} else if preprocFlag == 0x20 {
			text := string(preprocessed)
			return []byte(URLRestore(text)), nil
		}
		result := make([]byte, len(preprocessed))
		copy(result, preprocessed)
		return result, nil

	default:
		result := make([]byte, len(preprocessed))
		copy(result, preprocessed)
		return result, nil
	}
}
