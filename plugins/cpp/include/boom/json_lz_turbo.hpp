// JSON LZ Turbo (flag 0x16) decoder — header-only C++ port of src/json-lz-turbo.ts
// (the reference jsonLZTurboDecode) and the static-table rANS decoder from
// src/json-lz-static.ts.
//
// WIRE REALITY: the encoder ORs 3 mode bits into the top of the flag byte, so byte 5
// on the wire is 0x76 / 0x56 / 0x16 (etc.), NEVER a bare 0x16. decode() masks with
// (flag & 0x1F == 0x16) to accept the frame and (flag & 0xE0) to pick the sub-mode.
//
// Sub-modes this port decodes:
//   0x60 direct, no patterns           -> textDecode(inner)
//   0x40 direct, with value patterns    -> textDecode(inner) + restoreValuePatterns
//   0xE0 static tables, no patterns     -> static rANS decode + restoreDeltaEncoding
//   0x20 static tables, with patterns   -> static rANS decode + patterns + delta
//   0xA0 / 0xC0 numeric optimization     -> textDecode(inner) + patterns + delta + numeric
//   0x00 + 0x1F marker COLUMNAR          -> textDecode(inner) + patterns + columnar::restore
//   0x80 STRING EXTRACTION               -> textDecode(inner) + table split + patterns
//                                           + columnar::restoreStringExtraction
// COLUMNAR IS EMITTED ON REAL JSON (bare 0x16 on the wire): the reference encoder picks it
// for real github_torvalds_repos.json and the micro-json benchmark manifests (measured
// 2026-11-14; vectors in pact/turbo-vectors/columnar/). An earlier comment here claimed it
// was never emitted - that was false, and every FFI language refused those frames.
// STRING EXTRACTION IS EMITTED ON REAL JSON too (wire byte 0x96, e.g. github_prs_raw.json;
// vectors in pact/turbo-vectors/strext/). Ported 2026-11-14.
// Sub-mode NOT ported (fails LOUDLY rather than risk silent corruption):
//   0x00 without the columnar marker (legacy transform/dict, no longer emitted).
//
// DECOMPRESSION-AMPLIFICATION: the static path allocates `originalLength` bytes, a value
// the FRAME declares. A 20-byte frame can declare gigabytes, so the allocation is bounded
// against the compressed byte count (ceiling = min(HARD_CAP, max(FLOOR, compressedLen*K)))
// and the bound is charged BEFORE allocating. Removing it lets a crafted frame OOM.
#ifndef BOOM_JSON_LZ_TURBO_HPP
#define BOOM_JSON_LZ_TURBO_HPP

#include <cstdint>
#include <cstddef>
#include <climits>
#include <string>
#include <vector>
#include <array>
#include <stdexcept>
#include <unordered_map>
#include "boom/boom_lz.hpp"
#include "boom/json_static_tables.hpp"

namespace boom {
namespace json_turbo {

// Raised for a valid turbo frame whose sub-mode this port does not decode.
struct UnsupportedTurboMode : public std::runtime_error {
    explicit UnsupportedTurboMode(const std::string& m) : std::runtime_error(m) {}
};
// Raised when the frame's declared output size exceeds the amplification bound.
struct AmplificationGuard : public std::runtime_error {
    explicit AmplificationGuard(const std::string& m) : std::runtime_error(m) {}
};

inline constexpr int FLAG_JSON_LZ_TURBO = 0x16;

// ---- rANS constants (match src/json-lz-static.ts) ----
inline constexpr uint32_t RANS_L = 1u << 23;
inline constexpr uint32_t RANS_SCALE_BITS = 12;
inline constexpr uint32_t RANS_SCALE = 1u << RANS_SCALE_BITS; // 4096

// ---- LEN / DIST code tables (match src/json-lz-static.ts LEN_CODES / DIST_CODES) ----
struct CodeEntry { int mn; int extraBits; };

inline const std::array<CodeEntry, 27>& lenCodes() {
    static const std::array<CodeEntry, 27> t = {{
        {4,0},{5,0},{6,0},{7,0},{8,0},{9,0},{10,0},
        {11,1},{13,1},{15,1},{17,1},
        {19,2},{23,2},{27,2},{31,2},
        {35,3},{43,3},{51,3},{59,3},
        {67,4},{83,4},{99,4},{115,4},
        {131,5},{163,5},{195,5},{227,5},
    }};
    return t;
}
inline const std::array<CodeEntry, 22>& distCodes() {
    static const std::array<CodeEntry, 22> t = {{
        {1,0},{2,0},{3,1},{5,2},{9,3},{17,4},{33,5},{65,6},{129,7},{257,8},
        {513,9},{1025,10},{2049,11},{4097,12},{8193,13},{16385,14},{32769,15},
        {65537,16},{131073,17},{262145,18},{524289,19},{1048577,20},
    }};
    return t;
}

// ---- FreqTable with precomputed cumulative frequencies ----
struct FreqTable {
    const uint16_t* freqs;
    size_t n;
    std::vector<uint32_t> cumFreqs; // size n+1
    uint32_t total;
};

inline FreqTable buildStaticTable(const uint16_t* freqs, size_t n) {
    FreqTable t;
    t.freqs = freqs;
    t.n = n;
    t.cumFreqs.resize(n + 1);
    uint32_t cum = 0;
    for (size_t i = 0; i < n; ++i) { t.cumFreqs[i] = cum; cum += freqs[i]; }
    t.cumFreqs[n] = cum;
    t.total = cum;
    return t;
}

// Shared, built once.
inline const FreqTable& tagTable() {
    static FreqTable t = buildStaticTable(jsonStaticTagFreqs().data(), jsonStaticTagFreqs().size());
    return t;
}
inline const FreqTable& litTable() {
    static FreqTable t = buildStaticTable(jsonStaticLitFreqs().data(), jsonStaticLitFreqs().size());
    return t;
}
inline const FreqTable& distTable() {
    static FreqTable t = buildStaticTable(jsonStaticDistFreqs().data(), jsonStaticDistFreqs().size());
    return t;
}
inline const std::array<FreqTable, 8>& contextLitTables() {
    static std::array<FreqTable, 8> t = []{
        std::array<FreqTable, 8> r;
        const auto& src = jsonStaticContextLitFreqs();
        for (int c = 0; c < 8; ++c) r[c] = buildStaticTable(src[c].data(), src[c].size());
        return r;
    }();
    return t;
}

// ---- rANS static decoder (matches RANSStaticDecoder) ----
class RANSStaticDecoder {
public:
    RANSStaticDecoder(const uint8_t* data, size_t len) : data_(data), len_(len), pos_(0), state_(0) {
        for (int i = 0; i < 4 && pos_ < len_; ++i) {
            state_ = (state_ << 8) | data_[pos_++];
        }
    }
    uint32_t decode(const FreqTable& table) {
        uint32_t slot = state_ & (RANS_SCALE - 1);
        // binary search for symbol: largest i with cumFreqs[i] <= slot
        size_t lo = 0, hi = table.n - 1;
        while (lo < hi) {
            size_t mid = (lo + hi + 1) >> 1;
            if (table.cumFreqs[mid] <= slot) lo = mid; else hi = mid - 1;
        }
        uint32_t symbol = static_cast<uint32_t>(lo);
        uint32_t freq = table.freqs[symbol];
        uint32_t cumFreq = table.cumFreqs[symbol];
        state_ = freq * (state_ >> RANS_SCALE_BITS) + slot - cumFreq;
        while (state_ < RANS_L && pos_ < len_) {
            state_ = (state_ << 8) | data_[pos_++];
        }
        return symbol;
    }
private:
    const uint8_t* data_;
    size_t len_;
    size_t pos_;
    uint32_t state_;
};

// ---- bit reader for extra bits (matches BitReader) ----
class BitReader {
public:
    BitReader(const uint8_t* data, size_t len) : data_(data), len_(len), pos_(0), bits_(0), bitCount_(0) {}
    uint32_t read(uint32_t numBits) {
        while (bitCount_ < numBits && pos_ < len_) {
            bits_ |= static_cast<uint32_t>(data_[pos_++]) << bitCount_;
            bitCount_ += 8;
        }
        uint32_t mask = (numBits >= 32) ? 0xFFFFFFFFu : ((1u << numBits) - 1u);
        uint32_t result = bits_ & mask;
        bits_ >>= numBits;
        bitCount_ -= numBits;
        return result;
    }
private:
    const uint8_t* data_;
    size_t len_;
    size_t pos_;
    uint32_t bits_;
    uint32_t bitCount_;
};

// Read a LEB128 varint from `data` at `pos` (advances pos). Throws on truncation.
inline uint64_t readVarint(const uint8_t* data, size_t len, size_t& pos) {
    uint64_t result = 0; uint32_t shift = 0;
    while (true) {
        if (pos >= len) throw std::runtime_error("turbo: varint truncated");
        uint8_t b = data[pos++];
        result |= static_cast<uint64_t>(b & 0x7F) << shift;
        if ((b & 0x80) == 0) break;
        shift += 7;
        if (shift > 63) throw std::runtime_error("turbo: varint overflow");
    }
    return result;
}

// ---- amplification bound ----
// A tiny frame that declares gigabytes must be refused before allocation.
inline uint64_t amplificationCeiling(size_t compressedLen) {
    const uint64_t HARD_CAP = 256ull * 1024 * 1024; // 256 MB absolute ceiling
    const uint64_t FLOOR    = 1ull * 1024 * 1024;   // allow tiny frames to expand to 1 MB
    // K = 256: the measured worst case on 172 real static frames is
    // originalLength/clen = 4.47, so 256 is a ~57x safety margin while still refusing
    // a tiny frame that declares gigabytes. Tie the bound to the INPUT, never the
    // attacker-declared output length (CLAUDE.md DECOMPRESSION-AMPLIFICATION).
    const uint64_t K        = 256;
    uint64_t byTied = static_cast<uint64_t>(compressedLen) * K;
    uint64_t ceil = byTied > FLOOR ? byTied : FLOOR;
    return ceil < HARD_CAP ? ceil : HARD_CAP;
}

// ---- tag layout (matches src/json-lz-static.ts) ----
inline constexpr uint32_t TAG_LIT = 0;
inline constexpr uint32_t TAG_MATCH_REP0_BASE = 1;
inline constexpr uint32_t TAG_MATCH_REP1_BASE = 28;
inline constexpr uint32_t TAG_MATCH_REP2_BASE = 55;
inline constexpr uint32_t TAG_MATCH_EXPLICIT_BASE = 82;

// 8-context literal classifier (matches LIT_CONTEXT_8_LOOKUP)
inline const std::array<uint8_t, 256>& litContext8Lookup() {
    static std::array<uint8_t, 256> t = []{
        std::array<uint8_t, 256> r{};
        for (int i = 0; i < 256; ++i) {
            if (i >= 0x61 && i <= 0x7A) r[i] = 0;
            else if (i >= 0x41 && i <= 0x5A) r[i] = 1;
            else if (i >= 0x30 && i <= 0x39) r[i] = 2;
            else if (i == 0x20 || i == 0x09 || i == 0x0A || i == 0x0D) r[i] = 3;
            else if (i == 0x7B || i == 0x7D || i == 0x5B || i == 0x5D ||
                     i == 0x28 || i == 0x29 || i == 0x3B || i == 0x3A || i == 0x2C) r[i] = 4;
            else if (i == 0x2B || i == 0x2D || i == 0x2A || i == 0x2F ||
                     i == 0x3D || i == 0x21 || i == 0x3C || i == 0x3E ||
                     i == 0x26 || i == 0x7C || i == 0x25 || i == 0x5E ||
                     i == 0x7E || i == 0x40 || i == 0x23 || i == 0x24) r[i] = 5;
            else if (i == 0x22 || i == 0x27) r[i] = 6;
            else r[i] = 7;
        }
        return r;
    }();
    return t;
}

// Reconstruct the LZ token stream common to both static markers. `ctx8` selects
// per-context literal streams (marker 8) vs a single stream (marker 7).
inline std::vector<uint8_t> staticReconstruct(
    uint64_t originalLength,
    const std::vector<uint32_t>& tags,
    const std::vector<std::vector<uint32_t>>& lits, // [ctx][k]; marker7 uses lits[0]
    const std::vector<uint32_t>& dists,
    const uint8_t* extraData, size_t extraLen,
    bool ctx8)
{
    std::vector<uint8_t> output(static_cast<size_t>(originalLength));
    size_t outPos = 0;
    std::array<size_t, 8> litIdxs{};
    size_t distIdx = 0;
    int64_t repDists[3] = {0, 0, 0};
    uint32_t prevByte = 0;
    BitReader bitReader(extraData, extraLen);

    const auto& lcodes = lenCodes();
    const auto& dcodes = distCodes();

    for (uint32_t tag : tags) {
        if (tag == TAG_LIT) {
            int ctx = ctx8 ? litContext8Lookup()[prevByte] : 0;
            if (litIdxs[ctx] >= lits[ctx].size()) throw std::runtime_error("turbo: lit underflow");
            uint32_t lit = lits[ctx][litIdxs[ctx]++];
            if (outPos >= output.size()) throw std::runtime_error("turbo: output overflow");
            output[outPos++] = static_cast<uint8_t>(lit);
            prevByte = lit;
        } else {
            int repIdx; uint32_t lenCode;
            if (tag >= TAG_MATCH_EXPLICIT_BASE) { repIdx = -1; lenCode = tag - TAG_MATCH_EXPLICIT_BASE; }
            else if (tag >= TAG_MATCH_REP2_BASE) { repIdx = 2; lenCode = tag - TAG_MATCH_REP2_BASE; }
            else if (tag >= TAG_MATCH_REP1_BASE) { repIdx = 1; lenCode = tag - TAG_MATCH_REP1_BASE; }
            else { repIdx = 0; lenCode = tag - TAG_MATCH_REP0_BASE; }

            if (lenCode >= lcodes.size()) throw std::runtime_error("turbo: bad len code");
            const CodeEntry& lenEntry = lcodes[lenCode];
            uint32_t length = static_cast<uint32_t>(lenEntry.mn);
            if (lenEntry.extraBits > 0) length += bitReader.read(static_cast<uint32_t>(lenEntry.extraBits));

            int64_t distance;
            if (repIdx >= 0) {
                distance = repDists[repIdx];
            } else {
                if (distIdx >= dists.size()) throw std::runtime_error("turbo: dist underflow");
                uint32_t distCode = dists[distIdx++];
                if (distCode >= dcodes.size()) throw std::runtime_error("turbo: bad dist code");
                const CodeEntry& distEntry = dcodes[distCode];
                distance = distEntry.mn;
                if (distEntry.extraBits > 0) distance += static_cast<int64_t>(bitReader.read(static_cast<uint32_t>(distEntry.extraBits)));
            }

            if (repIdx < 0) { repDists[2] = repDists[1]; repDists[1] = repDists[0]; repDists[0] = distance; }
            else if (repIdx == 1) { int64_t tmp = repDists[1]; repDists[1] = repDists[0]; repDists[0] = tmp; }
            else if (repIdx == 2) { int64_t tmp = repDists[2]; repDists[2] = repDists[1]; repDists[1] = repDists[0]; repDists[0] = tmp; }

            int64_t matchStart = static_cast<int64_t>(outPos) - distance;
            if (matchStart < 0 || outPos + length > output.size())
                throw std::runtime_error("turbo: match out of range");
            for (uint32_t i = 0; i < length; ++i) {
                uint8_t b = output[static_cast<size_t>(matchStart) + i];
                output[outPos++] = b;
                prevByte = b;
            }
        }
    }
    return output;
}

// Static decode, marker 7 (single-context literals) and marker 8 (8-context literals).
inline std::vector<uint8_t> jsonLZStaticDecode(const uint8_t* compressed, size_t clen) {
    if (clen == 0) return {};
    size_t pos = 0;
    uint8_t marker = compressed[pos++];
    uint64_t originalLength = readVarint(compressed, clen, pos);
    if (originalLength == 0) return {};
    // (1) The DECLARED output size is attacker-controlled, so bound it against the
    // compressed byte count (an INPUT-tied work budget), never trust it on its own.
    if (originalLength > amplificationCeiling(clen))
        throw AmplificationGuard("turbo static: declared length exceeds amplification bound");

    // Overflow-safe slice: never forms `pos + sz` (which can wrap for an untrusted
    // frame), always `sz > clen - pos` with the invariant pos <= clen. Advances pos.
    auto take = [&](uint64_t sz) -> const uint8_t* {
        if (pos > clen || sz > static_cast<uint64_t>(clen - pos))
            throw std::runtime_error("turbo static: stream exceeds frame");
        const uint8_t* p = compressed + pos;
        pos += static_cast<size_t>(sz);
        return p;
    };

    // (2) Symbol-count budget tied to the SPECIFIC rANS STREAM that carries it, not to
    // originalLength and not to the whole frame. A static-table rANS stream can encode
    // at most 1/H_min symbols per byte; the most skewed table here (the tag table, with
    // the dominant symbol at 3448/4096) gives H_min = 0.248 bits -> ~32.25 symbols/byte,
    // an information-theoretic HARD ceiling that no stream can exceed. MAX_SYM_PER_BYTE
    // = 34 adds a small margin. Each count drives a uint32_t vector, so an unbounded
    // count is a memory bomb even when originalLength and the stream sizes look plausible.
    const uint64_t MAX_SYM_PER_BYTE = 34;
    auto capByStream = [&](uint64_t count, uint64_t streamBytes, const char* what) {
        // streamBytes <= clen <= INT_MAX, so streamBytes*34 cannot overflow uint64.
        if (count > streamBytes * MAX_SYM_PER_BYTE || count > originalLength)
            throw AmplificationGuard(std::string("turbo static: ") + what
                                     + " count exceeds its stream/output budget");
    };

    if (marker == 7) {
        // Read the whole header FIRST (cheap varints, no allocation), THEN validate
        // every count against its own stream before taking streams or allocating.
        uint64_t tokenCount = readVarint(compressed, clen, pos);
        uint64_t litCount   = readVarint(compressed, clen, pos);
        uint64_t distCount  = readVarint(compressed, clen, pos);
        uint64_t tagsSize   = readVarint(compressed, clen, pos);
        uint64_t litsSize   = readVarint(compressed, clen, pos);
        uint64_t distsSize  = readVarint(compressed, clen, pos);
        uint64_t extraSize  = readVarint(compressed, clen, pos);

        capByStream(tokenCount, tagsSize, "token");
        capByStream(litCount,   litsSize, "literal");
        capByStream(distCount,  distsSize, "distance");
        // Structural invariant: every literal and every explicit distance consumes a
        // token, so literals + distances <= tokens, exactly.
        if (litCount > tokenCount || distCount > tokenCount || litCount + distCount > tokenCount)
            throw AmplificationGuard("turbo static: literal+distance count exceeds token count");

        const uint8_t* tagsData  = take(tagsSize);
        const uint8_t* litsData  = take(litsSize);
        const uint8_t* distsData = take(distsSize);
        const uint8_t* extraData = take(extraSize);

        RANSStaticDecoder tagDec(tagsData, static_cast<size_t>(tagsSize));
        RANSStaticDecoder litDec(litsData, static_cast<size_t>(litsSize));
        RANSStaticDecoder distDec(distsData, static_cast<size_t>(distsSize));

        std::vector<uint32_t> tags(tokenCount);
        for (size_t i = 0; i < tags.size(); ++i) tags[i] = tagDec.decode(tagTable());
        std::vector<std::vector<uint32_t>> lits(8);
        lits[0].resize(static_cast<size_t>(litCount));
        for (size_t i = 0; i < lits[0].size(); ++i) lits[0][i] = litDec.decode(litTable());
        std::vector<uint32_t> dists(static_cast<size_t>(distCount));
        for (size_t i = 0; i < dists.size(); ++i) dists[i] = distDec.decode(distTable());

        return staticReconstruct(originalLength, tags, lits, dists,
                                 extraData, static_cast<size_t>(extraSize), false);
    } else if (marker == 8) {
        uint64_t tokenCount = readVarint(compressed, clen, pos);
        std::array<uint64_t, 8> litCounts{};
        for (int c = 0; c < 8; ++c) litCounts[c] = readVarint(compressed, clen, pos);
        uint64_t distCount = readVarint(compressed, clen, pos);
        uint64_t tagsSize  = readVarint(compressed, clen, pos);
        std::array<uint64_t, 8> litSizes{};
        for (int c = 0; c < 8; ++c) litSizes[c] = readVarint(compressed, clen, pos);
        uint64_t distsSize = readVarint(compressed, clen, pos);
        uint64_t extraSize = readVarint(compressed, clen, pos);

        capByStream(tokenCount, tagsSize, "token");
        capByStream(distCount,  distsSize, "distance");
        uint64_t litTotal = 0;
        for (int c = 0; c < 8; ++c) { capByStream(litCounts[c], litSizes[c], "literal"); litTotal += litCounts[c]; }
        if (litTotal > tokenCount || distCount > tokenCount || litTotal + distCount > tokenCount)
            throw AmplificationGuard("turbo static8: literal+distance count exceeds token count");

        const uint8_t* tagsData = take(tagsSize);
        std::array<const uint8_t*, 8> litData{};
        for (int c = 0; c < 8; ++c) litData[c] = take(litSizes[c]);
        const uint8_t* distsData = take(distsSize);
        const uint8_t* extraData = take(extraSize);

        RANSStaticDecoder tagDec(tagsData, static_cast<size_t>(tagsSize));
        std::vector<uint32_t> tags(tokenCount);
        for (size_t i = 0; i < tags.size(); ++i) tags[i] = tagDec.decode(tagTable());

        std::vector<std::vector<uint32_t>> lits(8);
        const auto& ctxTables = contextLitTables();
        for (int c = 0; c < 8; ++c) {
            RANSStaticDecoder litDec(litData[c], static_cast<size_t>(litSizes[c]));
            lits[c].resize(litCounts[c]);
            for (size_t i = 0; i < lits[c].size(); ++i) lits[c][i] = litDec.decode(ctxTables[c]);
        }
        RANSStaticDecoder distDec(distsData, static_cast<size_t>(distsSize));
        std::vector<uint32_t> dists(distCount);
        for (size_t i = 0; i < dists.size(); ++i) dists[i] = distDec.decode(distTable());

        return staticReconstruct(originalLength, tags, lits, dists,
                                 extraData, static_cast<size_t>(extraSize), true);
    }
    throw std::runtime_error("turbo static: unknown marker");
}

// ---- value-pattern restore (matches VALUE_PATTERNS / getMarkerChar / restoreValuePatterns) ----
inline const std::vector<std::string>& valuePatterns() {
    static const std::vector<std::string> p = {
        "\":", ":[", "],", "[0", ",0", "{\"", "},", "0.",
        "\":[", "\":0", "\":1", "\"}]", "},{", "],[", "\":n", "\":t", "\":f",
        "[0,", ",0,", ",0]", "\":{\"", ":[\"", "0.1", "0.8",
    };
    return p;
}
inline char markerChar(int index) {
    int code = 1 + index;        // MARKER_START = 0x01
    if (code >= 0x09) code++;    // skip TAB
    if (code >= 0x0A) code++;    // skip LF
    if (code >= 0x0D) code++;    // skip CR
    return static_cast<char>(code);
}
inline std::string replaceAll(const std::string& s, const std::string& from, const std::string& to) {
    if (from.empty()) return s;
    std::string out;
    out.reserve(s.size());
    size_t i = 0;
    while (i < s.size()) {
        size_t j = s.find(from, i);
        if (j == std::string::npos) { out.append(s, i, std::string::npos); break; }
        out.append(s, i, j - i);
        out.append(to);
        i = j + from.size();
    }
    return out;
}
// `budget` bounds the post-expansion size against the INPUT-tied ceiling: each
// 1-byte marker expands to a <=4-byte pattern, so growth is bounded, but we still
// refuse to materialise more than the ceiling permits.
inline void checkBudget(size_t sz, size_t budget) {
    if (sz > budget) throw AmplificationGuard("turbo: restore output exceeds input-tied budget");
}
inline std::string restoreValuePatterns(const std::string& text, size_t budget) {
    const auto& pats = valuePatterns();
    std::string result = text;
    for (int i = static_cast<int>(pats.size()) - 1; i >= 0; --i) {
        std::string marker(1, markerChar(i));
        result = replaceAll(result, marker, pats[i]);
        checkBudget(result.size(), budget);
    }
    return result;
}
// Strict int64 parse: optional '-', then one or more digits, whole token consumed.
// Rejects empty/invalid tokens (adversarial input) instead of silently treating as 0.
inline int64_t parseStrictInt64(const std::string& s) {
    if (s.empty()) throw std::runtime_error("turbo: empty integer token");
    size_t i = 0; bool neg = false;
    if (s[0] == '-') { neg = true; i = 1; if (s.size() == 1) throw std::runtime_error("turbo: lone minus"); }
    int64_t v = 0;
    for (; i < s.size(); ++i) {
        char c = s[i];
        if (c < '0' || c > '9') throw std::runtime_error("turbo: non-digit in integer token");
        int d = c - '0';
        // checked: v = v*10 + d (track against int64 range)
        if (v > (INT64_MAX - d) / 10) throw std::runtime_error("turbo: integer token overflow");
        v = v * 10 + d;
    }
    return neg ? -v : v;
}

// ---- delta restore (matches restoreDeltaEncoding regex /\["#D(-?\d+)\|([^\]"]+)"\]/g) ----
inline std::string formatInt64(int64_t v) {
    return std::to_string(v);
}
inline std::string restoreDeltaEncoding(const std::string& json, size_t budget) {
    // Find literal ["#D<base>|<deltas>"] and expand to [v0,v1,...].
    std::string out;
    out.reserve(json.size());
    size_t i = 0;
    const std::string prefix = "[\"#D";
    while (i < json.size()) {
        size_t start = json.find(prefix, i);
        if (start == std::string::npos) { out.append(json, i, std::string::npos); break; }
        // scan base: -?\d+
        size_t p = start + prefix.size();
        size_t baseBeg = p;
        if (p < json.size() && json[p] == '-') p++;
        size_t digBeg = p;
        while (p < json.size() && json[p] >= '0' && json[p] <= '9') p++;
        bool ok = (p > digBeg) && p < json.size() && json[p] == '|';
        if (!ok) { // not a match; emit through the prefix start and resume one char on
            out.append(json, i, (start - i) + 1); checkBudget(out.size(), budget); i = start + 1; continue;
        }
        std::string baseStr = json.substr(baseBeg, p - baseBeg);
        p++; // skip '|'
        // deltas: [^\]"]+  (one or more chars that are not ] or ")
        size_t dBeg = p;
        while (p < json.size() && json[p] != ']' && json[p] != '"') p++;
        if (p >= json.size()) { // SINGLE PASS: no terminator anywhere after -> copy rest, done
            out.append(json, i, std::string::npos); checkBudget(out.size(), budget); break;
        }
        // must be followed by "]
        bool tail = (p > dBeg) && (p + 1 < json.size()) && json[p] == '"' && json[p + 1] == ']';
        if (!tail) { out.append(json, i, (start - i) + 1); checkBudget(out.size(), budget); i = start + 1; continue; }
        std::string deltasStr = json.substr(dBeg, p - dBeg);
        // emit expansion
        out.append(json, i, start - i);
        int64_t base;
        try { base = parseStrictInt64(baseStr); }
        catch (...) { out.append(json, start, (p + 2) - start); checkBudget(out.size(), budget); i = p + 2; continue; }
        out.push_back('[');
        int64_t current = base;
        bool first = true;
        size_t q = 0;
        while (q <= deltasStr.size()) {
            size_t comma = deltasStr.find(',', q);
            std::string tok = deltasStr.substr(q, comma == std::string::npos ? std::string::npos : comma - q);
            int64_t d = parseStrictInt64(tok); // throws on empty/invalid (adversarial)
            // checked current += d
            if ((d > 0 && current > INT64_MAX - d) || (d < 0 && current < INT64_MIN - d))
                throw std::runtime_error("turbo: delta sum overflow");
            current += d;
            if (!first) out.push_back(',');
            out.append(formatInt64(current));
            checkBudget(out.size(), budget);
            first = false;
            if (comma == std::string::npos) break;
            q = comma + 1;
        }
        out.push_back(']');
        checkBudget(out.size(), budget);
        i = p + 2; // past "]
    }
    return out;
}

// ---- numeric-array restore (matches restoreNumericArrays regex /\[#(\d+)\|([^\]]+)\]/g) ----
inline std::string restoreNumericArrays(const std::string& json, size_t budget) {
    std::string out;
    out.reserve(json.size());
    size_t i = 0;
    const std::string prefix = "[#";
    while (i < json.size()) {
        size_t start = json.find(prefix, i);
        if (start == std::string::npos) { out.append(json, i, std::string::npos); break; }
        size_t p = start + prefix.size();
        size_t digBeg = p;
        while (p < json.size() && json[p] >= '0' && json[p] <= '9') p++;
        bool ok = (p > digBeg) && p < json.size() && json[p] == '|';
        if (!ok) { out.append(json, i, (start - i) + 1); checkBudget(out.size(), budget); i = start + 1; continue; }
        p++; // skip '|'
        size_t numBeg = p;
        while (p < json.size() && json[p] != ']') p++;
        if (p >= json.size()) { // SINGLE PASS: no ']' anywhere after -> copy rest, done
            out.append(json, i, std::string::npos); checkBudget(out.size(), budget); break;
        }
        std::string numbers = json.substr(numBeg, p - numBeg);
        out.append(json, i, start - i);
        out.push_back('[');
        out.append(numbers);
        out.push_back(']');
        checkBudget(out.size(), budget);
        i = p + 1; // past ]
    }
    return out;
}

// Decode a full BOOM Text LZ inner frame (flag 0x01 / 0x06) to a string, FAIL-CLOSED
// and output-bounded. boom::lz::textDecode allocates exactly the size the inner frame
// declares at offset 6, so a crafted inner frame is a decompression bomb unless the
// declared size is refused BEFORE the call. Mirrors boom_text_decode's guard.
//   outerOriginalLength is the turbo frame's own declared output, in UTF-16 UNITS (the
//   JS encoder writes `json.length`); the inner frame declares UTF-8 BYTES. One UTF-16
//   unit is at most 3 UTF-8 bytes and the numeric / string-table prefixes add a small
//   constant, so the cross-check is declared <= INNER_PER_OUTER (4) x outer. Comparing
//   the two raw refused valid frames for non-ASCII documents (fixed 2026-11-14).
inline constexpr uint64_t INNER_PER_OUTER = 4;
inline std::string textDecodeToString(const uint8_t* data, size_t len, uint64_t outerOriginalLength) {
    if (len < 7 || data[0] != 0x42 || data[1] != 0x4F || data[2] != 0x4F || data[3] != 0x4D
        || data[4] != 0x02 || (data[5] != 0x01 && data[5] != 0x06))
        throw std::runtime_error("turbo: inner frame is not BOOM v2 Text LZ (0x01/0x06)");
    // parse inner declared size (varint at offset 6), rejecting a truncated/over-long one
    uint64_t declared = 0; uint32_t shift = 0; size_t p = 6; bool ok = false;
    while (p < len) {
        uint8_t b = data[p++];
        declared |= static_cast<uint64_t>(b & 0x7F) << shift;
        if ((b & 0x80) == 0) { ok = true; break; }
        shift += 7;
        if (shift > 63) throw std::runtime_error("turbo: inner length varint overflow");
    }
    if (!ok) throw std::runtime_error("turbo: inner length varint truncated");
    const uint64_t ceil = amplificationCeiling(len);
    if (declared > ceil || declared > static_cast<uint64_t>(INT_MAX))
        throw AmplificationGuard("turbo: inner declared size exceeds amplification bound");
    if (outerOriginalLength && outerOriginalLength <= UINT64_MAX / INNER_PER_OUTER
        && declared > INNER_PER_OUTER * outerOriginalLength)
        throw AmplificationGuard("turbo: inner declared size exceeds outer output length");
    auto decoded = boom::lz::textDecode(data, len);
    return std::string(reinterpret_cast<const char*>(decoded.data()), decoded.size());
}

// ================= structural restores (columnar 0x00+0x1F, string-extraction 0x80) =====
//
// Reference: restoreFromColumnar()/fromColumnar() and the 0x80 branch (restoreStrings)
// in src/json-lz-turbo.ts. The JS decoder does JSON.parse -> rebuild -> JSON.stringify.
// This port never builds values: it parses the payload into SPANS and re-emits every
// scalar token verbatim, regenerating only the structural punctuation. That is
// byte-identical to the JS output for every payload the reference encoder can emit,
// because the payload is itself JSON.stringify output (both candidates are only tried
// when JSON.stringify(JSON.parse(x)) === x), on which parse+stringify is the identity
// for every scalar token. Rows are rebuilt in __k__ order with every column value
// INCLUDING null (the pre-a9bdc567 JS skip-null bug is not ported).
//
// FAIL-CLOSED: anything outside the shape the encoder emits is REFUSED, never guessed
// at - invalid UTF-8, invalid JSON, a columnar node with an unknown key, duplicate /
// missing / reordered columns, a column whose length is not __r__, a non-integer __r__,
// __x__ extras (unreachable: detectTabularArray() is strict, so toColumnar() never
// emits them), a string table that is not an array of strings, a non-canonical table
// length. The JS decoder (2026-11-14) refuses the same shapes.
// NOT closed (hand-built frames only, never encoder output): JS JSON.parse collapses
// duplicate object keys and re-sorts integer-like keys of ordinary objects, and
// re-serialises non-canonical number tokens; this port copies them verbatim.
//
// DECOMPRESSION-AMPLIFICATION, charged against min(256 MiB, 1024 * frameBytes):
//   * the PARSE TREE: PARSE_NODE_COST (24 B) per JSON value, charged as each node is
//     pushed, so a node-dense payload is refused before the tree outgrows the budget;
//   * the OUTPUT: exact size computed first (saturating), BEFORE allocation - a
//     columnar node repeats every key once PER ROW, and a string-table entry can be
//     referenced by every marker.
// Column names are matched through a hash map (no O(k^2) on a many-keys frame), and
// each validated columnar view is computed once in size() and reused by emit().
namespace columnar {

inline constexpr size_t MAX_DEPTH = 512;
inline constexpr uint64_t PARSE_NODE_COST = 24; // sizeof(Node) 20 + one kid index 4

inline uint64_t budgetFor(size_t frameBytes) {
    const uint64_t HARD_CAP = 256ull * 1024 * 1024;
    const uint64_t K = 1024;
    uint64_t tied = static_cast<uint64_t>(frameBytes) > HARD_CAP / K
                        ? HARD_CAP : static_cast<uint64_t>(frameBytes) * K;
    return tied < HARD_CAP ? tied : HARD_CAP;
}

inline uint64_t satAdd(uint64_t a, uint64_t b) { return (a > UINT64_MAX - b) ? UINT64_MAX : a + b; }
inline uint64_t satMul(uint64_t a, uint64_t b) { return (a != 0 && b > UINT64_MAX / a) ? UINT64_MAX : a * b; }

struct Corrupt : public std::runtime_error {
    explicit Corrupt(const std::string& m) : std::runtime_error("turbo columnar: " + m) {}
};

enum Kind : uint8_t { K_NUMBER, K_STRING, K_TRUE, K_FALSE, K_NULL, K_ARRAY, K_OBJECT };

// 20 bytes. Offsets fit in 32 bits: every payload is <= 256 MiB (text ceiling).
struct Node {
    Kind kind;
    uint32_t beg = 0, end = 0;   // raw token span (scalars / strings)
    uint32_t first = 0, count = 0; // children in `kids` (object: key,value pairs -> 2*count)
};

// Strict UTF-8 (RFC 3629): no overlongs, no surrogates, max U+10FFFF. JS decodes the
// inner payload with TextDecoder, which would silently substitute U+FFFD.
inline void validateUtf8(const std::string& s) {
    const auto* p = reinterpret_cast<const unsigned char*>(s.data());
    size_t n = s.size(), i = 0;
    while (i < n) {
        unsigned c = p[i];
        if (c < 0x80) { ++i; continue; }
        size_t len; unsigned lo = 0x80, hi = 0xBF;
        if (c >= 0xC2 && c <= 0xDF) len = 2;
        else if (c >= 0xE0 && c <= 0xEF) { len = 3; if (c == 0xE0) lo = 0xA0; if (c == 0xED) hi = 0x9F; }
        else if (c >= 0xF0 && c <= 0xF4) { len = 4; if (c == 0xF0) lo = 0x90; if (c == 0xF4) hi = 0x8F; }
        else throw Corrupt("payload is not valid UTF-8");
        if (n - i < len) throw Corrupt("payload is not valid UTF-8");
        if (p[i + 1] < lo || p[i + 1] > hi) throw Corrupt("payload is not valid UTF-8");
        for (size_t k = 2; k < len; ++k)
            if (p[i + k] < 0x80 || p[i + k] > 0xBF) throw Corrupt("payload is not valid UTF-8");
        i += len;
    }
}

// Shared parse-tree charge: one counter can span several trees of the same frame.
struct ParseCharge {
    uint64_t budget;
    uint64_t charged = 0;
};

class Tree {
public:
    Tree(const std::string& s, ParseCharge& charge) : s_(s), charge_(charge) {
        if (s.size() > UINT32_MAX) throw AmplificationGuard("turbo: structured payload exceeds 4 GiB");
    }

    size_t parseDocument(size_t start) {
        size_t pos = start;
        skipWs(pos);
        size_t root = parseValue(pos, 0);
        skipWs(pos);
        if (pos != s_.size()) throw Corrupt("trailing bytes after JSON value");
        stack_.clear();
        stack_.shrink_to_fit();
        return root;
    }

    // Decode a string token to its (WTF-8) value - used only to COMPARE / inspect.
    std::string strValue(const Node& n) const {
        std::string out;
        size_t i = n.beg + 1, e = n.end - 1;
        while (i < e) {
            char c = s_[i];
            if (c != '\\') { out.push_back(c); ++i; continue; }
            char x = s_[i + 1];
            i += 2;
            switch (x) {
                case '"': out.push_back('"'); break;
                case '\\': out.push_back('\\'); break;
                case '/': out.push_back('/'); break;
                case 'b': out.push_back('\b'); break;
                case 'f': out.push_back('\f'); break;
                case 'n': out.push_back('\n'); break;
                case 'r': out.push_back('\r'); break;
                case 't': out.push_back('\t'); break;
                default: { // 'u' (grammar already validated)
                    uint32_t cp = hex4(i); i += 4;
                    if (cp >= 0xD800 && cp <= 0xDBFF && i + 6 <= e && s_[i] == '\\' && s_[i + 1] == 'u') {
                        uint32_t lo = hex4(i + 2);
                        if (lo >= 0xDC00 && lo <= 0xDFFF) { cp = 0x10000 + ((cp - 0xD800) << 10) + (lo - 0xDC00); i += 6; }
                    }
                    appendUtf8(out, cp);
                }
            }
        }
        return out;
    }

    const Node& node(size_t i) const { return nodes_[i]; }
    size_t kid(size_t i) const { return kids_[i]; }
    size_t nodeCount() const { return nodes_.size(); }
    const std::string& text() const { return s_; }

private:
    const std::string& s_;
    ParseCharge& charge_;
    std::vector<Node> nodes_;
    std::vector<uint32_t> kids_;
    std::vector<uint32_t> stack_; // ONE scratch stack for every open container

    static bool isWs(char c) { return c == ' ' || c == '\t' || c == '\n' || c == '\r'; }
    void skipWs(size_t& pos) const { while (pos < s_.size() && isWs(s_[pos])) ++pos; }
    static int hexVal(char c) {
        if (c >= '0' && c <= '9') return c - '0';
        if (c >= 'a' && c <= 'f') return c - 'a' + 10;
        if (c >= 'A' && c <= 'F') return c - 'A' + 10;
        return -1;
    }
    uint32_t hex4(size_t at) const {
        uint32_t v = 0;
        for (size_t k = 0; k < 4; ++k) v = (v << 4) | static_cast<uint32_t>(hexVal(s_[at + k]));
        return v;
    }
    static void appendUtf8(std::string& out, uint32_t cp) {
        if (cp < 0x80) out.push_back(static_cast<char>(cp));
        else if (cp < 0x800) { out.push_back(static_cast<char>(0xC0 | (cp >> 6))); out.push_back(static_cast<char>(0x80 | (cp & 0x3F))); }
        else if (cp < 0x10000) { out.push_back(static_cast<char>(0xE0 | (cp >> 12))); out.push_back(static_cast<char>(0x80 | ((cp >> 6) & 0x3F))); out.push_back(static_cast<char>(0x80 | (cp & 0x3F))); }
        else { out.push_back(static_cast<char>(0xF0 | (cp >> 18))); out.push_back(static_cast<char>(0x80 | ((cp >> 12) & 0x3F))); out.push_back(static_cast<char>(0x80 | ((cp >> 6) & 0x3F))); out.push_back(static_cast<char>(0x80 | (cp & 0x3F))); }
    }

    // Every node is charged BEFORE it is stored: the tree can never outgrow the budget.
    uint32_t push(const Node& n) {
        charge_.charged += PARSE_NODE_COST;
        if (charge_.charged > charge_.budget)
            throw AmplificationGuard("turbo: parse tree exceeds input-tied budget");
        nodes_.push_back(n);
        return static_cast<uint32_t>(nodes_.size() - 1);
    }
    static Node span(Kind k, size_t beg, size_t end) {
        Node n{k}; n.beg = static_cast<uint32_t>(beg); n.end = static_cast<uint32_t>(end); return n;
    }

    uint32_t parseString(size_t& pos) {
        size_t beg = pos++;
        while (true) {
            if (pos >= s_.size()) throw Corrupt("unterminated string");
            unsigned char c = static_cast<unsigned char>(s_[pos]);
            if (c == '"') { ++pos; break; }
            if (c < 0x20) throw Corrupt("raw control character in string");
            if (c == '\\') {
                if (pos + 1 >= s_.size()) throw Corrupt("unterminated escape");
                char x = s_[pos + 1];
                if (x == 'u') {
                    if (pos + 6 > s_.size()) throw Corrupt("short \\u escape");
                    for (size_t k = 2; k < 6; ++k) if (hexVal(s_[pos + k]) < 0) throw Corrupt("bad \\u escape");
                    pos += 6;
                } else if (x == '"' || x == '\\' || x == '/' || x == 'b' || x == 'f' || x == 'n' || x == 'r' || x == 't') {
                    pos += 2;
                } else throw Corrupt("bad escape");
            } else ++pos;
        }
        return push(span(K_STRING, beg, pos));
    }

    uint32_t parseNumber(size_t& pos) {
        size_t beg = pos;
        auto digit = [&](size_t p) { return p < s_.size() && s_[p] >= '0' && s_[p] <= '9'; };
        if (pos < s_.size() && s_[pos] == '-') ++pos;
        if (!digit(pos)) throw Corrupt("bad number");
        if (s_[pos] == '0') ++pos; else while (digit(pos)) ++pos;
        if (pos < s_.size() && s_[pos] == '.') { ++pos; if (!digit(pos)) throw Corrupt("bad number"); while (digit(pos)) ++pos; }
        if (pos < s_.size() && (s_[pos] == 'e' || s_[pos] == 'E')) {
            ++pos;
            if (pos < s_.size() && (s_[pos] == '+' || s_[pos] == '-')) ++pos;
            if (!digit(pos)) throw Corrupt("bad number");
            while (digit(pos)) ++pos;
        }
        return push(span(K_NUMBER, beg, pos));
    }

    uint32_t parseLiteral(size_t& pos, const char* lit, Kind k) {
        size_t len = std::char_traits<char>::length(lit);
        if (s_.compare(pos, len, lit) != 0) throw Corrupt("bad literal");
        uint32_t id = push(span(k, pos, pos + len));
        pos += len;
        return id;
    }

    uint32_t parseValue(size_t& pos, size_t depth) {
        if (depth > MAX_DEPTH) throw Corrupt("nesting too deep");
        if (pos >= s_.size()) throw Corrupt("unexpected end of payload");
        char c = s_[pos];
        if (c == '"') return parseString(pos);
        if (c == '-' || (c >= '0' && c <= '9')) return parseNumber(pos);
        if (c == 't') return parseLiteral(pos, "true", K_TRUE);
        if (c == 'f') return parseLiteral(pos, "false", K_FALSE);
        if (c == 'n') return parseLiteral(pos, "null", K_NULL);
        if (c != '[' && c != '{') throw Corrupt("unexpected character");
        const bool obj = (c == '{');
        const char close = obj ? '}' : ']';
        // Charge the container itself first, so `[[[[...` is charged on the way DOWN.
        uint32_t self = push(Node{obj ? K_OBJECT : K_ARRAY});
        ++pos;
        const size_t base = stack_.size();
        skipWs(pos);
        if (pos < s_.size() && s_[pos] == close) {
            ++pos;
        } else {
            while (true) {
                skipWs(pos);
                if (obj) {
                    if (pos >= s_.size() || s_[pos] != '"') throw Corrupt("object key is not a string");
                    stack_.push_back(parseString(pos));
                    skipWs(pos);
                    if (pos >= s_.size() || s_[pos] != ':') throw Corrupt("missing ':'");
                    ++pos;
                    skipWs(pos);
                }
                stack_.push_back(parseValue(pos, depth + 1));
                skipWs(pos);
                if (pos >= s_.size()) throw Corrupt("unterminated container");
                if (s_[pos] == ',') { ++pos; continue; }
                if (s_[pos] == close) { ++pos; break; }
                throw Corrupt("expected ',' or close");
            }
        }
        const size_t n = stack_.size() - base;
        Node& me = nodes_[self];
        me.first = static_cast<uint32_t>(kids_.size());
        me.count = static_cast<uint32_t>(obj ? n / 2 : n);
        kids_.insert(kids_.end(), stack_.begin() + static_cast<std::ptrdiff_t>(base), stack_.end());
        stack_.resize(base);
        return self;
    }
};

// JS truthiness of a JSON value (mirrors `obj.__c__ && ... && obj.__k__`).
inline bool truthy(const Tree& t, const Node& n) {
    switch (n.kind) {
        case K_NULL: case K_FALSE: return false;
        case K_STRING: return n.end - n.beg > 2;
        case K_NUMBER: {
            for (size_t i = n.beg; i < n.end; ++i) {
                char c = t.text()[i];
                if (c == 'e' || c == 'E') break;
                if (c >= '1' && c <= '9') return true;
            }
            return false;
        }
        default: return true;
    }
}

// A canonical ECMAScript array index ("0" or [1-9][0-9]*, value <= 2^32-2). JS
// objects enumerate these first, ascending, so they can only appear in that order.
inline bool arrayIndexKey(const std::string& k, uint64_t& v) {
    if (k.empty() || k.size() > 10) return false;
    if (k.size() > 1 && k[0] == '0') return false;
    v = 0;
    for (char c : k) { if (c < '0' || c > '9') return false; v = v * 10 + static_cast<uint64_t>(c - '0'); }
    return v <= 4294967294ull;
}

struct ColumnarView {
    uint64_t rows = 0;
    std::vector<size_t> keyNodes;  // __k__ string nodes, output order
    std::vector<size_t> colNodes;  // matching __c__ array nodes
};

class Restorer {
public:
    Restorer(const Tree& t, uint64_t budget)
        : t_(t), budget_(budget), viewOf_(t.nodeCount(), -1) {}

    // Pass 1: exact output size, charged against the budget BEFORE any allocation.
    // Validates every columnar node ONCE and caches the view for emit().
    uint64_t size(size_t idx, size_t depth = 0) {
        if (depth > MAX_DEPTH + 1) throw Corrupt("nesting too deep");
        const Node& n = t_.node(idx);
        uint64_t total;
        if (n.kind == K_ARRAY) {
            total = 2 + (n.count ? n.count - 1 : 0);
            for (size_t i = 0; i < n.count; ++i) total = satAdd(total, size(t_.kid(n.first + i), depth + 1));
        } else if (n.kind == K_OBJECT) {
            ColumnarView v;
            if (columnarView(n, v)) {
                const uint64_t cols = v.keyNodes.size();
                uint64_t perRow = 2 + (cols ? cols - 1 : 0) + cols; // {} , :
                for (size_t k : v.keyNodes) { const Node& kn = t_.node(k); perRow = satAdd(perRow, kn.end - kn.beg); }
                total = satAdd(2 + (v.rows ? v.rows - 1 : 0), satMul(v.rows, perRow));
                // charge the per-row key repetition before walking any cell
                if (total > budget_) throw AmplificationGuard("turbo columnar: rows x keys exceeds input-tied budget");
                for (size_t c : v.colNodes) {
                    const Node& col = t_.node(c);
                    for (size_t r = 0; r < col.count; ++r) total = satAdd(total, size(t_.kid(col.first + r), depth + 1));
                }
                viewOf_[idx] = static_cast<int32_t>(views_.size());
                views_.push_back(std::move(v));
            } else {
                total = 2 + (n.count ? n.count - 1 : 0);
                for (size_t i = 0; i < n.count; ++i) {
                    const Node& kn = t_.node(t_.kid(n.first + 2 * i));
                    total = satAdd(total, (kn.end - kn.beg) + 1);
                    total = satAdd(total, size(t_.kid(n.first + 2 * i + 1), depth + 1));
                }
            }
        } else {
            total = n.end - n.beg;
        }
        if (total > budget_) throw AmplificationGuard("turbo columnar: output exceeds input-tied budget");
        return total;
    }

    // Pass 2: emit. Only called after size() accepted (and cached) the whole tree.
    void emit(size_t idx, std::string& out) const {
        const Node& n = t_.node(idx);
        if (n.kind == K_ARRAY) {
            out.push_back('[');
            for (size_t i = 0; i < n.count; ++i) { if (i) out.push_back(','); emit(t_.kid(n.first + i), out); }
            out.push_back(']');
        } else if (n.kind == K_OBJECT) {
            if (viewOf_[idx] >= 0) {
                const ColumnarView& v = views_[static_cast<size_t>(viewOf_[idx])];
                out.push_back('[');
                for (uint64_t r = 0; r < v.rows; ++r) {
                    if (r) out.push_back(',');
                    out.push_back('{');
                    for (size_t k = 0; k < v.keyNodes.size(); ++k) {
                        if (k) out.push_back(',');
                        appendSpan(out, t_.node(v.keyNodes[k]));
                        out.push_back(':');
                        const Node& col = t_.node(v.colNodes[k]);
                        emit(t_.kid(col.first + static_cast<size_t>(r)), out);
                    }
                    out.push_back('}');
                }
                out.push_back(']');
            } else {
                out.push_back('{');
                for (size_t i = 0; i < n.count; ++i) {
                    if (i) out.push_back(',');
                    appendSpan(out, t_.node(t_.kid(n.first + 2 * i)));
                    out.push_back(':');
                    emit(t_.kid(n.first + 2 * i + 1), out);
                }
                out.push_back('}');
            }
        } else {
            appendSpan(out, n);
        }
    }

private:
    const Tree& t_;
    uint64_t budget_;
    std::vector<int32_t> viewOf_;        // node -> index into views_, -1 = not columnar
    std::vector<ColumnarView> views_;
    // Rows materialised so far across ALL columnar nodes (cumulative charge), and the
    // allocation charged per row on top of its serialised bytes - the JS
    // TURBO_ROW_ALLOC_COST (src/json-lz-turbo.ts, 7e2652b2).
    mutable uint64_t rowsTotal_ = 0;   // charged inside the const columnarView()
    static constexpr uint64_t ROW_ALLOC_COST = 64;

    void appendSpan(std::string& out, const Node& n) const { out.append(t_.text(), n.beg, n.end - n.beg); }

    // Returns true iff JS restoreFromColumnar() would treat this object as columnar,
    // and validates it is exactly the shape toColumnar() emits (refuses otherwise).
    bool columnarView(const Node& n, ColumnarView& v) const {
        long ic = -1, ir = -1, ik = -1, ix = -1;
        for (size_t i = 0; i < n.count; ++i) {
            const Node& kn = t_.node(t_.kid(n.first + 2 * i));
            size_t len = kn.end - kn.beg;
            if (len < 7 || len > 64) continue; // "__c__" family is 7 raw bytes unescaped
            std::string k = t_.strValue(kn);
            long* slot = k == "__c__" ? &ic : k == "__r__" ? &ir : k == "__k__" ? &ik : k == "__x__" ? &ix : nullptr;
            if (slot) *slot = static_cast<long>(i); // JSON.parse: last duplicate wins
        }
        auto val = [&](long i) -> const Node& { return t_.node(t_.kid(n.first + 2 * static_cast<size_t>(i) + 1)); };
        if (ic < 0 || ir < 0 || ik < 0) return false;
        if (!truthy(t_, val(ic)) || !truthy(t_, val(ik))) return false;

        // From here JS takes the columnar path: refuse anything it cannot have emitted.
        if (ix >= 0) throw Corrupt("__x__ extras are never emitted by the reference encoder");
        if (n.count != 3) throw Corrupt("columnar node has unexpected keys");
        const Node& c = val(ic); const Node& r = val(ir); const Node& k = val(ik);
        if (c.kind != K_OBJECT || k.kind != K_ARRAY || r.kind != K_NUMBER) throw Corrupt("columnar node has wrong member types");

        // __r__: plain non-negative integer token (JSON.stringify of an array length)
        uint64_t rows = 0;
        for (size_t i = r.beg; i < r.end; ++i) {
            char ch = t_.text()[i];
            if (ch < '0' || ch > '9') throw Corrupt("__r__ is not a non-negative integer");
            if (rows > (UINT64_MAX - 9) / 10) throw Corrupt("__r__ overflow");
            rows = rows * 10 + static_cast<uint64_t>(ch - '0');
        }
        if (r.end - r.beg > 1 && t_.text()[r.beg] == '0') throw Corrupt("__r__ has a leading zero");
        if (rows > budget_) throw AmplificationGuard("turbo columnar: __r__ exceeds input-tied budget");
        v.rows = rows;

        if (c.count != k.count) throw Corrupt("__c__ and __k__ disagree on column count");
        // The reference encoder never emits a keyless columnar node (toColumnar needs >= 1
        // column); one would materialise __r__ empty objects for ~3 B each (real vector
        // hostile_keyless_rows: 49,450 B -> 16.9M rows, 50.6 MB). Refused, like JS.
        if (k.count == 0) throw Corrupt("keyless columnar node (no __k__ columns) is never emitted by the reference encoder");
        rowsTotal_ = rowsTotal_ + rows < rowsTotal_ ? UINT64_MAX : rowsTotal_ + rows;
        if (satMul(rowsTotal_, ROW_ALLOC_COST) > budget_)
            throw AmplificationGuard("turbo columnar: columnar row objects exceed input-tied budget");
        // rows x columns is charged BEFORE the per-column loop: every row spends at
        // least 4 bytes per column (key token >= 2, ':' , cell >= 1, ',' share).
        if (satMul(satMul(rows, k.count), 4) > budget_)
            throw AmplificationGuard("turbo columnar: rows x keys exceeds input-tied budget");
        std::unordered_map<std::string, size_t> names;
        names.reserve(k.count);
        bool sawNonIndex = false; uint64_t lastIndex = 0; bool haveIndex = false;
        for (size_t i = 0; i < k.count; ++i) {
            size_t kn = t_.kid(k.first + i);
            if (t_.node(kn).kind != K_STRING) throw Corrupt("__k__ entry is not a string");
            std::string name = t_.strValue(t_.node(kn));
            uint64_t idx;
            if (arrayIndexKey(name, idx)) {
                // JS enumerates integer-like keys first, ascending: any other order
                // would be re-sorted by JSON.stringify, so the encoder cannot emit it.
                if (sawNonIndex || (haveIndex && idx <= lastIndex)) throw Corrupt("__k__ is not in JS key-enumeration order");
                lastIndex = idx; haveIndex = true;
            } else sawNonIndex = true;
            if (!names.emplace(std::move(name), i).second) throw Corrupt("duplicate key in __k__");
            v.keyNodes.push_back(kn);
        }
        v.colNodes.assign(k.count, SIZE_MAX);
        for (size_t i = 0; i < c.count; ++i) {
            auto it = names.find(t_.strValue(t_.node(t_.kid(c.first + 2 * i))));
            if (it == names.end() || v.colNodes[it->second] != SIZE_MAX) throw Corrupt("__c__ column does not match __k__");
            size_t col = t_.kid(c.first + 2 * i + 1);
            if (t_.node(col).kind != K_ARRAY) throw Corrupt("__c__ column is not an array");
            if (t_.node(col).count != rows) throw Corrupt("__c__ column length is not __r__");
            v.colNodes[it->second] = col;
        }
        return true;
    }
};

// `payload` is the restored text AFTER the 0x1F marker (value patterns already
// expanded). `budget` is the INPUT-tied output ceiling.
inline std::string restore(const std::string& payload, uint64_t budget) {
    validateUtf8(payload);
    ParseCharge charge{budget};
    Tree tree(payload, charge);
    size_t root = tree.parseDocument(0);
    Restorer r(tree, budget);
    uint64_t total = r.size(root);           // charged before allocating
    std::string out;
    out.reserve(static_cast<size_t>(total));
    r.emit(root, out);
    if (out.size() != total) throw Corrupt("internal size mismatch");
    return out;
}

// ---- string extraction (mode 0x80) ----
// Payload: `<tableLen>\x01<JSON.stringify(table)><content>` where tableLen counts
// UTF-16 UNITS (the JS encoder writes `tableStr.length`). A string VALUE (never a key)
// whose decoded value starts with U+E000 is a reference to table[charCodeAt(1)]; an
// out-of-range index keeps the value (JS `table[idx] ?? value`). Value patterns apply
// to `content` only.
class StrExtRestorer {
public:
    StrExtRestorer(const Tree& content, const Tree& table, size_t tableRoot, uint64_t budget)
        : t_(content), tab_(table), budget_(budget) {
        const Node& root = tab_.node(tableRoot);
        if (root.kind != K_ARRAY) throw Corrupt("string table is not an array");
        entries_.reserve(root.count);
        for (size_t i = 0; i < root.count; ++i) {
            size_t e = tab_.kid(root.first + i);
            if (tab_.node(e).kind != K_STRING) throw Corrupt("string table entry is not a string");
            entries_.push_back(e);
        }
    }

    uint64_t size(size_t idx, size_t depth = 0) const {
        if (depth > MAX_DEPTH + 1) throw Corrupt("nesting too deep");
        const Node& n = t_.node(idx);
        uint64_t total;
        if (n.kind == K_ARRAY) {
            total = 2 + (n.count ? n.count - 1 : 0);
            for (size_t i = 0; i < n.count; ++i) total = satAdd(total, size(t_.kid(n.first + i), depth + 1));
        } else if (n.kind == K_OBJECT) {
            total = 2 + (n.count ? n.count - 1 : 0);
            for (size_t i = 0; i < n.count; ++i) {
                const Node& kn = t_.node(t_.kid(n.first + 2 * i));
                total = satAdd(total, (kn.end - kn.beg) + 1);
                total = satAdd(total, size(t_.kid(n.first + 2 * i + 1), depth + 1));
            }
        } else if (n.kind == K_STRING) {
            long ref = refIndex(n);
            if (ref >= 0) { const Node& e = tab_.node(entries_[static_cast<size_t>(ref)]); total = e.end - e.beg; }
            else total = n.end - n.beg;
        } else {
            total = n.end - n.beg;
        }
        if (total > budget_) throw AmplificationGuard("turbo string-extraction: output exceeds input-tied budget");
        return total;
    }

    void emit(size_t idx, std::string& out) const {
        const Node& n = t_.node(idx);
        if (n.kind == K_ARRAY) {
            out.push_back('[');
            for (size_t i = 0; i < n.count; ++i) { if (i) out.push_back(','); emit(t_.kid(n.first + i), out); }
            out.push_back(']');
        } else if (n.kind == K_OBJECT) {
            out.push_back('{');
            for (size_t i = 0; i < n.count; ++i) {
                if (i) out.push_back(',');
                const Node& kn = t_.node(t_.kid(n.first + 2 * i));
                out.append(t_.text(), kn.beg, kn.end - kn.beg); // keys are never references
                out.push_back(':');
                emit(t_.kid(n.first + 2 * i + 1), out);
            }
            out.push_back('}');
        } else if (n.kind == K_STRING) {
            long ref = refIndex(n);
            if (ref >= 0) { const Node& e = tab_.node(entries_[static_cast<size_t>(ref)]); out.append(tab_.text(), e.beg, e.end - e.beg); }
            else out.append(t_.text(), n.beg, n.end - n.beg);
        } else {
            out.append(t_.text(), n.beg, n.end - n.beg);
        }
    }

private:
    const Tree& t_;
    const Tree& tab_;
    uint64_t budget_;
    std::vector<size_t> entries_;

    // JS: value.startsWith('') ? table[value.charCodeAt(1)] ?? value : value
    long refIndex(const Node& n) const {
        const std::string& s = t_.text();
        if (n.end - n.beg < 3) return -1;
        const unsigned char c1 = static_cast<unsigned char>(s[n.beg + 1]);
        if (c1 != 0xEE && c1 != '\\') return -1; // cheap reject: U+E000 is EE 80 80 or \uXXXX
        std::string v = t_.strValue(n);
        if (v.size() < 4 || static_cast<unsigned char>(v[0]) != 0xEE
            || static_cast<unsigned char>(v[1]) != 0x80 || static_cast<unsigned char>(v[2]) != 0x80) return -1;
        // second UTF-16 unit, from the (WTF-8) code point that follows U+E000
        const unsigned char b = static_cast<unsigned char>(v[3]);
        uint32_t cp;
        if (b < 0x80) cp = b;
        else if (b < 0xE0) cp = ((b & 0x1Fu) << 6) | (static_cast<unsigned char>(v[4]) & 0x3Fu);
        else if (b < 0xF0) cp = ((b & 0x0Fu) << 12) | ((static_cast<unsigned char>(v[4]) & 0x3Fu) << 6)
                              | (static_cast<unsigned char>(v[5]) & 0x3Fu);
        else cp = ((b & 0x07u) << 18) | ((static_cast<unsigned char>(v[4]) & 0x3Fu) << 12)
                  | ((static_cast<unsigned char>(v[5]) & 0x3Fu) << 6) | (static_cast<unsigned char>(v[6]) & 0x3Fu);
        const uint32_t unit = cp < 0x10000 ? cp : 0xD800 + ((cp - 0x10000) >> 10);
        return unit < entries_.size() ? static_cast<long>(unit) : -1;
    }
};

// `decompressed` is the inner Text LZ output (patterns NOT yet restored). `textBudget`
// bounds the pattern expansion, `budget` the parse trees and the rebuilt output.
inline std::string restoreStringExtraction(const std::string& decompressed, size_t textBudget, uint64_t budget) {
    validateUtf8(decompressed);
    const size_t sep = decompressed.find('\x01');
    if (sep == std::string::npos || sep == 0 || sep > 10) throw Corrupt("string-extraction: missing table length");
    if (decompressed[0] == '0' && sep > 1) throw Corrupt("string-extraction: table length is not canonical");
    uint64_t units = 0;
    for (size_t i = 0; i < sep; ++i) {
        char ch = decompressed[i];
        if (ch < '0' || ch > '9') throw Corrupt("string-extraction: table length is not canonical");
        units = units * 10 + static_cast<uint64_t>(ch - '0');
    }
    // Walk `units` UTF-16 units of UTF-8 (a 4-byte sequence is 2 units).
    size_t p = sep + 1;
    uint64_t seen = 0;
    while (seen < units) {
        if (p >= decompressed.size()) throw Corrupt("string-extraction: table exceeds payload");
        const unsigned char b = static_cast<unsigned char>(decompressed[p]);
        const size_t len = b < 0x80 ? 1 : b < 0xE0 ? 2 : b < 0xF0 ? 3 : 4;
        const uint64_t u = len == 4 ? 2 : 1;
        if (seen + u > units) throw Corrupt("string-extraction: table length splits a surrogate pair");
        seen += u;
        p += len;
    }
    const std::string tableStr = decompressed.substr(sep + 1, p - (sep + 1));
    const std::string content = restoreValuePatterns(decompressed.substr(p), textBudget);

    ParseCharge charge{budget};
    Tree table(tableStr, charge);
    size_t tableRoot = table.parseDocument(0);
    Tree tree(content, charge);
    size_t root = tree.parseDocument(0);
    StrExtRestorer r(tree, table, tableRoot, budget);
    uint64_t total = r.size(root);           // charged before allocating
    std::string out;
    out.reserve(static_cast<size_t>(total));
    r.emit(root, out);
    if (out.size() != total) throw Corrupt("internal size mismatch");
    return out;
}

} // namespace columnar

// ================= top-level decode =================
inline std::string decode(const uint8_t* data, size_t dataLen) {
    if (dataLen < 6 || data[0] != 0x42 || data[1] != 0x4F || data[2] != 0x4F || data[3] != 0x4D)
        throw std::runtime_error("turbo: invalid BOOM header");
    uint8_t flag = data[5];
    uint8_t baseFlag = flag & 0x1F;
    uint8_t modeFlags = flag & 0xE0;
    if (baseFlag != FLAG_JSON_LZ_TURBO)
        throw std::runtime_error("turbo: not a JSON LZ Turbo frame");

    // read originalLength varint at offset 6 (informational — we never allocate from it here)
    size_t pos = 6;
    uint64_t originalLength = 0; uint32_t shift = 0;
    while (pos < dataLen) {
        uint8_t b = data[pos++];
        originalLength |= static_cast<uint64_t>(b & 0x7F) << shift;
        if ((b & 0x80) == 0) break;
        shift += 7;
        if (shift > 63) throw std::runtime_error("turbo: length varint overflow");
    }
    if (originalLength == 0) return std::string();

    const uint8_t* compressed = data + pos;
    size_t clen = dataLen - pos;
    // INPUT-tied budget for every post-decode string transform (never the attacker-
    // declared originalLength on its own).
    const size_t budget = static_cast<size_t>(amplificationCeiling(clen));

    // STATIC TABLE MODE WITHOUT PATTERNS (0xE0)
    if (modeFlags == 0xE0) {
        std::vector<uint8_t> dec = jsonLZStaticDecode(compressed, clen);
        std::string text(reinterpret_cast<const char*>(dec.data()), dec.size());
        return restoreDeltaEncoding(text, budget);
    }
    // STATIC TABLE MODE WITH PATTERNS (0x20)
    if (modeFlags == 0x20) {
        std::vector<uint8_t> dec = jsonLZStaticDecode(compressed, clen);
        std::string text(reinterpret_cast<const char*>(dec.data()), dec.size());
        text = restoreValuePatterns(text, budget);
        return restoreDeltaEncoding(text, budget);
    }

    // all other modes: inner payload is a BOOM Text LZ frame (bounded, fail-closed)
    std::string decompressed = textDecodeToString(compressed, clen, originalLength);

    if (modeFlags == 0xC0 || modeFlags == 0xA0) { // numeric (lossy / lossless)
        std::string r = restoreValuePatterns(decompressed, budget);
        r = restoreDeltaEncoding(r, budget);
        r = restoreNumericArrays(r, budget);
        return r;
    }
    if (modeFlags == 0x60) { // direct, no patterns
        return decompressed;
    }
    if (modeFlags == 0x40) { // direct, with patterns
        return restoreValuePatterns(decompressed, budget);
    }
    if (modeFlags == 0x80) { // string extraction (emitted on real JSON, e.g. github_prs_raw)
        return columnar::restoreStringExtraction(decompressed, budget, columnar::budgetFor(dataLen));
    }
    // modeFlags == 0x00: COLUMNAR when the payload starts with the 0x1F marker (what
    // the reference encoder emits on tabular JSON - e.g. real github_torvalds_repos).
    if (!decompressed.empty() && static_cast<unsigned char>(decompressed[0]) == 0x1F) {
        std::string content = restoreValuePatterns(decompressed.substr(1), budget);
        return columnar::restore(content, columnar::budgetFor(dataLen));
    }
    // 0x00 without the marker is the legacy transform/dict layout, which the reference
    // encoder no longer emits; it needs the JS restoreJSON analysis table.
    throw UnsupportedTurboMode("turbo: transform mode (0x00 without columnar marker) not supported by this decoder");
}

inline std::string decode(const std::vector<uint8_t>& data) {
    return decode(data.data(), data.size());
}

} // namespace json_turbo
} // namespace boom

#endif // BOOM_JSON_LZ_TURBO_HPP
