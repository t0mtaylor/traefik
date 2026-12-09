package quantum

import (
	"fmt"
	"time"

	"github.com/klauspost/compress/zstd"
)

// Config holds compression configuration options.
type Config struct {
	// ZstdLevel is the ZSTD compression level.
	// Maps to klauspost/compress levels: 1=SpeedFastest, 2=SpeedDefault, 3=BetterCompression, 4=BestCompression
	ZstdLevel int

	// EnableJSONH enables JSONH key replacement preprocessing.
	EnableJSONH bool

	// EnableBWT enables BWT+MTF transform preprocessing.
	EnableBWT bool

	// EnableURLDedup enables URL deduplication preprocessing.
	EnableURLDedup bool
}

// DefaultConfig returns a Config with recommended defaults:
// level 19, all preprocessing enabled.
func DefaultConfig() *Config {
	return &Config{
		ZstdLevel:      4, // SpeedBestCompression (klauspost max)
		EnableJSONH:    true,
		EnableBWT:      true,
		EnableURLDedup: true,
	}
}

// Stats holds compression statistics.
type Stats struct {
	OriginalSize      int
	CompressedSize    int
	Ratio             float64
	StrategyUsed      string
	CompressionTimeMs float64
}

// candidate holds a single compression strategy result.
type candidate struct {
	data      []byte
	strategy  byte
	extraByte *byte
	technique string
}

// headerSize returns the total header size for this candidate.
func (c *candidate) headerSize() int {
	size := 1
	if c.extraByte != nil {
		size++
	}
	return size
}

// totalSize returns header + compressed data size.
func (c *candidate) totalSize() int {
	return c.headerSize() + len(c.data)
}

// Compress compresses input data using a multi-strategy approach, picking the smallest result.
func Compress(input []byte, config *Config) ([]byte, *Stats, error) {
	start := time.Now()

	if len(input) == 0 {
		return nil, nil, wrapErr(ErrInvalidData, "empty input")
	}

	if config == nil {
		config = DefaultConfig()
	}

	stats := &Stats{
		OriginalSize: len(input),
	}

	var candidates []candidate

	// Strategy 0x05: Raw ZSTD (always available as fallback)
	if compressed, err := zstdCompress(input, config.ZstdLevel); err == nil {
		candidates = append(candidates, candidate{
			data:      compressed,
			strategy:  StrategyRaw,
			extraByte: nil,
			technique: "raw",
		})
	}

	// Text-based strategies require valid input
	inputStr := string(input)

	// Strategy 0x02: JSONH
	if config.EnableJSONH {
		packed := JSONHPack(input)
		if len(packed) < len(input) {
			if compressed, err := zstdCompress(packed, config.ZstdLevel); err == nil {
				candidates = append(candidates, candidate{
					data:      compressed,
					strategy:  StrategyJSONH,
					extraByte: nil,
					technique: "jsonh",
				})
			}
		}
	}

	// Strategy 0x06: URL deduplication
	if config.EnableURLDedup {
		deduped := URLDeduplicate(inputStr)
		if len(deduped) < len(inputStr) {
			if compressed, err := zstdCompress([]byte(deduped), config.ZstdLevel); err == nil {
				candidates = append(candidates, candidate{
					data:      compressed,
					strategy:  StrategyURLDedup,
					extraByte: nil,
					technique: "url_dedup",
				})
			}
		}
	}

	// Strategy 0x07: URL dedup + JSONH combined
	if config.EnableURLDedup && config.EnableJSONH {
		deduped := URLDeduplicate(inputStr)
		if len(deduped) < len(inputStr) {
			packed := JSONHPack([]byte(deduped))
			if compressed, err := zstdCompress(packed, config.ZstdLevel); err == nil {
				candidates = append(candidates, candidate{
					data:      compressed,
					strategy:  StrategySchema,
					extraByte: nil,
					technique: "url_dedup+jsonh",
				})
			}
		}
	}

	// Strategy 0x0F (sub 0x05): Raw + BWT + MTF
	if config.EnableBWT && len(input) > 10 && len(input) < 100000 {
		bwtEncoded := BWTEncode(input)
		if bwtEncoded != nil {
			if compressed, err := zstdCompress(bwtEncoded, config.ZstdLevel); err == nil {
				extra := byte(0x05)
				candidates = append(candidates, candidate{
					data:      compressed,
					strategy:  StrategyBWTMTF,
					extraByte: &extra,
					technique: "raw+bwt+mtf",
				})
			}
		}
	}

	// Strategy 0x0F (sub 0x02): JSONH + BWT + MTF
	if config.EnableJSONH && config.EnableBWT && len(input) > 10 && len(input) < 100000 {
		packed := JSONHPack(input)
		bwtEncoded := BWTEncode(packed)
		if bwtEncoded != nil {
			if compressed, err := zstdCompress(bwtEncoded, config.ZstdLevel); err == nil {
				extra := byte(0x02)
				candidates = append(candidates, candidate{
					data:      compressed,
					strategy:  StrategyBWTMTF,
					extraByte: &extra,
					technique: "jsonh+bwt+mtf",
				})
			}
		}
	}

	// Try archetype dictionaries (0x0B)
	for i := 0; i < len(ArchetypeDicts); i++ {
		dictData, err := LoadArchetypeDict(i)
		if err != nil {
			continue
		}
		compressed, err := zstdCompressWithDict(input, config.ZstdLevel, dictData)
		if err != nil {
			continue
		}
		extra := byte(i)
		candidates = append(candidates, candidate{
			data:      compressed,
			strategy:  StrategyArchetypeDict,
			extraByte: &extra,
			technique: fmt.Sprintf("archetype_%s", ArchetypeDicts[i].Name),
		})
	}

	// Try domain dictionaries (0x0C)
	for i := 0; i < len(DomainDicts); i++ {
		dictData, err := LoadDomainDict(i)
		if err != nil {
			continue
		}

		// Plain dict compression
		if compressed, err := zstdCompressWithDict(input, config.ZstdLevel, dictData); err == nil {
			extra := byte(i)
			candidates = append(candidates, candidate{
				data:      compressed,
				strategy:  StrategyDomainDict,
				extraByte: &extra,
				technique: fmt.Sprintf("%s_dict", DomainDicts[i].Name),
			})
		}

		// Dict + BWT+MTF (bit 7 flag)
		if config.EnableBWT && len(input) > 10 && len(input) < 100000 {
			bwtEncoded := BWTEncode(input)
			if bwtEncoded != nil {
				if compressed, err := zstdCompressWithDict(bwtEncoded, config.ZstdLevel, dictData); err == nil {
					extra := byte(i) | 0x80
					candidates = append(candidates, candidate{
						data:      compressed,
						strategy:  StrategyDomainDict,
						extraByte: &extra,
						technique: fmt.Sprintf("%s_dict+bwt+mtf", DomainDicts[i].Name),
					})
				}
			}
		}
	}

	// Pick the smallest candidate (accounting for header size)
	if len(candidates) == 0 {
		return nil, nil, wrapErr(ErrZstd, "all compression strategies failed")
	}

	best := candidates[0]
	for _, c := range candidates[1:] {
		if c.totalSize() < best.totalSize() {
			best = c
		}
	}

	// Build final output: header + compressed data
	header := &Header{
		Strategy:   best.strategy,
		Compressor: CompressorZSTD,
		ExtraByte:  best.extraByte,
	}

	headerBytes := header.Encode()
	output := make([]byte, 0, len(headerBytes)+len(best.data))
	output = append(output, headerBytes...)
	output = append(output, best.data...)

	stats.CompressedSize = len(output)
	stats.Ratio = float64(len(output)) / float64(len(input))
	stats.StrategyUsed = best.technique
	stats.CompressionTimeMs = float64(time.Since(start).Microseconds()) / 1000.0

	return output, stats, nil
}

// clampLevel ensures level is in the valid range for klauspost/compress/zstd (1-4).
func clampLevel(level int) zstd.EncoderLevel {
	if level <= 1 {
		return zstd.SpeedFastest // 1
	}
	if level >= 4 {
		return zstd.SpeedBestCompression // 4
	}
	return zstd.EncoderLevel(level)
}

// zstdCompress compresses data with ZSTD at the given level.
//
// WithSingleSegment(true): a single-segment frame ALWAYS carries Frame_Content_Size, which the
// fleet now requires ("a ZSTD frame must declare its size", so a no-FCS bomb is refused at the
// header everywhere). Without it klauspost omitted FCS on small inputs - measured 59 of 218 real
// frames, every one from a 19-310 B input, i.e. exactly Quantum's sub-1 KB target.
func zstdCompress(data []byte, level int) ([]byte, error) {
	encoder, err := zstd.NewWriter(nil,
		zstd.WithEncoderLevel(clampLevel(level)),
		zstd.WithEncoderConcurrency(1),
		zstd.WithSingleSegment(true),
	)
	if err != nil {
		return nil, wrapErr(ErrZstd, err.Error())
	}
	defer encoder.Close()

	return encoder.EncodeAll(data, nil), nil
}

// zstdCompressWithDict compresses data with ZSTD using a dictionary.
func zstdCompressWithDict(data []byte, level int, dictData []byte) ([]byte, error) {
	encoder, err := zstd.NewWriter(nil,
		zstd.WithEncoderLevel(clampLevel(level)),
		zstd.WithEncoderConcurrency(1),
		zstd.WithEncoderDict(dictData),
		zstd.WithSingleSegment(true), // always carry Frame_Content_Size (see zstdCompress)
	)
	if err != nil {
		return nil, wrapErr(ErrZstd, err.Error())
	}
	defer encoder.Close()

	return encoder.EncodeAll(data, nil), nil
}
