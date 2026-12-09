/**
 * A3 — PREFIX DICTIONARY FRAME, flag 0x19 VERSION 2 (decode only).
 *
 * Port of src/lz-prefix-dict-v2.ts plus the three safety properties it reuses from
 * src/lz-prefix-dict.ts (`lzPrefixDictFrameInfo`, `resolvePrefixDictionary`,
 * `prefixDictionaryDigest`). The inner block is `src/byte-lz-v2.ts`'s — markers 4-11,
 * and in practice marker 12, since the JS encoder's default table mode is 'fse' — so
 * this header is a frame reader on top of `boom::lz::decodeLZ`'s seeded path and
 * carries no codec of its own.
 *
 * WIRE:
 *
 *   'BOOM' 0x02 0x19 | ver(1) | dictId(4) | digest(4) | varint payloadLen | <Text LZ block>
 *                    \________________ HEADER_BYTES = 15 _______________/
 *
 *   ver 0x01  A3's own simpler codec (src/lz-prefix-dict.ts) — NOT decoded here; refused
 *             by name so it can never be mis-read as version 2.
 *   ver 0x02  Text LZ (this header).
 *
 * WHY THIS LIVES IN ITS OWN HEADER. It mirrors the JavaScript layout one-for-one
 * (`byte-lz-v2.ts` holds the codec and the dictionary-seeded window; `lz-prefix-dict-v2.ts`
 * holds the frame, the dictionary id and the refusal path). Keeping the split means a
 * change to either side has exactly one counterpart to check, which is the discipline
 * `boom_lz.hpp` already states for itself against plugins/rust/src/lz.rs.
 *
 * WHY A WRONG DICTIONARY MUST BE REFUSED, NOT TOLERATED. A payload compressed against a
 * dictionary is undecodable without that exact dictionary, and a wrong dictionary yields a
 * plausible WRONG document — DICTIONARY-SCALING-DELTA-2026-10-09 §4.1 measured brotli `-D`
 * returning exit 0 and a wrong document on 12 of 144 wrong-dictionary decodes. So there are
 * three independent layers here, all fail-closed and each refusing BY NAME:
 *
 *   1. `dictId` is the first 4 bytes of sha256 over the WHOLE dictionary, so appending
 *      bytes changes it (zstd's trained-dictionary dictID does not, and that defect
 *      returned exit 0 with a wrong 10,131-byte document).
 *   2. a dictionary of the wrong LENGTH cannot decode quietly: `originalSize` is
 *      `dictLen + payloadLen`, so the reconstruction buffer is the wrong size.
 *   3. `digest` is the first 4 bytes of sha256 over the payload, checked AFTER decode,
 *      because a single-byte rANS corruption decoded to a DIFFERENT document of exactly
 *      the declared length with no error. A length check cannot see that.
 *
 * THERE IS NO REGISTRY HERE, DELIBERATELY. The caller reads the frame's dictionary id
 * (`frameInfo`), looks the dictionary up in its own store, and passes the bytes to
 * `decode`. A global registry inside a shared library would be a side channel that makes
 * which dictionary was used depend on load order and on other callers.
 */
#ifndef BOOM_LZ_PREFIX_DICT_HPP
#define BOOM_LZ_PREFIX_DICT_HPP

#include "boom_lz.hpp"

#include <array>
#include <cstddef>
#include <cstdint>
#include <cstring>
#include <stdexcept>
#include <string>
#include <vector>

namespace boom {
namespace lz {
namespace prefixdict {

/** Unregistered BOOM flag carrying a prefix-dictionary frame. */
constexpr uint8_t FLAG_LZ_PREFIX_DICT = 0x19;
/** Frame version 1: A3's own codec. Refused here by name. */
constexpr uint8_t VERSION_A3_CODEC = 0x01;
/** Frame version 2: the Text LZ composition this header decodes. */
constexpr uint8_t VERSION_TEXT_LZ = 0x02;
/** Fixed prologue; everything after it is varint-framed. */
constexpr size_t HEADER_BYTES = 15;

/** The frame is not a flag 0x19 version 2 frame at all. */
class FormatError : public std::runtime_error {
public:
    explicit FormatError(const std::string& what) : std::runtime_error(what) {}
};

/** The dictionary the frame names is not the dictionary that was supplied. */
class DictionaryError : public std::runtime_error {
public:
    DictionaryError(const std::string& what, const std::string& idHex)
        : std::runtime_error(what), dictIdHex(idHex) {}
    std::string dictIdHex;
};

/** The frame decoded to the declared LENGTH but not to the declared BYTES. */
class IntegrityError : public std::runtime_error {
public:
    explicit IntegrityError(const std::string& what) : std::runtime_error(what) {}
};

// ---------------------------------------------------------------------------
// SHA-256 (dependency-free; the id must be computable wherever this header is)
// ---------------------------------------------------------------------------

namespace detail {

constexpr uint32_t SHA256_K[64] = {
    0x428a2f98u, 0x71374491u, 0xb5c0fbcfu, 0xe9b5dba5u, 0x3956c25bu, 0x59f111f1u,
    0x923f82a4u, 0xab1c5ed5u, 0xd807aa98u, 0x12835b01u, 0x243185beu, 0x550c7dc3u,
    0x72be5d74u, 0x80deb1feu, 0x9bdc06a7u, 0xc19bf174u, 0xe49b69c1u, 0xefbe4786u,
    0x0fc19dc6u, 0x240ca1ccu, 0x2de92c6fu, 0x4a7484aau, 0x5cb0a9dcu, 0x76f988dau,
    0x983e5152u, 0xa831c66du, 0xb00327c8u, 0xbf597fc7u, 0xc6e00bf3u, 0xd5a79147u,
    0x06ca6351u, 0x14292967u, 0x27b70a85u, 0x2e1b2138u, 0x4d2c6dfcu, 0x53380d13u,
    0x650a7354u, 0x766a0abbu, 0x81c2c92eu, 0x92722c85u, 0xa2bfe8a1u, 0xa81a664bu,
    0xc24b8b70u, 0xc76c51a3u, 0xd192e819u, 0xd6990624u, 0xf40e3585u, 0x106aa070u,
    0x19a4c116u, 0x1e376c08u, 0x2748774cu, 0x34b0bcb5u, 0x391c0cb3u, 0x4ed8aa4au,
    0x5b9cca4fu, 0x682e6ff3u, 0x748f82eeu, 0x78a5636fu, 0x84c87814u, 0x8cc70208u,
    0x90befffau, 0xa4506cebu, 0xbef9a3f7u, 0xc67178f2u
};

inline uint32_t rotr32(uint32_t x, int n) {
    return (x >> n) | (x << (32 - n));
}

inline void sha256Block(const uint8_t* p, uint32_t h[8]) {
    uint32_t w[64];
    for (int i = 0; i < 16; ++i) {
        w[i] = (static_cast<uint32_t>(p[i * 4]) << 24) |
               (static_cast<uint32_t>(p[i * 4 + 1]) << 16) |
               (static_cast<uint32_t>(p[i * 4 + 2]) << 8) |
               static_cast<uint32_t>(p[i * 4 + 3]);
    }
    for (int i = 16; i < 64; ++i) {
        const uint32_t s0 = rotr32(w[i - 15], 7) ^ rotr32(w[i - 15], 18) ^ (w[i - 15] >> 3);
        const uint32_t s1 = rotr32(w[i - 2], 17) ^ rotr32(w[i - 2], 19) ^ (w[i - 2] >> 10);
        w[i] = w[i - 16] + s0 + w[i - 7] + s1;
    }
    uint32_t a = h[0], b = h[1], c = h[2], d = h[3];
    uint32_t e = h[4], f = h[5], g = h[6], hh = h[7];
    for (int i = 0; i < 64; ++i) {
        const uint32_t S1 = rotr32(e, 6) ^ rotr32(e, 11) ^ rotr32(e, 25);
        const uint32_t ch = (e & f) ^ (~e & g);
        const uint32_t t1 = hh + S1 + ch + SHA256_K[i] + w[i];
        const uint32_t S0 = rotr32(a, 2) ^ rotr32(a, 13) ^ rotr32(a, 22);
        const uint32_t mj = (a & b) ^ (a & c) ^ (b & c);
        const uint32_t t2 = S0 + mj;
        hh = g; g = f; f = e; e = d + t1;
        d = c; c = b; b = a; a = t1 + t2;
    }
    h[0] += a; h[1] += b; h[2] += c; h[3] += d;
    h[4] += e; h[5] += f; h[6] += g; h[7] += hh;
}

}  // namespace detail

inline std::array<uint8_t, 32> sha256(const uint8_t* data, size_t len) {
    uint32_t h[8] = {0x6a09e667u, 0xbb67ae85u, 0x3c6ef372u, 0xa54ff53au,
                     0x510e527fu, 0x9b05688cu, 0x1f83d9abu, 0x5be0cd19u};
    size_t i = 0;
    for (; i + 64 <= len; i += 64) {
        detail::sha256Block(data + i, h);
    }

    // Tail: the remainder, 0x80, zero padding, then the 64-bit bit length. Two
    // blocks when the remainder leaves no room for the length field.
    uint8_t tail[128] = {0};
    const size_t rem = len - i;
    if (rem > 0) std::memcpy(tail, data + i, rem);
    tail[rem] = 0x80;
    const size_t tailLen = (rem >= 56) ? 128 : 64;
    const uint64_t bits = static_cast<uint64_t>(len) * 8u;
    for (int k = 0; k < 8; ++k) {
        tail[tailLen - 1 - static_cast<size_t>(k)] =
            static_cast<uint8_t>((bits >> (8 * k)) & 0xFF);
    }
    detail::sha256Block(tail, h);
    if (tailLen == 128) detail::sha256Block(tail + 64, h);

    std::array<uint8_t, 32> out{};
    for (int k = 0; k < 8; ++k) {
        out[static_cast<size_t>(k) * 4 + 0] = static_cast<uint8_t>(h[k] >> 24);
        out[static_cast<size_t>(k) * 4 + 1] = static_cast<uint8_t>(h[k] >> 16);
        out[static_cast<size_t>(k) * 4 + 2] = static_cast<uint8_t>(h[k] >> 8);
        out[static_cast<size_t>(k) * 4 + 3] = static_cast<uint8_t>(h[k]);
    }
    return out;
}

/** First 4 bytes of sha256 over the WHOLE dictionary — the id a frame names. */
inline std::array<uint8_t, 4> dictionaryId(const uint8_t* dict, size_t len) {
    const std::array<uint8_t, 32> full = sha256(dict, len);
    return {full[0], full[1], full[2], full[3]};
}

/** First 4 bytes of sha256 over the payload — the digest a frame carries. */
inline std::array<uint8_t, 4> payloadDigest(const uint8_t* data, size_t len) {
    return dictionaryId(data, len);
}

inline std::string toHex(const uint8_t* bytes, size_t len) {
    static const char* HEX = "0123456789abcdef";
    std::string out;
    out.reserve(len * 2);
    for (size_t i = 0; i < len; ++i) {
        out.push_back(HEX[bytes[i] >> 4]);
        out.push_back(HEX[bytes[i] & 0x0F]);
    }
    return out;
}

struct FrameInfo {
    uint8_t version = 0;
    std::array<uint8_t, 4> dictId{};
    std::array<uint8_t, 4> digest{};
    /** Declared payload length. 0 means an empty payload and no inner block. */
    size_t payloadLength = 0;
    /** Offset of the inner Text LZ block (past the payload-length varint). */
    size_t payloadOffset = 0;

    std::string dictIdHex() const { return toHex(dictId.data(), 4); }
    std::string digestHex() const { return toHex(digest.data(), 4); }
    bool namesNoDictionary() const {
        return dictId[0] == 0 && dictId[1] == 0 && dictId[2] == 0 && dictId[3] == 0;
    }
};

/**
 * Read the frame prologue WITHOUT decoding, so a caller can look the dictionary the
 * frame names up in its own store before committing to a decode.
 *
 * Throws FormatError for anything that is not a flag 0x19 frame. The VERSION is
 * returned rather than checked, because telling version 1 from version 2 by name is
 * exactly what stops one being mis-read as the other.
 */
inline FrameInfo frameInfo(const uint8_t* wire, size_t len) {
    if (wire == nullptr || len < HEADER_BYTES) {
        throw FormatError("boom: lz-prefix-dict frame shorter than its 15-byte header");
    }
    if (wire[0] != 0x42 || wire[1] != 0x4F || wire[2] != 0x4F || wire[3] != 0x4D) {
        throw FormatError("boom: lz-prefix-dict invalid BOOM header");
    }
    if (wire[5] != FLAG_LZ_PREFIX_DICT) {
        throw FormatError("boom: lz-prefix-dict expected flag 0x19, got another mode");
    }

    FrameInfo info;
    info.version = wire[6];
    for (size_t i = 0; i < 4; ++i) {
        info.dictId[i] = wire[7 + i];
        info.digest[i] = wire[11 + i];
    }

    size_t pos = HEADER_BYTES;
    size_t payloadLength = 0;
    int shift = 0;
    while (pos < len) {
        const uint8_t b = wire[pos++];
        payloadLength |= static_cast<size_t>(b & 0x7F) << shift;
        if ((b & 0x80) == 0) break;
        shift += 7;
        if (shift > 56) {
            throw FormatError("boom: lz-prefix-dict payload-length varint too long");
        }
    }
    info.payloadLength = payloadLength;
    info.payloadOffset = pos;
    return info;
}

/**
 * THE REFUSAL PATH. Returns the dictionary to decode against, or throws.
 *
 * Mirrors `resolvePrefixDictionary` in src/lz-prefix-dict.ts, minus the registry:
 * a shared library has no business holding process-global dictionary state, so the
 * only source is what the caller passed.
 */
inline void resolveDictionary(const FrameInfo& info, const uint8_t* dict, size_t dictLen) {
    const bool supplied = dict != nullptr && dictLen > 0;
    if (info.namesNoDictionary()) {
        if (supplied) {
            throw DictionaryError(
                "boom: lz-prefix-dict frame names no dictionary but one was supplied - refusing",
                "00000000");
        }
        return;
    }
    if (!supplied) {
        throw DictionaryError(
            "boom: lz-prefix-dict dictionary " + info.dictIdHex() +
            " is not available to this decoder - pass it to the decode call",
            info.dictIdHex());
    }
    const std::array<uint8_t, 4> got = dictionaryId(dict, dictLen);
    if (got != info.dictId) {
        throw DictionaryError(
            "boom: lz-prefix-dict frame requires dictionary " + info.dictIdHex() +
            "; the one supplied is " + toHex(got.data(), 4) + " - refusing",
            info.dictIdHex());
    }
}

/**
 * Decode a flag 0x19 VERSION 2 frame against `dict`.
 *
 * Refuses, by distinct exception type: a frame that is not flag 0x19 (FormatError),
 * a version this decoder does not speak (FormatError), a dictionary that is not the
 * one the frame names (DictionaryError), and a payload that decoded to the declared
 * length but not the declared bytes (IntegrityError). It never decodes against a
 * dictionary the frame did not name and never falls back to a dictionary-less decode.
 */
inline std::vector<uint8_t> decode(const uint8_t* wire, size_t len,
                                   const uint8_t* dict, size_t dictLen) {
    const FrameInfo info = frameInfo(wire, len);
    if (info.version != VERSION_TEXT_LZ) {
        throw FormatError(
            std::string("boom: lz-prefix-dict payload version is not Text LZ (this decoder ") +
            "speaks 0x2; version 0x1 is A3's own codec, which this build does not decode)");
    }

    resolveDictionary(info, dict, dictLen);
    const bool seeded = dict != nullptr && dictLen > 0;
    const size_t effectiveDictLen = seeded ? dictLen : 0;

    // Bound the declaration by frame + dictionary before OutBuf is sized from it
    // (parity with boom_lz_prefix_dict_decode, N0b). Throws DeclaredLimitError.
    checkDeclaredSize(info.payloadLength, static_cast<uint64_t>(len) + effectiveDictLen);

    if (info.payloadLength == 0) {
        return {};
    }
    if (info.payloadOffset >= len) {
        throw FormatError("boom: lz-prefix-dict frame declares a payload but carries no block");
    }

    const uint8_t* inner = wire + info.payloadOffset;
    const size_t innerLen = len - info.payloadOffset;

    // Markers 0 and 1 carry the payload verbatim and are reconstructed WITHOUT the
    // dictionary - the store guard in byteLZEncodeDictInner emits marker 1 when the
    // coded form would be larger than the payload. Mirrors byteLZDecodeDictInner.
    const uint8_t marker = inner[0];
    std::vector<uint8_t> decoded =
        (marker == 0 || marker == 1 || effectiveDictLen == 0)
            ? decodeLZ(inner, innerLen, info.payloadLength)
            : decodeLZ(inner, innerLen, effectiveDictLen + info.payloadLength,
                       dict, effectiveDictLen);

    if (decoded.size() != info.payloadLength) {
        throw FormatError("boom: lz-prefix-dict-textlz decoded a different length than the "
                          "frame declares");
    }

    // THE INTEGRITY CHECK. Not optional: a single-byte rANS corruption decodes to a
    // different document of exactly the declared length, so the length above cannot
    // see it, and a wrong dictionary of the right id-length would not either.
    const std::array<uint8_t, 4> got = payloadDigest(decoded.data(), decoded.size());
    if (got != info.digest) {
        throw IntegrityError(
            "boom: lz-prefix-dict-textlz payload digest mismatch - the frame decoded to "
            "the declared length but not to the declared bytes");
    }
    return decoded;
}

inline std::vector<uint8_t> decode(const std::vector<uint8_t>& wire,
                                   const std::vector<uint8_t>& dict) {
    return decode(wire.data(), wire.size(), dict.empty() ? nullptr : dict.data(), dict.size());
}

}  // namespace prefixdict
}  // namespace lz
}  // namespace boom

#endif  // BOOM_LZ_PREFIX_DICT_HPP
