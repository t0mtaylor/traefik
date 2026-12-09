/**
 * BOOM LZ Compression - Quality Tier Implementation
 *
 * Byte-level LZ compression with configurable quality levels 1-11.
 * Matches the TypeScript implementation in src/byte-lz-v2.ts
 *
 * Phase 3 optimizations (backported from streaming encoder):
 * - Word-at-a-time match comparison (8 bytes using uint64_t)
 * - FAST_BYTES early exit optimization (128 bytes)
 * - Unrolled rep distance checking with first/last byte filter
 * - Division-free rANS encoding
 *
 * Quality levels:
 * - 1-2: Ultra-fast (greedy parser)
 * - 3-4: Fast (lazy-1 parser)
 * - 5-8: Balanced (lazy-2 parser)
 * - 9-11: Best compression (optimal parser)
 */

#ifndef BOOM_LZ_HPP
#define BOOM_LZ_HPP

#include <algorithm>
#include <array>
#include <cstdint>
#include <cstring>
#include <limits>
#include <memory>
#include <stdexcept>
#include <string>
#include <vector>

namespace boom {
namespace lz {

// =============================================================================
// CONSTANTS
// =============================================================================

constexpr int MIN_MATCH = 4;
constexpr int MAX_MATCH = 258;
constexpr int HASH_BITS = 16;
constexpr int HASH_SIZE = 1 << HASH_BITS;
constexpr int HASH_MASK = HASH_SIZE - 1;
constexpr int NUM_REP_DISTS = 3;
constexpr int NUM_LEN_CODES = 27;

// Phase 3 optimization: FAST_BYTES early exit
// Accept matches >= 128 bytes immediately without searching further
constexpr int FAST_BYTES_THRESHOLD = 128;

// Joint TAG codes
constexpr int TAG_LIT = 0;
constexpr int TAG_MATCH_REP0_BASE = 1;      // 1-27
constexpr int TAG_MATCH_REP1_BASE = 28;     // 28-54
constexpr int TAG_MATCH_REP2_BASE = 55;     // 55-81
constexpr int TAG_MATCH_EXPLICIT_BASE = 82; // 82-108
constexpr int NUM_TAGS = 1 + NUM_LEN_CODES * 4; // 109

// Context thresholds
constexpr int CTX_MIN_BLOCK_SIZE = 8192;
constexpr int CTX_MIN_LITERAL_COUNT = 1024;
constexpr int NUM_CONTEXTS = 8;

// =============================================================================
// BLOCK-FORMAT DISTANCE GATE
// =============================================================================
//
// Each v2 block format can express a DIFFERENT maximum match distance, because
// each carries its own distance-slot table. Mirrors src/byte-lz-v2.ts:3140-3145
// (`canUseV1Compat` / `canUseSimple`), which is where the JavaScript encoder
// picks a block format from the largest distance its tokenizer actually
// produced:
//
//   block format   marker   slot table                  max distance
//   V1Compat       8 / 9    V1_DIST_CODES (16 slots)          32768
//   Simple         6 / 7    SIMPLE_DIST_CODES (21 slots)     131072
//   joint-tag      4/5/11   DIST_CODES (22 slots)           2097152
//   simple rANS    0x80     DIST_CODES (22 slots)           2097152
//
// The C++ BUFFERED encoder emits exactly ONE of these — the simple-rANS block
// (marker 0x80, `encodeLZWithRANS`) — whose slot table is DIST_CODES, so its
// reach is the full 2097152. The V1Compat / Simple constants are declared here
// so that the day a second C++ encoder lands it selects a format the same way
// JavaScript does rather than re-deriving the limits.
//
// WHY THIS MATTERS: `getDistCode` used to CLAMP an out-of-range distance to
// 2097152 and `tokenize` had no distance bound of its own, so a window raised
// past the table's reach would emit a distance the chosen format cannot
// express — the decoder then reconstructs a DIFFERENT distance and the stream
// decodes to the wrong bytes with no error, at the right length. Measured
// 2026-10-09 with the pre-fix shape restored and a deliberately oversized 8 MB
// window: real html_10_cnn_com.html (5,454,730 B) encoded to 879,037 B and
// decoded to 5,454,730 B of garbage, exit 0. JS reproduced the same class of
// failure at q4 on real input. The gate makes it impossible in three layers:
//   1. compile time  — `static_assert` that no quality's window exceeds the
//                      encoder's reach, which makes overflow UNREACHABLE,
//                      because the match finder bounds every distance by
//                      windowSize (`minPos = pos - windowSize`) and rep
//                      distances are previously-emitted explicit distances;
//   2. encode time   — `encodeLZWithRANS` refuses tokens whose max distance
//                      exceeds the emitted format's reach;
//   3. symbol time   — `getDistCode` throws instead of rewriting.
constexpr int V1COMPAT_MAX_DISTANCE = 32768;    // V1_DIST_CODES.back().max
constexpr int SIMPLE_MAX_DISTANCE = 131072;     // SIMPLE_DIST_CODES: 65537 + 2^16 - 1
constexpr int JOINT_TAG_MAX_DISTANCE = 2097152; // DIST_CODES.back().max

// Reach of the one block format the C++ buffered encoder emits (marker 0x80).
constexpr int ENCODER_MAX_DISTANCE = JOINT_TAG_MAX_DISTANCE;


// =============================================================================
// QUALITY CONFIGURATION
// =============================================================================

enum class ParserType {
    Greedy,
    Lazy1,
    Lazy2,
    Optimal,
    Hybrid
};

enum class ContextMode {
    None,
    Ctx2,
    Ctx8
};

struct QualityConfig {
    int level;
    ParserType parser;
    int windowSize;
    int hashChainLen;
    ContextMode contextMode;
    int fastBytes;
    bool tryAllEncodings;
};

// Quality configurations for each level (1-11)
//
// windowSize is a SEARCH BOUND, not an allocation: the buffered match finders
// compute `minPos = max(0, pos - windowSize)` over input that is already
// resident, and the hash chains are sized by data length, so raising it costs
// no memory. `hashChainLen` caps how many candidates are examined regardless of
// how far back they lie, which is why the gains flatten above 512 KB and why
// encode time barely moves.
//
// These values MIRROR src/quality-config.ts (raised 2026-10-09 after the JS
// measurement: 24 real top-sites files, q6, BOOM went +36.8% -> +19.3% vs
// brotli-11 taking the window 64 KB -> 2 MB, round-trip 24/24 at every step).
// Keep the two tables identical.
//
//   q1-4   16384 / 32768   NOT RAISED. These mirror the JS fast path, whose
//                          `encodeTokensFast` packs the V1Compat block
//                          UNCONDITIONALLY against a 32768-reach table. The
//                          C++ encoder has no such fast path today, but
//                          divergence from JS here buys nothing and the JS
//                          constraint is real, so leave them.
//   q5-6   262144          The STREAMING ceiling (262143, slot 21 + 17 extra
//                          bits). Servers route text >= 10 KB to streaming, so
//                          this is the whole of the win reachable at the
//                          default quality.
//   q7-8   524288          Buffered reach; streaming clamps.
//   q9-11  2097152         DIST_CODES table maximum == ENCODER_MAX_DISTANCE.
//                          Pre-compression of static assets.
inline constexpr std::array<QualityConfig, 11> QUALITY_CONFIG_TABLE = {{
    // Level 1: Ultra-fast greedy
    {1, ParserType::Greedy, 16384, 4, ContextMode::None, 32, false},
    // Level 2: Fast greedy
    {2, ParserType::Greedy, 16384, 8, ContextMode::None, 48, false},
    // Level 3: Lazy-1
    {3, ParserType::Lazy1, 32768, 16, ContextMode::None, 64, false},
    // Level 4: Lazy-1
    {4, ParserType::Lazy1, 32768, 24, ContextMode::None, 80, false},
    // Level 5: Lazy-2
    {5, ParserType::Lazy2, 262144, 32, ContextMode::None, 96, false},
    // Level 6: Lazy-2 with 2-context
    {6, ParserType::Lazy2, 262144, 48, ContextMode::Ctx2, 112, false},
    // Level 7: Lazy-2 with 2-context, larger window
    {7, ParserType::Lazy2, 524288, 64, ContextMode::Ctx2, 128, false},
    // Level 8: Lazy-2 with 8-context
    {8, ParserType::Lazy2, 524288, 96, ContextMode::Ctx8, 128, false},
    // Level 9: Hybrid parser
    {9, ParserType::Hybrid, 2097152, 128, ContextMode::Ctx8, 128, false},
    // Level 10: Optimal parser
    {10, ParserType::Optimal, 2097152, 192, ContextMode::Ctx8, 256, false},
    // Level 11: Optimal with try all encodings
    {11, ParserType::Optimal, 2097152, 256, ContextMode::Ctx8, 256, true}
}};

// Layer 1 of the block-format distance gate. Every explicit distance the
// buffered match finders can emit is bounded by windowSize, and rep distances
// are previously-emitted explicit distances, so this makes an inexpressible
// distance UNREACHABLE rather than merely checked. Raising a window past the
// emitted block format's reach is a COMPILE ERROR, not a silent corruption.
constexpr bool allWindowsWithinEncoderReach() {
    for (const auto& c : QUALITY_CONFIG_TABLE) {
        if (c.windowSize <= 0 || c.windowSize > ENCODER_MAX_DISTANCE) return false;
    }
    return true;
}
static_assert(allWindowsWithinEncoderReach(),
              "A quality level's windowSize exceeds the distance the emitted "
              "block format can express. Raising it would emit distances that "
              "do not decode. Add a block-format gate first.");

inline const QualityConfig& getQualityConfig(int level) {
    int clampedLevel = std::max(1, std::min(11, level));
    return QUALITY_CONFIG_TABLE[clampedLevel - 1];
}

constexpr int DEFAULT_QUALITY = 11;
constexpr int BALANCED_QUALITY = 6;
constexpr int FAST_QUALITY = 4;

// =============================================================================
// LENGTH CODES
// =============================================================================

struct LenCode {
    int min, max, code, extra;
};

constexpr std::array<LenCode, NUM_LEN_CODES> LEN_CODES = {{
    {4, 4, 0, 0},    {5, 5, 1, 0},    {6, 6, 2, 0},    {7, 7, 3, 0},
    {8, 8, 4, 0},    {9, 9, 5, 0},    {10, 10, 6, 0},  {11, 12, 7, 1},
    {13, 14, 8, 1},  {15, 16, 9, 1},  {17, 18, 10, 1}, {19, 22, 11, 2},
    {23, 26, 12, 2}, {27, 30, 13, 2}, {31, 34, 14, 2}, {35, 42, 15, 3},
    {43, 50, 16, 3}, {51, 58, 17, 3}, {59, 66, 18, 3}, {67, 82, 19, 4},
    {83, 98, 20, 4}, {99, 114, 21, 4}, {115, 130, 22, 4}, {131, 162, 23, 5},
    {163, 194, 24, 5}, {195, 226, 25, 5}, {227, 258, 26, 5}
}};

// =============================================================================
// DISTANCE CODES
// =============================================================================

struct DistCode {
    int min, max, code, extra;
};

constexpr int NUM_DIST_CODES = 22;

constexpr std::array<DistCode, NUM_DIST_CODES> DIST_CODES = {{
    {1, 1, 0, 0},        {2, 2, 1, 0},        {3, 4, 2, 1},
    {5, 8, 3, 2},        {9, 16, 4, 3},       {17, 32, 5, 4},
    {33, 64, 6, 5},      {65, 128, 7, 6},     {129, 256, 8, 7},
    {257, 512, 9, 8},    {513, 1024, 10, 9},  {1025, 2048, 11, 10},
    {2049, 4096, 12, 11}, {4097, 8192, 13, 12}, {8193, 16384, 14, 13},
    {16385, 32768, 15, 14}, {32769, 65536, 16, 15}, {65537, 131072, 17, 16},
    {131073, 262144, 18, 17}, {262145, 524288, 19, 18},
    {524289, 1048576, 20, 19}, {1048577, 2097152, 21, 20}
}};

static_assert(DIST_CODES.back().max == JOINT_TAG_MAX_DISTANCE,
              "JOINT_TAG_MAX_DISTANCE must track the DIST_CODES table");

// =============================================================================
// LOOKUP TABLES
// =============================================================================

// Pre-computed lookup tables (generated at compile time)
struct LenCodeResult {
    int code;
    int extra;
    int extraBits;
};

struct DistCodeResult {
    int code;
    int extra;
    int extraBits;
};

// Length code lookup (0-258)
inline LenCodeResult getLenCode(int length) {
    // Build lookup table on first call (lazy static initialization)
    static const auto lookup = []() {
        std::array<LenCodeResult, MAX_MATCH + 1> table{};
        for (int len = 0; len <= MAX_MATCH; ++len) {
            if (len < MIN_MATCH) {
                table[len] = {0, 0, 0};
            } else {
                for (const auto& entry : LEN_CODES) {
                    if (len >= entry.min && len <= entry.max) {
                        table[len] = {entry.code, len - entry.min, entry.extra};
                        break;
                    }
                }
            }
        }
        return table;
    }();

    if (length >= 0 && length <= MAX_MATCH) {
        return lookup[length];
    }
    // Fallback for out of range
    const auto& last = LEN_CODES.back();
    return {last.code, last.max - last.min, last.extra};
}

// Distance code lookup
inline DistCodeResult getDistCode(int distance) {
    // REFUSE, never rewrite. This used to read
    //     if (distance <= 0) distance = 1;
    //     if (distance > 2097152) distance = 2097152;
    // which silently substituted a DIFFERENT distance and produced a stream
    // that decodes to the wrong bytes. A distance outside the DIST_CODES table
    // is an encoder bug (see the BLOCK-FORMAT DISTANCE GATE above): the only
    // honest answer is to fail loudly. The static_assert on the quality table
    // makes this unreachable through the public API.
    if (distance <= 0 || distance > JOINT_TAG_MAX_DISTANCE) {
        throw std::runtime_error(
            "BOOM LZ: match distance " + std::to_string(distance) +
            " is outside the DIST_CODES table (1.." +
            std::to_string(JOINT_TAG_MAX_DISTANCE) + ")");
    }

    // For common distances <= 4096, use direct lookup
    static const auto smallLookup = []() {
        std::array<DistCodeResult, 4097> table{};
        for (int dist = 0; dist <= 4096; ++dist) {
            if (dist == 0) {
                table[dist] = {0, 0, 0};
            } else {
                for (const auto& entry : DIST_CODES) {
                    if (dist >= entry.min && dist <= entry.max) {
                        table[dist] = {entry.code, dist - entry.min, entry.extra};
                        break;
                    }
                }
            }
        }
        return table;
    }();

    if (distance > 0 && distance <= 4096) {
        return smallLookup[distance];
    }

    // Binary search for large distances
    for (const auto& entry : DIST_CODES) {
        if (distance >= entry.min && distance <= entry.max) {
            return {entry.code, distance - entry.min, entry.extra};
        }
    }

    // Unreachable: DIST_CODES covers 1..JOINT_TAG_MAX_DISTANCE contiguously and
    // anything outside that was refused above. The old code returned the last
    // slot with a bogus `extra` here, which is the same silent-rewrite defect.
    throw std::runtime_error("BOOM LZ: DIST_CODES table has a hole at distance " +
                             std::to_string(distance));
}

// isIdent lookup table
inline const std::array<uint8_t, 256>& getIsIdentLookup() {
    static const auto lookup = []() {
        std::array<uint8_t, 256> table{};
        for (int i = 0; i < 256; ++i) {
            table[i] = ((i >= 'a' && i <= 'z') ||
                       (i >= 'A' && i <= 'Z') ||
                       (i >= '0' && i <= '9') ||
                       i == '_' || i == '-') ? 1 : 0;
        }
        return table;
    }();
    return lookup;
}

// 8-context lookup table
inline const std::array<uint8_t, 256>& getContext8Lookup() {
    static const auto lookup = []() {
        std::array<uint8_t, 256> table{};
        for (int i = 0; i < 256; ++i) {
            if (i >= 'a' && i <= 'z') table[i] = 0;       // lowercase
            else if (i >= 'A' && i <= 'Z') table[i] = 1;  // uppercase
            else if (i >= '0' && i <= '9') table[i] = 2;  // digit
            else if (i == ' ' || i == '\t' || i == '\n' || i == '\r') table[i] = 3; // whitespace
            else if (i == '{' || i == '}' || i == '[' || i == ']' ||
                     i == '(' || i == ')' || i == ';' || i == ':' ||
                     i == ',') table[i] = 4;              // structural
            else if (i == '+' || i == '-' || i == '*' || i == '/' ||
                     i == '=' || i == '!' || i == '<' || i == '>' ||
                     i == '&' || i == '|' || i == '%' || i == '^' ||
                     i == '~' || i == '@' || i == '#' || i == '$') table[i] = 5; // operators
            else if (i == '"' || i == '\'') table[i] = 6; // quotes
            else table[i] = 7;                            // other
        }
        return table;
    }();
    return lookup;
}

inline int getLitContext(uint8_t prevByte) {
    return getIsIdentLookup()[prevByte] == 1 ? 0 : 1;
}

inline int getLitContext8(uint8_t prevByte) {
    return getContext8Lookup()[prevByte];
}

// =============================================================================
// MATCH CANDIDATE
// =============================================================================

struct MatchCandidate {
    int length;
    int distance;
    int repIdx;  // -1 for explicit, 0-2 for rep
};

// =============================================================================
// LZ TOKEN
// =============================================================================

struct LZToken {
    enum class Type { Literal, Match };
    Type type;
    uint8_t byte;      // For literal
    int length;        // For match
    int distance;      // For match
    int repIdx;        // For match: -1=explicit, 0-2=rep
    uint8_t prevByte;  // For literal context
};

// =============================================================================
// HASH FUNCTION
// =============================================================================

inline int hash4(const uint8_t* data, size_t pos, size_t len) {
    if (pos + 4 > len) return 0;
    int h = data[pos];
    h = ((h << 5) ^ data[pos + 1]) & HASH_MASK;
    h = ((h << 5) ^ data[pos + 2]) & HASH_MASK;
    h = ((h << 5) ^ data[pos + 3]) & HASH_MASK;
    return h;
}

// =============================================================================
// MATCH LENGTH (Phase 3.2 - Word-at-a-time comparison)
// =============================================================================

// Match length using 8-byte comparison for speed (Phase 3.2 optimization)
inline int matchLength(const uint8_t* data, size_t pos1, size_t pos2, int maxLen, size_t dataLen) {
    int len = 0;
    int limit = std::min(maxLen, static_cast<int>(dataLen - std::max(pos1, pos2)));

    // Compare 8 bytes at a time using uint64_t (Phase 3.2 optimization)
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
// COST ESTIMATION
// =============================================================================

inline int estimateMatchCost(int length, int distance, int repIdx) {
    auto lenInfo = getLenCode(length);
    int cost = 6 + lenInfo.extraBits;  // Joint tag + length extra

    if (repIdx < 0) {
        auto distInfo = getDistCode(distance);
        cost += 4 + distInfo.extraBits;
    }
    return cost;
}

// =============================================================================
// MATCH FINDER
// =============================================================================

inline MatchCandidate* findBestMatch(
    const uint8_t* data,
    size_t dataLen,
    size_t pos,
    std::vector<int32_t>& hashHead,
    std::vector<int32_t>& hashPrev,
    const std::array<int, 3>& repDists,
    int windowSize,
    int hashChainLen,
    MatchCandidate& result
) {
    if (pos + MIN_MATCH > dataLen) return nullptr;

    size_t minPos = pos > static_cast<size_t>(windowSize) ? pos - windowSize : 0;
    int bestLen = MIN_MATCH - 1;
    int bestDist = 0;
    int bestRepIdx = -1;
    double bestCost = std::numeric_limits<double>::infinity();

    // Check rep distances (they're cheap)
    for (int ri = 0; ri < 3; ++ri) {
        int rep = repDists[ri];
        if (rep > 0 && pos >= static_cast<size_t>(rep)) {
            // Skip duplicate reps
            bool duplicate = false;
            for (int j = 0; j < ri; ++j) {
                if (rep == repDists[j]) { duplicate = true; break; }
            }
            if (duplicate) continue;

            int len = matchLength(data, pos - rep, pos, MAX_MATCH, dataLen);
            if (len >= MIN_MATCH) {
                double cost = static_cast<double>(estimateMatchCost(len, rep, ri)) / len;
                if (len > bestLen || (len == bestLen && cost < bestCost)) {
                    bestLen = len;
                    bestDist = rep;
                    bestRepIdx = ri;
                    bestCost = cost;
                }
            }
        }
    }

    // Search hash chain
    int h = hash4(data, pos, dataLen);
    int matchPos = hashHead[h];
    int chainLen = 0;

    while (matchPos >= static_cast<int>(minPos) && chainLen < hashChainLen) {
        if (matchPos < static_cast<int>(pos)) {  // strictly past: see findBestMatchOptimized
            int dist = static_cast<int>(pos) - matchPos;
            if (data[matchPos] == data[pos] &&
                data[matchPos + MIN_MATCH - 1] == data[pos + MIN_MATCH - 1]) {
                int len = matchLength(data, matchPos, pos, MAX_MATCH, dataLen);
                if (len >= MIN_MATCH) {
                    double cost = static_cast<double>(estimateMatchCost(len, dist, -1)) / len;
                    if (len > bestLen || (len == bestLen && cost < bestCost)) {
                        bestLen = len;
                        bestDist = dist;
                        bestRepIdx = -1;
                        bestCost = cost;
                    }
                }
            }
        }
        matchPos = hashPrev[matchPos];
        ++chainLen;
    }

    if (bestLen >= MIN_MATCH) {
        result = {bestLen, bestDist, bestRepIdx};
        return &result;
    }
    return nullptr;
}

// =============================================================================
// GREEDY TOKENIZER (Quality 1-2)
// =============================================================================

// Phase 3.3, 3.4: Optimized greedy tokenizer with unrolled rep checking and FAST_BYTES
inline std::vector<LZToken> lzTokenizeGreedy(
    const uint8_t* data,
    size_t dataLen,
    int windowSize,
    int hashChainLen,
    int fastBytes
) {
    if (dataLen == 0) return {};

    std::vector<LZToken> tokens;
    tokens.reserve(dataLen / 2);  // Rough estimate

    std::vector<int32_t> hashHead(HASH_SIZE, -1);
    std::vector<int32_t> hashPrev(dataLen, -1);  // Must init to -1 to terminate hash chains

    std::array<int, 3> repDists = {1, 1, 1};
    size_t pos = 0;
    uint8_t prevByte = 0;

    // Use FAST_BYTES_THRESHOLD if config fastBytes is smaller
    const int effectiveFastBytes = std::max(fastBytes, FAST_BYTES_THRESHOLD);

    while (pos < dataLen) {
        if (pos + 4 <= dataLen) {
            int h = hash4(data, pos, dataLen);
            hashPrev[pos] = hashHead[h];
            hashHead[h] = static_cast<int>(pos);
        }

        int bestLen = 0, bestDist = 0, bestRepIdx = -1;
        size_t minPos = pos > static_cast<size_t>(windowSize) ? pos - windowSize : 0;

        // Phase 3.4: Unrolled rep distance checking (check rep0/rep1/rep2 separately)
        // rep0 is most common (50-70% of rep matches), check first with first/last byte filter
        if (repDists[0] > 0 && pos >= static_cast<size_t>(repDists[0])) {
            size_t repPos = pos - repDists[0];
            // First/last byte filter before full comparison
            if (data[repPos] == data[pos] &&
                (pos + MIN_MATCH > dataLen || data[repPos + MIN_MATCH - 1] == data[pos + MIN_MATCH - 1])) {
                int len = matchLength(data, repPos, pos, MAX_MATCH, dataLen);
                if (len >= MIN_MATCH) {
                    bestLen = len;
                    bestDist = repDists[0];
                    bestRepIdx = 0;
                }
            }
        }

        // Check rep1 only if rep0 didn't give FAST_BYTES
        if (bestLen < effectiveFastBytes && repDists[1] > 0 &&
            repDists[1] != repDists[0] && pos >= static_cast<size_t>(repDists[1])) {
            size_t repPos = pos - repDists[1];
            if (data[repPos] == data[pos] &&
                (pos + MIN_MATCH > dataLen || data[repPos + MIN_MATCH - 1] == data[pos + MIN_MATCH - 1])) {
                int len = matchLength(data, repPos, pos, MAX_MATCH, dataLen);
                if (len >= MIN_MATCH && len > bestLen) {
                    bestLen = len;
                    bestDist = repDists[1];
                    bestRepIdx = 1;
                }
            }
        }

        // Check rep2 only if rep0/rep1 didn't give FAST_BYTES
        if (bestLen < effectiveFastBytes && repDists[2] > 0 &&
            repDists[2] != repDists[0] && repDists[2] != repDists[1] &&
            pos >= static_cast<size_t>(repDists[2])) {
            size_t repPos = pos - repDists[2];
            if (data[repPos] == data[pos] &&
                (pos + MIN_MATCH > dataLen || data[repPos + MIN_MATCH - 1] == data[pos + MIN_MATCH - 1])) {
                int len = matchLength(data, repPos, pos, MAX_MATCH, dataLen);
                if (len >= MIN_MATCH && len > bestLen) {
                    bestLen = len;
                    bestDist = repDists[2];
                    bestRepIdx = 2;
                }
            }
        }

        // Phase 3.3: FAST_BYTES early exit - skip hash chain if we already have long match
        if (bestLen < effectiveFastBytes && pos + MIN_MATCH <= dataLen) {
            int h = hash4(data, pos, dataLen);
            int matchPos = hashHead[h];
            int chainLen = 0;

            while (matchPos >= static_cast<int>(minPos) &&
                   chainLen < hashChainLen &&
                   bestLen < effectiveFastBytes) {  // Early exit when FAST_BYTES reached
                if (matchPos < static_cast<int>(pos)) {  // strictly past: see findBestMatchOptimized
                    int dist = static_cast<int>(pos) - matchPos;
                    // First/last byte filter before full comparison
                    if (data[matchPos] == data[pos] &&
                        data[matchPos + MIN_MATCH - 1] == data[pos + MIN_MATCH - 1]) {
                        int len = matchLength(data, matchPos, pos, MAX_MATCH, dataLen);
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

        if (bestLen < MIN_MATCH) {
            tokens.push_back({LZToken::Type::Literal, data[pos], 0, 0, -1, prevByte});
            prevByte = data[pos];
            ++pos;
            continue;
        }

        // Skip invalid matches (defensive coding)
        if (bestDist <= 0) {
            tokens.push_back({LZToken::Type::Literal, data[pos], 0, 0, -1, prevByte});
            prevByte = data[pos];
            ++pos;
            continue;
        }

        tokens.push_back({LZToken::Type::Match, 0, bestLen, bestDist, bestRepIdx, 0});

        // Update rep distances
        if (bestRepIdx == -1) {
            repDists[2] = repDists[1];
            repDists[1] = repDists[0];
            repDists[0] = bestDist;
        } else if (bestRepIdx > 0) {
            int usedDist = repDists[bestRepIdx];
            for (int i = bestRepIdx; i > 0; --i) {
                repDists[i] = repDists[i - 1];
            }
            repDists[0] = usedDist;
        }

        // Update hash for skipped positions
        for (int i = 1; i < bestLen && pos + i + 4 <= dataLen; ++i) {
            int hh = hash4(data, pos + i, dataLen);
            hashPrev[pos + i] = hashHead[hh];
            hashHead[hh] = static_cast<int>(pos + i);
        }

        prevByte = data[pos + bestLen - 1];
        pos += bestLen;
    }

    return tokens;
}

// =============================================================================
// OPTIMIZED MATCH FINDER (Phase 3.3, 3.4)
// =============================================================================

// Phase 3.4: Optimized inline match finder with unrolled rep checking
// Must be defined before lazy-1 and lazy-2 tokenizers that use it
inline bool findBestMatchOptimized(
    const uint8_t* data,
    size_t dataLen,
    size_t pos,
    std::vector<int32_t>& hashHead,
    std::vector<int32_t>& hashPrev,
    const std::array<int, 3>& repDists,
    int windowSize,
    int hashChainLen,
    MatchCandidate& result
) {
    if (pos + MIN_MATCH > dataLen) return false;

    size_t minPos = pos > static_cast<size_t>(windowSize) ? pos - windowSize : 0;
    int bestLen = MIN_MATCH - 1;
    int bestDist = 0;
    int bestRepIdx = -1;

    // Phase 3.4: Unrolled rep distance checking with first/last byte filter
    // rep0 check (most common, 50-70% of rep matches)
    if (repDists[0] > 0 && pos >= static_cast<size_t>(repDists[0])) {
        size_t repPos = pos - repDists[0];
        if (data[repPos] == data[pos] &&
            (pos + MIN_MATCH > dataLen || data[repPos + MIN_MATCH - 1] == data[pos + MIN_MATCH - 1])) {
            int len = matchLength(data, repPos, pos, MAX_MATCH, dataLen);
            if (len >= MIN_MATCH) {
                bestLen = len;
                bestDist = repDists[0];
                bestRepIdx = 0;
            }
        }
    }

    // rep1 check - only if rep0 didn't give FAST_BYTES
    if (bestLen < FAST_BYTES_THRESHOLD && repDists[1] > 0 &&
        repDists[1] != repDists[0] && pos >= static_cast<size_t>(repDists[1])) {
        size_t repPos = pos - repDists[1];
        if (data[repPos] == data[pos] &&
            (pos + MIN_MATCH > dataLen || data[repPos + MIN_MATCH - 1] == data[pos + MIN_MATCH - 1])) {
            int len = matchLength(data, repPos, pos, MAX_MATCH, dataLen);
            if (len >= MIN_MATCH && len > bestLen) {
                bestLen = len;
                bestDist = repDists[1];
                bestRepIdx = 1;
            }
        }
    }

    // rep2 check - only if rep0/rep1 didn't give FAST_BYTES
    if (bestLen < FAST_BYTES_THRESHOLD && repDists[2] > 0 &&
        repDists[2] != repDists[0] && repDists[2] != repDists[1] &&
        pos >= static_cast<size_t>(repDists[2])) {
        size_t repPos = pos - repDists[2];
        if (data[repPos] == data[pos] &&
            (pos + MIN_MATCH > dataLen || data[repPos + MIN_MATCH - 1] == data[pos + MIN_MATCH - 1])) {
            int len = matchLength(data, repPos, pos, MAX_MATCH, dataLen);
            if (len >= MIN_MATCH && len > bestLen) {
                bestLen = len;
                bestDist = repDists[2];
                bestRepIdx = 2;
            }
        }
    }

    // Phase 3.3: FAST_BYTES early exit - skip hash chain if we have long match
    if (bestLen < FAST_BYTES_THRESHOLD) {
        int h = hash4(data, pos, dataLen);
        int matchPos = hashHead[h];
        int chainLen = 0;

        while (matchPos >= static_cast<int>(minPos) &&
               chainLen < hashChainLen &&
               bestLen < FAST_BYTES_THRESHOLD) {  // Early exit when FAST_BYTES reached
            // STRICTLY in the past. The lazy tokenizers insert pos+1 / pos+2
            // into the chain while looking ahead, and then re-insert pos+1 on
            // the next iteration, which links hashPrev[pos+1] -> pos+2: a
            // FUTURE position. `!= pos` let that through as distance -1, and
            // Lazy2's fast-exit path emitted it (2026-11-16, 12 real web-top5000
            // inputs refused). JS (byte-lz-v2.ts findBestMatch) and Rust
            // (lz.rs find_best_match) already test `< pos`.
            if (matchPos < static_cast<int>(pos)) {
                int dist = static_cast<int>(pos) - matchPos;
                // First/last byte filter
                if (data[matchPos] == data[pos] &&
                    data[matchPos + MIN_MATCH - 1] == data[pos + MIN_MATCH - 1]) {
                    int len = matchLength(data, matchPos, pos, MAX_MATCH, dataLen);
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

    if (bestLen >= MIN_MATCH) {
        result = {bestLen, bestDist, bestRepIdx};
        return true;
    }
    return false;
}

// =============================================================================
// LAZY-1 TOKENIZER (Quality 3-4) - Phase 3.3, 3.4 optimizations
// =============================================================================

inline std::vector<LZToken> lzTokenizeLazy1(
    const uint8_t* data,
    size_t dataLen,
    int windowSize,
    int hashChainLen,
    int fastBytes
) {
    if (dataLen == 0) return {};

    std::vector<LZToken> tokens;
    tokens.reserve(dataLen / 2);

    std::vector<int32_t> hashHead(HASH_SIZE, -1);
    std::vector<int32_t> hashPrev(dataLen, -1);  // Must init to -1 to terminate hash chains

    std::array<int, 3> repDists = {1, 1, 1};
    size_t pos = 0;
    uint8_t prevByte = 0;

    // Use FAST_BYTES_THRESHOLD if config fastBytes is smaller
    const int effectiveFastBytes = std::max(fastBytes, FAST_BYTES_THRESHOLD);

    while (pos < dataLen) {
        if (pos + 4 <= dataLen) {
            int h = hash4(data, pos, dataLen);
            hashPrev[pos] = hashHead[h];
            hashHead[h] = static_cast<int>(pos);
        }

        MatchCandidate match0;
        // Use optimized match finder with Phase 3.3/3.4 optimizations
        if (!findBestMatchOptimized(data, dataLen, pos, hashHead, hashPrev,
                                    repDists, windowSize, hashChainLen, match0)) {
            tokens.push_back({LZToken::Type::Literal, data[pos], 0, 0, -1, prevByte});
            prevByte = data[pos];
            ++pos;
            continue;
        }

        // Phase 3.3: Fast exit for long matches (skip lazy evaluation)
        if (match0.length >= effectiveFastBytes && match0.distance > 0) {
            tokens.push_back({LZToken::Type::Match, 0, match0.length, match0.distance, match0.repIdx, 0});

            if (match0.repIdx == -1) {
                repDists[2] = repDists[1];
                repDists[1] = repDists[0];
                repDists[0] = match0.distance;
            } else if (match0.repIdx > 0) {
                int usedDist = repDists[match0.repIdx];
                for (int i = match0.repIdx; i > 0; --i) {
                    repDists[i] = repDists[i - 1];
                }
                repDists[0] = usedDist;
            }

            // Update hash for all skipped positions
            for (int i = 1; i < match0.length && pos + i + 4 <= dataLen; ++i) {
                int hh = hash4(data, pos + i, dataLen);
                hashPrev[pos + i] = hashHead[hh];
                hashHead[hh] = static_cast<int>(pos + i);
            }

            prevByte = data[pos + match0.length - 1];
            pos += match0.length;
            continue;
        }

        // Lazy-1: check pos+1
        if (pos + 1 < dataLen && pos + 5 <= dataLen) {
            int h1 = hash4(data, pos + 1, dataLen);
            hashPrev[pos + 1] = hashHead[h1];
            hashHead[h1] = static_cast<int>(pos + 1);

            MatchCandidate match1;
            if (findBestMatchOptimized(data, dataLen, pos + 1, hashHead, hashPrev,
                                       repDists, windowSize, hashChainLen, match1)) {
                if (match1.length > match0.length + 1) {
                    tokens.push_back({LZToken::Type::Literal, data[pos], 0, 0, -1, prevByte});
                    prevByte = data[pos];
                    ++pos;
                    continue;
                }
            }
        }

        // Skip invalid matches (defensive coding)
        if (match0.distance <= 0) {
            tokens.push_back({LZToken::Type::Literal, data[pos], 0, 0, -1, prevByte});
            prevByte = data[pos];
            ++pos;
            continue;
        }

        // Emit match
        tokens.push_back({LZToken::Type::Match, 0, match0.length, match0.distance, match0.repIdx, 0});

        if (match0.repIdx == -1) {
            repDists[2] = repDists[1];
            repDists[1] = repDists[0];
            repDists[0] = match0.distance;
        } else if (match0.repIdx > 0) {
            int usedDist = repDists[match0.repIdx];
            for (int i = match0.repIdx; i > 0; --i) {
                repDists[i] = repDists[i - 1];
            }
            repDists[0] = usedDist;
        }

        for (int i = 1; i < match0.length && pos + i + 4 <= dataLen; ++i) {
            int hh = hash4(data, pos + i, dataLen);
            hashPrev[pos + i] = hashHead[hh];
            hashHead[hh] = static_cast<int>(pos + i);
        }

        prevByte = data[pos + match0.length - 1];
        pos += match0.length;
    }

    return tokens;
}

// =============================================================================
// LAZY-2 TOKENIZER (Quality 5-8) - Phase 3.3, 3.4 optimizations
// =============================================================================

inline std::vector<LZToken> lzTokenizeLazy2(
    const uint8_t* data,
    size_t dataLen,
    int windowSize,
    int hashChainLen
) {
    if (dataLen == 0) return {};

    std::vector<LZToken> tokens;
    tokens.reserve(dataLen / 2);

    std::vector<int32_t> hashHead(HASH_SIZE, -1);
    std::vector<int32_t> hashPrev(dataLen, -1);  // Must init to -1 to terminate hash chains

    std::array<int, 3> repDists = {1, 1, 1};
    size_t pos = 0;
    uint8_t prevByte = 0;

    while (pos < dataLen) {
        if (pos + 4 <= dataLen) {
            int h = hash4(data, pos, dataLen);
            hashPrev[pos] = hashHead[h];
            hashHead[h] = static_cast<int>(pos);
        }

        MatchCandidate match0;
        if (!findBestMatchOptimized(data, dataLen, pos, hashHead, hashPrev,
                                    repDists, windowSize, hashChainLen, match0)) {
            tokens.push_back({LZToken::Type::Literal, data[pos], 0, 0, -1, prevByte});
            prevByte = data[pos];
            ++pos;
            continue;
        }

        // Phase 3.3: Skip lazy evaluation for very long matches
        if (match0.length >= FAST_BYTES_THRESHOLD) {
            // Fast exit - emit match immediately
            tokens.push_back({LZToken::Type::Match, 0, match0.length, match0.distance, match0.repIdx, 0});

            if (match0.repIdx == -1) {
                repDists[2] = repDists[1];
                repDists[1] = repDists[0];
                repDists[0] = match0.distance;
            } else if (match0.repIdx > 0) {
                int usedDist = repDists[match0.repIdx];
                for (int i = match0.repIdx; i > 0; --i) {
                    repDists[i] = repDists[i - 1];
                }
                repDists[0] = usedDist;
            }

            for (int i = 1; i < match0.length && pos + i + 4 <= dataLen; ++i) {
                int hh = hash4(data, pos + i, dataLen);
                hashPrev[pos + i] = hashHead[hh];
                hashHead[hh] = static_cast<int>(pos + i);
            }

            prevByte = data[pos + match0.length - 1];
            pos += match0.length;
            continue;
        }

        // Lazy-1: check pos+1
        if (pos + 1 < dataLen && pos + 5 <= dataLen) {
            int h1 = hash4(data, pos + 1, dataLen);
            hashPrev[pos + 1] = hashHead[h1];
            hashHead[h1] = static_cast<int>(pos + 1);

            MatchCandidate match1;
            if (findBestMatchOptimized(data, dataLen, pos + 1, hashHead, hashPrev,
                                       repDists, windowSize, hashChainLen, match1)) {
                if (match1.length > match0.length + 1) {
                    tokens.push_back({LZToken::Type::Literal, data[pos], 0, 0, -1, prevByte});
                    prevByte = data[pos];
                    ++pos;
                    continue;
                }
            }

            // Lazy-2: check pos+2
            if (pos + 2 < dataLen && pos + 6 <= dataLen) {
                int h2 = hash4(data, pos + 2, dataLen);
                hashPrev[pos + 2] = hashHead[h2];
                hashHead[h2] = static_cast<int>(pos + 2);

                MatchCandidate match2;
                if (findBestMatchOptimized(data, dataLen, pos + 2, hashHead, hashPrev,
                                           repDists, windowSize, hashChainLen, match2)) {
                    if (match2.length > match0.length + 2) {
                        tokens.push_back({LZToken::Type::Literal, data[pos], 0, 0, -1, prevByte});
                        prevByte = data[pos];
                        ++pos;
                        continue;
                    }
                }
            }
        }

        // Skip invalid matches (defensive coding)
        if (match0.distance <= 0) {
            tokens.push_back({LZToken::Type::Literal, data[pos], 0, 0, -1, prevByte});
            prevByte = data[pos];
            ++pos;
            continue;
        }

        // Emit match
        tokens.push_back({LZToken::Type::Match, 0, match0.length, match0.distance, match0.repIdx, 0});

        if (match0.repIdx == -1) {
            repDists[2] = repDists[1];
            repDists[1] = repDists[0];
            repDists[0] = match0.distance;
        } else if (match0.repIdx > 0) {
            int usedDist = repDists[match0.repIdx];
            for (int i = match0.repIdx; i > 0; --i) {
                repDists[i] = repDists[i - 1];
            }
            repDists[0] = usedDist;
        }

        for (int i = 1; i < match0.length && pos + i + 4 <= dataLen; ++i) {
            int hh = hash4(data, pos + i, dataLen);
            hashPrev[pos + i] = hashHead[hh];
            hashHead[hh] = static_cast<int>(pos + i);
        }

        prevByte = data[pos + match0.length - 1];
        pos += match0.length;
    }

    return tokens;
}

// =============================================================================
// TOKENIZE WITH QUALITY
// =============================================================================

inline std::vector<LZToken> tokenize(
    const uint8_t* data,
    size_t dataLen,
    int quality = DEFAULT_QUALITY
) {
    const auto& config = getQualityConfig(quality);

    switch (config.parser) {
        case ParserType::Greedy:
            return lzTokenizeGreedy(data, dataLen, config.windowSize,
                                    config.hashChainLen, config.fastBytes);
        case ParserType::Lazy1:
            return lzTokenizeLazy1(data, dataLen, config.windowSize,
                                   config.hashChainLen, config.fastBytes);
        case ParserType::Lazy2:
        case ParserType::Hybrid:  // TODO: Implement hybrid
        case ParserType::Optimal: // TODO: Implement optimal
        default:
            return lzTokenizeLazy2(data, dataLen, config.windowSize,
                                   config.hashChainLen);
    }
}

// =============================================================================
// rANS ENTROPY CODING (Asymmetric Numeral Systems)
// =============================================================================
// rANS provides better compression than Huffman by encoding at fractional bits.
// Matches the TypeScript implementation in src/byte-lz-v2.ts

constexpr uint32_t RANS_L = 1 << 23;
constexpr int RANS_SCALE_BITS = 12;
constexpr uint32_t RANS_SCALE = 1 << RANS_SCALE_BITS;

struct FreqTable {
    std::vector<uint16_t> freqs;
    std::vector<uint32_t> cumFreqs;
    std::vector<uint32_t> reciprocals;  // Precomputed reciprocals for division-free encoding
    uint32_t total;
};

// Compute reciprocal for division-free rANS encoding
// Uses the formula: q = (x * reciprocal) >> 32 to approximate x / freq
// We use floor(2^32 / freq) and handle the potential off-by-one in encode()
inline uint32_t computeReciprocal(uint16_t freq) {
    if (freq == 0) return 0;
    if (freq == 1) return UINT32_MAX;  // Special case to avoid issues
    // We compute floor(2^32 / freq)
    // This allows: x / freq ≈ (uint64_t(x) * reciprocal) >> 32 (with adjustment)
    return static_cast<uint32_t>((UINT64_C(1) << 32) / freq);
}

// Build frequency table with scaling to RANS_SCALE
inline FreqTable buildFreqTable(const std::vector<int>& counts, int smooth = 1) {
    size_t n = counts.size();
    FreqTable table;
    table.freqs.resize(n);
    table.cumFreqs.resize(n + 1);
    table.reciprocals.resize(n);

    // Add smoothing and compute total
    uint32_t total = 0;
    for (size_t i = 0; i < n; ++i) {
        table.freqs[i] = static_cast<uint16_t>((counts[i] >= 0 ? counts[i] : 0) + smooth);
        total += table.freqs[i];
    }

    // Scale to RANS_SCALE
    uint32_t scaledTotal = 0;
    for (size_t i = 0; i < n; ++i) {
        table.freqs[i] = static_cast<uint16_t>(
            std::max(1u, (table.freqs[i] * RANS_SCALE) / total));
        scaledTotal += table.freqs[i];
    }

    // Adjust to exactly match RANS_SCALE
    // IMPORTANT: Never decrement a frequency below 1 to avoid rANS divide-by-zero
    while (scaledTotal > RANS_SCALE) {
        size_t maxIdx = 0;
        for (size_t i = 1; i < n; ++i) {
            if (table.freqs[i] > table.freqs[maxIdx]) maxIdx = i;
        }
        // Only decrement if freq > 1 to avoid creating zero frequencies
        if (table.freqs[maxIdx] > 1) {
            table.freqs[maxIdx]--;
            scaledTotal--;
        } else {
            // Can't reduce further without creating zero frequencies
            break;
        }
    }
    while (scaledTotal < RANS_SCALE) {
        size_t minIdx = 0;
        for (size_t i = 1; i < n; ++i) {
            if (table.freqs[i] < table.freqs[minIdx]) minIdx = i;
        }
        table.freqs[minIdx]++;
        scaledTotal++;
    }

    // Build cumulative frequencies
    table.cumFreqs[0] = 0;
    for (size_t i = 0; i < n; ++i) {
        table.cumFreqs[i + 1] = table.cumFreqs[i] + table.freqs[i];
    }

    // Precompute reciprocals for division-free encoding
    for (size_t i = 0; i < n; ++i) {
        table.reciprocals[i] = computeReciprocal(table.freqs[i]);
    }

    table.total = RANS_SCALE;
    return table;
}

// rANS Encoder (8-bit normalization to match Rust/JS implementations)
// Optimized with division-free encoding using precomputed reciprocals
class RANSEncoder {
private:
    uint32_t state_ = RANS_L;
    std::vector<uint8_t> output_;

public:
    void encode(int symbol, const FreqTable& table) {
        uint16_t freq = table.freqs[symbol];
        uint32_t cumFreq = table.cumFreqs[symbol];
        uint32_t reciprocal = table.reciprocals[symbol];

        // Normalize: output 8-bit chunks while state is too high
        // With 8-bit output, state stays in [RANS_L, RANS_L * 256) after encoding
        uint32_t maxState = ((RANS_L >> RANS_SCALE_BITS) << 8) * freq;
        while (state_ >= maxState) {
            output_.push_back(static_cast<uint8_t>(state_ & 0xFF));
            state_ >>= 8;
        }

        // Division-free encoding using precomputed reciprocal:
        // q = state / freq ≈ (uint64_t(state) * reciprocal) >> 32
        // r = state % freq = state - q * freq
        uint32_t q, r;
        if (freq == 1) {
            // Special case: division by 1 is exact
            q = state_;
            r = 0;
        } else {
            q = static_cast<uint32_t>((static_cast<uint64_t>(state_) * reciprocal) >> 32);
            r = state_ - q * freq;

            // Handle potential off-by-one due to floor division in reciprocal
            // If r >= freq, we need to adjust q up by 1
            if (r >= freq) {
                q++;
                r -= freq;
            }
        }

        state_ = q * table.total + cumFreq + r;
    }

    std::vector<uint8_t> finish() {
        // Output final state as 4 bytes (little-endian)
        output_.push_back(static_cast<uint8_t>(state_ & 0xFF));
        output_.push_back(static_cast<uint8_t>((state_ >> 8) & 0xFF));
        output_.push_back(static_cast<uint8_t>((state_ >> 16) & 0xFF));
        output_.push_back(static_cast<uint8_t>((state_ >> 24) & 0xFF));
        return output_;
    }

    void reset() {
        state_ = RANS_L;
        output_.clear();
    }
};

// rANS Decoder (8-bit normalization to match Rust/JS implementations)
class RANSDecoder {
private:
    uint32_t state_;
    const uint8_t* data_;
    size_t pos_;

public:
    RANSDecoder(const uint8_t* data, size_t len)
        : data_(data), pos_(0) {
        // Read initial state (last 4 bytes, little-endian)
        if (len < 4) throw std::runtime_error("rANS data too short");
        pos_ = len - 4;
        state_ = static_cast<uint32_t>(data_[pos_]) |
                 (static_cast<uint32_t>(data_[pos_ + 1]) << 8) |
                 (static_cast<uint32_t>(data_[pos_ + 2]) << 16) |
                 (static_cast<uint32_t>(data_[pos_ + 3]) << 24);
    }

    int decode(const FreqTable& table) {
        // Find symbol by cumulative frequency
        uint32_t slot = state_ & (RANS_SCALE - 1);
        int symbol = 0;
        while (table.cumFreqs[symbol + 1] <= slot) {
            symbol++;
        }

        uint16_t freq = table.freqs[symbol];
        uint32_t cumFreq = table.cumFreqs[symbol];

        // Update state
        state_ = freq * (state_ >> RANS_SCALE_BITS) + slot - cumFreq;

        // Renormalize with 8-bit input (read backwards)
        while (state_ < RANS_L && pos_ >= 1) {
            pos_ -= 1;
            state_ = (state_ << 8) | static_cast<uint32_t>(data_[pos_]);
        }

        return symbol;
    }
};

// =============================================================================
// BIT WRITER (for extra bits in rANS encoding)
// =============================================================================

class BitWriter {
public:
    explicit BitWriter(size_t estimatedSize = 4096) {
        buffer_.reserve(estimatedSize);
    }

    void writeBits(uint32_t value, int numBits) {
        while (numBits > 0) {
            int write = std::min(numBits, 8 - bitPos_);
            uint32_t mask = (1u << write) - 1;
            currentByte_ |= ((value & mask) << bitPos_);
            value >>= write;
            numBits -= write;
            bitPos_ += write;

            if (bitPos_ == 8) {
                buffer_.push_back(static_cast<uint8_t>(currentByte_));
                currentByte_ = 0;
                bitPos_ = 0;
            }
        }
    }

    void writeCode(const struct HuffmanTable& table, int symbol);  // Forward declaration

    void flush() {
        if (bitPos_ > 0) {
            buffer_.push_back(static_cast<uint8_t>(currentByte_));
            currentByte_ = 0;
            bitPos_ = 0;
        }
    }

    const std::vector<uint8_t>& data() const { return buffer_; }
    std::vector<uint8_t>&& release() { flush(); return std::move(buffer_); }

private:
    std::vector<uint8_t> buffer_;
    uint32_t currentByte_ = 0;
    int bitPos_ = 0;
};

// =============================================================================
// rANS LZ ENCODER (New - better compression than Huffman)
// =============================================================================

// Encode with rANS entropy coding (matches JavaScript byte-lz-v2.ts)
inline std::vector<uint8_t> encodeLZWithRANS(
    const uint8_t* data,
    size_t dataLen,
    int quality = DEFAULT_QUALITY
) {
    if (dataLen == 0) {
        return {0x00};  // Empty block flag
    }

    // Tokenize
    auto tokens = tokenize(data, dataLen, quality);

    // Layer 2 of the block-format distance gate. Mirrors
    // src/byte-lz-v2.ts:3144-3145: measure the largest distance the tokenizer
    // actually produced, and only emit a block format that can express it.
    //
    // The C++ buffered encoder emits one format (simple rANS, marker 0x80,
    // DIST_CODES), so the selection collapses to a single branch — but the
    // CHECK is what matters: without it a window raised past the table's reach
    // would emit a distance the format cannot carry, which the old clamping
    // `getDistCode` turned into a stream that decodes to the wrong bytes
    // without erroring. `canUseV1Compat` / `canUseSimple` are computed so a
    // future second encoder selects exactly as JavaScript does.
    //
    // Scanned over EVERY match token, reps included, exactly as the JS gate
    // does. Rep distances are previously-emitted explicit distances so the
    // maximum is the same either way, but mirroring the JS loop removes the
    // need to re-derive that argument whenever this is read.
    int maxDist = 0;
    int minDist = 1;
    for (const auto& token : tokens) {
        if (token.type == LZToken::Type::Literal) continue;
        if (token.distance > maxDist) maxDist = token.distance;
        if (token.distance < minDist) minDist = token.distance;
    }
    // The gate is two-sided. Scanning only for `> max` let a distance of -1
    // pass this layer and surface as a getDistCode refusal deep in symbol
    // collection; a non-positive distance is a tokenizer bug and is named here.
    if (minDist < 1) {
        throw std::runtime_error(
            "BOOM LZ: tokenizer produced match distance " + std::to_string(minDist) +
            " (a match must reference an earlier byte)");
    }
    const bool canUseV1Compat = maxDist <= V1COMPAT_MAX_DISTANCE;
    const bool canUseSimple = maxDist <= SIMPLE_MAX_DISTANCE;
    (void)canUseV1Compat;  // no C++ V1Compat encoder yet
    (void)canUseSimple;    // no C++ Simple encoder yet
    if (maxDist > ENCODER_MAX_DISTANCE) {
        throw std::runtime_error(
            "BOOM LZ: tokenizer produced match distance " + std::to_string(maxDist) +
            " but the emitted block format reaches only " +
            std::to_string(ENCODER_MAX_DISTANCE));
    }

    // Collect symbols and count frequencies
    std::vector<int> tagFreqs(NUM_TAGS, 0);
    std::vector<int> litFreqs(256, 0);
    std::vector<int> distFreqs(NUM_DIST_CODES, 0);

    std::vector<int> tagSymbols;
    std::vector<int> litSymbols;
    std::vector<int> distSymbols;
    std::vector<std::pair<int, int>> extraBits;  // {value, numBits}

    for (const auto& token : tokens) {
        if (token.type == LZToken::Type::Literal) {
            tagSymbols.push_back(TAG_LIT);
            litSymbols.push_back(token.byte);
            ++tagFreqs[TAG_LIT];
            ++litFreqs[token.byte];
        } else {
            auto lenInfo = getLenCode(token.length);
            int tag;
            if (token.repIdx == 0) tag = TAG_MATCH_REP0_BASE + lenInfo.code;
            else if (token.repIdx == 1) tag = TAG_MATCH_REP1_BASE + lenInfo.code;
            else if (token.repIdx == 2) tag = TAG_MATCH_REP2_BASE + lenInfo.code;
            else tag = TAG_MATCH_EXPLICIT_BASE + lenInfo.code;

            tagSymbols.push_back(tag);
            ++tagFreqs[tag];

            if (lenInfo.extraBits > 0) {
                extraBits.push_back({lenInfo.extra, lenInfo.extraBits});
            }

            if (token.repIdx < 0) {
                auto distInfo = getDistCode(token.distance);
                distSymbols.push_back(distInfo.code);
                ++distFreqs[distInfo.code];
                if (distInfo.extraBits > 0) {
                    extraBits.push_back({distInfo.extra, distInfo.extraBits});
                }
            }
        }
    }

    // Build frequency tables
    auto tagTable = buildFreqTable(tagFreqs);
    auto litTable = buildFreqTable(litFreqs);
    auto distTable = buildFreqTable(distFreqs);

    // Encode with rANS (in reverse order)
    RANSEncoder tagEnc, litEnc, distEnc;

    for (int i = static_cast<int>(tagSymbols.size()) - 1; i >= 0; --i) {
        tagEnc.encode(tagSymbols[i], tagTable);
    }

    for (int i = static_cast<int>(litSymbols.size()) - 1; i >= 0; --i) {
        litEnc.encode(litSymbols[i], litTable);
    }

    for (int i = static_cast<int>(distSymbols.size()) - 1; i >= 0; --i) {
        distEnc.encode(distSymbols[i], distTable);
    }

    auto tagData = tagEnc.finish();
    auto litData = litEnc.finish();
    auto distData = distEnc.finish();

    // Build output
    std::vector<uint8_t> result;
    result.reserve(tagData.size() + litData.size() + distData.size() + 1000);

    // Flag byte: 0x80 = rANS encoding
    result.push_back(0x80);

    // Write symbol counts as varints
    auto writeVarint = [&result](size_t val) {
        while (val >= 128) {
            result.push_back(static_cast<uint8_t>((val & 0x7F) | 0x80));
            val >>= 7;
        }
        result.push_back(static_cast<uint8_t>(val));
    };

    writeVarint(tagSymbols.size());
    writeVarint(litSymbols.size());
    writeVarint(distSymbols.size());

    // Write frequency tables (scaled to RANS_SCALE) - LITTLE-ENDIAN to match JS
    for (size_t i = 0; i < NUM_TAGS; ++i) {
        result.push_back(tagTable.freqs[i] & 0xFF);        // Low byte first
        result.push_back((tagTable.freqs[i] >> 8) & 0xFF); // High byte second
    }
    for (size_t i = 0; i < 256; ++i) {
        result.push_back(litTable.freqs[i] & 0xFF);
        result.push_back((litTable.freqs[i] >> 8) & 0xFF);
    }
    for (size_t i = 0; i < NUM_DIST_CODES; ++i) {
        result.push_back(distTable.freqs[i] & 0xFF);        // Low byte first
        result.push_back((distTable.freqs[i] >> 8) & 0xFF); // High byte second
    }

    // Write rANS-encoded stream sizes
    writeVarint(tagData.size());
    writeVarint(litData.size());
    writeVarint(distData.size());

    // Write rANS-encoded streams
    result.insert(result.end(), tagData.begin(), tagData.end());
    result.insert(result.end(), litData.begin(), litData.end());
    result.insert(result.end(), distData.begin(), distData.end());

    // Write extra bits
    BitWriter extraWriter(extraBits.size() * 4);
    for (const auto& [value, numBits] : extraBits) {
        extraWriter.writeBits(value, numBits);
    }
    auto extraData = extraWriter.release();
    writeVarint(extraData.size());
    result.insert(result.end(), extraData.begin(), extraData.end());

    return result;
}

// =============================================================================
// HUFFMAN CODING (Legacy - kept for compatibility)
// =============================================================================

// Canonical Huffman code lengths for symbols
struct HuffmanTable {
    std::vector<uint8_t> lengths;   // Code lengths per symbol
    std::vector<uint16_t> codes;    // Actual codes per symbol
    int maxLen;
};

// Build canonical Huffman codes from code lengths
inline void buildCanonicalCodes(HuffmanTable& table) {
    int numSymbols = static_cast<int>(table.lengths.size());
    table.codes.resize(numSymbols, 0);

    // Count symbols at each code length
    std::array<int, 17> blCount{};  // Max 16-bit codes
    for (int i = 0; i < numSymbols; ++i) {
        if (table.lengths[i] > 0 && table.lengths[i] <= 16) {
            ++blCount[table.lengths[i]];
        }
    }

    // Find starting code for each length
    std::array<uint16_t, 17> nextCode{};
    uint16_t code = 0;
    table.maxLen = 0;
    for (int len = 1; len <= 16; ++len) {
        code = (code + blCount[len - 1]) << 1;
        nextCode[len] = code;
        if (blCount[len] > 0) {
            table.maxLen = len;
        }
    }

    // Assign codes to symbols
    for (int i = 0; i < numSymbols; ++i) {
        int len = table.lengths[i];
        if (len > 0 && len <= 16) {
            table.codes[i] = nextCode[len]++;
        }
    }
}

// Build Huffman table from symbol frequencies
inline HuffmanTable buildHuffmanTable(const std::vector<int>& freqs, int maxCodeLen = 15) {
    int n = static_cast<int>(freqs.size());
    HuffmanTable table;
    table.lengths.resize(n, 0);

    // Count non-zero frequencies
    int nonZero = 0;
    for (int i = 0; i < n; ++i) {
        if (freqs[i] > 0) ++nonZero;
    }

    if (nonZero == 0) {
        // All zero - give first symbol length 1
        table.lengths[0] = 1;
    } else if (nonZero == 1) {
        // Single symbol - give it length 1
        for (int i = 0; i < n; ++i) {
            if (freqs[i] > 0) {
                table.lengths[i] = 1;
                break;
            }
        }
    } else {
        // Package-merge algorithm (simplified)
        // For now, use length-limited heuristic
        std::vector<std::pair<int, int>> sorted;
        for (int i = 0; i < n; ++i) {
            if (freqs[i] > 0) {
                sorted.push_back({freqs[i], i});
            }
        }
        std::sort(sorted.begin(), sorted.end(), std::greater<>());

        // Assign increasing lengths to less frequent symbols
        int len = 1;
        int remaining = 2;  // Kraft inequality
        for (size_t i = 0; i < sorted.size(); ++i) {
            while (remaining == 0 && len < maxCodeLen) {
                ++len;
                remaining = 1 << (maxCodeLen - len);
            }
            table.lengths[sorted[i].second] = len;
            --remaining;
        }
    }

    buildCanonicalCodes(table);
    return table;
}

// =============================================================================
// BIT WRITER - writeCode implementation
// =============================================================================

inline void BitWriter::writeCode(const HuffmanTable& table, int symbol) {
    if (symbol >= 0 && symbol < static_cast<int>(table.codes.size())) {
        // Write bits in reverse order for canonical Huffman
        int len = table.lengths[symbol];
        uint16_t code = table.codes[symbol];
        for (int i = len - 1; i >= 0; --i) {
            writeBits((code >> i) & 1, 1);
        }
    }
}

// =============================================================================
// LZ ENCODER
// =============================================================================

// Block format:
// - 1 byte: flags (bit 0: has context, bit 1: 8-context mode)
// - Tag Huffman table
// - Literal Huffman table(s)
// - Distance Huffman table
// - Encoded data

inline std::vector<uint8_t> encodeLZ(
    const uint8_t* data,
    size_t dataLen,
    int quality = DEFAULT_QUALITY
) {
    if (dataLen == 0) {
        return {0};  // Empty block
    }

    // Note: config is available via getQualityConfig(quality) if needed

    // Tokenize
    auto tokens = tokenize(data, dataLen, quality);

    // Count frequencies
    std::vector<int> tagFreqs(NUM_TAGS, 0);
    std::vector<int> litFreqs(256, 0);
    std::vector<int> distFreqs(NUM_DIST_CODES, 0);

    for (const auto& token : tokens) {
        if (token.type == LZToken::Type::Literal) {
            ++tagFreqs[TAG_LIT];
            ++litFreqs[token.byte];
        } else {
            auto lenInfo = getLenCode(token.length);
            int tag;
            if (token.repIdx == 0) tag = TAG_MATCH_REP0_BASE + lenInfo.code;
            else if (token.repIdx == 1) tag = TAG_MATCH_REP1_BASE + lenInfo.code;
            else if (token.repIdx == 2) tag = TAG_MATCH_REP2_BASE + lenInfo.code;
            else tag = TAG_MATCH_EXPLICIT_BASE + lenInfo.code;
            ++tagFreqs[tag];

            if (token.repIdx < 0) {
                auto distInfo = getDistCode(token.distance);
                ++distFreqs[distInfo.code];
            }
        }
    }

    // Build Huffman tables
    auto tagTable = buildHuffmanTable(tagFreqs);
    auto litTable = buildHuffmanTable(litFreqs);
    auto distTable = buildHuffmanTable(distFreqs);

    // Encode
    BitWriter writer(dataLen);

    // Flags byte (no context for now)
    writer.writeBits(0, 8);

    // Write tag table lengths (5 bits each, packed)
    for (int i = 0; i < NUM_TAGS; ++i) {
        writer.writeBits(tagTable.lengths[i], 5);
    }

    // Write literal table lengths
    for (int i = 0; i < 256; ++i) {
        writer.writeBits(litTable.lengths[i], 5);
    }

    // Write distance table lengths
    for (int i = 0; i < NUM_DIST_CODES; ++i) {
        writer.writeBits(distTable.lengths[i], 5);
    }

    // Write encoded data
    for (const auto& token : tokens) {
        if (token.type == LZToken::Type::Literal) {
            writer.writeCode(tagTable, TAG_LIT);
            writer.writeCode(litTable, token.byte);
        } else {
            auto lenInfo = getLenCode(token.length);
            int tag;
            if (token.repIdx == 0) tag = TAG_MATCH_REP0_BASE + lenInfo.code;
            else if (token.repIdx == 1) tag = TAG_MATCH_REP1_BASE + lenInfo.code;
            else if (token.repIdx == 2) tag = TAG_MATCH_REP2_BASE + lenInfo.code;
            else tag = TAG_MATCH_EXPLICIT_BASE + lenInfo.code;

            writer.writeCode(tagTable, tag);

            // Write length extra bits
            if (lenInfo.extraBits > 0) {
                writer.writeBits(lenInfo.extra, lenInfo.extraBits);
            }

            // Write distance for explicit matches
            if (token.repIdx < 0) {
                auto distInfo = getDistCode(token.distance);
                writer.writeCode(distTable, distInfo.code);
                if (distInfo.extraBits > 0) {
                    writer.writeBits(distInfo.extra, distInfo.extraBits);
                }
            }
        }
    }

    return writer.release();
}

// =============================================================================
// PUBLIC API
// =============================================================================

/**
 * Encode text/binary data with BOOM LZ compression
 * @param data Input data
 * @param dataLen Input data length
 * @param quality Compression quality (1-11, default 11)
 * @return Compressed data with BOOM header
 */
inline std::vector<uint8_t> textEncode(
    const uint8_t* data,
    size_t dataLen,
    int quality = DEFAULT_QUALITY
) {
    // Use rANS encoder for better compression
    auto compressed = encodeLZWithRANS(data, dataLen, quality);

    // Add BOOM header
    std::vector<uint8_t> result;
    result.reserve(compressed.size() + 8);

    // Magic: BOOM
    result.push_back(0x42);
    result.push_back(0x4F);
    result.push_back(0x4F);
    result.push_back(0x4D);
    // Version
    result.push_back(0x02);  // v2 for LZ compression
    // Flags: LZ compressed with rANS
    result.push_back(0x01);
    // Original size (varint)
    size_t origSize = dataLen;
    while (origSize >= 128) {
        result.push_back(static_cast<uint8_t>((origSize & 0x7F) | 0x80));
        origSize >>= 7;
    }
    result.push_back(static_cast<uint8_t>(origSize));

    // Append compressed data
    result.insert(result.end(), compressed.begin(), compressed.end());

    // STORE GUARD (BOOM-owned, no brotli): if the rANS LZ stream expanded past the
    // raw input, emit a stored block instead so we NEVER ship output larger than the
    // original. Stored wire form = magic + version(0x02) + flag(0x06) + varint(origSize)
    // + raw bytes; textDecode copies it back verbatim. Mirrors the streaming useRaw guard.
    // Flag 0x06 (not 0x02): 0x02 is already FLAG_BINARY_LZ in the JS Binary LZ format.
    std::vector<uint8_t> stored;
    stored.reserve(dataLen + 8);
    stored.push_back(0x42);
    stored.push_back(0x4F);
    stored.push_back(0x4F);
    stored.push_back(0x4D);
    stored.push_back(0x02);  // version
    stored.push_back(0x06);  // flag: stored / uncompressed text
    size_t storedOrig = dataLen;
    while (storedOrig >= 128) {
        stored.push_back(static_cast<uint8_t>((storedOrig & 0x7F) | 0x80));
        storedOrig >>= 7;
    }
    stored.push_back(static_cast<uint8_t>(storedOrig));
    stored.insert(stored.end(), data, data + dataLen);

    return (stored.size() < result.size()) ? stored : result;
}

/**
 * Convenience overload for std::vector
 */
inline std::vector<uint8_t> textEncode(
    const std::vector<uint8_t>& data,
    int quality = DEFAULT_QUALITY
) {
    return textEncode(data.data(), data.size(), quality);
}

/**
 * Convenience overload for std::string
 */
inline std::vector<uint8_t> textEncode(
    const std::string& data,
    int quality = DEFAULT_QUALITY
) {
    return textEncode(reinterpret_cast<const uint8_t*>(data.data()), data.size(), quality);
}

// =============================================================================
// BIT READER (for decoding)
// =============================================================================

class BitReader {
private:
    const uint8_t* data_;
    size_t dataLen_;
    size_t bytePos_;
    int bitPos_;

public:
    BitReader(const uint8_t* data, size_t len)
        : data_(data), dataLen_(len), bytePos_(0), bitPos_(0) {}

    bool hasData() const {
        return bytePos_ < dataLen_ || bitPos_ > 0;
    }

    uint32_t readBits(int numBits) {
        uint32_t result = 0;
        int bitsRead = 0;

        while (bitsRead < numBits) {
            if (bytePos_ >= dataLen_) {
                throw std::runtime_error("Unexpected end of data");
            }

            uint8_t byte = data_[bytePos_];
            int bitsAvailable = 8 - bitPos_;
            int bitsToRead = std::min(numBits - bitsRead, bitsAvailable);

            uint32_t mask = (1u << bitsToRead) - 1;
            uint32_t value = (byte >> bitPos_) & mask;
            result |= value << bitsRead;

            bitsRead += bitsToRead;
            bitPos_ += bitsToRead;

            if (bitPos_ >= 8) {
                bytePos_++;
                bitPos_ = 0;
            }
        }

        return result;
    }
};

// =============================================================================
// HUFFMAN DECODER
// =============================================================================

class HuffmanDecoder {
private:
    std::vector<uint32_t> firstCode_;
    std::vector<size_t> firstSymbol_;
    std::vector<size_t> symbols_;
    size_t maxLen_;

public:
    HuffmanDecoder() : maxLen_(0) {}

    void buildFromLengths(const std::vector<uint8_t>& lengths) {
        maxLen_ = 0;
        for (uint8_t len : lengths) {
            if (len > maxLen_) maxLen_ = len;
        }

        if (maxLen_ == 0) {
            firstCode_.assign(16, 0);
            firstSymbol_.assign(16, 0);
            symbols_.clear();
            return;
        }

        // Count code lengths
        std::vector<uint32_t> blCount(maxLen_ + 1, 0);
        for (uint8_t len : lengths) {
            if (len > 0) blCount[len]++;
        }

        // Calculate first code for each length
        firstCode_.assign(maxLen_ + 2, 0);
        uint32_t code = 0;
        for (size_t bits = 1; bits <= maxLen_; bits++) {
            code = (code + blCount[bits - 1]) << 1;
            firstCode_[bits] = code;
        }

        // Build symbols array sorted by (length, symbol)
        std::vector<std::pair<size_t, uint8_t>> symbolsWithLen;
        for (size_t i = 0; i < lengths.size(); i++) {
            if (lengths[i] > 0) {
                symbolsWithLen.push_back({i, lengths[i]});
            }
        }
        std::sort(symbolsWithLen.begin(), symbolsWithLen.end(),
            [](const auto& a, const auto& b) {
                return a.second < b.second || (a.second == b.second && a.first < b.first);
            });

        symbols_.clear();
        for (const auto& p : symbolsWithLen) {
            symbols_.push_back(p.first);
        }

        // Build first_symbol index for each length
        firstSymbol_.assign(maxLen_ + 2, 0);
        size_t symIdx = 0;
        for (size_t bits = 1; bits <= maxLen_; bits++) {
            firstSymbol_[bits] = symIdx;
            symIdx += blCount[bits];
        }
    }

    size_t decode(BitReader& reader) const {
        if (maxLen_ == 0 || symbols_.empty()) {
            throw std::runtime_error("Empty Huffman table");
        }

        uint32_t code = 0;
        for (size_t len = 1; len <= maxLen_; len++) {
            uint32_t bit = reader.readBits(1);
            code = (code << 1) | bit;

            uint32_t first = firstCode_[len];
            size_t count = (len < maxLen_)
                ? firstSymbol_[len + 1] - firstSymbol_[len]
                : symbols_.size() - firstSymbol_[len];

            if (code >= first && code < first + count) {
                size_t idx = firstSymbol_[len] + (code - first);
                if (idx < symbols_.size()) {
                    return symbols_[idx];
                }
            }
        }

        throw std::runtime_error("Invalid Huffman code");
    }
};

// =============================================================================
// LZ DECODER
// =============================================================================

/**
 * Decode length from length code
 */
inline size_t decodeLength(BitReader& reader, size_t lenCode) {
    if (lenCode >= static_cast<size_t>(NUM_LEN_CODES)) {
        throw std::runtime_error("Invalid length code");
    }

    const auto& entry = LEN_CODES[lenCode];
    if (entry.extra > 0) {
        uint32_t extra = reader.readBits(entry.extra);
        return entry.min + extra;
    }
    return entry.min;
}

/**
 * Decode distance using Huffman table
 */
inline size_t decodeDistance(BitReader& reader, const HuffmanDecoder& distDecoder) {
    size_t distCode = distDecoder.decode(reader);
    if (distCode >= static_cast<size_t>(NUM_DIST_CODES)) {
        throw std::runtime_error("Invalid distance code");
    }

    const auto& entry = DIST_CODES[distCode];
    if (entry.extra > 0) {
        uint32_t extra = reader.readBits(entry.extra);
        return entry.min + extra;
    }
    return entry.min;
}

/**
 * Decode rANS LZ-compressed data (new format with flag 0x80)
 */
inline std::vector<uint8_t> decodeLZWithRANS(const uint8_t* data, size_t dataLen, size_t originalSize) {
    if (dataLen == 0 || data[0] != 0x80) {
        throw std::runtime_error("Not rANS format");
    }

    size_t pos = 1;  // Skip flag byte

    // Helper to read varint
    auto readVarint = [&]() -> size_t {
        size_t result = 0;
        int shift = 0;
        while (pos < dataLen) {
            uint8_t byte = data[pos++];
            result |= static_cast<size_t>(byte & 0x7F) << shift;
            if ((byte & 0x80) == 0) break;
            shift += 7;
        }
        return result;
    };

    // Read symbol counts
    size_t numTags = readVarint();
    size_t numLits = readVarint();
    size_t numDists = readVarint();

    // Read frequency tables - LITTLE-ENDIAN to match JS
    FreqTable tagTable, litTable, distTable;
    tagTable.freqs.resize(NUM_TAGS);
    tagTable.cumFreqs.resize(NUM_TAGS + 1);
    for (size_t i = 0; i < NUM_TAGS; ++i) {
        tagTable.freqs[i] = data[pos] | (data[pos + 1] << 8);  // Little-endian
        pos += 2;
    }
    tagTable.cumFreqs[0] = 0;
    for (size_t i = 0; i < NUM_TAGS; ++i) {
        tagTable.cumFreqs[i + 1] = tagTable.cumFreqs[i] + tagTable.freqs[i];
    }
    tagTable.total = RANS_SCALE;

    litTable.freqs.resize(256);
    litTable.cumFreqs.resize(257);
    for (size_t i = 0; i < 256; ++i) {
        litTable.freqs[i] = data[pos] | (data[pos + 1] << 8);  // Little-endian
        pos += 2;
    }
    litTable.cumFreqs[0] = 0;
    for (size_t i = 0; i < 256; ++i) {
        litTable.cumFreqs[i + 1] = litTable.cumFreqs[i] + litTable.freqs[i];
    }
    litTable.total = RANS_SCALE;

    distTable.freqs.resize(NUM_DIST_CODES);
    distTable.cumFreqs.resize(NUM_DIST_CODES + 1);
    for (size_t i = 0; i < NUM_DIST_CODES; ++i) {
        distTable.freqs[i] = data[pos] | (data[pos + 1] << 8);  // Little-endian
        pos += 2;
    }
    distTable.cumFreqs[0] = 0;
    for (size_t i = 0; i < NUM_DIST_CODES; ++i) {
        distTable.cumFreqs[i + 1] = distTable.cumFreqs[i] + distTable.freqs[i];
    }
    distTable.total = RANS_SCALE;

    // Read rANS stream sizes
    size_t tagDataSize = readVarint();
    size_t litDataSize = readVarint();
    size_t distDataSize = readVarint();

    // Create rANS decoders
    RANSDecoder tagDec(data + pos, tagDataSize);
    pos += tagDataSize;
    RANSDecoder litDec(data + pos, litDataSize);
    pos += litDataSize;
    RANSDecoder distDec(data + pos, distDataSize);
    pos += distDataSize;

    // Read extra bits size and data
    size_t extraDataSize = readVarint();
    BitReader extraReader(data + pos, extraDataSize);

    // Decode symbols
    std::vector<int> tagSymbols(numTags);
    std::vector<int> litSymbols(numLits);
    std::vector<int> distSymbols(numDists);

    for (size_t i = 0; i < numTags; ++i) {
        tagSymbols[i] = tagDec.decode(tagTable);
    }
    for (size_t i = 0; i < numLits; ++i) {
        litSymbols[i] = litDec.decode(litTable);
    }
    for (size_t i = 0; i < numDists; ++i) {
        distSymbols[i] = distDec.decode(distTable);
    }

    // Reconstruct output
    std::vector<uint8_t> output;
    output.reserve(originalSize);
    std::array<size_t, 3> repDists = {1, 1, 1};
    size_t litIdx = 0, distIdx = 0;

    for (size_t i = 0; i < numTags; ++i) {
        int tag = tagSymbols[i];

        if (tag == TAG_LIT) {
            output.push_back(static_cast<uint8_t>(litSymbols[litIdx++]));
        } else {
            size_t lenCode;
            int repIdx;

            if (tag >= TAG_MATCH_EXPLICIT_BASE) {
                lenCode = tag - TAG_MATCH_EXPLICIT_BASE;
                repIdx = -1;
            } else if (tag >= TAG_MATCH_REP2_BASE) {
                lenCode = tag - TAG_MATCH_REP2_BASE;
                repIdx = 2;
            } else if (tag >= TAG_MATCH_REP1_BASE) {
                lenCode = tag - TAG_MATCH_REP1_BASE;
                repIdx = 1;
            } else {
                lenCode = tag - TAG_MATCH_REP0_BASE;
                repIdx = 0;
            }

            // Decode length from extra bits
            size_t length;
            if (lenCode < LEN_CODES.size()) {
                const auto& entry = LEN_CODES[lenCode];
                if (entry.extra > 0) {
                    length = entry.min + extraReader.readBits(entry.extra);
                } else {
                    length = entry.min;
                }
            } else {
                length = 4;
            }

            // Get distance
            size_t distance;
            if (repIdx < 0) {
                int distCode = distSymbols[distIdx++];
                if (distCode < static_cast<int>(DIST_CODES.size())) {
                    const auto& entry = DIST_CODES[distCode];
                    if (entry.extra > 0) {
                        distance = entry.min + extraReader.readBits(entry.extra);
                    } else {
                        distance = entry.min;
                    }
                } else {
                    distance = 1;
                }
                // Update rep distances
                repDists[2] = repDists[1];
                repDists[1] = repDists[0];
                repDists[0] = distance;
            } else {
                distance = repDists[repIdx];
                if (repIdx > 0) {
                    size_t tmp = repDists[repIdx];
                    for (int j = repIdx; j > 0; --j) {
                        repDists[j] = repDists[j - 1];
                    }
                    repDists[0] = tmp;
                }
            }

            // Copy match
            for (size_t j = 0; j < length; ++j) {
                if (output.size() >= distance) {
                    output.push_back(output[output.size() - distance]);
                }
            }
        }
    }

    return output;
}


// =============================================================================
// JAVASCRIPT byte-lz-v2 BLOCK FORMATS (markers 1, 4-11)
// =============================================================================
// The JavaScript reference encoder (src/byte-lz-v2.ts) runs a tournament over
// nine block formats and tags the winner with marker 1 or 4-11. Before
// 2026-08-31 this decoder understood only 0, 0x80 and the legacy Huffman block,
// so ANY buffered Text LZ payload produced by the JS encoder (flag 0x01) fell
// through to the Huffman branch and decoded to garbage - roughly 70% NUL bytes
// - while still returning success. Because libboom_lz wraps this header, that
// silently broke Go, Java, Python and Ruby via FFI and every server module.
// See pact/conformance/fixtures/text_lz.boom for the regression fixture.
//
// This is a direct port of plugins/rust/src/lz.rs (commit 645b4e57); the two
// implementations MUST stay byte-for-byte in agreement.

constexpr int SIMPLE_TAG_LIT = 0;
constexpr int SIMPLE_TAG_MATCH_BASE = 1;
constexpr int SIMPLE_NUM_TAGS = 1 + NUM_LEN_CODES; // 28

/**
 * Distance codes for the "simple" block formats (markers 6/7).
 * Codes 0-2 are the rep0/rep1/rep2 slots; codes 3+ are explicit distances.
 */
struct SimpleDistCode {
    int min;
    int extra;
    bool isRep;
};

constexpr int SIMPLE_NUM_DIST_CODES = 21;

constexpr std::array<SimpleDistCode, SIMPLE_NUM_DIST_CODES> SIMPLE_DIST_CODES = {{
    {0, 0, true},   // 0: rep0
    {0, 0, true},   // 1: rep1
    {0, 0, true},   // 2: rep2
    {1, 0, false},      {2, 0, false},      {3, 1, false},
    {5, 2, false},      {9, 3, false},      {17, 4, false},
    {33, 5, false},     {65, 6, false},     {129, 7, false},
    {257, 8, false},    {513, 9, false},    {1025, 10, false},
    {2049, 11, false},  {4097, 12, false},  {8193, 13, false},
    {16385, 14, false}, {32769, 15, false}, {65537, 16, false}
}};

/** Distance codes for the v1-compatible block formats (markers 8/9). No rep slots. */
constexpr int V1_NUM_DIST_CODES = 16;

constexpr std::array<DistCode, V1_NUM_DIST_CODES> V1_DIST_CODES = {{
    {1, 1, 0, 0},         {2, 2, 1, 0},         {3, 4, 2, 1},
    {5, 8, 3, 2},         {9, 16, 4, 3},        {17, 32, 5, 4},
    {33, 64, 6, 5},       {65, 128, 7, 6},      {129, 256, 8, 7},
    {257, 512, 9, 8},     {513, 1024, 10, 9},   {1025, 2048, 11, 10},
    {2049, 4096, 12, 11}, {4097, 8192, 13, 12}, {8193, 16384, 14, 13},
    {16385, 32768, 15, 14}
}};

/** Decode a distance from an already-decoded joint-TAG distance code. */
inline size_t decodeDistanceRANS(BitReader& reader, size_t distCode) {
    if (distCode >= static_cast<size_t>(NUM_DIST_CODES)) {
        throw std::runtime_error("Invalid distance code");
    }
    const auto& entry = DIST_CODES[distCode];
    if (entry.extra > 0) {
        return static_cast<size_t>(entry.min) + reader.readBits(entry.extra);
    }
    return static_cast<size_t>(entry.min);
}

/** Read a LEB128-style varint at `pos`, advancing it. */
inline size_t v2ReadVarint(const uint8_t* data, size_t dataLen, size_t& pos) {
    size_t result = 0;
    int shift = 0;
    for (;;) {
        if (pos >= dataLen) {
            throw std::runtime_error("Truncated varint");
        }
        uint8_t byte = data[pos++];
        result |= static_cast<size_t>(byte & 0x7F) << shift;
        if ((byte & 0x80) == 0) return result;
        shift += 7;
        if (shift > 63) {
            throw std::runtime_error("Varint too long");
        }
    }
}

/** Read a serialized (already scaled) frequency table of `n` little-endian uint16s. */
inline FreqTable v2ReadTable(const uint8_t* data, size_t dataLen, size_t& pos, size_t n) {
    if (pos + n * 2 > dataLen) {
        throw std::runtime_error("Truncated frequency table");
    }
    FreqTable table;
    table.freqs.resize(n);
    table.cumFreqs.resize(n + 1);
    uint32_t cumulative = 0;
    for (size_t i = 0; i < n; ++i) {
        table.freqs[i] = static_cast<uint16_t>(data[pos] | (data[pos + 1] << 8));
        pos += 2;
        table.cumFreqs[i] = cumulative;
        cumulative += table.freqs[i];
    }
    table.cumFreqs[n] = cumulative;
    table.total = RANS_SCALE;
    return table;
}

// =============================================================================
// A2 - FSE NORMALISED-COUNT FREQUENCY TABLES (wrapper marker 12)
// =============================================================================
// Port of `readTableFSE` / `readFSECounts` in src/byte-lz-v2.ts (commit c8618833).
// `v2ReadTable` above writes/reads `n * 2` bytes unconditionally, so a literal
// table is ALWAYS 512 B whether the block used 40 byte values or 256. A2 sends
// the normalised counts instead: the counts sum to a known RANS_SCALE, so each
// one fits in `bitLength(remaining)` bits with the last implied, and the
// used-symbol set travels as whichever of a bitmap or a run-length list is
// smaller. Measured in JS: table bytes -65.80%, total wire -6.35%, 53 wins / 0
// losses, and decode 9-19% FASTER than the raw dump.
//
// WIRE. A block whose tables are FSE-coded is PREFIXED with marker 12:
//     [12] [inner marker 4|5|6|7|8|9|11] <the inner body, tables FSE-coded>
// Everything else about the inner body is unchanged, which is why the only
// difference in the seven decoders below is where the body starts and which
// table reader they call. Legacy payloads (markers 4-11 and 0x80 at the top)
// decode exactly as before - accept-old, emit-new. This decoder does not emit
// marker 12; the C++ buffered encoder still emits marker 0x80.
//
// NOTE a zero-frequency symbol is legal here (that sparsity is half the saving),
// and `RANSDecoder::decode` handles it: its linear scan stops at the smallest
// index with `cumFreqs[i + 1] > slot`, which steps over a run of zeros to the
// symbol that actually owns the slot. No change was needed there.

/** Wrapper marker announcing FSE-coded frequency tables in the block that follows. */
constexpr uint8_t FSE_TABLE_MARKER = 12;

/** Compact-table serialisation sub-modes (the first byte of a compact table). */
constexpr uint8_t CT_SINGLE = 0;  // exactly one used symbol; it holds the whole scale
constexpr uint8_t CT_DENSE  = 1;  // every symbol used; no presence map needed
constexpr uint8_t CT_BITMAP = 2;  // presence as a ceil(N/8)-byte bitmap
constexpr uint8_t CT_RLE    = 3;  // presence as alternating zero/one run lengths

inline int v2BitLength(uint32_t x) {
    int n = 0;
    while (x > 0) { ++n; x >>= 1; }
    return n;
}

/**
 * Read the normalised counts of `used`, FSE-style - zstd's `FSE_readNCount`
 * shape, reproduced exactly so the port is mechanical.
 *
 * `remaining` starts at RANS_SCALE - used.size() (every used symbol holds at
 * least 1), each value is read over [0, remaining], and the final value is
 * whatever is left.
 */
inline void v2ReadFSECounts(BitReader& reader, std::vector<uint16_t>& freqs,
                            const std::vector<size_t>& used) {
    int32_t remaining = static_cast<int32_t>(RANS_SCALE) - static_cast<int32_t>(used.size());
    if (remaining < 0) {
        throw std::runtime_error("FSE table declares more used symbols than the scale holds");
    }
    for (size_t j = 0; j + 1 < used.size(); ++j) {
        int32_t value = 0;
        if (remaining != 0) {
            const int nbBits = v2BitLength(static_cast<uint32_t>(remaining) + 1);
            const int32_t threshold = static_cast<int32_t>(1) << (nbBits - 1);
            const int32_t small = (2 * threshold - 1) - remaining;
            const int32_t lo = static_cast<int32_t>(reader.readBits(nbBits - 1));
            if (lo < small) {
                value = lo;
            } else {
                const int32_t w = lo | (static_cast<int32_t>(reader.readBits(1)) << (nbBits - 1));
                value = w >= threshold ? w - small : w;
            }
            if (value > remaining) {
                throw std::runtime_error("FSE table count exceeds the remaining scale");
            }
        }
        freqs[used[j]] = static_cast<uint16_t>(value + 1);
        remaining -= value;
    }
    freqs[used.back()] = static_cast<uint16_t>(remaining + 1);
}

/**
 * Read one FSE-coded table, advancing `pos` past exactly the bytes it occupies.
 *
 * The declared payload length is CHECKED against the alphabet and the buffer:
 * a desynchronised table would otherwise mis-decode the whole block silently,
 * which is the defect class the distance clamps belonged to. The final sum is
 * checked against RANS_SCALE for the same reason - the bit widths are derived
 * from the running remainder, so a table that does not sum would have been read
 * as plausible garbage.
 */
inline FreqTable v2ReadTableFSE(const uint8_t* data, size_t dataLen, size_t& pos, size_t n) {
    if (pos >= dataLen) {
        throw std::runtime_error("Truncated FSE table");
    }
    std::vector<uint16_t> freqs(n, 0);
    const uint8_t mode = data[pos++];

    if (mode == CT_SINGLE) {
        const size_t sym = v2ReadVarint(data, dataLen, pos);
        if (sym >= n) {
            throw std::runtime_error("FSE table symbol out of range");
        }
        freqs[sym] = static_cast<uint16_t>(RANS_SCALE);
    } else {
        std::vector<size_t> used;
        if (mode == CT_DENSE) {
            used.reserve(n);
            for (size_t i = 0; i < n; ++i) used.push_back(i);
        } else if (mode == CT_BITMAP) {
            const size_t bitmapBytes = (n + 7) >> 3;
            if (bitmapBytes > dataLen || pos > dataLen - bitmapBytes) {
                throw std::runtime_error("Truncated FSE presence bitmap");
            }
            for (size_t i = 0; i < n; ++i) {
                if ((data[pos + (i >> 3)] >> (i & 7)) & 1) used.push_back(i);
            }
            pos += bitmapBytes;
        } else if (mode == CT_RLE) {
            const size_t runCount = v2ReadVarint(data, dataLen, pos);
            if (runCount > n + 1) {
                throw std::runtime_error("FSE presence run count out of range");
            }
            size_t i = 0;
            int present = 0;
            for (size_t r = 0; r < runCount; ++r) {
                const size_t len = v2ReadVarint(data, dataLen, pos);
                if (len > n - i) {
                    throw std::runtime_error("FSE presence run overruns the alphabet");
                }
                if (present) {
                    for (size_t k = 0; k < len; ++k) used.push_back(i + k);
                }
                i += len;
                present ^= 1;
            }
            if (i != n) {
                throw std::runtime_error("FSE presence runs do not cover the alphabet");
            }
        } else {
            throw std::runtime_error("Unknown FSE table mode");
        }
        if (used.size() < 2) {
            throw std::runtime_error("FSE table with fewer than two used symbols");
        }

        const size_t payloadLen = v2ReadVarint(data, dataLen, pos);
        if (payloadLen > dataLen || pos > dataLen - payloadLen) {
            throw std::runtime_error("Truncated FSE table payload");
        }
        BitReader reader(data + pos, payloadLen);
        v2ReadFSECounts(reader, freqs, used);
        pos += payloadLen;
    }

    FreqTable table;
    table.freqs = std::move(freqs);
    table.cumFreqs.resize(n + 1);
    uint32_t cumulative = 0;
    for (size_t i = 0; i < n; ++i) {
        table.cumFreqs[i] = cumulative;
        cumulative += table.freqs[i];
    }
    table.cumFreqs[n] = cumulative;
    if (cumulative != RANS_SCALE) {
        throw std::runtime_error("FSE table does not sum to the rANS scale");
    }
    table.total = cumulative;
    return table;
}

/** Read one table in whichever layout the block declared. */
inline FreqTable v2ReadTableAny(const uint8_t* data, size_t dataLen, size_t& pos,
                                size_t n, bool fse) {
    return fse ? v2ReadTableFSE(data, dataLen, pos, n)
               : v2ReadTable(data, dataLen, pos, n);
}

/**
 * What a v2 block decoder needs beyond the bytes: A2's table layout and A3's
 * prefix dictionary. Both are properties of the FRAME, not of the block, so they
 * travel together rather than as two more positional parameters on seven
 * functions.
 */
struct V2DecodeCtx {
    /** Tables are FSE-coded; the body starts one byte later (after marker 12). */
    bool fse = false;
    /**
     * Prefix dictionary (A3 frame version 2), or nullptr. The reconstruction
     * buffer's first `seedLen` bytes ARE the dictionary and the payload is
     * written after them, so a match may legally reach back into it.
     */
    const uint8_t* seed = nullptr;
    size_t seedLen = 0;

    /** Offset of the block body: past the marker, and past marker 12 if present. */
    size_t bodyStart() const { return fse ? 2 : 1; }
    /** The literal-context predecessor a seeded block starts from. */
    uint8_t initialPrevByte() const { return seedLen > 0 ? seed[seedLen - 1] : 0; }
};

/** A view over a `len`-byte slice at `pos`, advancing it. */
struct V2Slice {
    const uint8_t* data;
    size_t len;
};

inline V2Slice v2Take(const uint8_t* data, size_t dataLen, size_t& pos, size_t len) {
    // Bounds check written as a subtraction: len comes from an attacker-controlled
    // varint, so pos + len could wrap around.
    if (len > dataLen || pos > dataLen - len) {
        throw std::runtime_error("Truncated rANS stream");
    }
    V2Slice slice{data + pos, len};
    pos += len;
    return slice;
}

/**
 * A rANS stream that may legitimately be empty (a context with zero literals).
 * Construction is deferred so a zero-symbol stream never throws, while an actual
 * decode from a too-short stream does.
 */
class OptionalRans {
public:
    explicit OptionalRans(const V2Slice& slice) {
        if (slice.len >= 4) {
            decoder_.reset(new RANSDecoder(slice.data, slice.len));
        }
    }

    int decode(const FreqTable& table) {
        if (!decoder_) {
            throw std::runtime_error("rANS stream too short");
        }
        return decoder_->decode(table);
    }

private:
    std::unique_ptr<RANSDecoder> decoder_;
};

/**
 * Output sink mirroring the JS `new Uint8Array(originalSize)` semantics:
 * writes past the declared size are dropped rather than reallocating.
 */
class OutBuf {
public:
    explicit OutBuf(size_t originalSize) : buf_(originalSize, 0), pos_(0), seedLen_(0) {}

    /**
     * Dictionary-seeded form (A3 frame version 2, flag 0x19). `originalSize` is
     * `seedLen + payloadLength`, the dictionary is written in first, and
     * `finish()` returns ONLY the tail - the dictionary's own bytes are never
     * part of the result. Mirrors `reconstructOutput*`'s `seed` handling in
     * src/byte-lz-v2.ts.
     */
    OutBuf(size_t originalSize, const uint8_t* seed, size_t seedLen)
        : buf_(originalSize, 0), pos_(0), seedLen_(0) {
        if (seed != nullptr && seedLen > 0) {
            if (seedLen > buf_.size()) {
                throw std::runtime_error("Dictionary longer than the declared output");
            }
            std::memcpy(buf_.data(), seed, seedLen);
            pos_ = seedLen;
            seedLen_ = seedLen;
        }
    }

    inline void push(uint8_t byte) {
        if (pos_ < buf_.size()) {
            buf_[pos_] = byte;
        }
        ++pos_;
    }

    inline uint8_t at(size_t idx) const {
        return idx < buf_.size() ? buf_[idx] : 0;
    }

    /**
     * Copy `length` bytes from `distance` back. `lastByte` receives the last byte
     * written (needed by the context-coded formats to track prevByte) and is left
     * untouched for a zero-length copy.
     */
    void copyMatch(size_t distance, size_t length, uint8_t* lastByte) {
        if (distance == 0 || distance > pos_) {
            throw std::runtime_error("Invalid distance");
        }
        size_t src = pos_ - distance;
        for (size_t i = 0; i < length; ++i) {
            uint8_t byte = at(src + (i % distance));
            push(byte);
            if (lastByte) *lastByte = byte;
        }
    }

    std::vector<uint8_t> finish() {
        if (seedLen_ > 0) {
            return std::vector<uint8_t>(
                buf_.begin() + static_cast<std::ptrdiff_t>(seedLen_), buf_.end());
        }
        return std::move(buf_);
    }

private:
    std::vector<uint8_t> buf_;
    size_t pos_;
    size_t seedLen_;
};

/** Rep-distance slots shared by the joint-TAG and "simple" formats. */
class RepDists {
public:
    RepDists() : dists_{1, 1, 1} {}

    void pushExplicit(size_t dist) {
        dists_[2] = dists_[1];
        dists_[1] = dists_[0];
        dists_[0] = dist;
    }

    size_t useRep(size_t repIdx) {
        size_t used = dists_[repIdx];
        if (repIdx > 0) {
            for (size_t i = repIdx; i > 0; --i) {
                dists_[i] = dists_[i - 1];
            }
            dists_[0] = used;
        }
        return used;
    }

private:
    std::array<size_t, NUM_REP_DISTS> dists_;
};

/**
 * Split a joint TAG symbol into (length code, rep slot).
 * `repIdx` of -1 means an explicitly coded distance.
 */
inline void splitJointTag(int tag, size_t& lenCode, int& repIdx) {
    if (tag >= TAG_MATCH_EXPLICIT_BASE) {
        lenCode = static_cast<size_t>(tag - TAG_MATCH_EXPLICIT_BASE);
        repIdx = -1;
    } else if (tag >= TAG_MATCH_REP2_BASE) {
        lenCode = static_cast<size_t>(tag - TAG_MATCH_REP2_BASE);
        repIdx = 2;
    } else if (tag >= TAG_MATCH_REP1_BASE) {
        lenCode = static_cast<size_t>(tag - TAG_MATCH_REP1_BASE);
        repIdx = 1;
    } else {
        lenCode = static_cast<size_t>(tag - TAG_MATCH_REP0_BASE);
        repIdx = 0;
    }
}

/** Resolve a joint-TAG match distance (rep slot, or explicit rANS-coded code). */
inline size_t jointTagDistance(int repIdx, OptionalRans& distDec, const FreqTable& distTable,
                               BitReader& extra, RepDists& reps) {
    if (repIdx >= 0) {
        return reps.useRep(static_cast<size_t>(repIdx));
    }
    size_t code = static_cast<size_t>(distDec.decode(distTable));
    size_t dist = decodeDistanceRANS(extra, code);
    reps.pushExplicit(dist);
    return dist;
}

/** Resolve a "simple"-format match distance (rep slots live in the dist stream). */
inline size_t simpleDistance(OptionalRans& distDec, const FreqTable& distTable,
                             BitReader& extra, RepDists& reps) {
    int code = distDec.decode(distTable);
    if (code < 0 || code >= SIMPLE_NUM_DIST_CODES) {
        throw std::runtime_error("Invalid simple distance code");
    }
    const auto& entry = SIMPLE_DIST_CODES[static_cast<size_t>(code)];
    if (entry.isRep) {
        return reps.useRep(static_cast<size_t>(code));
    }
    size_t dist = entry.extra > 0
        ? static_cast<size_t>(entry.min) + extra.readBits(entry.extra)
        : static_cast<size_t>(entry.min);
    reps.pushExplicit(dist);
    return dist;
}

/** Resolve a v1-compat match distance (16-entry table, no rep slots). */
inline size_t v1CompatDistance(OptionalRans& distDec, const FreqTable& distTable,
                               BitReader& extra) {
    int code = distDec.decode(distTable);
    if (code < 0 || code >= V1_NUM_DIST_CODES) {
        throw std::runtime_error("Invalid V1 distance code");
    }
    const auto& entry = V1_DIST_CODES[static_cast<size_t>(code)];
    if (entry.extra > 0) {
        return static_cast<size_t>(entry.min) + extra.readBits(entry.extra);
    }
    return static_cast<size_t>(entry.min);
}

/** Header shared by markers 4/6/8: counts followed by the four stream lengths. */
struct V2Header {
    size_t tokenCount;
    size_t numLits;
    size_t tagsLen;
    size_t litsLen;
    size_t distsLen;
    size_t extraLen;
};

inline V2Header v2ReadHeader(const uint8_t* data, size_t dataLen, size_t& pos) {
    V2Header h{};
    v2ReadVarint(data, dataLen, pos);              // dataLen (unused)
    h.tokenCount = v2ReadVarint(data, dataLen, pos);
    h.numLits    = v2ReadVarint(data, dataLen, pos);
    v2ReadVarint(data, dataLen, pos);              // numMatches (unused)
    h.tagsLen    = v2ReadVarint(data, dataLen, pos);
    h.litsLen    = v2ReadVarint(data, dataLen, pos);
    h.distsLen   = v2ReadVarint(data, dataLen, pos);
    h.extraLen   = v2ReadVarint(data, dataLen, pos);
    return h;
}

/** Header shared by markers 5/7/9: adds per-context literal counts and a second stream. */
struct V2Header2Ctx {
    size_t tokenCount;
    size_t numLits0;
    size_t numLits1;
    size_t tagsLen;
    size_t lits0Len;
    size_t lits1Len;
    size_t distsLen;
    size_t extraLen;
};

inline V2Header2Ctx v2ReadHeader2Ctx(const uint8_t* data, size_t dataLen, size_t& pos) {
    V2Header2Ctx h{};
    v2ReadVarint(data, dataLen, pos);              // dataLen (unused)
    h.tokenCount = v2ReadVarint(data, dataLen, pos);
    v2ReadVarint(data, dataLen, pos);              // numLits (unused)
    v2ReadVarint(data, dataLen, pos);              // numMatches (unused)
    h.numLits0   = v2ReadVarint(data, dataLen, pos);
    h.numLits1   = v2ReadVarint(data, dataLen, pos);
    h.tagsLen    = v2ReadVarint(data, dataLen, pos);
    h.lits0Len   = v2ReadVarint(data, dataLen, pos);
    h.lits1Len   = v2ReadVarint(data, dataLen, pos);
    h.distsLen   = v2ReadVarint(data, dataLen, pos);
    h.extraLen   = v2ReadVarint(data, dataLen, pos);
    return h;
}

inline std::vector<int> v2DecodeSymbols(OptionalRans& dec, const FreqTable& table, size_t count) {
    std::vector<int> out;
    out.reserve(count);
    for (size_t i = 0; i < count; ++i) {
        out.push_back(dec.decode(table));
    }
    return out;
}

inline int v2NextLiteral(const std::vector<int>& lits, size_t& idx) {
    if (idx >= lits.size()) {
        throw std::runtime_error("Literal index out of bounds");
    }
    return lits[idx++];
}

/** Marker 1: raw stored block (varint length + verbatim bytes). */
inline std::vector<uint8_t> decodeV2Raw(const uint8_t* data, size_t dataLen) {
    size_t pos = 1;
    size_t len = v2ReadVarint(data, dataLen, pos);
    if (len > dataLen || pos > dataLen - len) {
        throw std::runtime_error("Truncated raw block");
    }
    return std::vector<uint8_t>(data + pos, data + pos + len);
}

/** Marker 4: joint TAG codes, single literal table. */
inline std::vector<uint8_t> decodeV2NoCtx(const uint8_t* data, size_t dataLen, size_t originalSize,
                                          const V2DecodeCtx& ctx) {
    size_t pos = ctx.bodyStart();
    V2Header h = v2ReadHeader(data, dataLen, pos);

    FreqTable tagTable  = v2ReadTableAny(data, dataLen, pos, NUM_TAGS, ctx.fse);
    FreqTable litTable  = v2ReadTableAny(data, dataLen, pos, 256, ctx.fse);
    FreqTable distTable = v2ReadTableAny(data, dataLen, pos, NUM_DIST_CODES, ctx.fse);

    V2Slice tagsData  = v2Take(data, dataLen, pos, h.tagsLen);
    V2Slice litsData  = v2Take(data, dataLen, pos, h.litsLen);
    V2Slice distsData = v2Take(data, dataLen, pos, h.distsLen);
    V2Slice extraData = v2Take(data, dataLen, pos, h.extraLen);

    OptionalRans tagDec(tagsData);
    OptionalRans litDec(litsData);
    std::vector<int> tags = v2DecodeSymbols(tagDec, tagTable, h.tokenCount);
    std::vector<int> lits = v2DecodeSymbols(litDec, litTable, h.numLits);

    OptionalRans distDec(distsData);
    BitReader extra(extraData.data, extraData.len);
    OutBuf out(originalSize, ctx.seed, ctx.seedLen);
    RepDists reps;
    size_t litIdx = 0;

    for (int tag : tags) {
        if (tag == TAG_LIT) {
            out.push(static_cast<uint8_t>(v2NextLiteral(lits, litIdx)));
        } else {
            size_t lenCode;
            int repIdx;
            splitJointTag(tag, lenCode, repIdx);
            size_t length = decodeLength(extra, lenCode);
            size_t distance = jointTagDistance(repIdx, distDec, distTable, extra, reps);
            out.copyMatch(distance, length, nullptr);
        }
    }

    return out.finish();
}

/** Marker 5: joint TAG codes, two literal tables selected by ident context. */
inline std::vector<uint8_t> decodeV22Ctx(const uint8_t* data, size_t dataLen, size_t originalSize,
                                         const V2DecodeCtx& ctx) {
    size_t pos = ctx.bodyStart();
    V2Header2Ctx h = v2ReadHeader2Ctx(data, dataLen, pos);

    FreqTable tagTable  = v2ReadTableAny(data, dataLen, pos, NUM_TAGS, ctx.fse);
    FreqTable litTable0 = v2ReadTableAny(data, dataLen, pos, 256, ctx.fse);
    FreqTable litTable1 = v2ReadTableAny(data, dataLen, pos, 256, ctx.fse);
    FreqTable distTable = v2ReadTableAny(data, dataLen, pos, NUM_DIST_CODES, ctx.fse);

    V2Slice tagsData  = v2Take(data, dataLen, pos, h.tagsLen);
    V2Slice lits0Data = v2Take(data, dataLen, pos, h.lits0Len);
    V2Slice lits1Data = v2Take(data, dataLen, pos, h.lits1Len);
    V2Slice distsData = v2Take(data, dataLen, pos, h.distsLen);
    V2Slice extraData = v2Take(data, dataLen, pos, h.extraLen);

    OptionalRans tagDec(tagsData);
    OptionalRans lit0Dec(lits0Data);
    OptionalRans lit1Dec(lits1Data);
    std::vector<int> tags  = v2DecodeSymbols(tagDec, tagTable, h.tokenCount);
    std::vector<int> lits0 = v2DecodeSymbols(lit0Dec, litTable0, h.numLits0);
    std::vector<int> lits1 = v2DecodeSymbols(lit1Dec, litTable1, h.numLits1);

    OptionalRans distDec(distsData);
    BitReader extra(extraData.data, extraData.len);
    OutBuf out(originalSize, ctx.seed, ctx.seedLen);
    RepDists reps;
    size_t idx0 = 0, idx1 = 0;
    uint8_t prevByte = ctx.initialPrevByte();
    const auto& identLookup = getIsIdentLookup();

    for (int tag : tags) {
        if (tag == TAG_LIT) {
            uint8_t byte = static_cast<uint8_t>(identLookup[prevByte]
                ? v2NextLiteral(lits0, idx0)
                : v2NextLiteral(lits1, idx1));
            out.push(byte);
            prevByte = byte;
        } else {
            size_t lenCode;
            int repIdx;
            splitJointTag(tag, lenCode, repIdx);
            size_t length = decodeLength(extra, lenCode);
            size_t distance = jointTagDistance(repIdx, distDec, distTable, extra, reps);
            out.copyMatch(distance, length, &prevByte);
        }
    }

    return out.finish();
}

/** Marker 11: joint TAG codes, eight literal tables selected by byte class. */
inline std::vector<uint8_t> decodeV28Ctx(const uint8_t* data, size_t dataLen, size_t originalSize,
                                         const V2DecodeCtx& ctx) {
    size_t pos = ctx.bodyStart();
    v2ReadVarint(data, dataLen, pos);                            // dataLen (unused)
    size_t tokenCount = v2ReadVarint(data, dataLen, pos);
    v2ReadVarint(data, dataLen, pos);                            // numLits (unused)
    v2ReadVarint(data, dataLen, pos);                            // numMatches (unused)

    std::array<size_t, NUM_CONTEXTS> litCounts{};
    for (size_t c = 0; c < static_cast<size_t>(NUM_CONTEXTS); ++c) {
        litCounts[c] = v2ReadVarint(data, dataLen, pos);
    }

    size_t tagsLen = v2ReadVarint(data, dataLen, pos);
    std::array<size_t, NUM_CONTEXTS> litsLens{};
    for (size_t c = 0; c < static_cast<size_t>(NUM_CONTEXTS); ++c) {
        litsLens[c] = v2ReadVarint(data, dataLen, pos);
    }
    size_t distsLen = v2ReadVarint(data, dataLen, pos);
    size_t extraLen = v2ReadVarint(data, dataLen, pos);

    FreqTable tagTable = v2ReadTableAny(data, dataLen, pos, NUM_TAGS, ctx.fse);
    std::vector<FreqTable> litTables;
    litTables.reserve(NUM_CONTEXTS);
    for (size_t c = 0; c < static_cast<size_t>(NUM_CONTEXTS); ++c) {
        litTables.push_back(v2ReadTableAny(data, dataLen, pos, 256, ctx.fse));
    }
    FreqTable distTable = v2ReadTableAny(data, dataLen, pos, NUM_DIST_CODES, ctx.fse);

    V2Slice tagsData = v2Take(data, dataLen, pos, tagsLen);
    std::vector<V2Slice> litsData;
    litsData.reserve(NUM_CONTEXTS);
    for (size_t c = 0; c < static_cast<size_t>(NUM_CONTEXTS); ++c) {
        litsData.push_back(v2Take(data, dataLen, pos, litsLens[c]));
    }
    V2Slice distsData = v2Take(data, dataLen, pos, distsLen);
    V2Slice extraData = v2Take(data, dataLen, pos, extraLen);

    OptionalRans tagDec(tagsData);
    std::vector<int> tags = v2DecodeSymbols(tagDec, tagTable, tokenCount);

    std::vector<std::vector<int>> lits;
    lits.reserve(NUM_CONTEXTS);
    for (size_t c = 0; c < static_cast<size_t>(NUM_CONTEXTS); ++c) {
        OptionalRans litDec(litsData[c]);
        lits.push_back(v2DecodeSymbols(litDec, litTables[c], litCounts[c]));
    }

    OptionalRans distDec(distsData);
    BitReader extra(extraData.data, extraData.len);
    OutBuf out(originalSize, ctx.seed, ctx.seedLen);
    RepDists reps;
    std::array<size_t, NUM_CONTEXTS> litIdxs{};
    uint8_t prevByte = ctx.initialPrevByte();

    for (int tag : tags) {
        if (tag == TAG_LIT) {
            int ctx = getLitContext8(prevByte);
            uint8_t byte = static_cast<uint8_t>(
                v2NextLiteral(lits[static_cast<size_t>(ctx)], litIdxs[static_cast<size_t>(ctx)]));
            out.push(byte);
            prevByte = byte;
        } else {
            size_t lenCode;
            int repIdx;
            splitJointTag(tag, lenCode, repIdx);
            size_t length = decodeLength(extra, lenCode);
            size_t distance = jointTagDistance(repIdx, distDec, distTable, extra, reps);
            out.copyMatch(distance, length, &prevByte);
        }
    }

    return out.finish();
}

/** Marker 6: "simple" tags (LIT + length code), rep slots inside the dist stream. */
inline std::vector<uint8_t> decodeV2Simple(const uint8_t* data, size_t dataLen, size_t originalSize,
                                           const V2DecodeCtx& ctx) {
    size_t pos = ctx.bodyStart();
    V2Header h = v2ReadHeader(data, dataLen, pos);

    FreqTable tagTable  = v2ReadTableAny(data, dataLen, pos, SIMPLE_NUM_TAGS, ctx.fse);
    FreqTable litTable  = v2ReadTableAny(data, dataLen, pos, 256, ctx.fse);
    FreqTable distTable = v2ReadTableAny(data, dataLen, pos, SIMPLE_NUM_DIST_CODES, ctx.fse);

    V2Slice tagsData  = v2Take(data, dataLen, pos, h.tagsLen);
    V2Slice litsData  = v2Take(data, dataLen, pos, h.litsLen);
    V2Slice distsData = v2Take(data, dataLen, pos, h.distsLen);
    V2Slice extraData = v2Take(data, dataLen, pos, h.extraLen);

    OptionalRans tagDec(tagsData);
    OptionalRans litDec(litsData);
    std::vector<int> tags = v2DecodeSymbols(tagDec, tagTable, h.tokenCount);
    std::vector<int> lits = v2DecodeSymbols(litDec, litTable, h.numLits);

    OptionalRans distDec(distsData);
    BitReader extra(extraData.data, extraData.len);
    OutBuf out(originalSize, ctx.seed, ctx.seedLen);
    RepDists reps;
    size_t litIdx = 0;

    for (int tag : tags) {
        if (tag == SIMPLE_TAG_LIT) {
            out.push(static_cast<uint8_t>(v2NextLiteral(lits, litIdx)));
        } else {
            size_t lenCode = static_cast<size_t>(tag - SIMPLE_TAG_MATCH_BASE);
            size_t length = decodeLength(extra, lenCode);
            size_t distance = simpleDistance(distDec, distTable, extra, reps);
            out.copyMatch(distance, length, nullptr);
        }
    }

    return out.finish();
}

/** Marker 7: marker 6 with two ident-context literal tables. */
inline std::vector<uint8_t> decodeV2Simple2Ctx(const uint8_t* data, size_t dataLen, size_t originalSize,
                                               const V2DecodeCtx& ctx) {
    size_t pos = ctx.bodyStart();
    V2Header2Ctx h = v2ReadHeader2Ctx(data, dataLen, pos);

    FreqTable tagTable  = v2ReadTableAny(data, dataLen, pos, SIMPLE_NUM_TAGS, ctx.fse);
    FreqTable litTable0 = v2ReadTableAny(data, dataLen, pos, 256, ctx.fse);
    FreqTable litTable1 = v2ReadTableAny(data, dataLen, pos, 256, ctx.fse);
    FreqTable distTable = v2ReadTableAny(data, dataLen, pos, SIMPLE_NUM_DIST_CODES, ctx.fse);

    V2Slice tagsData  = v2Take(data, dataLen, pos, h.tagsLen);
    V2Slice lits0Data = v2Take(data, dataLen, pos, h.lits0Len);
    V2Slice lits1Data = v2Take(data, dataLen, pos, h.lits1Len);
    V2Slice distsData = v2Take(data, dataLen, pos, h.distsLen);
    V2Slice extraData = v2Take(data, dataLen, pos, h.extraLen);

    OptionalRans tagDec(tagsData);
    OptionalRans lit0Dec(lits0Data);
    OptionalRans lit1Dec(lits1Data);
    std::vector<int> tags  = v2DecodeSymbols(tagDec, tagTable, h.tokenCount);
    std::vector<int> lits0 = v2DecodeSymbols(lit0Dec, litTable0, h.numLits0);
    std::vector<int> lits1 = v2DecodeSymbols(lit1Dec, litTable1, h.numLits1);

    OptionalRans distDec(distsData);
    BitReader extra(extraData.data, extraData.len);
    OutBuf out(originalSize, ctx.seed, ctx.seedLen);
    RepDists reps;
    size_t idx0 = 0, idx1 = 0;
    uint8_t prevByte = ctx.initialPrevByte();
    const auto& identLookup = getIsIdentLookup();

    for (int tag : tags) {
        if (tag == SIMPLE_TAG_LIT) {
            uint8_t byte = static_cast<uint8_t>(identLookup[prevByte]
                ? v2NextLiteral(lits0, idx0)
                : v2NextLiteral(lits1, idx1));
            out.push(byte);
            prevByte = byte;
        } else {
            size_t lenCode = static_cast<size_t>(tag - SIMPLE_TAG_MATCH_BASE);
            size_t length = decodeLength(extra, lenCode);
            size_t distance = simpleDistance(distDec, distTable, extra, reps);
            out.copyMatch(distance, length, &prevByte);
        }
    }

    return out.finish();
}

/** Marker 8: v1-compatible - "simple" tags, 16-entry v1 distance table, no rep distances. */
inline std::vector<uint8_t> decodeV2V1Compat(const uint8_t* data, size_t dataLen, size_t originalSize,
                                             const V2DecodeCtx& ctx) {
    size_t pos = ctx.bodyStart();
    V2Header h = v2ReadHeader(data, dataLen, pos);

    FreqTable tagTable  = v2ReadTableAny(data, dataLen, pos, SIMPLE_NUM_TAGS, ctx.fse);
    FreqTable litTable  = v2ReadTableAny(data, dataLen, pos, 256, ctx.fse);
    FreqTable distTable = v2ReadTableAny(data, dataLen, pos, V1_NUM_DIST_CODES, ctx.fse);

    V2Slice tagsData  = v2Take(data, dataLen, pos, h.tagsLen);
    V2Slice litsData  = v2Take(data, dataLen, pos, h.litsLen);
    V2Slice distsData = v2Take(data, dataLen, pos, h.distsLen);
    V2Slice extraData = v2Take(data, dataLen, pos, h.extraLen);

    OptionalRans tagDec(tagsData);
    OptionalRans litDec(litsData);
    std::vector<int> tags = v2DecodeSymbols(tagDec, tagTable, h.tokenCount);
    std::vector<int> lits = v2DecodeSymbols(litDec, litTable, h.numLits);

    OptionalRans distDec(distsData);
    BitReader extra(extraData.data, extraData.len);
    OutBuf out(originalSize, ctx.seed, ctx.seedLen);
    size_t litIdx = 0;

    for (int tag : tags) {
        if (tag == SIMPLE_TAG_LIT) {
            out.push(static_cast<uint8_t>(v2NextLiteral(lits, litIdx)));
        } else {
            size_t lenCode = static_cast<size_t>(tag - SIMPLE_TAG_MATCH_BASE);
            size_t length = decodeLength(extra, lenCode);
            size_t distance = v1CompatDistance(distDec, distTable, extra);
            out.copyMatch(distance, length, nullptr);
        }
    }

    return out.finish();
}

/**
 * Marker 9: v1-compatible with two ident-context literal tables.
 *
 * NOTE: `decodeLZV1Compat2Ctx` in src/byte-lz-v2.ts reads the joint-TAG table
 * sizes (NUM_TAGS / NUM_DIST_CODES) while `encodeBlockV1Compat2Ctx` writes the
 * v1-compat sizes (SIMPLE_NUM_TAGS / V1_NUM_DIST_CODES), so the JS decoder
 * cannot read its own marker-9 blocks. This implementation follows the ENCODER,
 * which is the wire format that actually exists, and matches plugins/rust.
 */
inline std::vector<uint8_t> decodeV2V1Compat2Ctx(const uint8_t* data, size_t dataLen, size_t originalSize,
                                                 const V2DecodeCtx& ctx) {
    size_t pos = ctx.bodyStart();
    V2Header2Ctx h = v2ReadHeader2Ctx(data, dataLen, pos);

    FreqTable tagTable  = v2ReadTableAny(data, dataLen, pos, SIMPLE_NUM_TAGS, ctx.fse);
    FreqTable litTable0 = v2ReadTableAny(data, dataLen, pos, 256, ctx.fse);
    FreqTable litTable1 = v2ReadTableAny(data, dataLen, pos, 256, ctx.fse);
    FreqTable distTable = v2ReadTableAny(data, dataLen, pos, V1_NUM_DIST_CODES, ctx.fse);

    V2Slice tagsData  = v2Take(data, dataLen, pos, h.tagsLen);
    V2Slice lits0Data = v2Take(data, dataLen, pos, h.lits0Len);
    V2Slice lits1Data = v2Take(data, dataLen, pos, h.lits1Len);
    V2Slice distsData = v2Take(data, dataLen, pos, h.distsLen);
    V2Slice extraData = v2Take(data, dataLen, pos, h.extraLen);

    OptionalRans tagDec(tagsData);
    OptionalRans lit0Dec(lits0Data);
    OptionalRans lit1Dec(lits1Data);
    std::vector<int> tags  = v2DecodeSymbols(tagDec, tagTable, h.tokenCount);
    std::vector<int> lits0 = v2DecodeSymbols(lit0Dec, litTable0, h.numLits0);
    std::vector<int> lits1 = v2DecodeSymbols(lit1Dec, litTable1, h.numLits1);

    OptionalRans distDec(distsData);
    BitReader extra(extraData.data, extraData.len);
    OutBuf out(originalSize, ctx.seed, ctx.seedLen);
    size_t idx0 = 0, idx1 = 0;
    uint8_t prevByte = ctx.initialPrevByte();
    const auto& identLookup = getIsIdentLookup();

    for (int tag : tags) {
        if (tag == SIMPLE_TAG_LIT) {
            uint8_t byte = static_cast<uint8_t>(identLookup[prevByte]
                ? v2NextLiteral(lits0, idx0)
                : v2NextLiteral(lits1, idx1));
            out.push(byte);
            prevByte = byte;
        } else {
            size_t lenCode = static_cast<size_t>(tag - SIMPLE_TAG_MATCH_BASE);
            size_t length = decodeLength(extra, lenCode);
            size_t distance = v1CompatDistance(distDec, distTable, extra);
            out.copyMatch(distance, length, &prevByte);
        }
    }

    return out.finish();
}

/** Dispatch one v2 block (markers 4-11) with A2/A3 context already resolved. */
inline std::vector<uint8_t> decodeV2Block(uint8_t marker, const uint8_t* data, size_t dataLen,
                                          size_t originalSize, const V2DecodeCtx& ctx) {
    switch (marker) {
        case 4:  return decodeV2NoCtx(data, dataLen, originalSize, ctx);
        case 5:  return decodeV22Ctx(data, dataLen, originalSize, ctx);
        case 6:  return decodeV2Simple(data, dataLen, originalSize, ctx);
        case 7:  return decodeV2Simple2Ctx(data, dataLen, originalSize, ctx);
        case 8:  return decodeV2V1Compat(data, dataLen, originalSize, ctx);
        case 9:  return decodeV2V1Compat2Ctx(data, dataLen, originalSize, ctx);
        case 10: throw std::runtime_error("Marker 10 (sparse) format is not supported");
        case 11: return decodeV28Ctx(data, dataLen, originalSize, ctx);
        default: break;
    }
    throw std::runtime_error("Unsupported v2 block marker");
}

/**
 * Decode LZ-compressed data (auto-detect block format).
 *
 * `seed` / `seedLen` are the A3 prefix dictionary (flag 0x19 frame version 2).
 * `originalSize` is then `seedLen + payloadLength` and only the tail is
 * returned; pass nullptr/0 for an ordinary dictionary-less block.
 */
inline std::vector<uint8_t> decodeLZ(const uint8_t* data, size_t dataLen, size_t originalSize,
                                     const uint8_t* seed = nullptr, size_t seedLen = 0) {
    if (dataLen == 0) {
        return {};
    }

    V2DecodeCtx ctx;
    ctx.seed = seedLen > 0 ? seed : nullptr;
    ctx.seedLen = seed != nullptr ? seedLen : 0;
    const bool seeded = ctx.seed != nullptr && ctx.seedLen > 0;

    // A seeded decode is only defined for the v2 block formats. Markers 0, 1,
    // 0x80 and the legacy Huffman block carry the payload without needing a
    // dictionary, so a seed arriving with one of them means the frame is
    // malformed - refuse rather than silently ignore the dictionary, which is
    // how a wrong-dictionary decode becomes a plausible wrong document.
    // Mirrors the same guard in src/byte-lz-v2.ts's decodeLZInternal.
    if (seeded && (data[0] == 0 || data[0] == 1 || data[0] == 0x80 ||
                   data[0] == 2 || data[0] == 3)) {
        throw std::runtime_error("Dictionary-seeded decode is not defined for this marker");
    }

    // Dispatch on the block marker. Markers 1 and 4-11 are the JavaScript
    // byte-lz-v2 block formats (see the section above); 12 is A2's wrapper,
    // announcing that the block it prefixes carries FSE-coded frequency tables;
    // 0x80 is the C++/Rust "simple rANS" block; anything else falls through to
    // the legacy Huffman block below. Adding a marker here without a decoder
    // silently produces garbage - that is exactly how buffered Text LZ was
    // broken until 2026-08-31. Keep this table in sync with plugins/rust/src/lz.rs.
    switch (data[0]) {
        case 0:    return {};
        case 1:    return decodeV2Raw(data, dataLen);
        case 4:
        case 5:
        case 6:
        case 7:
        case 8:
        case 9:
        case 10:
        case 11:
            return decodeV2Block(data[0], data, dataLen, originalSize, ctx);
        case FSE_TABLE_MARKER: {
            if (dataLen < 2) {
                throw std::runtime_error("Truncated FSE-table block: no inner marker");
            }
            ctx.fse = true;
            const uint8_t inner = data[1];
            // Marker 12 only ever wraps a table-carrying block. Marker 1 (raw
            // store) and marker 0 have no tables, so wrapping them would be
            // meaningless, and marker 10 has no decoder - name the refusal
            // instead of falling through to the Huffman branch, which would
            // return 70%-NUL garbage with no error.
            if (inner < 4 || inner > 11 || inner == 10) {
                throw std::runtime_error("Unsupported FSE-table inner marker");
            }
            return decodeV2Block(inner, data, dataLen, originalSize, ctx);
        }
        case 0x80: return decodeLZWithRANS(data, dataLen, originalSize);
        default:   break;
    }

    if (seeded) {
        throw std::runtime_error("Dictionary-seeded decode is not defined for this marker");
    }

    BitReader reader(data, dataLen);

    // Read flags byte
    reader.readBits(8);

    // Read Huffman table lengths
    std::vector<uint8_t> tagLengths(NUM_TAGS);
    for (int i = 0; i < NUM_TAGS; i++) {
        tagLengths[i] = static_cast<uint8_t>(reader.readBits(5));
    }

    std::vector<uint8_t> litLengths(256);
    for (int i = 0; i < 256; i++) {
        litLengths[i] = static_cast<uint8_t>(reader.readBits(5));
    }

    std::vector<uint8_t> distLengths(NUM_DIST_CODES);
    for (int i = 0; i < NUM_DIST_CODES; i++) {
        distLengths[i] = static_cast<uint8_t>(reader.readBits(5));
    }

    // Build decoders
    HuffmanDecoder tagDecoder, litDecoder, distDecoder;
    tagDecoder.buildFromLengths(tagLengths);
    litDecoder.buildFromLengths(litLengths);
    distDecoder.buildFromLengths(distLengths);

    // Decode tokens
    std::vector<uint8_t> output;
    output.reserve(originalSize);
    std::array<size_t, 3> repDists = {1, 1, 1};

    while (output.size() < originalSize) {
        size_t tag = tagDecoder.decode(reader);

        if (tag == static_cast<size_t>(TAG_LIT)) {
            // Literal
            uint8_t byte = static_cast<uint8_t>(litDecoder.decode(reader));
            output.push_back(byte);
        } else {
            // Match
            size_t lenCode;
            int repIdx;

            if (tag >= static_cast<size_t>(TAG_MATCH_EXPLICIT_BASE)) {
                lenCode = tag - TAG_MATCH_EXPLICIT_BASE;
                repIdx = -1;
            } else if (tag >= static_cast<size_t>(TAG_MATCH_REP2_BASE)) {
                lenCode = tag - TAG_MATCH_REP2_BASE;
                repIdx = 2;
            } else if (tag >= static_cast<size_t>(TAG_MATCH_REP1_BASE)) {
                lenCode = tag - TAG_MATCH_REP1_BASE;
                repIdx = 1;
            } else {
                lenCode = tag - TAG_MATCH_REP0_BASE;
                repIdx = 0;
            }

            // Decode length
            size_t length = decodeLength(reader, lenCode);

            // Decode or get distance
            size_t distance;
            if (repIdx < 0) {
                distance = decodeDistance(reader, distDecoder);
                // Update rep distances
                repDists[2] = repDists[1];
                repDists[1] = repDists[0];
                repDists[0] = distance;
            } else {
                distance = repDists[repIdx];
                // Rotate rep distances
                if (repIdx > 0) {
                    size_t usedDist = repDists[repIdx];
                    for (int i = repIdx; i > 0; i--) {
                        repDists[i] = repDists[i - 1];
                    }
                    repDists[0] = usedDist;
                }
            }

            // Copy from output
            if (distance > output.size()) {
                throw std::runtime_error("Invalid distance");
            }
            size_t srcPos = output.size() - distance;
            for (size_t i = 0; i < length; i++) {
                output.push_back(output[srcPos + (i % distance)]);
            }
        }
    }

    return output;
}

// =============================================================================
// PUBLIC DECODE API
// =============================================================================

/**
 * Decode BOOM LZ compressed text data
 * @param data Compressed data with BOOM header
 * @param dataLen Length of compressed data
 * @return Decompressed data
 * @throws std::runtime_error on decode error
 */
/**
 * A DECLARED output size refused before any buffer is sized from it: the frame says
 * more than max(64 KiB, 1024 x input) bytes. The same K and floor as libboom_lz
 * (BOOM_TEXT_DECLARED_K / _FLOOR), the Rust crate and the JS decoders. Vectors:
 * pact/ffi-outbuf-vectors.
 */
class DeclaredLimitError : public std::runtime_error {
public:
    explicit DeclaredLimitError(const std::string& what) : std::runtime_error(what) {}
};

constexpr uint64_t DECLARED_TRUST_K = 1024;
constexpr uint64_t DECLARED_TRUST_FLOOR = 64 * 1024;

/** `inputLen` is every byte the output may be built from: the frame, plus the
 *  dictionary for a flag 0x19 decode. */
inline void checkDeclaredSize(uint64_t declared, uint64_t inputLen) {
    const uint64_t tied = inputLen > (std::numeric_limits<uint64_t>::max)() / DECLARED_TRUST_K
                              ? (std::numeric_limits<uint64_t>::max)()
                              : inputLen * DECLARED_TRUST_K;
    const uint64_t bound = (std::max)(DECLARED_TRUST_FLOOR, tied);
    if (declared > bound) {
        throw DeclaredLimitError(
            "boom: a declared limit was exceeded (rc=-3): the frame declares " +
            std::to_string(declared) + " B, over max(64 KiB, 1024 x " + std::to_string(inputLen) +
            " input B) = " + std::to_string(bound) + " B; refused before allocating");
    }
}

inline std::vector<uint8_t> textDecode(const uint8_t* data, size_t dataLen) {
    // Check minimum size
    if (dataLen < 6) {
        throw std::runtime_error("Data too short");
    }

    // Check BOOM magic
    if (data[0] != 0x42 || data[1] != 0x4F || data[2] != 0x4F || data[3] != 0x4D) {
        throw std::runtime_error("Invalid BOOM header");
    }

    // Check version
    if (data[4] != 0x02) {
        throw std::runtime_error("Unsupported version");
    }

    // Check LZ flag: 0x01 = rANS LZ compressed, 0x06 = stored / uncompressed (store guard).
    // NOTE: 0x02 is FLAG_BINARY_LZ (a different format) — must NOT be accepted here.
    uint8_t flag = data[5];
    if (flag != 0x01 && flag != 0x06) {
        throw std::runtime_error("Not LZ compressed");
    }

    // Read original size (varint)
    size_t pos = 6;
    size_t originalSize = 0;
    int shift = 0;
    while (pos < dataLen) {
        uint8_t byte = data[pos++];
        originalSize |= static_cast<size_t>(byte & 0x7F) << shift;
        if ((byte & 0x80) == 0) break;
        shift += 7;
    }

    // Stored block: payload is the raw bytes verbatim (bounded by the frame itself).
    if (flag == 0x06) {
        if (originalSize > dataLen - pos) {
            throw std::runtime_error("Truncated stored block");
        }
        return std::vector<uint8_t>(data + pos, data + pos + originalSize);
    }

    // OutBuf is sized from this declaration: bound it by the frame first.
    checkDeclaredSize(originalSize, dataLen);

    // Decode compressed data
    return decodeLZ(data + pos, dataLen - pos, originalSize);
}

/**
 * Convenience overload for std::vector
 */
inline std::vector<uint8_t> textDecode(const std::vector<uint8_t>& data) {
    return textDecode(data.data(), data.size());
}

/**
 * Decode to string
 */
inline std::string textDecodeStr(const uint8_t* data, size_t dataLen) {
    auto decoded = textDecode(data, dataLen);
    return std::string(decoded.begin(), decoded.end());
}

inline std::string textDecodeStr(const std::vector<uint8_t>& data) {
    return textDecodeStr(data.data(), data.size());
}

} // namespace lz
} // namespace boom

#endif // BOOM_LZ_HPP
