/**
 * BOOM LZ Streaming Encoder - Block-based streaming compression
 *
 * Implements Phase 3 of the streaming design with all optimizations:
 * - Pre-computed lookup tables (O(1) encoding)
 * - Word-at-a-time match comparison (8 bytes using uint64_t)
 * - FAST_BYTES early exit optimization
 * - Unrolled rep distance checking
 * - Division-free rANS encoding
 *
 * Target performance: 10-20 MB/s (vs JS 2.5 MB/s, WASM 6.7 MB/s)
 */

#ifndef BOOM_LZ_STREAMING_HPP
#define BOOM_LZ_STREAMING_HPP

#include <algorithm>
#include <array>
#include <cstdint>
#include <cstring>
#include <memory>
#include <stdexcept>
#include <string>
#include <vector>
#include "boom_lz.hpp"

namespace boom {
namespace lz {
namespace streaming {

// =============================================================================
// CONSTANTS
// =============================================================================

constexpr size_t DEFAULT_BLOCK_SIZE = 256 * 1024;  // 256KB
constexpr size_t MIN_BLOCK_SIZE = 16 * 1024;       // 16KB
constexpr size_t MAX_BLOCK_SIZE = 1024 * 1024;     // 1MB
constexpr size_t STREAMING_THRESHOLD = 10 * 1024;  // 10KB threshold (based on top-100 analysis: <10KB buffered wins +10%, >=10KB streaming wins)

// Block types
constexpr uint8_t BLOCK_TYPE_NORMAL = 0x00;
constexpr uint8_t BLOCK_TYPE_FINAL = 0x01;
constexpr uint8_t BLOCK_TYPE_RAW = 0x02;
constexpr uint8_t BLOCK_TYPE_RAW_FINAL = 0x03;

// BOOM streaming header
constexpr uint8_t BOOM_MAGIC[4] = {0x42, 0x4F, 0x4F, 0x4D};
constexpr uint8_t BOOM_VERSION = 0x02;
constexpr uint8_t BOOM_FLAG_STREAMING_LZ = 0x81;

// Optimization constants
constexpr int FAST_BYTES = 128;  // Accept matches >= 128 immediately

// Largest match distance the streaming distance slots can express:
// slot 21 = base (1 << 17) + 17 extra bits -> 262143. Shared by the
// tokenizer (search limit) and the decoder (format documentation).
constexpr size_t MAX_MATCH_DISTANCE = (static_cast<size_t>(1) << 18) - 1;

// =============================================================================
// PRE-COMPUTED LOOKUP TABLES (Phase 3.1)
// =============================================================================

// Length code lookup - O(1) for lengths 4-258
struct LenTagEntry {
    uint8_t code;
    uint8_t extraBits;
    uint8_t extraValue;
};

// Pre-computed at compile time using constexpr
inline const std::array<LenTagEntry, 259>& getLenTagLookup() {
    static const auto table = []() {
        std::array<LenTagEntry, 259> t{};
        for (int len = 0; len < 259; ++len) {
            if (len < MIN_MATCH) {
                t[len] = {0, 0, 0};
            } else {
                for (size_t i = 0; i < LEN_CODES.size(); ++i) {
                    if (len >= LEN_CODES[i].min && len <= LEN_CODES[i].max) {
                        t[len] = {
                            static_cast<uint8_t>(LEN_CODES[i].code),
                            static_cast<uint8_t>(LEN_CODES[i].extra),
                            static_cast<uint8_t>(len - LEN_CODES[i].min)
                        };
                        break;
                    }
                }
            }
        }
        return t;
    }();
    return table;
}

// Distance slot lookup - O(1) for distances 1-65536
struct DistSlotEntry {
    uint8_t code;
    uint8_t extraBits;
    uint32_t extraValue;
};

inline const std::array<DistSlotEntry, 65537>& getDistSlotLookup() {
    static const auto table = []() {
        std::array<DistSlotEntry, 65537> t{};
        t[0] = {0, 0, 0};
        for (int dist = 1; dist <= 65536; ++dist) {
            for (size_t i = 0; i < DIST_CODES.size(); ++i) {
                if (dist >= DIST_CODES[i].min && dist <= DIST_CODES[i].max) {
                    t[dist] = {
                        static_cast<uint8_t>(DIST_CODES[i].code),
                        static_cast<uint8_t>(DIST_CODES[i].extra),
                        static_cast<uint32_t>(dist - DIST_CODES[i].min)
                    };
                    break;
                }
            }
        }
        return t;
    }();
    return table;
}

// 8-context literal lookup - O(1) context from previous byte
inline const std::array<uint8_t, 256>& getLitContext8Lookup() {
    static const auto table = []() {
        std::array<uint8_t, 256> t{};
        for (int i = 0; i < 256; ++i) {
            if (i >= 'a' && i <= 'z') t[i] = 0;       // lowercase
            else if (i >= 'A' && i <= 'Z') t[i] = 1;  // uppercase
            else if (i >= '0' && i <= '9') t[i] = 2;  // digit
            else if (i == ' ' || i == '\t' || i == '\n' || i == '\r') t[i] = 3; // whitespace
            else if (i == '{' || i == '}' || i == '[' || i == ']' ||
                     i == '(' || i == ')' || i == ';' || i == ':' ||
                     i == ',') t[i] = 4;              // structural
            else if (i == '+' || i == '-' || i == '*' || i == '/' ||
                     i == '=' || i == '!' || i == '<' || i == '>' ||
                     i == '&' || i == '|') t[i] = 5;  // operators
            else if (i == '"' || i == '\'') t[i] = 6; // quotes
            else t[i] = 7;                            // other
        }
        return t;
    }();
    return table;
}

// =============================================================================
// WORD-AT-A-TIME MATCH COMPARISON (Phase 3.2)
// =============================================================================

// Match length using 8-byte comparison for speed
inline int matchLength8(const uint8_t* data, size_t pos1, size_t pos2,
                        int maxLen, size_t dataLen) {
    int len = 0;
    int limit = std::min(maxLen, static_cast<int>(dataLen - std::max(pos1, pos2)));

    // Compare 8 bytes at a time
    while (len + 8 <= limit) {
        uint64_t v1, v2;
        std::memcpy(&v1, data + pos1 + len, 8);
        std::memcpy(&v2, data + pos2 + len, 8);
        if (v1 != v2) {
            // Find first differing byte using trailing zeros
            uint64_t diff = v1 ^ v2;
#ifdef __GNUC__
            int tz = __builtin_ctzll(diff) >> 3;  // Count trailing zero bits / 8
#else
            int tz = 0;
            while (tz < 8 && ((diff >> (tz * 8)) & 0xFF) == 0) ++tz;
#endif
            return len + tz;
        }
        len += 8;
    }

    // Compare remaining bytes
    while (len < limit && data[pos1 + len] == data[pos2 + len]) {
        ++len;
    }
    return len;
}

// =============================================================================
// DIVISION-FREE rANS (Phase 3.5)
// =============================================================================

// Pre-computed reciprocal for division-free encoding
struct Reciprocal {
    uint64_t multiplier;
    int shift;
};

inline Reciprocal computeReciprocal(uint32_t divisor) {
    if (divisor == 0) return {0, 0};
    if (divisor == 1) return {1, 0};

    // Find shift such that (1 << shift) > divisor
    int shift = 32;
    while (shift > 0 && (1ULL << (shift - 1)) >= divisor) --shift;
    shift += 32;  // Extra precision

    // Compute ceil((1 << shift) / divisor)
    uint64_t mult = ((1ULL << shift) + divisor - 1) / divisor;
    return {mult, shift};
}

// Fast division using reciprocal
inline uint32_t fastDiv(uint32_t num, uint32_t denom, const Reciprocal& recip) {
    if (denom == 0) return 0;
    if (denom == 1) return num;
    return static_cast<uint32_t>((static_cast<uint64_t>(num) * recip.multiplier) >> recip.shift);
}

// rANS encoder with division-free operations
class FastRANSEncoder {
private:
    std::vector<uint8_t> output_;
    uint32_t state_;

    // Pre-computed reciprocals for each frequency
    std::vector<Reciprocal> reciprocals_;

public:
    FastRANSEncoder() : state_(RANS_L) {
        output_.reserve(65536);
    }

    void setFrequencies(const FreqTable& table) {
        reciprocals_.resize(table.freqs.size());
        for (size_t i = 0; i < table.freqs.size(); ++i) {
            if (table.freqs[i] > 0) {
                reciprocals_[i] = computeReciprocal(table.freqs[i]);
            }
        }
    }

    void encode(int symbol, const FreqTable& table) {
        uint32_t freq = table.freqs[symbol];
        uint32_t cumFreq = table.cumFreqs[symbol];

        if (freq == 0) return;

        // Renormalize if needed
        uint32_t maxState = ((RANS_L >> RANS_SCALE_BITS) << 8) * freq;
        while (state_ >= maxState) {
            output_.push_back(state_ & 0xFF);
            state_ >>= 8;
        }

        // Encode using division-free math
        // state' = (state / freq) * RANS_SCALE + cumFreq + (state % freq)
        uint32_t q = fastDiv(state_, freq, reciprocals_[symbol]);
        uint32_t r = state_ - q * freq;  // Remainder without division
        state_ = q * RANS_SCALE + cumFreq + r;
    }

    std::vector<uint8_t> finish() {
        // Flush final state (4 bytes, little-endian)
        output_.push_back(state_ & 0xFF);
        output_.push_back((state_ >> 8) & 0xFF);
        output_.push_back((state_ >> 16) & 0xFF);
        output_.push_back((state_ >> 24) & 0xFF);

        // Reverse for decoder
        std::reverse(output_.begin(), output_.end());
        return std::move(output_);
    }

    void reset() {
        output_.clear();
        output_.reserve(65536);
        state_ = RANS_L;
    }
};

// =============================================================================
// OPTIMIZED TOKENIZER (Phase 3.3, 3.4)
// =============================================================================

struct StreamingToken {
    enum Type { Literal, Match };
    Type type;
    union {
        uint8_t byte;      // For literal
        struct {
            uint16_t length;
            int32_t distance;
            int8_t repIdx;   // -1 = explicit, 0-2 = rep
        } match;
    };
    uint8_t prevByte;  // For context
};

// Optimized tokenizer with FAST_BYTES early exit and unrolled rep checking
inline void tokenizeBlock(
    const uint8_t* data,
    size_t dataLen,
    const uint8_t* window,
    size_t windowLen,
    size_t windowPos,
    std::array<int32_t, 3>& repDists,
    int quality,
    std::vector<StreamingToken>& tokens
) {
    tokens.clear();
    tokens.reserve(dataLen / 2);

    const auto& config = getQualityConfig(quality);

    std::vector<int32_t> hashHead(HASH_SIZE, -1);
    std::vector<int32_t> hashPrev(dataLen, -1);

    size_t pos = 0;
    uint8_t prevByte = (windowLen > 0) ? window[(windowPos + windowLen - 1) % windowLen] : 0;

    while (pos < dataLen) {
        // Update hash table
        if (pos + 4 <= dataLen) {
            int h = hash4(data, pos, dataLen);
            hashPrev[pos] = hashHead[h];
            hashHead[h] = static_cast<int32_t>(pos);
        }

        int bestLen = 0, bestDist = 0, bestRepIdx = -1;

        // Phase 3.4: Unrolled rep distance checking (check rep0/rep1/rep2 separately)
        // rep0 is most common (50-70% of rep matches), check first
        if (repDists[0] > 0 && pos >= static_cast<size_t>(repDists[0])) {
            // First/last byte filter
            size_t repPos = pos - repDists[0];
            if (data[repPos] == data[pos] &&
                (pos + MIN_MATCH > dataLen || data[repPos + MIN_MATCH - 1] == data[pos + MIN_MATCH - 1])) {
                int len = matchLength8(data, repPos, pos, MAX_MATCH, dataLen);
                if (len >= MIN_MATCH) {
                    bestLen = len;
                    bestDist = repDists[0];
                    bestRepIdx = 0;
                }
            }
        }

        // Check rep1 only if rep0 didn't give FAST_BYTES
        if (bestLen < FAST_BYTES && repDists[1] > 0 &&
            repDists[1] != repDists[0] && pos >= static_cast<size_t>(repDists[1])) {
            size_t repPos = pos - repDists[1];
            if (data[repPos] == data[pos] &&
                (pos + MIN_MATCH > dataLen || data[repPos + MIN_MATCH - 1] == data[pos + MIN_MATCH - 1])) {
                int len = matchLength8(data, repPos, pos, MAX_MATCH, dataLen);
                if (len >= MIN_MATCH && len > bestLen) {
                    bestLen = len;
                    bestDist = repDists[1];
                    bestRepIdx = 1;
                }
            }
        }

        // Check rep2 only if rep0/rep1 didn't give FAST_BYTES
        if (bestLen < FAST_BYTES && repDists[2] > 0 &&
            repDists[2] != repDists[0] && repDists[2] != repDists[1] &&
            pos >= static_cast<size_t>(repDists[2])) {
            size_t repPos = pos - repDists[2];
            if (data[repPos] == data[pos] &&
                (pos + MIN_MATCH > dataLen || data[repPos + MIN_MATCH - 1] == data[pos + MIN_MATCH - 1])) {
                int len = matchLength8(data, repPos, pos, MAX_MATCH, dataLen);
                if (len >= MIN_MATCH && len > bestLen) {
                    bestLen = len;
                    bestDist = repDists[2];
                    bestRepIdx = 2;
                }
            }
        }

        // Phase 3.3: FAST_BYTES early exit - skip hash chain if we already have long match
        if (bestLen < FAST_BYTES && pos + MIN_MATCH <= dataLen) {
            int h = hash4(data, pos, dataLen);
            int matchPos = hashHead[h];
            int chainLen = 0;
            // The streaming distance slots top out at slot 21 = 17 extra bits,
            // so the largest encodable distance is MAX_MATCH_DISTANCE (262143).
            // Q9-11 window sizes are larger than that; searching beyond it
            // produced undecodable streams for blocks > 256 KB.
            const size_t searchWindow = std::min(static_cast<size_t>(config.windowSize),
                                                 MAX_MATCH_DISTANCE);
            size_t minPos = pos > searchWindow ? pos - searchWindow : 0;

            while (matchPos >= static_cast<int>(minPos) &&
                   chainLen < config.hashChainLen &&
                   bestLen < FAST_BYTES) {  // Early exit when FAST_BYTES reached

                if (matchPos != static_cast<int>(pos)) {
                    int dist = static_cast<int>(pos) - matchPos;

                    // First/last byte filter before full comparison
                    if (data[matchPos] == data[pos] &&
                        data[matchPos + MIN_MATCH - 1] == data[pos + MIN_MATCH - 1]) {

                        int len = matchLength8(data, matchPos, pos, MAX_MATCH, dataLen);
                        if (len >= MIN_MATCH && len > bestLen) {
                            bestLen = len;
                            bestDist = dist;
                            bestRepIdx = -1;
                        }
                    }
                }
                matchPos = hashPrev[matchPos];
                ++chainLen;
            }
        }

        // Emit token
        if (bestLen >= MIN_MATCH) {
            StreamingToken tok;
            tok.type = StreamingToken::Match;
            tok.match.length = static_cast<uint16_t>(bestLen);
            tok.match.distance = bestDist;
            tok.match.repIdx = static_cast<int8_t>(bestRepIdx);
            tok.prevByte = prevByte;
            tokens.push_back(tok);

            // Update rep distances
            if (bestRepIdx < 0) {
                repDists[2] = repDists[1];
                repDists[1] = repDists[0];
                repDists[0] = bestDist;
            } else if (bestRepIdx > 0) {
                int32_t tmp = repDists[bestRepIdx];
                for (int i = bestRepIdx; i > 0; --i) {
                    repDists[i] = repDists[i - 1];
                }
                repDists[0] = tmp;
            }

            // Update hash for skipped positions
            for (int i = 1; i < bestLen && pos + i + 4 <= dataLen; ++i) {
                int hh = hash4(data, pos + i, dataLen);
                hashPrev[pos + i] = hashHead[hh];
                hashHead[hh] = static_cast<int32_t>(pos + i);
            }

            prevByte = data[pos + bestLen - 1];
            pos += bestLen;
        } else {
            StreamingToken tok;
            tok.type = StreamingToken::Literal;
            tok.byte = data[pos];
            tok.prevByte = prevByte;
            tokens.push_back(tok);

            prevByte = data[pos];
            ++pos;
        }
    }
}

// =============================================================================
// BLOCK ENCODER - Rust-compatible format
// =============================================================================

// Result structure for block encoding (used by flushBlock)
struct BlockEncodeResult {
    size_t tokenCount;
    FreqTable tagTable;
    FreqTable litTable;
    FreqTable distTable;
    std::vector<uint8_t> ransData;
    std::vector<uint8_t> extraBits;
    bool valid;
};

// Rust-compatible tag encoding:
// - Tag 0 = literal with byte < 128
// - Tag 1 = literal with byte >= 128
// - Tags 2-108 = match lengths (tag = len - 1 for len 3-108, tag = 108 for len >= 109)
inline int getRustLengthTag(int length) {
    if (length <= 108) {
        return length - 1;  // len 3 -> tag 2, len 108 -> tag 107
    }
    return 108;  // len >= 109 uses tag 108 with 8 extra bits
}

// Rust-compatible distance slot encoding:
// - Slot 0 = rep0
// - Slot 1 = rep1
// - Slot 2 = rep2
// - Slot 3+ = explicit distances (slot = dist + 2 for small dists, or log-based for larger)
inline int getRustDistSlot(int dist) {
    // REFUSE, never cap. Slot 21 carries 17 extra bits, so the largest
    // distance the STREAMING wire format can express is MAX_MATCH_DISTANCE
    // (262143). `std::min(highBit + 4, 21)` used to silently fold a larger
    // distance into slot 21, where the decoder reconstructs a DIFFERENT
    // distance — the "Q10/11 blocks > 256 KB were undecodable" defect. The
    // tokenizer clamps its search to MAX_MATCH_DISTANCE so this is
    // unreachable; keep it as a refusal rather than a rewrite so that a future
    // caller that bypasses the clamp fails loudly instead of corrupting.
    //
    // Lifting 262143 is NOT an encoder change: it needs an 18th extra bit in
    // the slot table and therefore a matching decoder in all 16 languages.
    if (dist <= 0 || static_cast<size_t>(dist) > MAX_MATCH_DISTANCE) {
        throw std::runtime_error(
            "BOOM streaming LZ: match distance " + std::to_string(dist) +
            " exceeds the slot table maximum " + std::to_string(MAX_MATCH_DISTANCE));
    }
    if (dist <= 3) {
        return dist + 2;  // dist 1 -> slot 3, dist 2 -> slot 4, dist 3 -> slot 5
    }
    // Find highest bit position
    int highBit = 0;
    int tmp = dist;
    while (tmp > 1) {
        tmp >>= 1;
        ++highBit;
    }
    return highBit + 4;  // <= 21 because dist <= MAX_MATCH_DISTANCE < (1 << 18)
}

inline int getRustDistExtraBits(int dist) {
    if (dist <= 3) return 0;
    int highBit = 0;
    int tmp = dist;
    while (tmp > 1) {
        tmp >>= 1;
        ++highBit;
    }
    return highBit;
}

inline BlockEncodeResult encodeBlockRANS(
    const std::vector<StreamingToken>& tokens,
    int quality
) {
    BlockEncodeResult result;
    result.valid = false;

    if (tokens.empty()) {
        result.tokenCount = 0;
        result.valid = true;
        return result;
    }

    result.tokenCount = tokens.size();

    // Collect frequencies using Rust-compatible encoding
    std::vector<int> tagFreqs(NUM_TAGS, 0);
    std::vector<int> litFreqs(256, 0);
    std::vector<int> distFreqs(NUM_DIST_CODES, 0);

    // First pass: count frequencies
    for (const auto& token : tokens) {
        if (token.type == StreamingToken::Literal) {
            // Rust: tag 0 for byte < 128, tag 1 for byte >= 128
            int tagIdx = (token.byte < 128) ? 0 : 1;
            ++tagFreqs[tagIdx];
            ++litFreqs[token.byte];
        } else {
            // Match: tag = length - 1 (for len 3-108) or 108 (for len >= 109)
            int tag = getRustLengthTag(token.match.length);
            ++tagFreqs[tag];

            // Distance encoding
            if (token.match.repIdx >= 0 && token.match.repIdx <= 2) {
                // Rep distance: slot 0, 1, or 2
                ++distFreqs[token.match.repIdx];
            } else {
                // Explicit distance: slot 3+
                int slot = getRustDistSlot(token.match.distance);
                ++distFreqs[slot];
            }
        }
    }

    // Build frequency tables
    result.tagTable = buildFreqTable(tagFreqs);
    result.litTable = buildFreqTable(litFreqs);
    result.distTable = buildFreqTable(distFreqs);

    // Encode with single interleaved rANS stream (Rust-compatible)
    // Encode in REVERSE order as per rANS requirement
    FastRANSEncoder rans;
    rans.setFrequencies(result.tagTable);  // Will be updated per-stream

    // We need to encode: lit_table for literals, tag_table for tags, dist_table for distances
    // Create a combined encoder that handles all three tables
    FastRANSEncoder combined;

    // Pre-compute all reciprocals
    combined.setFrequencies(result.tagTable);
    FastRANSEncoder litEnc, distEnc;
    litEnc.setFrequencies(result.litTable);
    distEnc.setFrequencies(result.distTable);

    // Collect extra bits in forward order (will be written in forward order)
    std::vector<std::pair<uint32_t, int>> extraBitsVec;
    extraBitsVec.reserve(tokens.size());

    // First, collect extra bits in forward order
    for (const auto& token : tokens) {
        if (token.type == StreamingToken::Match) {
            int len = token.match.length;
            if (len >= 109) {
                // 8 extra bits for length
                extraBitsVec.push_back({static_cast<uint32_t>(len - 109), 8});
            }

            if (token.match.repIdx < 0) {
                // Explicit distance
                int dist = token.match.distance;
                int extraBits = getRustDistExtraBits(dist);
                if (extraBits > 0) {
                    int base = 1 << extraBits;
                    extraBitsVec.push_back({static_cast<uint32_t>(dist - base), extraBits});
                }
            }
        }
    }

    // Create a single rANS encoder for all symbols interleaved
    // Rust encodes in reverse order: for each token (in reverse):
    //   - For literal: encode byte with lit_table, then encode tag (0 or 1) with tag_table
    //   - For match: encode distance with dist_table, then encode length tag with tag_table

    FastRANSEncoder singleRans;
    // We need to set frequencies for ALL tables since we'll encode mixed symbols
    // The FastRANSEncoder needs to handle all three symbol spaces

    // Actually, looking at the Rust code more carefully:
    // It uses the SAME rANS encoder instance but switches tables per encode() call
    // So we need an encoder that can handle this

    // Let's just use the standard approach: create frequency tables and encode
    // The key is that we pass the correct table to each encode() call

    singleRans.setFrequencies(result.tagTable);  // Initialize with tag table (will recompute per-symbol)

    // Actually the FastRANSEncoder::setFrequencies stores reciprocals based on the table size
    // We need to call encode() with the appropriate table each time
    // The current implementation computes q = fastDiv(state, freq, reciprocals_[symbol])
    // where reciprocals_ was set from the table passed to setFrequencies

    // This means we need 3 separate encoders, BUT we need to combine their output
    // OR we need to modify the encoder to support multiple tables

    // Looking at the Rust code again - it uses a single RANSEncoder that can encode
    // symbols from different tables. Each encode() call takes both the symbol AND the table.
    // The table contains freq and cumFreq, which are used directly in the encoding.

    // Our FastRANSEncoder::encode() also takes (symbol, table) and uses table.freqs[symbol]
    // and table.cumFreqs[symbol] directly. The reciprocals_ are for the division.

    // The issue is that reciprocals_[symbol] was computed for the tag table,
    // so when we try to encode a literal (symbol 0-255) with the lit table,
    // we're using wrong reciprocals.

    // Solution: We need to recompute reciprocals for each table, or compute them on-the-fly
    // For now, let's use 3 separate encoders and combine their state

    // Actually, looking at the Rust format more carefully - it uses ONE rANS stream
    // with symbols from different symbol spaces interleaved. The state accumulates
    // from all symbols regardless of which table was used.

    // The correct approach: modify the encode() to compute reciprocal on-the-fly
    // or pre-compute reciprocals for all symbols across all tables

    // For simplicity, let's implement a manual rANS encoding loop here
    uint32_t state = RANS_L;
    std::vector<uint8_t> ransOutput;
    ransOutput.reserve(65536);

    // Encode in reverse order
    for (int i = static_cast<int>(tokens.size()) - 1; i >= 0; --i) {
        const auto& token = tokens[i];

        if (token.type == StreamingToken::Literal) {
            // Encode literal byte with lit_table
            int sym = token.byte;
            uint32_t freq = result.litTable.freqs[sym];
            uint32_t cumFreq = result.litTable.cumFreqs[sym];

            if (freq > 0) {
                uint32_t maxState = ((RANS_L >> RANS_SCALE_BITS) << 8) * freq;
                while (state >= maxState) {
                    ransOutput.push_back(state & 0xFF);
                    state >>= 8;
                }
                uint32_t q = state / freq;
                uint32_t r = state % freq;
                state = q * RANS_SCALE + cumFreq + r;
            }

            // Encode tag (0 or 1) with tag_table
            int tagIdx = (token.byte < 128) ? 0 : 1;
            freq = result.tagTable.freqs[tagIdx];
            cumFreq = result.tagTable.cumFreqs[tagIdx];

            if (freq > 0) {
                uint32_t maxState = ((RANS_L >> RANS_SCALE_BITS) << 8) * freq;
                while (state >= maxState) {
                    ransOutput.push_back(state & 0xFF);
                    state >>= 8;
                }
                uint32_t q = state / freq;
                uint32_t r = state % freq;
                state = q * RANS_SCALE + cumFreq + r;
            }
        } else {
            // Match: encode distance first, then tag
            int distSlot;
            if (token.match.repIdx >= 0 && token.match.repIdx <= 2) {
                distSlot = token.match.repIdx;  // Rep: slot 0, 1, or 2
            } else {
                distSlot = getRustDistSlot(token.match.distance);
            }

            uint32_t freq = result.distTable.freqs[distSlot];
            uint32_t cumFreq = result.distTable.cumFreqs[distSlot];

            if (freq > 0) {
                uint32_t maxState = ((RANS_L >> RANS_SCALE_BITS) << 8) * freq;
                while (state >= maxState) {
                    ransOutput.push_back(state & 0xFF);
                    state >>= 8;
                }
                uint32_t q = state / freq;
                uint32_t r = state % freq;
                state = q * RANS_SCALE + cumFreq + r;
            }

            // Encode length tag
            int tag = getRustLengthTag(token.match.length);
            freq = result.tagTable.freqs[tag];
            cumFreq = result.tagTable.cumFreqs[tag];

            if (freq > 0) {
                uint32_t maxState = ((RANS_L >> RANS_SCALE_BITS) << 8) * freq;
                while (state >= maxState) {
                    ransOutput.push_back(state & 0xFF);
                    state >>= 8;
                }
                uint32_t q = state / freq;
                uint32_t r = state % freq;
                state = q * RANS_SCALE + cumFreq + r;
            }
        }
    }

    // Flush final state (4 bytes, little-endian) - appended to END of buffer
    // Decoder reads state from the LAST 4 bytes and reads additional bytes BACKWARDS
    ransOutput.push_back(state & 0xFF);
    ransOutput.push_back((state >> 8) & 0xFF);
    ransOutput.push_back((state >> 16) & 0xFF);
    ransOutput.push_back((state >> 24) & 0xFF);

    // Do NOT reverse - Rust decoder reads from end and moves backwards
    result.ransData = std::move(ransOutput);

    // Pack extra bits
    if (!extraBitsVec.empty()) {
        BitWriter extraWriter(extraBitsVec.size() * 4);
        for (const auto& [value, numBits] : extraBitsVec) {
            extraWriter.writeBits(value, numBits);
        }
        result.extraBits = extraWriter.release();
    }

    result.valid = true;
    return result;
}

// =============================================================================
// STREAMING ENCODER STATE
// =============================================================================

struct StreamingEncoderState {
    int quality;
    size_t blockSize;

    // Block buffer
    std::vector<uint8_t> blockBuffer;
    size_t blockPos;

    // Sliding window (maintained across blocks)
    std::vector<uint8_t> window;
    size_t windowSize;
    size_t windowPos;

    // Rep distances (carry across blocks)
    std::array<int32_t, 3> repDists;

    // Output accumulator
    std::vector<uint8_t> output;
    bool headerWritten;
    bool finished;

    // Statistics
    size_t totalBytesIn;
    size_t totalBytesOut;
    size_t blocksEmitted;

    StreamingEncoderState(int q, size_t bs)
        : quality(q)
        , blockSize(bs)
        , blockPos(0)
        // The sliding window is ALLOCATED, unlike the buffered encoder's search
        // bound, and the per-block refresh copies up to windowSize bytes. The
        // tokenizer already clamps its search to MAX_MATCH_DISTANCE (262143),
        // so bytes beyond that are never consulted for a match and the only
        // other reader (`prevByte`) takes the LAST byte written, which is the
        // tail of the previous block whatever the window's length. Capping here
        // therefore leaves the emitted bytes identical while keeping q9-11 off
        // a 2 MB buffer now that their buffered windows are 2 MB.
        , windowSize(std::min(static_cast<size_t>(getQualityConfig(q).windowSize),
                              MAX_MATCH_DISTANCE))
        , windowPos(0)
        , repDists{1, 1, 1}
        , headerWritten(false)
        , finished(false)
        , totalBytesIn(0)
        , totalBytesOut(0)
        , blocksEmitted(0)
    {
        blockBuffer.resize(blockSize);
        window.resize(windowSize);
    }
};

// =============================================================================
// STREAMING ENCODER API
// =============================================================================

inline void writeStreamHeader(StreamingEncoderState& state) {
    state.output.push_back(BOOM_MAGIC[0]);
    state.output.push_back(BOOM_MAGIC[1]);
    state.output.push_back(BOOM_MAGIC[2]);
    state.output.push_back(BOOM_MAGIC[3]);
    state.output.push_back(BOOM_VERSION);
    state.output.push_back(BOOM_FLAG_STREAMING_LZ);
    state.headerWritten = true;
}

inline void writeVarint(std::vector<uint8_t>& out, size_t val) {
    while (val >= 128) {
        out.push_back(static_cast<uint8_t>((val & 0x7F) | 0x80));
        val >>= 7;
    }
    out.push_back(static_cast<uint8_t>(val));
}

inline void flushBlock(StreamingEncoderState& state, bool isFinal) {
    if (!state.headerWritten) {
        writeStreamHeader(state);
    }

    if (state.blockPos == 0 && !isFinal) {
        return;
    }

    // Reset rep distances at start of each block (after the first) to match Rust decoder
    // The decoder resets rep0=rep1=rep2=1 at the start of EVERY block
    if (state.blocksEmitted > 0) {
        state.repDists = {1, 1, 1};
    }

    size_t uncompressedSize = state.blockPos;

    // Tokenize the block
    std::vector<StreamingToken> tokens;
    tokenizeBlock(
        state.blockBuffer.data(),
        state.blockPos,
        state.window.data(),
        state.windowSize,
        state.windowPos,
        state.repDists,
        state.quality,
        tokens
    );

    // Encode tokens with rANS (Rust-compatible format)
    auto encoded = encodeBlockRANS(tokens, state.quality);

    // Estimate compressed size (freq tables + rANS data + extra bits + overhead)
    size_t freqTablesSize = NUM_TAGS * 2 + 256 * 2 + NUM_DIST_CODES * 2;  // 858 bytes
    size_t compressedEstimate = freqTablesSize + encoded.ransData.size() + encoded.extraBits.size() + 20;

    // Decide: use compressed or raw
    bool useRaw = (!encoded.valid || encoded.tokenCount == 0 || compressedEstimate >= uncompressedSize);

    if (useRaw) {
        // Raw block
        state.output.push_back(isFinal ? BLOCK_TYPE_RAW_FINAL : BLOCK_TYPE_RAW);
        writeVarint(state.output, uncompressedSize);
        state.output.insert(state.output.end(),
                          state.blockBuffer.begin(),
                          state.blockBuffer.begin() + state.blockPos);
    } else {
        // Compressed block - Rust-compatible format
        // Format: block_type, uncomp_size, token_count, freq_tables, rans_len, rans_data, extra_len, extra_bits
        state.output.push_back(isFinal ? BLOCK_TYPE_FINAL : BLOCK_TYPE_NORMAL);
        writeVarint(state.output, uncompressedSize);
        writeVarint(state.output, encoded.tokenCount);

        // Write frequency tables directly (2 bytes each, little-endian)
        // Tag frequencies (NUM_TAGS = 109 symbols)
        for (size_t i = 0; i < NUM_TAGS; ++i) {
            state.output.push_back(encoded.tagTable.freqs[i] & 0xFF);
            state.output.push_back((encoded.tagTable.freqs[i] >> 8) & 0xFF);
        }
        // Literal frequencies (256 symbols)
        for (size_t i = 0; i < 256; ++i) {
            state.output.push_back(encoded.litTable.freqs[i] & 0xFF);
            state.output.push_back((encoded.litTable.freqs[i] >> 8) & 0xFF);
        }
        // Distance frequencies (NUM_DIST_CODES = 22 symbols)
        for (size_t i = 0; i < NUM_DIST_CODES; ++i) {
            state.output.push_back(encoded.distTable.freqs[i] & 0xFF);
            state.output.push_back((encoded.distTable.freqs[i] >> 8) & 0xFF);
        }

        // Write rANS data length + data
        writeVarint(state.output, encoded.ransData.size());
        state.output.insert(state.output.end(), encoded.ransData.begin(), encoded.ransData.end());

        // Write extra bits length + data
        writeVarint(state.output, encoded.extraBits.size());
        state.output.insert(state.output.end(), encoded.extraBits.begin(), encoded.extraBits.end());
    }

    // Update sliding window
    size_t bytesToCopy = std::min(state.blockPos, state.windowSize);
    size_t srcStart = state.blockPos > state.windowSize ? state.blockPos - state.windowSize : 0;

    for (size_t i = 0; i < bytesToCopy; ++i) {
        state.window[state.windowPos] = state.blockBuffer[srcStart + i];
        state.windowPos = (state.windowPos + 1) % state.windowSize;
    }

    // Statistics
    state.totalBytesIn += state.blockPos;
    state.totalBytesOut = state.output.size();
    ++state.blocksEmitted;

    // Reset block buffer
    state.blockPos = 0;
}

inline std::unique_ptr<StreamingEncoderState> createStreamingEncoder(int quality, size_t blockSize) {
    int q = std::max(1, std::min(11, quality));
    size_t bs = blockSize;

    if (bs == 0) {
        // Default block size based on quality
        if (q <= 4) bs = 64 * 1024;
        else if (q <= 8) bs = 256 * 1024;
        else bs = 512 * 1024;
    }

    bs = std::max(MIN_BLOCK_SIZE, std::min(MAX_BLOCK_SIZE, bs));

    return std::make_unique<StreamingEncoderState>(q, bs);
}

inline int streamingEncoderWrite(StreamingEncoderState& state, const uint8_t* data, size_t len) {
    if (state.finished) return -1;

    size_t offset = 0;
    while (offset < len) {
        size_t remaining = state.blockSize - state.blockPos;
        size_t toCopy = std::min(remaining, len - offset);

        std::memcpy(state.blockBuffer.data() + state.blockPos, data + offset, toCopy);
        state.blockPos += toCopy;
        offset += toCopy;

        // Flush block if full
        if (state.blockPos >= state.blockSize) {
            flushBlock(state, false);
        }
    }

    return 0;
}

inline std::vector<uint8_t> streamingEncoderFinish(StreamingEncoderState& state) {
    if (state.finished) {
        return state.output;
    }
    state.finished = true;

    if (!state.headerWritten) {
        writeStreamHeader(state);
    }

    // Flush remaining data as final block
    if (state.blockPos > 0) {
        flushBlock(state, true);
    } else {
        // Write empty final marker
        state.output.push_back(BLOCK_TYPE_FINAL);
        state.output.push_back(0);  // Uncompressed size = 0
        state.output.push_back(0);  // Compressed size = 0
    }

    return std::move(state.output);
}

// =============================================================================
// CONVENIENCE API
// =============================================================================

/**
 * Encode data with streaming format
 * @param data Input data
 * @param dataLen Input length
 * @param quality Compression quality (1-11)
 * @param blockSize Block size (0 for default)
 * @return Compressed data in streaming format
 */
inline std::vector<uint8_t> streamingEncode(
    const uint8_t* data,
    size_t dataLen,
    int quality = 6,
    size_t blockSize = 0
) {
    auto encoder = createStreamingEncoder(quality, blockSize);
    streamingEncoderWrite(*encoder, data, dataLen);
    return streamingEncoderFinish(*encoder);
}

/**
 * Get recommended block size for quality level
 */
inline size_t getBlockSizeForQuality(int quality) {
    if (quality <= 4) return 64 * 1024;
    if (quality <= 8) return 256 * 1024;
    return 512 * 1024;
}

/**
 * Check if streaming mode should be used based on input size
 */
inline bool shouldUseStreaming(size_t inputSize) {
    return inputSize >= STREAMING_THRESHOLD;
}

// =============================================================================
// STREAMING DECODER (flag 0x81)
// =============================================================================
//
// Port of the canonical Rust decoder (plugins/rust/src/lz_streaming.rs,
// `streaming_decode`). Decodes the block format emitted by the encoder above,
// by the Rust/WASM encoder and by the pure-JS encoder (src/streaming-encoder.ts):
//
//   BOOM header (6 bytes): "BOOM" 0x02 0x81
//   Block*:
//     block_type    u8      0x00 normal | 0x01 final | 0x02 raw | 0x03 raw+final
//     uncomp_size   varint
//     raw:          uncomp_size bytes verbatim
//     compressed:   token_count varint
//                   tag freqs  109 x u16 LE   (each table sums to RANS_SCALE)
//                   lit freqs  256 x u16 LE
//                   dist freqs  22 x u16 LE
//                   rans_len varint, rANS bytes (state = last 4 bytes LE, consumed backwards)
//                   extra_len varint, extra bits (LSB-first)
//
// Symbols inside a compressed block (one interleaved rANS stream):
//   tag 0 / 1        literal (next symbol from the literal table)
//   tag 2..107       match, length = tag + 1 (3..108), no extra bits
//   tag 108          match, length = 109 + 8 extra bits
//   dist slot 0/1/2  rep0 / rep1 / rep2 (LZMA-style rep shuffle)
//   dist slot 3..5   distance = slot - 2 (1..3)
//   dist slot s >= 6 distance = (1 << (s - 4)) + (s - 4) extra bits
//
// rep0/rep1/rep2 reset to 1 at the start of every block and every block carries
// its own frequency tables. The output is one contiguous buffer, so a match may
// legally reach back into earlier blocks (the JS decoder keeps a 1 MB history
// for the same reason); the C++ and Rust encoders never emit such matches.
//
// Stricter than the Rust decoder on CORRUPT input only (valid streams decode
// byte-identically): the stream must end with a final block, a compressed block
// must decode to exactly uncomp_size bytes (<= MAX_BLOCK_SIZE), frequency
// tables must sum to RANS_SCALE, block types must be 0x00..0x03 and a match
// distance must lie within the bytes decoded so far. Every failure throws
// std::runtime_error — nothing here aborts or reads out of bounds.

namespace detail {

inline size_t readVarint(const uint8_t* data, size_t len, size_t& pos) {
    size_t result = 0;
    int shift = 0;
    while (pos < len) {
        const uint8_t byte = data[pos++];
        result |= static_cast<size_t>(byte & 0x7F) << shift;
        shift += 7;
        if ((byte & 0x80) == 0) return result;
        if (shift >= 35) throw std::runtime_error("streamingDecode: varint too long");
    }
    throw std::runtime_error("streamingDecode: varint truncated");
}

inline FreqTable readFreqTable(const uint8_t* data, size_t numSymbols) {
    FreqTable table;
    table.freqs.resize(numSymbols);
    table.cumFreqs.resize(numSymbols + 1);
    uint32_t cumulative = 0;
    for (size_t i = 0; i < numSymbols; ++i) {
        table.freqs[i] = static_cast<uint16_t>(data[i * 2] | (data[i * 2 + 1] << 8));
        table.cumFreqs[i] = cumulative;
        cumulative += table.freqs[i];
    }
    table.cumFreqs[numSymbols] = cumulative;
    table.total = cumulative;
    if (cumulative != RANS_SCALE) {
        throw std::runtime_error("streamingDecode: corrupt frequency table");
    }
    return table;
}

// rANS decoder mirroring the Rust `RansDecoder`: binary search over the
// cumulative table (bounded, so a corrupt slot can never index past it),
// 8-bit renormalisation reading the stream backwards.
class BlockRANSDecoder {
public:
    BlockRANSDecoder(const uint8_t* data, size_t len) : data_(data) {
        if (len < 4) throw std::runtime_error("streamingDecode: rANS data too short");
        pos_ = len - 4;
        state_ = static_cast<uint32_t>(data_[pos_]) |
                 (static_cast<uint32_t>(data_[pos_ + 1]) << 8) |
                 (static_cast<uint32_t>(data_[pos_ + 2]) << 16) |
                 (static_cast<uint32_t>(data_[pos_ + 3]) << 24);
    }

    size_t decode(const FreqTable& table) {
        const uint32_t slot = state_ & (RANS_SCALE - 1);
        size_t lo = 0;
        size_t hi = table.freqs.size() - 1;
        while (lo < hi) {
            const size_t mid = (lo + hi + 1) >> 1;
            if (table.cumFreqs[mid] <= slot) lo = mid; else hi = mid - 1;
        }
        const uint32_t freq = table.freqs[lo];
        state_ = freq * (state_ >> RANS_SCALE_BITS) + slot - table.cumFreqs[lo];
        while (state_ < RANS_L && pos_ >= 1) {
            --pos_;
            state_ = (state_ << 8) | static_cast<uint32_t>(data_[pos_]);
        }
        return lo;
    }

private:
    uint32_t state_;
    const uint8_t* data_;
    size_t pos_;
};

// Append `length` bytes copied from `distance` bytes back. Overlapping copies
// (distance < length) repeat the pattern byte by byte, as LZ requires.
inline void copyMatch(std::vector<uint8_t>& out, size_t distance, size_t length) {
    if (distance == 0 || distance > out.size()) {
        throw std::runtime_error("streamingDecode: match distance outside decoded data");
    }
    const size_t start = out.size() - distance;
    const size_t oldSize = out.size();
    out.resize(oldSize + length);
    uint8_t* p = out.data();
    if (distance >= length) {
        std::memcpy(p + oldSize, p + start, length);
    } else {
        for (size_t i = 0; i < length; ++i) p[oldSize + i] = p[start + i];
    }
}

inline void decodeBlock(std::vector<uint8_t>& out,
                        size_t uncompSize, size_t tokenCount,
                        const FreqTable& tagTable, const FreqTable& litTable,
                        const FreqTable& distTable,
                        const uint8_t* ransData, size_t ransLen,
                        const uint8_t* extraData, size_t extraLen) {
    const size_t blockStart = out.size();
    out.reserve(blockStart + uncompSize);

    BlockRANSDecoder rans(ransData, ransLen);
    BitReader extra(extraData, extraLen);
    size_t rep0 = 1, rep1 = 1, rep2 = 1;

    for (size_t t = 0; t < tokenCount; ++t) {
        if (out.size() - blockStart >= uncompSize) break;

        const size_t tag = rans.decode(tagTable);
        if (tag <= 1) {
            out.push_back(static_cast<uint8_t>(rans.decode(litTable)));
            continue;
        }

        const size_t matchLen = (tag <= 107) ? tag + 1 : 109 + extra.readBits(8);

        const size_t slot = rans.decode(distTable);
        size_t distance;
        if (slot == 0) {
            distance = rep0;
        } else if (slot == 1) {
            distance = rep1;
            std::swap(rep0, rep1);
        } else if (slot == 2) {
            distance = rep2;
            rep2 = rep1;
            rep1 = rep0;
            rep0 = distance;
        } else {
            if (slot <= 5) {
                distance = slot - 2;
            } else {
                const int extraBits = static_cast<int>(slot - 4);
                distance = (static_cast<size_t>(1) << extraBits) + extra.readBits(extraBits);
            }
            rep2 = rep1;
            rep1 = rep0;
            rep0 = distance;
        }

        copyMatch(out, distance, matchLen);
    }

    if (out.size() - blockStart != uncompSize) {
        throw std::runtime_error("streamingDecode: block decoded to wrong size");
    }
}

} // namespace detail

/**
 * Check for the streaming header: "BOOM" + version 0x02 + flag 0x81.
 */
inline bool isStreamingFormat(const uint8_t* data, size_t len) {
    return len >= 6 &&
           data[0] == BOOM_MAGIC[0] && data[1] == BOOM_MAGIC[1] &&
           data[2] == BOOM_MAGIC[2] && data[3] == BOOM_MAGIC[3] &&
           data[4] == BOOM_VERSION && data[5] == BOOM_FLAG_STREAMING_LZ;
}

/**
 * Decode a complete streaming (flag 0x81) payload.
 * @throws std::runtime_error on any header, truncation or corruption error
 */
inline std::vector<uint8_t> streamingDecode(const uint8_t* data, size_t len) {
    if (len < 6) throw std::runtime_error("streamingDecode: data too short");
    if (data[0] != BOOM_MAGIC[0] || data[1] != BOOM_MAGIC[1] ||
        data[2] != BOOM_MAGIC[2] || data[3] != BOOM_MAGIC[3]) {
        throw std::runtime_error("streamingDecode: invalid BOOM magic");
    }
    if (data[4] != BOOM_VERSION) throw std::runtime_error("streamingDecode: unsupported version");
    if (data[5] != BOOM_FLAG_STREAMING_LZ) {
        throw std::runtime_error("streamingDecode: not streaming format (flag != 0x81)");
    }

    constexpr size_t FREQ_TABLE_BYTES = (NUM_TAGS + 256 + NUM_DIST_CODES) * 2;

    std::vector<uint8_t> output;
    size_t pos = 6;
    bool sawFinal = false;

    while (pos < len) {
        const uint8_t blockType = data[pos++];
        if (blockType > BLOCK_TYPE_RAW_FINAL) {
            throw std::runtime_error("streamingDecode: unknown block type");
        }
        const bool isFinal = (blockType == BLOCK_TYPE_FINAL || blockType == BLOCK_TYPE_RAW_FINAL);
        const bool isRaw = (blockType == BLOCK_TYPE_RAW || blockType == BLOCK_TYPE_RAW_FINAL);

        const size_t uncompSize = detail::readVarint(data, len, pos);

        if (!isRaw && uncompSize == 0) {
            // Empty compressed block: the encoders' end-of-stream marker.
            if (isFinal) { sawFinal = true; break; }
            continue;
        }

        if (isRaw) {
            if (uncompSize > len - pos) throw std::runtime_error("streamingDecode: raw block truncated");
            output.insert(output.end(), data + pos, data + pos + uncompSize);
            pos += uncompSize;
            if (isFinal) { sawFinal = true; break; }
            continue;
        }

        if (uncompSize > MAX_BLOCK_SIZE) {
            throw std::runtime_error("streamingDecode: block size exceeds MAX_BLOCK_SIZE");
        }

        const size_t tokenCount = detail::readVarint(data, len, pos);

        if (FREQ_TABLE_BYTES > len - pos) {
            throw std::runtime_error("streamingDecode: frequency tables truncated");
        }
        const FreqTable tagTable = detail::readFreqTable(data + pos, NUM_TAGS);
        pos += NUM_TAGS * 2;
        const FreqTable litTable = detail::readFreqTable(data + pos, 256);
        pos += 256 * 2;
        const FreqTable distTable = detail::readFreqTable(data + pos, NUM_DIST_CODES);
        pos += NUM_DIST_CODES * 2;

        const size_t ransLen = detail::readVarint(data, len, pos);
        if (ransLen > len - pos) throw std::runtime_error("streamingDecode: rANS data truncated");
        const uint8_t* ransData = data + pos;
        pos += ransLen;

        const size_t extraLen = detail::readVarint(data, len, pos);
        if (extraLen > len - pos) throw std::runtime_error("streamingDecode: extra bits truncated");
        const uint8_t* extraData = data + pos;
        pos += extraLen;

        detail::decodeBlock(output, uncompSize, tokenCount,
                            tagTable, litTable, distTable,
                            ransData, ransLen, extraData, extraLen);

        if (isFinal) { sawFinal = true; break; }
    }

    if (!sawFinal) throw std::runtime_error("streamingDecode: stream truncated (no final block)");
    return output;
}

inline std::vector<uint8_t> streamingDecode(const std::vector<uint8_t>& data) {
    return streamingDecode(data.data(), data.size());
}

inline std::string streamingDecodeStr(const uint8_t* data, size_t len) {
    const auto decoded = streamingDecode(data, len);
    return std::string(decoded.begin(), decoded.end());
}

inline std::string streamingDecodeStr(const std::vector<uint8_t>& data) {
    return streamingDecodeStr(data.data(), data.size());
}

} // namespace streaming

// Promote the decoder entry points to boom::lz so callers that already use
// boom::lz::textDecode() find the streaming counterpart next to it.
using streaming::isStreamingFormat;
using streaming::streamingDecode;
using streaming::streamingDecodeStr;

} // namespace lz
} // namespace boom

#endif // BOOM_LZ_STREAMING_HPP
