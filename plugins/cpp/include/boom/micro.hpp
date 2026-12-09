/**
 * BOOM Micro - a JSON codec for payloads under ~2 KB (C++ port).
 *
 * Byte-identical to the JavaScript reference in `src/micro/` and to the Python
 * port in `plugins/python/boom/micro/`. NO third-party compressor is used
 * anywhere: it is an integer-only binary range coder driven by static context
 * models that are compiled in (`micro_tables.hpp`) and cost zero bytes on the
 * wire.
 *
 * Normative spec:   docs/plans/BOOM-MICRO-CODEC-SPEC.md
 * Porting notes:    plugins/python/boom/micro/PORTING.md
 *
 * ---------------------------------------------------------------------------
 * FIXED-WIDTH HAZARD LIST (the C++ inverse of PORTING.md's mask list)
 * ---------------------------------------------------------------------------
 * PORTING.md was written for a bignum language, where the JavaScript
 * reference's implicit 32-bit truncations must be added back as explicit masks.
 * C++ has the opposite failure mode - fixed-width types wrap silently - so the
 * same list reads as "which of these values must be WIDER than 32 bits":
 *
 *   site 1,2  `range = range * 256`      uint32_t. The wrap IS the `>>> 0`.
 *   site 3    `code = code * 256 + next` uint32_t. The wrap IS the `% 2^32`.
 *             (code*256 mod 2^32 <= 0xFFFFFF00, so the `+ next()` cannot wrap.)
 *   site 4    `low += bound`             **uint64_t**. Measured max 8,319,386,751
 *             (> 2^32) over the corpus; a uint32_t `low` drops the carry and
 *             diverges on 153 of 156 files. 3,580 carries fire on the corpus.
 *   site 5    `bound = (range >> 11) * p` <= 0x1FFFFF * 2032 = 4,261,410,832,
 *             which fits uint32_t exactly - but it is computed in uint64_t here
 *             so the bound is a fact of the code, not of a hand proof.
 *   site 6    `cache = (low / TOP) & 0xff` integer division on uint64_t.
 *   site 9    FNV-1a `h = (h ^ b) * 0x01000193` uint32_t; the wrap is the mod.
 *   site 11   `p` stays in [16, 2032]; uint16_t storage is exact.
 *
 * MEASURED over the 156-file corpus by an instrumented build of THIS file
 * (2026-09-02), reproducing the Python port's figures exactly:
 *     bit() calls 163,561    max low 8,319,386,751 (> 2^33)
 *     max bound   4,261,410,832           carries fired 3,580
 * Holding `low` in a uint32_t diverges on 153 of 156 files - measured here, and
 * the same number the Python port measured.
 *
 * FOOTNOTE on sites 1-3, verified by removing each truncation and re-running the
 * whole conformance suite: they are DEFENSIVE, not load-bearing. The renorm loop
 * only multiplies when `range < 2^24`, so `range * 256 < 2^32`; and the decoder
 * invariant `code <= range` holds by construction on ANY input, so
 * `code * 256 + next() < 2^32` too. Widening `range` and `code` to uint64_t
 * changes nothing on 156 corpus files + 54 derived vectors. They are kept
 * because they are what the reference does and the proof is not local. Site 4 is
 * the one that is real.
 *
 * Every comparison of `code`, `bound` and `range` is UNSIGNED. All the integer
 * division in this file is truncating division on non-negative values.
 *
 * There is NO floating point in the coding path. `Math.floor(v / POW2[i]) % 2`
 * in the reference is `(v >> i) & 1` on a uint64_t here, because `isCanonInt`
 * has already proved `v` is a safe integer.
 *
 * Strings are BYTE strings (`std::string` used as a byte buffer, indexed
 * through `unsigned char`). A UTF-8-aware string type would silently change the
 * length and the per-byte model context of the 13 corpus strings containing
 * bytes >= 0x80.
 *
 * ---------------------------------------------------------------------------
 * API CONVENTION: BYTES IN, BYTES OUT (deliberate, matching the Python port)
 * ---------------------------------------------------------------------------
 * The reference `microEncode` accepts a JavaScript string OR a Buffer; the
 * Python port takes `bytes` and rejects `str` by name. This port follows the
 * PYTHON convention: the primary entry point is
 * `microEncode(const uint8_t*, size_t)`, and the `std::string` overloads treat
 * their argument as a BYTE BUFFER, never as text.
 *
 * WHY. The codec's contract is byte-exactness over the ORIGINAL document -
 * whitespace, escapes and the trailing newline included - which a text type
 * cannot express. C++ has no str/bytes distinction to enforce, so there is
 * deliberately NO transcoding overload and no `std::u8string` surface: an
 * encode is always over the exact bytes the caller handed in, and a decode
 * always returns the exact bytes the encoder was given. A caller holding UTF-8
 * text passes its bytes and gets the same bytes back.
 */

#pragma once

#include <cstddef>
#include <cstdint>
#include <cstdio>
#include <cstdlib>
#include <cstring>
#include <cmath>
#include <stdexcept>
#include <string>
#include <unordered_map>
#include <unordered_set>
#include <vector>

#include "dictionary.hpp"
#include "micro_tables.hpp"

namespace boom {
namespace micro {

// ---------------------------------------------------------------------------
// Errors
// ---------------------------------------------------------------------------

/** Base class for every attributable BOOM Micro failure. */
class MicroError : public std::runtime_error {
public:
    explicit MicroError(const std::string& m) : std::runtime_error(m) {}
};

/** Length or checksum mismatch: damaged in transit, or not our payload.
 *  NEVER return partially decoded data alongside one of these. */
class MicroIntegrityError : public MicroError {
public:
    explicit MicroIntegrityError(const std::string& m) : MicroError(m) {}
};

/** A declared or implied resource limit was exceeded (spec P0-4 / P0-5).
 *  A SUBCLASS of MicroIntegrityError on purpose - see framing.ts. */
class MicroLimitError : public MicroIntegrityError {
public:
    explicit MicroLimitError(const std::string& m) : MicroIntegrityError(m) {}
};

/** Table container load failure. A build-time/startup error, never a wire one. */
class MicroTableError : public MicroError {
public:
    explicit MicroTableError(const std::string& m) : MicroError(m) {}
};

/**
 * Structural failures raised from inside the tokeniser or the codec driver.
 *
 * Deliberately NOT derived from MicroError: the reference throws a plain
 * `Error` in these places and `microDecode` re-labels it as a corrupt payload.
 * Deriving it from MicroError would let it escape that re-labelling.
 */
class JsonParseError : public std::runtime_error {
public:
    explicit JsonParseError(const std::string& m) : std::runtime_error(m) {}
};
class MicroCodecError : public std::runtime_error {
public:
    explicit MicroCodecError(const std::string& m) : std::runtime_error(m) {}
};

// ---------------------------------------------------------------------------
// Framing constants (framing.ts)
// ---------------------------------------------------------------------------

inline constexpr int MICRO_VERSION = 1;
inline constexpr uint8_t HDR_CODED = static_cast<uint8_t>(0xb0 | MICRO_VERSION);
inline constexpr uint8_t HDR_STORED = static_cast<uint8_t>(0xb0 | 0x08 | MICRO_VERSION);

/**
 * BOOM Micro v2 - the infix-LZ coded body (header byte 0xB2). A strictly
 * additive wire version: v1 (0xB1 coded / 0xB9 stored) is UNCHANGED and still
 * emitted whenever it is smaller. A decoder dispatches on the WHOLE header byte;
 * 0xB2 is a distinct version, never a v1 payload. There is no separate v2 stored
 * form - a stored body is version-independent, so the store guard emits 0xB9.
 */
inline constexpr int MICRO_VERSION_LZ = 2;
inline constexpr uint8_t HDR_CODED_LZ = static_cast<uint8_t>(0xb0 | MICRO_VERSION_LZ);

/** ENCODER POLICY (not wire-normative): smallest original length the encoder
 *  will attempt v2 at. The DECODER accepts v2 at any size. Keeping <= 2048 B on
 *  v1 leaves the cross-port corpus goldens byte-identical while v2 ports land. */
inline constexpr int64_t MICRO_LZ_MIN_INPUT = 2048;

inline constexpr int MAX_NESTING = 64;
inline constexpr int64_t MICRO_MAX_LENGTH = 0x7fffffff;
inline constexpr int MICRO_VARINT_GROUPS = 5;
inline constexpr int64_t MICRO_WORK_BASE = 1024;
inline constexpr int64_t MICRO_WORK_PER_BYTE = 32;
inline constexpr int64_t MICRO_WORK_PER_CODED_BYTE = 512;

/** The exact budget formula. One function so no port can paraphrase it. */
inline int64_t microWorkBudget(int64_t declaredLength, int64_t codedBodyLength) {
    const int64_t byDeclared = MICRO_WORK_PER_BYTE * declaredLength;
    const int64_t byPayload = MICRO_WORK_PER_CODED_BYTE * codedBodyLength;
    return MICRO_WORK_BASE + (byDeclared < byPayload ? byDeclared : byPayload);
}

/**
 * Decode OUTPUT budget (v2 infix-LZ) - NORMATIVE. The per-bit work budget
 * cannot see decompression amplification: a v2 match copy emits up to 290 output
 * bytes for ~20 coded bits. So the v2 decoder charges every residual byte it
 * materialises (literal = 1, match = its length) against this budget, SMALLER
 * term winning, and aborts the instant it is spent. v1 and stored never call it.
 */
inline constexpr int64_t MICRO_OUTPUT_BASE = 1024;
inline constexpr int64_t MICRO_OUTPUT_PER_CODED_BYTE = 64;

inline int64_t microOutputBudget(int64_t declaredLength, int64_t codedBodyLength) {
    const int64_t byPayload = MICRO_OUTPUT_BASE + MICRO_OUTPUT_PER_CODED_BYTE * codedBodyLength;
    return declaredLength < byPayload ? declaredLength : byPayload;
}

/**
 * FNV-1a over the ORIGINAL bytes, then the length mixed in, truncated to 24
 * bits. 32-bit unsigned arithmetic only - the wrap of uint32_t IS the `mod 2^32`
 * the normative definition calls for.
 */
inline uint32_t checksum24(const uint8_t* bytes, size_t n, uint32_t len) {
    uint32_t h = 0x811c9dc5u;
    for (size_t i = 0; i < n; i++) h = (h ^ bytes[i]) * 0x01000193u;
    h = (h ^ (len & 0xffu)) * 0x01000193u;
    h = (h ^ ((len >> 8) & 0xffu)) * 0x01000193u;
    h = (h ^ ((len >> 16) & 0xffu)) * 0x01000193u;
    return h & 0xffffffu;
}

/** True when `data` is plausibly a BOOM Micro frame. A SNIFF, not proof. */
inline bool isMicroFrame(const uint8_t* data, size_t n) {
    return n >= 5 && (data[0] == HDR_CODED || data[0] == HDR_CODED_LZ || data[0] == HDR_STORED);
}

/** Human name for a header byte, or empty when the byte is not one of ours.
 *  Compares the WHOLE byte; `b & 0xf0` would be a bug (0xB2 is a future version). */
inline std::string microHeaderName(uint8_t byte) {
    if ((byte & 0xf0) != 0xb0) return std::string();
    const int version = byte & 0x07;
    const bool stored = (byte & 0x08) != 0;
    if (version == 0) return "BOOM Micro, reserved version 0 (INVALID, never emitted)";
    const char* body = stored ? "stored body" : "arithmetic-coded body";
    if (version != MICRO_VERSION && version != MICRO_VERSION_LZ) {
        return "BOOM Micro v" + std::to_string(version) + " (" + body +
               ") - this build implements v" + std::to_string(MICRO_VERSION) + " and v" +
               std::to_string(MICRO_VERSION_LZ) + " only";
    }
    return "BOOM Micro v" + std::to_string(version) + " (" + body + ")";
}

inline size_t varintSize(uint64_t n) {
    size_t s = 1;
    while (n >= 0x80) { n /= 128; s++; }
    return s;
}

inline size_t writeVarint(uint8_t* out, size_t pos, uint64_t n) {
    while (n >= 0x80) {
        out[pos++] = static_cast<uint8_t>((n & 0x7f) | 0x80);
        n /= 128;
    }
    out[pos++] = static_cast<uint8_t>(n & 0x7f);
    return pos;
}

struct VarintResult { int64_t value; size_t pos; };

/**
 * Read the declared length. At most MICRO_VARINT_GROUPS groups and at most
 * MICRO_MAX_LENGTH; both violations raise MicroLimitError BY NAME.
 *
 * The accumulator never exceeds 5 groups = 2^35 - 1, so int64_t is exact and
 * cannot diverge from the reference on the way to the check.
 */
inline VarintResult readVarint(const uint8_t* src, size_t n, size_t pos) {
    int64_t value = 0;
    int64_t mul = 1;
    for (int i = 0; i < MICRO_VARINT_GROUPS; i++) {
        if (pos >= n) throw MicroIntegrityError("micro: truncated length field");
        const uint8_t b = src[pos++];
        value += static_cast<int64_t>(b & 0x7f) * mul;
        if ((b & 0x80) == 0) {
            if (value > MICRO_MAX_LENGTH) {
                throw MicroLimitError(
                    "micro: declared length " + std::to_string(value) +
                    " exceeds the maximum " + std::to_string(MICRO_MAX_LENGTH) +
                    " (MICRO_MAX_LENGTH)");
            }
            return VarintResult{value, pos};
        }
        mul *= 128;
    }
    throw MicroLimitError(
        "micro: length field longer than " + std::to_string(MICRO_VARINT_GROUPS) +
        " groups; the maximum declared length is " + std::to_string(MICRO_MAX_LENGTH) +
        " (MICRO_MAX_LENGTH)");
}

// ---------------------------------------------------------------------------
// Range coder (rangecoder.ts)
// ---------------------------------------------------------------------------

inline constexpr int PROB_BITS = 11;
inline constexpr uint32_t PROB_ONE = 1u << PROB_BITS;   // 2048
inline constexpr uint16_t PROB_INIT = 1024;
inline constexpr int MOVE_BITS = 5;
inline constexpr uint32_t RC_TOP = 0x1000000u;          // 2^24

/**
 * The symmetric bit interface. The codec driver is written ONCE against this
 * and ALWAYS branches on the RETURN value, never on the argument - so encode
 * and decode necessarily walk identical paths.
 */
class BitIO {
public:
    virtual ~BitIO() = default;
    virtual int bit(uint32_t ctx, int value) = 0;
    /**
     * Charge `n` OUTPUT bytes against a decode output budget (v2 infix-LZ). A
     * match copy produces many bytes from a handful of coded bits - the
     * decompression-amplification shape the per-bit budget cannot see - so the
     * bound is expressed per OUTPUT byte. A no-op on encode and on the raw
     * coders; only BudgetedBitIO enforces it.
     */
    virtual void charge(int64_t /*n*/) {}
};

class RangeEncoder : public BitIO {
public:
    explicit RangeEncoder(std::vector<uint16_t>& probs) : probs_(probs) {}

    int bit(uint32_t ctx, int value) override {
        const uint32_t p = probs_[ctx];
        // site 5: the true product is < 2^32; computed in 64 bits so that is a
        // property of the code and not of a hand proof.
        const uint32_t bound =
            static_cast<uint32_t>((static_cast<uint64_t>(range_ >> PROB_BITS)) * p);
        if (value == 0) {
            range_ = bound;
            probs_[ctx] = static_cast<uint16_t>(p + ((PROB_ONE - p) >> MOVE_BITS));
        } else {
            low_ += bound;                       // site 4: uint64_t, NEVER masked
            range_ -= bound;
            probs_[ctx] = static_cast<uint16_t>(p - (p >> MOVE_BITS));
        }
        while (range_ < RC_TOP) {
            shiftLow();
            range_ = range_ * 256u;              // site 1: uint32_t wrap == `>>> 0`
        }
        return value;
    }

    /**
     * Flush and return the coded bytes. The first byte the LZMA shift-low
     * scheme produces is provably always 0, so it is dropped; the decoder
     * primes with an implicit leading zero.
     */
    std::vector<uint8_t> finish() {
        for (int i = 0; i < 5; i++) shiftLow();
        if (buf_.empty() || buf_[0] != 0) {
            throw MicroCodecError("micro: range coder invariant broken (leading byte != 0)");
        }
        return std::vector<uint8_t>(buf_.begin() + 1, buf_.end());
    }

private:
    void shiftLow() {
        if (low_ < 0xff000000ull || low_ > 0xffffffffull) {
            const uint32_t carry = low_ > 0xffffffffull ? 1u : 0u;
            uint32_t temp = cache_;
            do {
                buf_.push_back(static_cast<uint8_t>((temp + carry) & 0xff));  // site 7
                temp = 0xff;
            } while (--cacheSize_);
            cache_ = static_cast<uint32_t>((low_ / RC_TOP) & 0xffull);        // site 6
        }
        cacheSize_++;
        low_ = (low_ % RC_TOP) * 256ull;                                      // site 8
    }

    std::vector<uint16_t>& probs_;
    uint64_t low_ = 0;
    uint32_t range_ = 0xffffffffu;
    uint32_t cache_ = 0;
    uint32_t cacheSize_ = 1;
    std::vector<uint8_t> buf_;
};

class RangeDecoder : public BitIO {
public:
    RangeDecoder(std::vector<uint16_t>& probs, const uint8_t* src, size_t srcLen, size_t start)
        : probs_(probs), src_(src), srcLen_(srcLen), pos_(start) {
        // 4 bytes here + the implicit leading zero the encoder dropped = LZMA's 5.
        for (int i = 0; i < 4; i++) code_ = code_ * 256u + next();
    }

    int bit(uint32_t ctx, int /*value*/) override {
        const uint32_t p = probs_[ctx];
        const uint32_t bound =
            static_cast<uint32_t>((static_cast<uint64_t>(range_ >> PROB_BITS)) * p);
        int b;
        if (code_ < bound) {                     // UNSIGNED comparison
            range_ = bound;
            probs_[ctx] = static_cast<uint16_t>(p + ((PROB_ONE - p) >> MOVE_BITS));
            b = 0;
        } else {
            code_ -= bound;
            range_ -= bound;
            probs_[ctx] = static_cast<uint16_t>(p - (p >> MOVE_BITS));
            b = 1;
        }
        while (range_ < RC_TOP) {
            code_ = code_ * 256u + next();       // site 3: uint32_t wrap == `% 2^32`
            range_ = range_ * 256u;              // site 2
        }
        return b;
    }

    /** Bytes read so far (start included), COUNTING reads past srcLen (which return 0). A stream
     *  the matching encoder wrote is consumed exactly, so a framing container can require
     *  consumed() == start + streamLength (rangecoder.ts RangeDecoder.consumed()). */
    size_t consumed() const { return pos_; }

private:
    uint32_t next() { const uint32_t b = pos_ < srcLen_ ? src_[pos_] : 0u; ++pos_; return b; }

    std::vector<uint16_t>& probs_;
    const uint8_t* src_;
    size_t srcLen_;
    size_t pos_;
    uint32_t range_ = 0xffffffffu;
    uint32_t code_ = 0;
};

/** LZMA-style bit tree over `nbits` bits. `base` addresses 2^nbits probs. */
inline int codeTree(BitIO& io, uint32_t base, int nbits, int value) {
    int m = 1;
    for (int i = nbits - 1; i >= 0; i--) {
        const int b = io.bit(base + static_cast<uint32_t>(m), (value >> i) & 1);
        m = (m << 1) | b;
    }
    return m - (1 << nbits);
}

// ---------------------------------------------------------------------------
// Model layout (model.ts)
// ---------------------------------------------------------------------------

inline constexpr int NVCLASS = 6;
inline constexpr int CLASS_KEY = 6;
inline constexpr int CLASS_NUM = 7;
inline constexpr int KC = 8;

inline constexpr int SUCC_N = 8;
inline constexpr int MAX_CANDS = 64;
inline constexpr int MAX_DOCKEYS = 64;
inline constexpr int MAX_RECENT = 48;
inline constexpr int MIN_PREFIX = 4;
inline constexpr int MIN_SUFFIX = 4;

// --- v2 infix-LZ parameters (wire-normative) ---------------------------------
/** Shortest match the encoder will emit; below this a literal is cheaper. */
inline constexpr int LZ_MIN_MATCH = 4;
/** Hash-chain candidates examined per position (encoder search effort only). */
inline constexpr int LZ_MAX_TRIES = 128;
/** Longest match the encoder will emit (search cap). */
inline constexpr int LZ_MAX_MATCH = 259;

/** Previous-byte buckets for the character model. `c < 0` = start of string. */
inline int prevBucket(int c) {
    if (c < 0) return 0;
    if (c >= 0x80) return 10;
    if (c >= 0x30 && c <= 0x39) return 1;
    if (c >= 0x61 && c <= 0x7a) return 2;
    if (c >= 0x41 && c <= 0x5a) return 3;
    switch (c) {
        case 0x2e: return 4;   // .
        case 0x2f: return 5;   // /
        case 0x2d: return 6;   // -
        case 0x3a: return 7;   // :
        case 0x5f: return 8;   // _
        case 0x20: return 9;   // space
        case 0x5c: return 11;  // backslash
        case 0x22: return 12;  // quote
        case 0x3d:
        case 0x2b:
        case 0x25: return 13;
        default: return 14;
    }
}

inline int depthBucket(int d) { return d < 3 ? d : 3; }

struct Layout {
    int V = 0;
    int KSLOTS = 0;
    int SLOT_UNKNOWN = 0;
    int SLOT_ROOT = 0;
    int SLOT_KEYLIT = 0;
    int KEYCTX_N = 0;
    int KEYCTX_UNKNOWN = 0;
    int VBITS = 0;
    int VTREE = 0;
    uint32_t O_KIND = 0;
    uint32_t O_KEYRANK = 0;
    uint32_t O_KEYESC_END = 0;
    uint32_t O_KEYESC_VOC = 0;
    uint32_t O_KEYVOC = 0;
    uint32_t O_KEYESC_LOC = 0;
    uint32_t O_KEYLOC = 0;
    uint32_t O_ARRMORE = 0;
    uint32_t O_STRMODE = 0;
    uint32_t O_STREX0 = 0;
    uint32_t O_STREXT = 0;
    uint32_t O_STRPREF = 0;
    uint32_t O_STRPLEN = 0;
    uint32_t O_STRSUF = 0;
    uint32_t O_STRSREF = 0;
    uint32_t O_STRSLEN = 0;
    uint32_t O_STRLEN = 0;
    uint32_t O_STRLENBIG = 0;
    uint32_t O_CHAR = 0;
    uint32_t O_NUMSAME = 0;
    uint32_t O_NUMINT = 0;
    uint32_t O_NUMSIGN = 0;
    uint32_t O_NUMLEN = 0;
    uint32_t O_NUMBITS = 0;
    uint32_t O_LAYOUT = 0;
    uint32_t NCTX = 0;
    // v2 infix-LZ control contexts, appended ABOVE the (checked) v1 NCTX so no
    // v1 offset and no trained table is perturbed. A v1 document never
    // references these indices; a v2 document uses a prob buffer of length
    // NCTX_LZ. (model.ts buildProbsLz.)
    uint32_t O_LZISM = 0;
    uint32_t O_LZLENL = 0;
    uint32_t O_LZLENH = 0;
    uint32_t O_LZDSLOT = 0;
    uint32_t O_LZDEXT = 0;
    uint32_t NCTX_LZ = 0;
};

inline Layout makeLayout(int V) {
    Layout L;
    L.V = V;
    L.KSLOTS = V + 3;
    int VBITS = 1;
    const int vmax = V > 2 ? V : 2;
    while ((1 << VBITS) < vmax) VBITS++;
    L.VBITS = VBITS;
    L.VTREE = 1 << VBITS;
    L.KEYCTX_N = V + L.KSLOTS + 1;
    L.SLOT_UNKNOWN = V;
    L.SLOT_ROOT = V + 1;
    L.SLOT_KEYLIT = V + 2;
    L.KEYCTX_UNKNOWN = L.KEYCTX_N - 1;
    uint32_t o = 0;
    L.O_KIND = o;        o += static_cast<uint32_t>(L.KSLOTS) * 2u * 8u;
    L.O_KEYRANK = o;     o += static_cast<uint32_t>(L.KEYCTX_N) * SUCC_N;
    L.O_KEYESC_END = o;  o += static_cast<uint32_t>(L.KEYCTX_N);
    L.O_KEYESC_VOC = o;  o += static_cast<uint32_t>(L.KEYCTX_N);
    L.O_KEYVOC = o;      o += 4u * static_cast<uint32_t>(L.VTREE);
    L.O_KEYESC_LOC = o;  o += 4u;
    L.O_KEYLOC = o;      o += 64u;
    L.O_ARRMORE = o;     o += static_cast<uint32_t>(L.KSLOTS) * 4u;
    L.O_STRMODE = o;     o += static_cast<uint32_t>(L.KSLOTS) * 2u;
    L.O_STREX0 = o;      o += static_cast<uint32_t>(L.KSLOTS);
    L.O_STREXT = o;      o += KC * 64u;
    L.O_STRPREF = o;     o += KC * 64u;
    L.O_STRPLEN = o;     o += KC * 256u;
    L.O_STRSUF = o;      o += KC;
    L.O_STRSREF = o;     o += KC * 64u;
    L.O_STRSLEN = o;     o += KC * 256u;
    L.O_STRLEN = o;      o += KC * 256u;
    L.O_STRLENBIG = o;   o += 4096u;
    L.O_CHAR = o;        o += KC * 16u * 256u;
    L.O_NUMSAME = o;     o += static_cast<uint32_t>(L.KSLOTS);
    L.O_NUMINT = o;      o += static_cast<uint32_t>(L.KSLOTS);
    L.O_NUMSIGN = o;     o += static_cast<uint32_t>(L.KSLOTS);
    L.O_NUMLEN = o;      o += static_cast<uint32_t>(L.KSLOTS) * 64u;
    L.O_NUMBITS = o;     o += KC * 64u;
    L.O_LAYOUT = o;      o += 8u;
    L.NCTX = o;
    // v2 infix-LZ control contexts, appended after the (checked) v1 NCTX.
    L.O_LZISM = o;       o += 16u;   // isMatch, keyed by prevBucket (0..14)
    L.O_LZLENL = o;      o += 32u;   // match-length 5-bit tree (0..30, 31 = escape)
    L.O_LZLENH = o;      o += 256u;  // match-length 8-bit extension tree
    L.O_LZDSLOT = o;     o += 32u;   // distance bit-length 5-bit tree
    L.O_LZDEXT = o;      o += 32u;   // distance extra-bit contexts
    L.NCTX_LZ = o;
    return L;
}

/** Static, pre-trained tables. Compiled in; ZERO bytes of this go on the wire. */
struct MicroTables {
    int version = 0;
    std::vector<std::string> keyVocab;
    std::vector<int16_t> keySucc;
    std::vector<uint8_t> keyClass;
    std::vector<std::string> valVocab;
    std::vector<int32_t> valByKeyOff;
    std::vector<int32_t> valByKeyIdx;
    std::vector<int32_t> valGlobal;
    std::vector<uint32_t> probIdx;
    std::vector<uint16_t> probVal;
    std::unordered_map<std::string, int> keyId;
    /** The seeded probability template, memcpy'd per document. */
    std::vector<uint16_t> probTemplate;
};

// ---------------------------------------------------------------------------
// Table container (tables-container.ts) - build-time concern, NOT on the wire
// ---------------------------------------------------------------------------
//
// INTEGER DISCIPLINE. All multi-byte integers are little-endian two's
// complement; LEB128 groups are 7 bits, low group first. Nothing here shifts a
// value wider than 24 bits - `bytesPer = 4` would overflow a signed 32-bit
// intermediate in a naive port - so everything multiplies/divides by 256 or
// uses a genuine 64-bit accumulator.

namespace container {

inline constexpr uint8_t MAGIC[4] = {0x42, 0x4d, 0x54, 0x31};  // "BMT1"
inline constexpr int CONTAINER_FORMAT = 1;
inline constexpr int DIR_ENTRY_SIZE = 36;
inline constexpr int HEADER_SIZE = 8;
inline constexpr int MAX_SECTION_NAME = 16;

inline constexpr int KIND_INT = 0;
inline constexpr int KIND_VOCAB = 1;

inline constexpr int ENC_RAW_LE = 0;
inline constexpr int ENC_LEB128 = 1;
inline constexpr int ENC_ZIGZAG_LEB128 = 2;
inline constexpr int ENC_DELTA_LEB128 = 3;
inline constexpr int ENC_VOCAB = 4;

struct IntSectionSpec { const char* name; int width; bool isSigned; };

/** Integer sections, in container order, with their LOGICAL element shape. */
inline const std::vector<IntSectionSpec>& intSections() {
    static const std::vector<IntSectionSpec> v = {
        {"keySucc", 2, true},
        {"keyClass", 1, false},
        {"valByKeyOff", 4, true},
        {"valByKeyIdx", 4, true},
        {"valGlobal", 4, true},
        {"probIdx", 4, false},
        {"probVal", 2, false},
    };
    return v;
}

inline const std::vector<std::string>& vocabSections() {
    static const std::vector<std::string> v = {"keyVocab", "valVocab"};
    return v;
}

struct SectionInfo {
    std::string name;
    int kind = 0;
    int encoding = 0;
    int width = 0;
    bool isSigned = false;
    uint32_t count = 0;
    uint32_t byteLength = 0;
    uint32_t offset = 0;
};

/** A vocabulary entry: either a literal byte string or a BOOM dictionary index. */
struct VocabEntry {
    bool isIndex = false;
    long index = 0;
    std::string literal;
};

struct MicroTableData {
    int version = 0;
    std::vector<VocabEntry> keyVocab;
    std::vector<VocabEntry> valVocab;
    std::unordered_map<std::string, std::vector<int64_t>> ints;
};

inline int64_t pow256(int width) {
    int64_t s = 1;
    for (int k = 0; k < width; k++) s *= 256;
    return s;
}

inline int64_t readIntLE(const uint8_t* src, size_t pos, int width, bool isSigned) {
    int64_t v = 0;
    for (int k = width - 1; k >= 0; k--) v = v * 256 + src[pos + static_cast<size_t>(k)];
    if (isSigned) {
        const int64_t mod = pow256(width);
        if (v >= mod / 2) v -= mod;
    }
    return v;
}

struct LebResult { int64_t value; size_t pos; };

inline LebResult readLeb(const uint8_t* src, size_t n, size_t pos) {
    int64_t value = 0;
    int64_t mul = 1;
    for (int i = 0; i < 8; i++) {
        if (pos >= n) throw MicroTableError("micro tables: truncated LEB128 group");
        const uint8_t b = src[pos++];
        value += static_cast<int64_t>(b & 0x7f) * mul;
        if ((b & 0x80) == 0) return LebResult{value, pos};
        mul *= 128;
    }
    throw MicroTableError("micro tables: LEB128 longer than 8 groups");
}

inline int64_t unzigzag(int64_t v) { return (v % 2 == 0) ? v / 2 : -(v + 1) / 2; }

inline uint32_t readU32(const uint8_t* src, size_t pos) {
    return static_cast<uint32_t>(src[pos]) + static_cast<uint32_t>(src[pos + 1]) * 256u +
           static_cast<uint32_t>(src[pos + 2]) * 65536u +
           static_cast<uint32_t>(src[pos + 3]) * 16777216u;
}

inline std::vector<uint8_t> b64decode(const char* const* parts) {
    static const int8_t rev[256] = {
        -1,-1,-1,-1,-1,-1,-1,-1,-1,-1,-1,-1,-1,-1,-1,-1,
        -1,-1,-1,-1,-1,-1,-1,-1,-1,-1,-1,-1,-1,-1,-1,-1,
        -1,-1,-1,-1,-1,-1,-1,-1,-1,-1,-1,62,-1,-1,-1,63,
        52,53,54,55,56,57,58,59,60,61,-1,-1,-1,-1,-1,-1,
        -1, 0, 1, 2, 3, 4, 5, 6, 7, 8, 9,10,11,12,13,14,
        15,16,17,18,19,20,21,22,23,24,25,-1,-1,-1,-1,-1,
        -1,26,27,28,29,30,31,32,33,34,35,36,37,38,39,40,
        41,42,43,44,45,46,47,48,49,50,51,-1,-1,-1,-1,-1,
        -1,-1,-1,-1,-1,-1,-1,-1,-1,-1,-1,-1,-1,-1,-1,-1,
        -1,-1,-1,-1,-1,-1,-1,-1,-1,-1,-1,-1,-1,-1,-1,-1,
        -1,-1,-1,-1,-1,-1,-1,-1,-1,-1,-1,-1,-1,-1,-1,-1,
        -1,-1,-1,-1,-1,-1,-1,-1,-1,-1,-1,-1,-1,-1,-1,-1,
        -1,-1,-1,-1,-1,-1,-1,-1,-1,-1,-1,-1,-1,-1,-1,-1,
        -1,-1,-1,-1,-1,-1,-1,-1,-1,-1,-1,-1,-1,-1,-1,-1,
        -1,-1,-1,-1,-1,-1,-1,-1,-1,-1,-1,-1,-1,-1,-1,-1,
        -1,-1,-1,-1,-1,-1,-1,-1,-1,-1,-1,-1,-1,-1,-1,-1};
    std::vector<uint8_t> out;
    uint32_t acc = 0;
    int bits = 0;
    for (size_t p = 0; parts[p] != nullptr; p++) {
        for (const char* c = parts[p]; *c; c++) {
            const int8_t v = rev[static_cast<uint8_t>(*c)];
            if (v < 0) continue;
            acc = (acc << 6) | static_cast<uint32_t>(v);
            bits += 6;
            if (bits >= 8) {
                bits -= 8;
                out.push_back(static_cast<uint8_t>((acc >> bits) & 0xff));
            }
        }
    }
    return out;
}

struct Directory { int version; std::vector<SectionInfo> sections; };

inline Directory readDirectory(const uint8_t* src, size_t n) {
    if (n < static_cast<size_t>(HEADER_SIZE)) {
        throw MicroTableError("micro tables: container shorter than its header");
    }
    for (int i = 0; i < 4; i++) {
        if (src[i] != MAGIC[i]) throw MicroTableError("micro tables: bad magic (expected \"BMT1\")");
    }
    if (src[4] != CONTAINER_FORMAT) {
        throw MicroTableError("micro tables: container format " + std::to_string(src[4]) +
                              ", this build reads " + std::to_string(CONTAINER_FORMAT));
    }
    Directory d;
    d.version = src[5];
    const int count = src[6];
    for (int i = 0; i < count; i++) {
        size_t e = static_cast<size_t>(HEADER_SIZE) + static_cast<size_t>(i) * DIR_ENTRY_SIZE;
        if (e + DIR_ENTRY_SIZE > n) throw MicroTableError("micro tables: directory overruns the container");
        const int nameLen = src[e];
        if (nameLen < 1 || nameLen > MAX_SECTION_NAME) {
            throw MicroTableError("micro tables: bad section-name length");
        }
        SectionInfo info;
        info.name.assign(reinterpret_cast<const char*>(src + e + 1), static_cast<size_t>(nameLen));
        e += 1 + static_cast<size_t>(MAX_SECTION_NAME);
        info.kind = src[e];
        info.encoding = src[e + 1];
        info.width = src[e + 2];
        info.isSigned = src[e + 3] == 1;
        info.count = readU32(src, e + 7);
        info.byteLength = readU32(src, e + 11);
        info.offset = readU32(src, e + 15);
        if (static_cast<size_t>(info.offset) + info.byteLength > n) {
            throw MicroTableError("micro tables: section \"" + info.name + "\" overruns the container");
        }
        d.sections.push_back(info);
    }
    return d;
}

inline std::vector<VocabEntry> decodeVocab(const uint8_t* src, size_t n, const SectionInfo& s) {
    std::vector<VocabEntry> out;
    out.reserve(s.count);
    size_t p = s.offset;
    const size_t end = static_cast<size_t>(s.offset) + s.byteLength;
    for (uint32_t i = 0; i < s.count; i++) {
        const LebResult t = readLeb(src, n, p);
        p = t.pos;
        const int64_t tag = t.value;
        VocabEntry e;
        if (tag % 2 == 1) {
            e.isIndex = true;
            e.index = static_cast<long>((tag - 1) / 2);
        } else {
            const size_t len = static_cast<size_t>(tag / 2);
            if (p + len > end) throw MicroTableError("micro tables: vocab entry overruns its section");
            e.literal.assign(reinterpret_cast<const char*>(src + p), len);
            p += len;
        }
        out.push_back(std::move(e));
    }
    if (p != end) {
        throw MicroTableError("micro tables: vocab section consumed " + std::to_string(p - s.offset) +
                              " B of " + std::to_string(s.byteLength) + " B (count mismatch)");
    }
    return out;
}

inline std::vector<int64_t> decodeInts(const uint8_t* src, size_t n, const SectionInfo& s) {
    std::vector<int64_t> out;
    out.reserve(s.count);
    if (s.encoding == ENC_RAW_LE) {
        if (s.byteLength != s.count * static_cast<uint32_t>(s.width)) {
            throw MicroTableError("micro tables: section \"" + s.name + "\" is " +
                                  std::to_string(s.byteLength) + " B, expected " +
                                  std::to_string(s.count * static_cast<uint32_t>(s.width)) + " B");
        }
        for (uint32_t i = 0; i < s.count; i++) {
            out.push_back(readIntLE(src, static_cast<size_t>(s.offset) + static_cast<size_t>(i) * s.width,
                                    s.width, s.isSigned));
        }
        return out;
    }
    size_t p = s.offset;
    const size_t end = static_cast<size_t>(s.offset) + s.byteLength;
    int64_t prev = 0;
    for (uint32_t i = 0; i < s.count; i++) {
        const LebResult r = readLeb(src, n, p);
        p = r.pos;
        if (s.encoding == ENC_LEB128) out.push_back(r.value);
        else if (s.encoding == ENC_ZIGZAG_LEB128) out.push_back(unzigzag(r.value));
        else if (s.encoding == ENC_DELTA_LEB128) { prev += r.value; out.push_back(prev); }
        else throw MicroTableError("micro tables: unknown encoding " + std::to_string(s.encoding) +
                                   " for section \"" + s.name + "\"");
    }
    if (p != end) {
        throw MicroTableError("micro tables: section \"" + s.name + "\" consumed " +
                              std::to_string(p - s.offset) + " B of " + std::to_string(s.byteLength) +
                              " B (count mismatch)");
    }
    return out;
}

/**
 * Decode the container. Sections are looked up BY NAME and every declared
 * width/signedness is checked against what this build expects, so a `probVal`
 * stored as 4-byte elements cannot be read as 2-byte ones.
 */
inline MicroTableData decodeContainer(const uint8_t* src, size_t n) {
    const Directory dir = readDirectory(src, n);
    std::unordered_map<std::string, SectionInfo> byName;
    for (const SectionInfo& s : dir.sections) {
        if (byName.count(s.name)) throw MicroTableError("micro tables: duplicate section \"" + s.name + "\"");
        byName[s.name] = s;
    }
    auto need = [&](const std::string& name) -> const SectionInfo& {
        auto it = byName.find(name);
        if (it == byName.end()) throw MicroTableError("micro tables: missing section \"" + name + "\"");
        return it->second;
    };
    MicroTableData d;
    d.version = dir.version;
    for (const std::string& name : vocabSections()) {
        const SectionInfo& s = need(name);
        if (s.kind != KIND_VOCAB) throw MicroTableError("micro tables: section \"" + name + "\" is not a vocabulary");
        std::vector<VocabEntry> v = decodeVocab(src, n, s);
        if (name == "keyVocab") d.keyVocab = std::move(v);
        else d.valVocab = std::move(v);
    }
    for (const IntSectionSpec& spec : intSections()) {
        const SectionInfo& s = need(spec.name);
        if (s.kind != KIND_INT) {
            throw MicroTableError(std::string("micro tables: section \"") + spec.name + "\" is not an integer table");
        }
        if (s.width != spec.width || s.isSigned != spec.isSigned) {
            throw MicroTableError(std::string("micro tables: section \"") + spec.name +
                                  "\" declares width " + std::to_string(s.width) + "/signed " +
                                  std::to_string(s.isSigned ? 1 : 0) + ", this build expects " +
                                  std::to_string(spec.width) + "/" + std::to_string(spec.isSigned ? 1 : 0));
        }
        d.ints[spec.name] = decodeInts(src, n, s);
    }
    if (byName.size() != vocabSections().size() + intSections().size()) {
        throw MicroTableError("micro tables: container has " + std::to_string(byName.size()) +
                              " sections, this build knows " +
                              std::to_string(vocabSections().size() + intSections().size()));
    }
    return d;
}

} // namespace container

// ---------------------------------------------------------------------------
// Table loading (tables.ts)
// ---------------------------------------------------------------------------

/** The canonical `tables-v1.bin` bytes this build embeds. */
inline const std::vector<uint8_t>& microTableBytes() {
    static const std::vector<uint8_t> bytes = container::b64decode(MICRO_TABLES_V1_B64_PARTS);
    return bytes;
}

/**
 * Vocabulary entries that already exist in BOOM_DICTIONARY_V1 are stored as
 * dictionary indices, not literals, so those bytes are not shipped twice. An
 * out-of-range index resolves to the empty string, exactly as the reference's
 * `BOOM_DICTIONARY_V1[e] ?? ''` does.
 */
inline std::vector<std::string> resolveVocab(const std::vector<container::VocabEntry>& entries) {
    const std::vector<std::string>& dict = getBoomDictionaryV1();
    std::vector<std::string> out;
    out.reserve(entries.size());
    for (const container::VocabEntry& e : entries) {
        if (e.isIndex) {
            if (e.index >= 0 && static_cast<size_t>(e.index) < dict.size()) out.push_back(dict[static_cast<size_t>(e.index)]);
            else out.push_back(std::string());
        } else {
            out.push_back(e.literal);
        }
    }
    return out;
}

struct LoadedTables {
    Layout L;
    MicroTables T;
};

namespace detail {

template <typename T>
inline std::vector<T> narrow(const std::vector<int64_t>& in) {
    std::vector<T> out;
    out.reserve(in.size());
    for (int64_t v : in) out.push_back(static_cast<T>(v));
    return out;
}

inline void checkCounts(const container::MicroTableData& d) {
    for (const auto& kv : microTablesV1Counts()) {
        size_t got;
        if (kv.first == "keyVocab") got = d.keyVocab.size();
        else if (kv.first == "valVocab") got = d.valVocab.size();
        else {
            auto it = d.ints.find(kv.first);
            if (it == d.ints.end()) {
                throw MicroTableError("micro tables: container has no section \"" + kv.first + "\"");
            }
            got = it->second.size();
        }
        if (static_cast<long>(got) != kv.second) {
            throw MicroTableError("micro tables: section \"" + kv.first + "\" has " + std::to_string(got) +
                                  " elements, this build expects " + std::to_string(kv.second));
        }
    }
}

inline void checkLayout(const Layout& L) {
    for (const auto& kv : microTablesV1Layout()) {
        long got;
        if (kv.first == "V") got = L.V;
        else if (kv.first == "KSLOTS") got = L.KSLOTS;
        else if (kv.first == "KEYCTX_N") got = L.KEYCTX_N;
        else if (kv.first == "VBITS") got = L.VBITS;
        else if (kv.first == "VTREE") got = L.VTREE;
        else if (kv.first == "NCTX") got = static_cast<long>(L.NCTX);
        else throw MicroTableError("micro tables: unknown layout constant \"" + kv.first + "\"");
        if (got != kv.second) {
            throw MicroTableError("micro tables: layout " + kv.first + " = " + std::to_string(got) +
                                  ", generator computed " + std::to_string(kv.second) +
                                  " (makeLayout and the generator disagree)");
        }
    }
}

inline LoadedTables buildTables(const uint8_t* bin, size_t n, bool isDefault) {
    const container::MicroTableData d = container::decodeContainer(bin, n);
    LoadedTables out;
    out.T.version = d.version;
    out.T.keyVocab = resolveVocab(d.keyVocab);
    out.T.valVocab = resolveVocab(d.valVocab);
    out.T.keySucc = narrow<int16_t>(d.ints.at("keySucc"));
    out.T.keyClass = narrow<uint8_t>(d.ints.at("keyClass"));
    out.T.valByKeyOff = narrow<int32_t>(d.ints.at("valByKeyOff"));
    out.T.valByKeyIdx = narrow<int32_t>(d.ints.at("valByKeyIdx"));
    out.T.valGlobal = narrow<int32_t>(d.ints.at("valGlobal"));
    out.T.probIdx = narrow<uint32_t>(d.ints.at("probIdx"));
    out.T.probVal = narrow<uint16_t>(d.ints.at("probVal"));
    for (size_t i = 0; i < out.T.keyVocab.size(); i++) {
        out.T.keyId.emplace(out.T.keyVocab[i], static_cast<int>(i));  // FIRST id wins
    }
    out.L = makeLayout(static_cast<int>(out.T.keyVocab.size()));
    if (isDefault) {
        checkCounts(d);
        checkLayout(out.L);
    }
    out.T.probTemplate.assign(out.L.NCTX, PROB_INIT);
    for (size_t i = 0; i < out.T.probIdx.size(); i++) {
        const uint32_t ci = out.T.probIdx[i];
        if (ci < out.T.probTemplate.size()) out.T.probTemplate[ci] = out.T.probVal[i];
    }
    return out;
}

} // namespace detail

/** Load the compiled-in tables (cached). */
inline const LoadedTables& loadTables() {
    static const LoadedTables t = detail::buildTables(microTableBytes().data(), microTableBytes().size(), true);
    return t;
}

/** Load a different table set (tests, retraining experiments). */
inline LoadedTables loadTables(const uint8_t* bin, size_t n) {
    return detail::buildTables(bin, n, false);
}

/**
 * Canonical byte serialisation of the LOADED arrays, for the second committed
 * digest (BOOM-MICRO-CODEC-SPEC.md 11.4).
 *
 * A file SHA proves only that the bytes arrived. This proves the arrays this
 * build ended up HOLDING are the arrays the reference holds - the container
 * reader, the BOOM dictionary resolution and the element widths all included.
 * It is the check that catches a C++ `dictionary.hpp` that has drifted from
 * `dictionary-v1.json`, which would otherwise show up only as file-specific
 * compression divergence.
 */
inline std::vector<uint8_t> canonicalLoadedArrays(const uint8_t* bin, size_t n) {
    const container::MicroTableData d = container::decodeContainer(bin, n);
    const std::vector<std::string> keyVocab = resolveVocab(d.keyVocab);
    const std::vector<std::string> valVocab = resolveVocab(d.valVocab);
    const Layout L = makeLayout(static_cast<int>(keyVocab.size()));

    std::vector<uint8_t> out;
    const char* tag = "BMT1-ARRAYS\n";
    for (const char* c = tag; *c; c++) out.push_back(static_cast<uint8_t>(*c));
    auto intLE = [&out](int64_t v, int width) {
        int64_t x = v;
        if (x < 0) x += container::pow256(width);
        for (int k = 0; k < width; k++) {
            out.push_back(static_cast<uint8_t>(x % 256));
            x /= 256;
        }
    };
    auto leb = [&out](uint64_t v) {
        while (v >= 0x80) { out.push_back(static_cast<uint8_t>((v & 0x7f) | 0x80)); v /= 128; }
        out.push_back(static_cast<uint8_t>(v & 0x7f));
    };
    intLE(L.V, 4);
    intLE(static_cast<int64_t>(L.NCTX), 4);
    intLE(L.KSLOTS, 4);
    intLE(L.KEYCTX_N, 4);
    intLE(L.VBITS, 4);
    intLE(L.VTREE, 4);
    intLE(d.version, 4);
    for (const std::vector<std::string>* list : {&keyVocab, &valVocab}) {
        intLE(static_cast<int64_t>(list->size()), 4);
        for (const std::string& sv : *list) {
            leb(sv.size());
            for (char c : sv) out.push_back(static_cast<uint8_t>(c));
        }
    }
    for (const container::IntSectionSpec& spec : container::intSections()) {
        const std::vector<int64_t>& values = d.ints.at(spec.name);
        intLE(static_cast<int64_t>(values.size()), 4);
        out.push_back(static_cast<uint8_t>(spec.width));
        out.push_back(static_cast<uint8_t>(spec.isSigned ? 1 : 0));
        for (int64_t v : values) intLE(v, spec.width);
    }
    return out;
}

/** The compiled-in tables' canonical loaded-array serialisation. */
inline std::vector<uint8_t> canonicalLoadedArrays() {
    return canonicalLoadedArrays(microTableBytes().data(), microTableBytes().size());
}

// ---------------------------------------------------------------------------
// JSON tokeniser (jsonlex.ts) - byte-exact, LAX on numbers
// ---------------------------------------------------------------------------
//
// Operates on a byte string so every slice is byte-exact, including UTF-8
// sequences and \uXXXX escapes. Strings and numbers keep their RAW source text:
// re-rendering must reproduce the original bytes exactly, and canonicalising
// does not.

inline constexpr int T_OBJ = 0;
inline constexpr int T_ARR = 1;
inline constexpr int T_STR = 2;
inline constexpr int T_NUM = 3;
inline constexpr int T_TRUE = 4;
inline constexpr int T_FALSE = 5;
inline constexpr int T_NULL = 6;

struct MNode {
    int t = T_NULL;
    std::vector<std::string> keys;  // T_OBJ
    std::vector<MNode> vals;        // T_OBJ
    std::vector<MNode> items;       // T_ARR
    std::string raw;                // T_STR / T_NUM
};

inline constexpr int LAYOUT_COMPACT = 0;
inline constexpr int LAYOUT_PRETTY2 = 1;
inline constexpr int LAYOUT_PRETTY4 = 2;

/**
 * `Number(raw)` is finite - used ONLY as a validity predicate; the parsed value
 * is discarded and `raw` is what gets coded.
 *
 * The reachable character set is `[0-9 . e E + -]` (numberRaw's scan), so this
 * only has to agree with JavaScript over decimal literals. Two parts:
 *
 *  1. the ECMAScript StrDecimalLiteral grammar - anything outside it is `NaN`
 *     in JavaScript and must be rejected here;
 *  2. finiteness. Decided STRUCTURALLY from the decimal exponent wherever that
 *     is unambiguous, so the locale-sensitive `strtod` is only ever reached for
 *     a literal within one power of ten of DBL_MAX (`e10 == 309`), which no
 *     real payload contains.
 */
inline bool jsNumberIsFinite(const std::string& raw) {
    const size_t n = raw.size();
    size_t i = 0;
    if (i < n && (raw[i] == '+' || raw[i] == '-')) i++;
    const size_t intStart = i;
    while (i < n && raw[i] >= '0' && raw[i] <= '9') i++;
    const size_t intEnd = i;
    size_t fracStart = i, fracEnd = i;
    if (i < n && raw[i] == '.') {
        i++;
        fracStart = i;
        while (i < n && raw[i] >= '0' && raw[i] <= '9') i++;
        fracEnd = i;
    }
    // Mantissa must have at least one digit somewhere.
    if (intEnd == intStart && fracEnd == fracStart) return false;
    int64_t exp = 0;
    if (i < n && (raw[i] == 'e' || raw[i] == 'E')) {
        i++;
        bool negExp = false;
        if (i < n && (raw[i] == '+' || raw[i] == '-')) { negExp = raw[i] == '-'; i++; }
        const size_t expStart = i;
        while (i < n && raw[i] >= '0' && raw[i] <= '9') {
            if (exp < 1000000) exp = exp * 10 + (raw[i] - '0');
            i++;
        }
        if (i == expStart) return false;   // "1e" / "1e+" is NaN
        if (negExp) exp = -exp;
    }
    if (i != n) return false;              // trailing junk, e.g. "1.2.3", "1-2"

    // Find the first significant digit across intPart ++ fracPart.
    const size_t intDigits = intEnd - intStart;
    size_t firstSig = std::string::npos;
    for (size_t k = intStart; k < intEnd; k++) {
        if (raw[k] != '0') { firstSig = k - intStart; break; }
    }
    if (firstSig == std::string::npos) {
        for (size_t k = fracStart; k < fracEnd; k++) {
            if (raw[k] != '0') { firstSig = intDigits + (k - fracStart); break; }
        }
    }
    if (firstSig == std::string::npos) return true;   // the value is exactly zero

    // value = 0.D * 10^e10 with 0.D in [0.1, 1), so value < 10^e10.
    const int64_t e10 = static_cast<int64_t>(intDigits) - static_cast<int64_t>(firstSig) + exp;
    if (e10 <= 308) return true;    // < 1e308 < DBL_MAX
    if (e10 >= 310) return false;   // >= 1e309 > DBL_MAX
    return std::isfinite(std::strtod(raw.c_str(), nullptr));
}

namespace detail {

class Parser {
public:
    explicit Parser(const std::string& s) : s_(s) {}

    size_t i = 0;

    void ws() {
        while (i < s_.size()) {
            const unsigned char c = static_cast<unsigned char>(s_[i]);
            if (c == 32 || c == 9 || c == 10 || c == 13) i++;
            else break;
        }
    }

    MNode value(int depth) {
        if (depth > MAX_NESTING) {
            throw JsonParseError("nesting deeper than " + std::to_string(MAX_NESTING));
        }
        // Dispatch is on the first byte only; end-of-input falls into the number
        // production and is rejected there (i == start).
        const int c = at(i);
        switch (c) {
            case 0x7b: return object(depth);
            case 0x5b: return array(depth);
            case 0x22: { MNode n; n.t = T_STR; n.raw = stringRaw(); return n; }
            case 0x74: { expect("true");  MNode n; n.t = T_TRUE;  return n; }
            case 0x66: { expect("false"); MNode n; n.t = T_FALSE; return n; }
            case 0x6e: { expect("null");  MNode n; n.t = T_NULL;  return n; }
            default:   { MNode n; n.t = T_NUM; n.raw = numberRaw(); return n; }
        }
    }

    const std::string& src() const { return s_; }

private:
    /** `charCodeAt` semantics: out of range is not any byte value. */
    int at(size_t k) const {
        return k < s_.size() ? static_cast<int>(static_cast<unsigned char>(s_[k])) : -1;
    }

    void expect(const char* word) {
        const size_t len = std::strlen(word);
        if (i + len > s_.size() || s_.compare(i, len, word) != 0) {
            throw JsonParseError("bad literal");
        }
        i += len;
    }

    MNode object(int depth) {
        i++;  // {
        MNode n;
        n.t = T_OBJ;
        ws();
        if (at(i) == 0x7d) { i++; return n; }
        for (;;) {
            ws();
            if (at(i) != 0x22) throw JsonParseError("expected key");
            n.keys.push_back(stringRaw());
            ws();
            if (at(i) != 0x3a) throw JsonParseError("expected :");
            i++;
            ws();
            n.vals.push_back(value(depth + 1));
            ws();
            const int c = at(i);
            if (c == 0x2c) { i++; continue; }
            if (c == 0x7d) { i++; return n; }
            throw JsonParseError("expected , or }");
        }
    }

    MNode array(int depth) {
        i++;  // [
        MNode n;
        n.t = T_ARR;
        ws();
        if (at(i) == 0x5d) { i++; return n; }
        for (;;) {
            ws();
            n.items.push_back(value(depth + 1));
            ws();
            const int c = at(i);
            if (c == 0x2c) { i++; continue; }
            if (c == 0x5d) { i++; return n; }
            throw JsonParseError("expected , or ]");
        }
    }

    /** The raw INNER text of the string: escapes untouched, quotes stripped. */
    std::string stringRaw() {
        size_t k = i + 1;
        const size_t start = k;
        for (;;) {
            if (k >= s_.size()) throw JsonParseError("unterminated string");
            const unsigned char c = static_cast<unsigned char>(s_[k]);
            if (c == 0x5c) { k += 2; continue; }
            if (c == 0x22) break;
            k++;
        }
        i = k + 1;
        return s_.substr(start, k - start);
    }

    /**
     * LAX by design: the scan accepts anything over `[0-9 . e E + -]` (plus a
     * leading `-`) and the only validity check is that JavaScript's `Number()`
     * would be finite. So `0123`, `.5`, `1.`, `+1` and `00` are all accepted and
     * kept VERBATIM. A strict-JSON grammar here diverges on 6 of the derived
     * vectors (PORTING.md section 4).
     */
    std::string numberRaw() {
        const size_t start = i;
        size_t k = i;
        if (at(k) == 0x2d) k++;
        while (k < s_.size()) {
            const unsigned char c = static_cast<unsigned char>(s_[k]);
            if ((c >= 0x30 && c <= 0x39) || c == 0x2e || c == 0x65 || c == 0x45 || c == 0x2b || c == 0x2d) k++;
            else break;
        }
        if (k == start) throw JsonParseError("expected value");
        const std::string raw = s_.substr(start, k - start);
        if (!jsNumberIsFinite(raw) || raw.empty() || raw == "-") throw JsonParseError("bad number");
        i = k;
        return raw;
    }

    const std::string& s_;
};

} // namespace detail

inline MNode parseMicro(const std::string& src) {
    detail::Parser p(src);
    p.ws();
    MNode v = p.value(0);
    p.ws();
    if (p.i != src.size()) throw JsonParseError("trailing content");
    return v;
}

namespace detail {

inline void emit(const MNode& n, std::string& out, const std::string& unit, const std::string& ind) {
    switch (n.t) {
        case T_OBJ: {
            if (n.keys.empty()) { out += "{}"; return; }
            const std::string inner = ind + unit;
            out += '{';
            for (size_t i = 0; i < n.keys.size(); i++) {
                if (i > 0) out += ',';
                if (!unit.empty()) { out += '\n'; out += inner; }
                out += '"'; out += n.keys[i]; out += '"'; out += ':';
                if (!unit.empty()) out += ' ';
                emit(n.vals[i], out, unit, inner);
            }
            if (!unit.empty()) { out += '\n'; out += ind; }
            out += '}';
            return;
        }
        case T_ARR: {
            if (n.items.empty()) { out += "[]"; return; }
            const std::string inner = ind + unit;
            out += '[';
            for (size_t i = 0; i < n.items.size(); i++) {
                if (i > 0) out += ',';
                if (!unit.empty()) { out += '\n'; out += inner; }
                emit(n.items[i], out, unit, inner);
            }
            if (!unit.empty()) { out += '\n'; out += ind; }
            out += ']';
            return;
        }
        case T_STR: out += '"'; out += n.raw; out += '"'; return;
        case T_NUM: out += n.raw; return;
        case T_TRUE: out += "true"; return;
        case T_FALSE: out += "false"; return;
        default: out += "null"; return;
    }
}

} // namespace detail

/**
 * Render a document under one whitespace layout.
 *
 * Any mode that is not PRETTY2 or PRETTY4 renders COMPACT, matching the
 * reference's `mode === 1 ? '  ' : mode === 2 ? '    ' : ''`. That matters only
 * for a damaged frame, where the 2-bit layout field can decode to 3; the length
 * and checksum then reject it.
 */
inline std::string render(const MNode& node, int mode) {
    const std::string unit = mode == LAYOUT_PRETTY2 ? "  " : (mode == LAYOUT_PRETTY4 ? "    " : "");
    std::string out;
    detail::emit(node, out, unit, std::string());
    return out;
}

// ---------------------------------------------------------------------------
// The symmetric codec driver (codec.ts)
// ---------------------------------------------------------------------------
//
// Written ONCE and used for encode and decode. Every data-dependent branch
// reads the RETURN value of `io.bit(...)` / `codeTree(...)`, so the decoder's
// path is the encoder's path by construction.
//
// Punctuation ({ } [ ] : , ") is never coded - it is implied by the grammar.
//
// BYTE-IDENTITY RULES A ROUND-TRIP TEST CANNOT SEE (PORTING.md section 4):
//   * candidate lists take their ORDER from the arrays; `seen` is dedup ONLY and
//     never reorders, and the 64-entry cap is checked BEFORE the push;
//   * `bestPrefix` / `bestSuffix` use `l > bestLen`, so the FIRST candidate wins
//     a tie, and their necessary-condition guards are load-bearing;
//   * the prefix sub-order is LENGTH then REFERENCE; the suffix sub-order is
//     REFERENCE then LENGTH. The asymmetry is normative;
//   * `codeKey` step 4 guards on TRUTHINESS, so the empty key never takes the
//     local-reference path even when it is already in docKeys;
//   * `docKeys` is iterated in REVERSE when building key-literal candidates;
//   * `recent` is move-to-front and evicts the LAST element; `docKeys` is
//     append-if-absent and evicts the FIRST.

inline constexpr int MAX_STR_LEN = 4095;

/**
 * v2 infix-LZ state, shared across the whole document so a match can reach an
 * infix that first appeared in an EARLIER string value. `R` is the running
 * string-character residual (every byte any codeChars call has produced, in
 * document order). `head`/`chain` are the encoder's hash-chain search over `R`
 * and are unused on decode (the decoder reads match decisions, it does not
 * search). `enc` records which side built this state.
 */
struct LzState {
    std::vector<uint8_t> R;
    std::unordered_map<uint32_t, int> head;  // encoder only
    std::vector<int> chain;                  // encoder only, indexed by residual pos
    bool enc = false;
};

class DocState {
public:
    std::vector<std::string> recent;
    std::vector<std::string> docKeys;
    std::unordered_map<std::string, std::string> lastByKey;
    std::unordered_map<std::string, std::string> lastNumByKey;
    /** nullptr = v1 (no match layer); non-null = v2 infix-LZ. Owned by codeDocument. */
    LzState* lz = nullptr;

    /** MOVE-TO-FRONT, cap 48. Evicts the LAST element. Keys never enter here. */
    void pushRecent(const std::string& s) {
        for (size_t i = 0; i < recent.size(); i++) {
            if (recent[i] == s) { recent.erase(recent.begin() + static_cast<long>(i)); break; }
        }
        recent.insert(recent.begin(), s);
        if (static_cast<int>(recent.size()) > MAX_RECENT) recent.pop_back();
    }

    /** APPEND-IF-ABSENT, cap 64. No reordering; eviction is a SHIFT (drop the
     *  FIRST), not a pop. Deliberately different from pushRecent. */
    void pushKey(const std::string& k) {
        for (const std::string& e : docKeys) if (e == k) return;
        docKeys.push_back(k);
        if (static_cast<int>(docKeys.size()) > MAX_DOCKEYS) docKeys.erase(docKeys.begin());
    }
};

struct MicroDoc {
    MNode node;
    int layout = LAYOUT_COMPACT;
    bool trailingNewline = false;
};

namespace detail {

struct CandBuilder {
    std::vector<std::string> out;
    std::unordered_set<std::string> seen;
    void push(const std::string& s) {
        if (static_cast<int>(out.size()) >= MAX_CANDS) return;   // cap BEFORE the push
        if (!seen.insert(s).second) return;
        out.push_back(s);
    }
};

inline std::vector<std::string> keyLitCandidates(const DocState& st, const MicroTables& T) {
    CandBuilder b;
    for (size_t i = st.docKeys.size(); i-- > 0;) b.push(st.docKeys[i]);   // REVERSE
    for (const std::string& s : st.recent) b.push(s);
    for (int32_t gi : T.valGlobal) {
        if (gi >= 0 && static_cast<size_t>(gi) < T.valVocab.size()) b.push(T.valVocab[static_cast<size_t>(gi)]);
    }
    return b.out;
}

inline std::vector<std::string> strCandidates(const DocState& st, const Layout& L, const MicroTables& T,
                                              const std::string& keyRaw, int keySlot) {
    CandBuilder b;
    // rank 0: "same as the previous value at this key" - the context-relative ref.
    auto it = st.lastByKey.find(keyRaw);
    if (it != st.lastByKey.end()) b.push(it->second);
    if (keySlot < L.V) {
        const int32_t a = T.valByKeyOff[static_cast<size_t>(keySlot)];
        const int32_t z = T.valByKeyOff[static_cast<size_t>(keySlot) + 1];
        for (int32_t i = a; i < z; i++) {
            if (i < 0 || static_cast<size_t>(i) >= T.valByKeyIdx.size()) continue;
            const int32_t vi = T.valByKeyIdx[static_cast<size_t>(i)];
            if (vi >= 0 && static_cast<size_t>(vi) < T.valVocab.size()) b.push(T.valVocab[static_cast<size_t>(vi)]);
        }
    }
    for (const std::string& s : st.recent) b.push(s);
    for (int32_t gi : T.valGlobal) {
        if (gi >= 0 && static_cast<size_t>(gi) < T.valVocab.size()) b.push(T.valVocab[static_cast<size_t>(gi)]);
    }
    return b.out;
}

struct Match { int idx; int len; };

/** Longest shared HEAD across the first 64 candidates; -1 when none reaches
 *  MIN_PREFIX. `l > bestLen` means the FIRST candidate wins a tie. */
inline Match bestPrefix(const std::vector<std::string>& cands, const std::string& target) {
    int bestIdx = -1;
    int bestLen = MIN_PREFIX - 1;
    const size_t n = cands.size() < 64 ? cands.size() : 64;
    const size_t tlen = target.size();
    for (size_t i = 0; i < n; i++) {
        const std::string& c = cands[i];
        size_t max = c.size() < tlen ? c.size() : tlen;
        if (max > 255) max = 255;
        // Cheap necessary condition: to beat bestLen the candidate must at least
        // agree at position bestLen. Also what makes `>` and `>=` equivalent.
        if (static_cast<int>(max) <= bestLen ||
            static_cast<unsigned char>(c[static_cast<size_t>(bestLen)]) !=
                static_cast<unsigned char>(target[static_cast<size_t>(bestLen)])) {
            continue;
        }
        size_t l = 0;
        while (l < max && static_cast<unsigned char>(c[l]) == static_cast<unsigned char>(target[l])) l++;
        if (static_cast<int>(l) > bestLen) { bestLen = static_cast<int>(l); bestIdx = static_cast<int>(i); }
    }
    return Match{bestIdx, bestIdx < 0 ? 0 : bestLen};
}

/** Longest shared TAIL, same tie-break and the same necessary-condition guard. */
inline Match bestSuffix(const std::vector<std::string>& cands, const std::string& target) {
    int bestIdx = -1;
    int bestLen = MIN_SUFFIX - 1;
    const size_t n = cands.size() < 64 ? cands.size() : 64;
    const size_t tlen = target.size();
    for (size_t i = 0; i < n; i++) {
        const std::string& c = cands[i];
        size_t max = c.size() < tlen ? c.size() : tlen;
        if (max > 255) max = 255;
        if (static_cast<int>(max) <= bestLen ||
            static_cast<unsigned char>(c[c.size() - 1 - static_cast<size_t>(bestLen)]) !=
                static_cast<unsigned char>(target[tlen - 1 - static_cast<size_t>(bestLen)])) {
            continue;
        }
        size_t l = 0;
        while (l < max && static_cast<unsigned char>(c[c.size() - 1 - l]) ==
                              static_cast<unsigned char>(target[tlen - 1 - l])) l++;
        if (static_cast<int>(l) > bestLen) { bestLen = static_cast<int>(l); bestIdx = static_cast<int>(i); }
    }
    return Match{bestIdx, bestIdx < 0 ? 0 : bestLen};
}

// --- v2 infix-LZ helpers -----------------------------------------------------

/** 3-byte rolling hash into a 16-bit bucket. Wire-normative (encoder search). */
inline uint32_t lzHash(int a, int b, int c) {
    return (static_cast<uint32_t>(((a * 131 + b) * 131 + c)) & 0xffffu);
}

/** Record the encoder's hash-chain entry for the residual position of target[i]. */
inline void lzInsert(LzState& lz, const std::string& target, int i, int len, int base) {
    if (i + 2 >= len) return;  // need 3 in-string bytes to form the key
    const uint32_t key = lzHash(static_cast<unsigned char>(target[static_cast<size_t>(i)]),
                                static_cast<unsigned char>(target[static_cast<size_t>(i + 1)]),
                                static_cast<unsigned char>(target[static_cast<size_t>(i + 2)]));
    const int pos = base + i;
    if (static_cast<size_t>(pos) >= lz.chain.size()) lz.chain.resize(static_cast<size_t>(pos) + 1, -1);
    auto it = lz.head.find(key);
    lz.chain[static_cast<size_t>(pos)] = it == lz.head.end() ? -1 : it->second;
    lz.head[key] = pos;
}

struct LzMatch { int len; int dist; bool found; };

/**
 * Greedy longest-match search for target[i..len) against the residual already
 * produced. The lookahead past the current residual end is read from `target`,
 * exactly how a standard LZ encoder sees its own input; the decoder needs no
 * search, only the copy.
 */
inline LzMatch lzFind(LzState& lz, const std::string& target, int i, int len) {
    const int remaining = len - i;
    if (remaining < LZ_MIN_MATCH || i + 2 >= len) return LzMatch{0, 0, false};
    const std::vector<uint8_t>& R = lz.R;
    const int pos = static_cast<int>(R.size());  // absolute residual position of target[i]
    const uint32_t key = lzHash(static_cast<unsigned char>(target[static_cast<size_t>(i)]),
                                static_cast<unsigned char>(target[static_cast<size_t>(i + 1)]),
                                static_cast<unsigned char>(target[static_cast<size_t>(i + 2)]));
    auto it = lz.head.find(key);
    int j = it == lz.head.end() ? -1 : it->second;
    int best = 0, bestD = 0, tries = LZ_MAX_TRIES;
    const int maxl = remaining < LZ_MAX_MATCH ? remaining : LZ_MAX_MATCH;
    while (j >= 0 && tries-- > 0) {
        int l = 0;
        while (l < maxl) {
            const int sb = (j + l < pos)
                               ? static_cast<int>(R[static_cast<size_t>(j + l)])
                               : static_cast<int>(static_cast<unsigned char>(
                                     target[static_cast<size_t>(i + (j + l - pos))]));
            if (sb != static_cast<int>(static_cast<unsigned char>(target[static_cast<size_t>(i + l)]))) break;
            l++;
        }
        if (l > best) {
            best = l;
            bestD = pos - j;
            if (l >= maxl) break;
        }
        j = (static_cast<size_t>(j) < lz.chain.size()) ? lz.chain[static_cast<size_t>(j)] : -1;
    }
    return best >= LZ_MIN_MATCH ? LzMatch{best, bestD, true} : LzMatch{0, 0, false};
}

inline int bitLen(uint64_t v);  // defined just below codeNum; declared here for codeDist

/**
 * Code an LZ distance (>= 1): a 5-bit bit-length, then the low bits below the
 * implicit top bit. Distance 1 codes as bit-length 0.
 */
inline int codeDist(BitIO& io, const Layout& L, bool enc, int dist) {
    const uint32_t d = enc ? static_cast<uint32_t>(dist - 1) : 0;
    const int bl = enc ? bitLen(d) : 0;
    const int blCoded = codeTree(io, L.O_LZDSLOT, 5, bl);
    if (blCoded == 0) return 1;
    uint32_t val = 1;
    for (int k = blCoded - 2; k >= 0; k--) {
        const int b = io.bit(L.O_LZDEXT + static_cast<uint32_t>(k < 32 ? k : 31),
                             enc ? static_cast<int>((d >> k) & 1u) : 0);
        val = val * 2u + static_cast<uint32_t>(b);
    }
    return static_cast<int>(val) + 1;
}

inline std::string codeChars(BitIO& io, const Layout& L, int keyClass, int prevChar,
                             DocState& st, bool enc, const std::string& target) {
    const int n = enc ? static_cast<int>(target.size()) : 0;
    if (enc && n > MAX_STR_LEN) throw MicroCodecError("micro: string too long");
    int len = codeTree(io, L.O_STRLEN + static_cast<uint32_t>(keyClass) * 256u, 8,
                       enc ? (n < 255 ? n : 255) : 0);
    // A 255-byte run codes 255 TWICE: the escape is unconditional on `len == 255`.
    if (len == 255) len = codeTree(io, L.O_STRLENBIG, 12, enc ? n : 0);

    if (st.lz == nullptr) {
        // v1: code every character through the seeded 8-context literal model.
        int prev = prevChar;
        std::string out;
        out.reserve(static_cast<size_t>(len));
        for (int i = 0; i < len; i++) {
            const uint32_t b = L.O_CHAR + (static_cast<uint32_t>(keyClass) * 16u +
                                           static_cast<uint32_t>(prevBucket(prev))) * 256u;
            const int c = codeTree(io, b, 8,
                                  enc ? static_cast<int>(static_cast<unsigned char>(target[static_cast<size_t>(i)])) : 0);
            out += static_cast<char>(static_cast<unsigned char>(c));
            prev = c;
        }
        return out;
    }

    // v2: greedy infix-LZ over the global residual. Literals go through the SAME
    // seeded O_CHAR model as v1; only the match decisions use the fresh LZ
    // contexts. Matches may reach back into residual produced by earlier strings
    // but are bounded within THIS string's remaining length, so a decode that
    // produces bytes beyond the declared run is a hostile frame.
    LzState& lz = *st.lz;
    std::vector<uint8_t>& R = lz.R;
    const int base = static_cast<int>(R.size());  // absolute residual position where this string begins
    int prev = prevChar;
    std::string out;
    out.reserve(static_cast<size_t>(len));
    int i = 0;
    while (i < len) {
        const int pb = prevBucket(prev);
        LzMatch m{0, 0, false};
        if (enc) m = lzFind(lz, target, i, len);
        if (io.bit(L.O_LZISM + static_cast<uint32_t>(pb), enc ? (m.found ? 1 : 0) : 0)) {
            const int lv = enc ? m.len - LZ_MIN_MATCH : 0;
            const int c5 = codeTree(io, L.O_LZLENL, 5, enc ? (lv < 31 ? lv : 31) : 0);
            int mlen;
            if (c5 < 31) {
                mlen = c5 + LZ_MIN_MATCH;
            } else {
                const int hi = codeTree(io, L.O_LZLENH, 8, enc ? (lv - 31 < 255 ? lv - 31 : 255) : 0);
                mlen = 31 + hi + LZ_MIN_MATCH;
            }
            const int dist = codeDist(io, L, enc, enc ? m.dist : 0);
            if (!enc) {
                // Reference before the residual start, or a run overshooting the
                // declared string length: neither comes from this encoder.
                if (dist < 1 || static_cast<size_t>(dist) > R.size()) {
                    throw MicroIntegrityError("micro: v2 LZ distance references before residual start");
                }
                if (mlen > len - i) {
                    throw MicroIntegrityError("micro: v2 LZ match overruns the declared string length");
                }
            }
            const int srcStart = static_cast<int>(R.size()) - dist;
            for (int k = 0; k < mlen; k++) {
                const uint8_t b = R[static_cast<size_t>(srcStart + k)];  // overlap-safe: pushed before next read
                R.push_back(b);
                out += static_cast<char>(b);
            }
            if (enc) for (int k = 0; k < mlen; k++) lzInsert(lz, target, i + k, len, base);
            io.charge(mlen);
            prev = R.back();
            i += mlen;
        } else {
            const uint32_t ctx = L.O_CHAR + (static_cast<uint32_t>(keyClass) * 16u +
                                             static_cast<uint32_t>(pb)) * 256u;
            const int c = codeTree(io, ctx, 8,
                                  enc ? static_cast<int>(static_cast<unsigned char>(target[static_cast<size_t>(i)])) : 0);
            R.push_back(static_cast<uint8_t>(c));
            out += static_cast<char>(static_cast<unsigned char>(c));
            if (enc) lzInsert(lz, target, i, len, base);
            io.charge(1);
            prev = c;
            i++;
        }
    }
    return out;
}

inline std::string codeStr(BitIO& io, const Layout& L, int keySlot, int keyClass,
                           const std::vector<std::string>& cands, DocState& st,
                           bool enc, const std::string& target) {
    // 1. exact match against a candidate (rank 0 is "same value as last time at
    //    this key" - the context-relative ref).
    int exactIdx = -1;
    if (enc) {
        for (size_t i = 0; i < cands.size(); i++) {
            if (cands[i] == target) { exactIdx = static_cast<int>(i); break; }
        }
    }
    if (io.bit(L.O_STRMODE + static_cast<uint32_t>(keySlot) * 2u, exactIdx >= 0 ? 1 : 0)) {
        if (io.bit(L.O_STREX0 + static_cast<uint32_t>(keySlot), exactIdx == 0 ? 1 : 0)) {
            if (cands.empty()) throw MicroCodecError("micro: candidate index out of range");
            return cands[0];
        }
        const int idx = codeTree(io, L.O_STREXT + static_cast<uint32_t>(keyClass) * 64u, 6,
                                 enc ? exactIdx - 1 : 0);
        if (idx + 1 < 0 || static_cast<size_t>(idx + 1) >= cands.size()) {
            throw MicroCodecError("micro: candidate index out of range");
        }
        return cands[static_cast<size_t>(idx + 1)];
    }

    // 2. ref mode: borrow a head from one candidate and a tail from another and
    //    code only the middle.
    int pIdx = -1, pLen = 0, sIdx = -1, sLen = 0;
    if (enc) {
        const Match bp = bestPrefix(cands, target);
        if (bp.idx >= 0) { pIdx = bp.idx; pLen = bp.len; }
        const Match bs = bestSuffix(cands, target.substr(static_cast<size_t>(pLen)));
        if (bs.idx >= 0) { sIdx = bs.idx; sLen = bs.len; }
    }
    if (io.bit(L.O_STRMODE + static_cast<uint32_t>(keySlot) * 2u + 1u, (pLen > 0 || sLen > 0) ? 1 : 0)) {
        // PREFIX: LENGTH then REFERENCE.
        const int plen = codeTree(io, L.O_STRPLEN + static_cast<uint32_t>(keyClass) * 256u, 8, enc ? pLen : 0);
        std::string prefix;
        if (plen > 0) {
            const int idx = codeTree(io, L.O_STRPREF + static_cast<uint32_t>(keyClass) * 64u, 6, enc ? pIdx : 0);
            if (idx < 0 || static_cast<size_t>(idx) >= cands.size()) {
                throw MicroCodecError("micro: prefix candidate out of range");
            }
            const std::string& baseStr = cands[static_cast<size_t>(idx)];
            const size_t use = static_cast<size_t>(plen) > baseStr.size() ? baseStr.size() : static_cast<size_t>(plen);
            prefix = baseStr.substr(0, use);
        }
        // SUFFIX: REFERENCE then LENGTH. The asymmetry with the prefix is normative.
        std::string suffix;
        if (io.bit(L.O_STRSUF + static_cast<uint32_t>(keyClass), sLen > 0 ? 1 : 0)) {
            const int idx = codeTree(io, L.O_STRSREF + static_cast<uint32_t>(keyClass) * 64u, 6, enc ? sIdx : 0);
            if (idx < 0 || static_cast<size_t>(idx) >= cands.size()) {
                throw MicroCodecError("micro: suffix candidate out of range");
            }
            const std::string& baseStr = cands[static_cast<size_t>(idx)];
            const int slen = codeTree(io, L.O_STRSLEN + static_cast<uint32_t>(keyClass) * 256u, 8, enc ? sLen : 0);
            const size_t use = static_cast<size_t>(slen) > baseStr.size() ? baseStr.size() : static_cast<size_t>(slen);
            suffix = baseStr.substr(baseStr.size() - use);
        }
        const int prev = prefix.empty()
                             ? -1
                             : static_cast<int>(static_cast<unsigned char>(prefix[prefix.size() - 1]));
        std::string midSrc;
        if (enc) {
            const size_t a = prefix.size();
            const size_t b = target.size() >= suffix.size() ? target.size() - suffix.size() : 0;
            if (b > a) midSrc = target.substr(a, b - a);
        }
        const std::string mid = codeChars(io, L, keyClass, prev, st, enc, midSrc);
        return prefix + mid + suffix;
    }

    // 3. plain literal.
    return codeChars(io, L, keyClass, -1, st, enc, target);
}

/** `^-?(0|[1-9][0-9]*)$`, a SAFE integer, and `String(v) === raw`.
 *  So "-0" is NOT canonical, and neither is "1e3", "1.0", "007", or any
 *  integer beyond 2^53 - 1. */
inline bool isCanonInt(const std::string& raw) {
    const size_t n = raw.size();
    const bool neg = n > 0 && raw[0] == '-';
    const size_t i = neg ? 1 : 0;
    if (i >= n) return false;
    if (raw[i] == '0') {
        if (n - i != 1) return false;
    } else {
        for (size_t k = i; k < n; k++) if (raw[k] < '0' || raw[k] > '9') return false;
    }
    if (n - i > 16) return false;   // 2^53 - 1 = 9007199254740991 is 16 digits
    uint64_t v = 0;
    for (size_t k = i; k < n; k++) v = v * 10 + static_cast<uint64_t>(raw[k] - '0');
    if (v > 9007199254740991ull) return false;
    const int64_t sv = neg ? -static_cast<int64_t>(v) : static_cast<int64_t>(v);
    return std::to_string(sv) == raw;   // rejects "-0"
}

/** Magnitude of a string already accepted by isCanonInt. */
inline uint64_t canonMagnitude(const std::string& raw) {
    uint64_t v = 0;
    for (size_t k = (raw.size() > 0 && raw[0] == '-') ? 1 : 0; k < raw.size(); k++) {
        v = v * 10 + static_cast<uint64_t>(raw[k] - '0');
    }
    return v;
}

inline int bitLen(uint64_t v) {
    if (v == 0) return 0;
    int n = 0;
    while (n < 53 && v >= (1ull << (n + 1))) n++;
    return n + 1;
}

inline std::string codeNum(BitIO& io, DocState& st, const Layout& L, const std::string& keyRaw,
                           int keySlot, int keyClass, bool enc, const std::string& target) {
    auto it = st.lastNumByKey.find(keyRaw);
    const bool hasLast = it != st.lastNumByKey.end();
    const bool same = enc && hasLast && it->second == target;
    if (io.bit(L.O_NUMSAME + static_cast<uint32_t>(keySlot), same ? 1 : 0)) {
        if (!hasLast) throw MicroCodecError("micro: no previous number for key");
        return it->second;
    }
    const bool canon = enc ? isCanonInt(target) : false;
    if (io.bit(L.O_NUMINT + static_cast<uint32_t>(keySlot), canon ? 1 : 0)) {
        // The sign bit is coded even when the integer is positive.
        const int neg = io.bit(L.O_NUMSIGN + static_cast<uint32_t>(keySlot),
                               (enc && !target.empty() && target[0] == '-') ? 1 : 0);
        const uint64_t v = enc ? canonMagnitude(target) : 0;
        const int bl = enc ? bitLen(v) : 0;
        const int blen = codeTree(io, L.O_NUMLEN + static_cast<uint32_t>(keySlot) * 64u, 6, bl);
        if (blen > 53) throw MicroCodecError("micro: number bit length out of range");
        uint64_t outV = 0;
        if (blen > 0) {
            outV = 1;   // the implicit leading 1
            for (int i = blen - 2; i >= 0; i--) {
                const int pos = blen - 2 - i;
                const int b = io.bit(L.O_NUMBITS + static_cast<uint32_t>(keyClass) * 64u +
                                         static_cast<uint32_t>(pos < 63 ? pos : 63),
                                     enc ? static_cast<int>((v >> i) & 1ull) : 0);
                outV = outV * 2 + static_cast<uint64_t>(b);
            }
        }
        return (neg ? std::string("-") : std::string()) + std::to_string(outV);
    }
    return codeChars(io, L, CLASS_NUM, -1, st, enc, target);
}

inline int slotOf(const Layout& L, const MicroTables& T, const std::string& key) {
    auto it = T.keyId.find(key);
    return it == T.keyId.end() ? L.SLOT_UNKNOWN : it->second;
}

// forward declaration: codeKey and codeValue are mutually recursive through the
// object production.
inline MNode codeValue(BitIO& io, DocState& st, const Layout& L, const MicroTables& T,
                       const std::string& keyRaw, int keySlot, bool isElem, int depth, const MNode* src);

/** Returns false for END-OF-OBJECT; otherwise fills `outKey`. */
inline bool codeKey(BitIO& io, DocState& st, const Layout& L, const MicroTables& T,
                    int ctxK, int depth, bool enc, const std::string* target, std::string& outKey) {
    const uint32_t base = static_cast<uint32_t>(ctxK) * SUCC_N;
    int tid = -1;
    if (enc && target != nullptr) {
        auto it = T.keyId.find(*target);
        if (it != T.keyId.end()) tid = it->second;
    }
    for (int r = 0; r < SUCC_N; r++) {
        if (base + static_cast<uint32_t>(r) >= T.keySucc.size()) break;
        const int sym = T.keySucc[base + static_cast<size_t>(r)];
        if (sym < 0) break;
        const bool hit = enc ? (sym == L.V ? (target == nullptr) : sym == tid) : false;
        if (io.bit(L.O_KEYRANK + base + static_cast<uint32_t>(r), hit ? 1 : 0)) {
            if (sym == L.V) return false;
            if (static_cast<size_t>(sym) >= T.keyVocab.size()) {
                throw MicroCodecError("micro: key vocab index out of range");
            }
            outKey = T.keyVocab[static_cast<size_t>(sym)];
            return true;
        }
    }
    if (io.bit(L.O_KEYESC_END + static_cast<uint32_t>(ctxK), (enc && target == nullptr) ? 1 : 0)) return false;
    const int db = depthBucket(depth);
    if (io.bit(L.O_KEYESC_VOC + static_cast<uint32_t>(ctxK), (enc && tid >= 0) ? 1 : 0)) {
        const int id = codeTree(io, L.O_KEYVOC + static_cast<uint32_t>(db) * static_cast<uint32_t>(L.VTREE),
                                L.VBITS, enc ? tid : 0);
        if (id < 0 || static_cast<size_t>(id) >= T.keyVocab.size()) {
            throw MicroCodecError("micro: key vocab index out of range");
        }
        outKey = T.keyVocab[static_cast<size_t>(id)];
        return true;
    }
    // TRUTHINESS guard: the empty key never takes the local-reference path.
    int li = -1;
    if (enc && target != nullptr && !target->empty()) {
        for (size_t i = 0; i < st.docKeys.size(); i++) {
            if (st.docKeys[i] == *target) { li = static_cast<int>(i); break; }
        }
    }
    if (io.bit(L.O_KEYESC_LOC + static_cast<uint32_t>(db), (li >= 0 && li < 64) ? 1 : 0)) {
        const int idx = codeTree(io, L.O_KEYLOC, 6, enc ? li : 0);
        if (idx < 0 || static_cast<size_t>(idx) >= st.docKeys.size()) {
            throw MicroCodecError("micro: doc key index out of range");
        }
        outKey = st.docKeys[static_cast<size_t>(idx)];
        return true;
    }
    const std::vector<std::string> cands = keyLitCandidates(st, T);
    outKey = codeStr(io, L, L.SLOT_KEYLIT, CLASS_KEY, cands, st, enc, enc ? *target : std::string());
    return true;
}

inline MNode codeValue(BitIO& io, DocState& st, const Layout& L, const MicroTables& T,
                       const std::string& keyRaw, int keySlot, bool isElem, int depth, const MNode* src) {
    if (depth > MAX_NESTING) {
        throw MicroCodecError("micro: nesting deeper than " + std::to_string(MAX_NESTING));
    }
    const bool enc = src != nullptr;
    const uint32_t kindCtx = (static_cast<uint32_t>(keySlot) * 2u + (isElem ? 1u : 0u)) * 8u;
    const int kind = codeTree(io, L.O_KIND + kindCtx, 3, enc ? src->t : 0);
    const int keyClass = keySlot < L.V ? static_cast<int>(T.keyClass[static_cast<size_t>(keySlot)]) : 0;

    switch (kind) {
        case T_OBJ: {
            MNode out;
            out.t = T_OBJ;
            int ctxK = L.V + keySlot;   // object-start context, keyed by the object's own slot
            for (size_t i = 0;; i++) {
                const std::string* target = nullptr;
                if (enc && i < src->keys.size()) target = &src->keys[i];
                std::string k;
                if (!codeKey(io, st, L, T, ctxK, depth, enc, target, k)) break;
                st.pushKey(k);
                const int ks = slotOf(L, T, k);
                const MNode* childSrc = (enc && i < src->vals.size()) ? &src->vals[i] : nullptr;
                MNode v = codeValue(io, st, L, T, k, ks, false, depth + 1, childSrc);
                out.keys.push_back(k);
                out.vals.push_back(std::move(v));
                ctxK = ks < L.V ? ks : L.KEYCTX_UNKNOWN;
                if (i > 4096) throw MicroCodecError("micro: object too large");
            }
            return out;
        }
        case T_ARR: {
            MNode out;
            out.t = T_ARR;
            for (size_t i = 0;; i++) {
                const int more = io.bit(
                    L.O_ARRMORE + static_cast<uint32_t>(keySlot) * 4u + static_cast<uint32_t>(i < 3 ? i : 3),
                    enc ? (i < src->items.size() ? 1 : 0) : 0);
                if (!more) break;
                const MNode* childSrc = (enc && i < src->items.size()) ? &src->items[i] : nullptr;
                out.items.push_back(codeValue(io, st, L, T, keyRaw, keySlot, true, depth + 1, childSrc));
                if (i > 4096) throw MicroCodecError("micro: array too large");
            }
            return out;
        }
        case T_STR: {
            const std::vector<std::string> cands = strCandidates(st, L, T, keyRaw, keySlot);
            const std::string raw = codeStr(io, L, keySlot, keyClass, cands, st, enc, enc ? src->raw : std::string());
            st.lastByKey[keyRaw] = raw;
            st.pushRecent(raw);
            MNode out;
            out.t = T_STR;
            out.raw = raw;
            return out;
        }
        case T_NUM: {
            const std::string raw = codeNum(io, st, L, keyRaw, keySlot, keyClass, enc,
                                            enc ? src->raw : std::string());
            st.lastNumByKey[keyRaw] = raw;
            MNode out;
            out.t = T_NUM;
            out.raw = raw;
            return out;
        }
        case T_TRUE:  { MNode out; out.t = T_TRUE;  return out; }
        case T_FALSE: { MNode out; out.t = T_FALSE; return out; }
        case T_NULL:  { MNode out; out.t = T_NULL;  return out; }
        default: throw MicroCodecError("micro: invalid node kind " + std::to_string(kind));
    }
}

} // namespace detail

/** `^-?(0|[1-9][0-9]*)$`, a SAFE integer, and `String(v) === raw`. Exported
 *  because the reference exports it and every port's tests assert on it. */
using detail::isCanonInt;

struct CodeResult {
    MNode node;
    int layout = LAYOUT_COMPACT;
    bool trailingNewline = false;
    /** Total string-character residual bytes produced (v2 only; 0 for v1). The
     *  encoder uses it to refuse emitting a v2 frame its own decoder's output
     *  budget would reject - see microEncode. */
    int64_t residualLength = 0;
};

/** Drive the whole document. `src` present => encoding; absent => decoding.
 *  `lzEnabled` selects the v2 infix-LZ match layer (header 0xB2). */
inline CodeResult codeDocument(BitIO& io, const Layout& L, const MicroTables& T, const MicroDoc* src,
                               bool lzEnabled = false) {
    const bool enc = src != nullptr;
    const int layout = codeTree(io, L.O_LAYOUT, 2, enc ? src->layout : 0);
    const int nl = io.bit(L.O_LAYOUT + 4, enc ? (src->trailingNewline ? 1 : 0) : 0);
    DocState st;
    LzState lz;
    if (lzEnabled) {
        lz.enc = enc;
        st.lz = &lz;
    }
    CodeResult r;
    r.node = detail::codeValue(io, st, L, T, std::string(), L.SLOT_ROOT, false, 0,
                               enc ? &src->node : nullptr);
    r.layout = layout;
    r.trailingNewline = nl == 1;
    r.residualLength = st.lz ? static_cast<int64_t>(st.lz->R.size()) : 0;
    return r;
}

// ---------------------------------------------------------------------------
// Public API (index.ts)
// ---------------------------------------------------------------------------

/**
 * Parse an input into the codec's document model, choosing the whitespace
 * layout that reproduces the source bytes EXACTLY. Returns false when no
 * supported layout does (then the caller must use the stored form).
 *
 * Exactly ONE trailing newline is stripped, and COMPACT is probed FIRST. Both
 * are load-bearing: stripping all newlines diverges on 16 derived vectors and
 * probing COMPACT last diverges on 43.
 */
inline bool analyse(const std::string& text, MicroDoc& out) {
    std::string body = text;
    bool nl = false;
    if (!body.empty() && static_cast<unsigned char>(body[body.size() - 1]) == 10) {
        nl = true;
        body.erase(body.size() - 1);
    }
    MNode node;
    try {
        node = parseMicro(body);
    } catch (const std::exception&) {
        return false;
    }
    static const int MODES[3] = {LAYOUT_COMPACT, LAYOUT_PRETTY2, LAYOUT_PRETTY4};
    for (int m : MODES) {
        if (render(node, m) == body) {
            out.node = std::move(node);
            out.layout = m;
            out.trailingNewline = nl;
            return true;
        }
    }
    return false;
}

namespace detail {

/**
 * A BitIO that spends a fixed budget of coding operations and then stops.
 *
 * The enforcement point for the decode bound (P0-5). It sits at `bit()` because
 * that is the ONE interface the whole driver goes through, so there is exactly
 * one place to get right and no way for a later decode path to escape it.
 *
 * DECODE ONLY: the encoder's input is a document the caller already holds.
 */
class BudgetedBitIO : public BitIO {
public:
    BudgetedBitIO(BitIO& inner, int64_t budget, int64_t declared, int64_t body, int64_t outBudget)
        : inner_(inner), budget_(budget), declared_(declared), body_(body),
          outBudget_(outBudget), left_(budget), outLeft_(outBudget) {}

    int bit(uint32_t ctx, int value) override {
        if (--left_ < 0) {
            throw MicroLimitError(
                "micro: decode work budget exhausted after " + std::to_string(budget_) +
                " coding operations (declared length " + std::to_string(declared_) +
                " B, coded body " + std::to_string(body_) + " B; budget = " +
                std::to_string(MICRO_WORK_BASE) + " + min(" + std::to_string(MICRO_WORK_PER_BYTE) +
                " x declared, " + std::to_string(MICRO_WORK_PER_CODED_BYTE) + " x body)). " +
                "A conformant frame decodes well inside this; the payload is damaged or was "
                "not produced by a BOOM Micro encoder");
        }
        return inner_.bit(ctx, value);
    }

    /** Charge OUTPUT bytes against the decompression-amplification bound (v2). */
    void charge(int64_t n) override {
        outLeft_ -= n;
        if (outLeft_ < 0) {
            throw MicroLimitError(
                "micro: decode output budget exhausted (declared length " + std::to_string(declared_) +
                " B, coded body " + std::to_string(body_) + " B; output budget = min(declared, " +
                std::to_string(MICRO_OUTPUT_BASE) + " + " + std::to_string(MICRO_OUTPUT_PER_CODED_BYTE) +
                " x body) = " + std::to_string(outBudget_) + " B). A v2 frame that materialises more "
                "residual than this is an amplification attempt, not a conformant payload");
        }
    }

private:
    BitIO& inner_;
    int64_t budget_;
    int64_t declared_;
    int64_t body_;
    int64_t outBudget_;
    int64_t left_;
    int64_t outLeft_;
};

inline std::vector<uint8_t> frame(uint8_t header, const std::vector<uint8_t>& body,
                                  const uint8_t* original, size_t originalLen) {
    const uint32_t len = static_cast<uint32_t>(originalLen);
    const uint32_t ck = checksum24(original, originalLen, len);
    const size_t hdrLen = 1 + varintSize(len) + 3;
    std::vector<uint8_t> out(hdrLen + body.size());
    out[0] = header;
    size_t p = writeVarint(out.data(), 1, len);
    out[p++] = static_cast<uint8_t>(ck & 0xff);
    out[p++] = static_cast<uint8_t>((ck >> 8) & 0xff);
    out[p++] = static_cast<uint8_t>((ck >> 16) & 0xff);
    if (!body.empty()) std::memcpy(out.data() + p, body.data(), body.size());
    return out;
}

} // namespace detail

/**
 * Encode JSON bytes with BOOM Micro.
 *
 * Condition 4 (the stored-form guard) compares the CODED BODY against the
 * ORIGINAL length, not against the framed total. Comparing the framed total
 * diverges on 119 of the derived vectors.
 */
inline std::vector<uint8_t> microEncode(const uint8_t* data, size_t n, const LoadedTables& tables) {
    // An encoder must never emit a frame its own decoder is required to refuse.
    if (static_cast<int64_t>(n) > MICRO_MAX_LENGTH) {
        throw MicroLimitError("micro: input is " + std::to_string(n) +
                              " B; the frame cannot declare more than " +
                              std::to_string(MICRO_MAX_LENGTH) + " (MICRO_MAX_LENGTH)");
    }
    const std::string text(reinterpret_cast<const char*>(data), n);
    MicroDoc doc;
    if (analyse(text, doc)) {
        try {
            // v1 (0xB1), unchanged; then v2 (0xB2) adds the infix-LZ layer.
            // Emit whichever wins - the no-regression gate. v2 is attempted only
            // above MICRO_LZ_MIN_INPUT and only when it is BOTH smaller AND
            // within the decoder's output budget (an encoder must never emit a
            // frame its own decoder is required to refuse).
            std::vector<uint16_t> probs = tables.T.probTemplate;
            RangeEncoder rc(probs);
            codeDocument(rc, tables.L, tables.T, &doc);
            std::vector<uint8_t> best = rc.finish();
            uint8_t header = HDR_CODED;
            if (static_cast<int64_t>(n) > MICRO_LZ_MIN_INPUT) {
                try {
                    std::vector<uint16_t> probs2 = tables.T.probTemplate;
                    probs2.resize(tables.L.NCTX_LZ, PROB_INIT);
                    RangeEncoder rc2(probs2);
                    const CodeResult res = codeDocument(rc2, tables.L, tables.T, &doc, true);
                    const std::vector<uint8_t> v2 = rc2.finish();
                    if (v2.size() < best.size() &&
                        res.residualLength <=
                            microOutputBudget(static_cast<int64_t>(n), static_cast<int64_t>(v2.size()))) {
                        best = v2;
                        header = HDR_CODED_LZ;
                    }
                } catch (const std::exception&) {
                    /* v2 failed to produce - keep v1 */
                }
            }
            if (best.size() < n) return detail::frame(header, best, data, n);
        } catch (const std::exception&) {
            /* fall through to the stored form */
        }
    }
    return detail::frame(HDR_STORED, std::vector<uint8_t>(data, data + n), data, n);
}

inline std::vector<uint8_t> microEncode(const uint8_t* data, size_t n) {
    return microEncode(data, n, loadTables());
}

inline std::vector<uint8_t> microEncode(const std::string& json) {
    return microEncode(reinterpret_cast<const uint8_t*>(json.data()), json.size(), loadTables());
}

/** Decode a BOOM Micro payload back to the original bytes. */
inline std::vector<uint8_t> microDecode(const uint8_t* src, size_t n, const LoadedTables& tables) {
    if (n < 1) throw MicroError("micro: empty input");
    const uint8_t hdr = src[0];
    if (hdr != HDR_CODED && hdr != HDR_CODED_LZ && hdr != HDR_STORED) {
        // Name what it IS where we can - a future Micro version and an unrelated
        // byte are different failures and must not read the same.
        const std::string known = microHeaderName(hdr);
        char hex[8];
        std::snprintf(hex, sizeof(hex), "%02x", hdr);
        throw MicroError(std::string("micro: unsupported header byte 0x") + hex +
                         (known.empty() ? "" : " (" + known + ")") +
                         "; this decoder accepts 0xb1 (v1 coded), 0xb2 (v2 coded) and 0xb9 (stored)");
    }
    const VarintResult lv = readVarint(src, n, 1);
    size_t p = lv.pos;
    if (p + 3 > n) throw MicroIntegrityError("micro: truncated checksum field");
    const uint32_t wantCk = static_cast<uint32_t>(src[p]) |
                            (static_cast<uint32_t>(src[p + 1]) << 8) |
                            (static_cast<uint32_t>(src[p + 2]) << 16);
    p += 3;

    std::vector<uint8_t> out;
    if (hdr == HDR_STORED) {
        out.assign(src + p, src + n);
    } else {
        // The decode is bounded BEFORE it starts, by the two numbers already in
        // hand: what the header says the output will be, and how many coded
        // bytes were actually sent.
        const int64_t bodyLen = static_cast<int64_t>(n - p);
        const bool lzEnabled = (hdr == HDR_CODED_LZ);
        const int64_t budget = microWorkBudget(lv.value, bodyLen);
        const int64_t outBudget = microOutputBudget(lv.value, bodyLen);
        std::vector<uint16_t> probs = tables.T.probTemplate;
        if (lzEnabled) probs.resize(tables.L.NCTX_LZ, PROB_INIT);
        try {
            RangeDecoder rd(probs, src, n, p);
            detail::BudgetedBitIO bio(rd, budget, lv.value, bodyLen, outBudget);
            const CodeResult res = codeDocument(bio, tables.L, tables.T, nullptr, lzEnabled);
            std::string body = render(res.node, res.layout);
            if (res.trailingNewline) body += '\n';
            out.assign(body.begin(), body.end());
        } catch (const MicroError&) {
            // Already an attributable Micro failure (the work budget, or a limit
            // the frame itself violated): it IS the diagnosis.
            throw;
        } catch (const std::exception& e) {
            // A range coder cannot detect damage on its own; a structural throw
            // here means the bitstream was not one we produced.
            throw MicroIntegrityError(std::string("micro: corrupt payload (") + e.what() + ")");
        }
    }

    if (static_cast<int64_t>(out.size()) != lv.value) {
        throw MicroIntegrityError("micro: length mismatch - header says " + std::to_string(lv.value) +
                                  " B, decoded " + std::to_string(out.size()) +
                                  " B (payload damaged or truncated)");
    }
    const uint32_t gotCk = checksum24(out.data(), out.size(), static_cast<uint32_t>(out.size()));
    if (gotCk != wantCk) {
        char a[16], b[16];
        std::snprintf(a, sizeof(a), "%06x", wantCk);
        std::snprintf(b, sizeof(b), "%06x", gotCk);
        throw MicroIntegrityError(std::string("micro: checksum mismatch - header says 0x") + a +
                                  ", decoded 0x" + b + " (payload damaged)");
    }
    return out;
}

inline std::vector<uint8_t> microDecode(const uint8_t* src, size_t n) {
    return microDecode(src, n, loadTables());
}

inline std::vector<uint8_t> microDecode(const std::vector<uint8_t>& src) {
    return microDecode(src.data(), src.size(), loadTables());
}

/** Encode JSON text; the result is the same byte API, just spelt for strings. */
inline std::string microEncodeString(const std::string& json) {
    const std::vector<uint8_t> v = microEncode(json);
    return std::string(reinterpret_cast<const char*>(v.data()), v.size());
}

/** Decode to JSON text. */
inline std::string microDecodeString(const std::string& frame) {
    const std::vector<uint8_t> v =
        microDecode(reinterpret_cast<const uint8_t*>(frame.data()), frame.size());
    return std::string(reinterpret_cast<const char*>(v.data()), v.size());
}

/**
 * Worst-case output size for `inputLen` bytes of input.
 *
 * The stored form is the ceiling: header byte + up to 5 varint groups + the
 * 3-byte checksum + the payload verbatim. The coded form is only ever emitted
 * when it is strictly SMALLER than the input, so it can never exceed this.
 */
inline int microMaxSize(int inputLen) {
    if (inputLen <= 0) return 16;
    return inputLen + 1 + MICRO_VARINT_GROUPS + 3;
}

} // namespace micro
} // namespace boom
