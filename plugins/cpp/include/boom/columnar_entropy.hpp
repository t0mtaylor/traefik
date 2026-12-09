// columnar_entropy.hpp — BOOM Columnar-E DECODER (self-framed 0xC1 coded / 0xC9 stored), header-only.
//
// A port of the JS reference decoder (src/columnar-entropy.ts, 2026-11-22). It must produce the SAME
// BYTES as the reference for every frame, and refuse every frame the reference refuses, in the same
// class: pact/columnar-entropy-vectors/vectors.json is the contract (ok / limit / integrity / format).
//
// Frame: [header] [varint declaredLength] [varint arenaSize] [checksum24 LE] [body]
//   0xC1 = v1 range-coded body, 0xC9 = v1 STORED body (the minified JSON verbatim). Any other byte,
//   including 0xC0 (reserved) and 0xC2..0xCF (future versions), is not this format.
//
// The output is minified JSON TEXT written in CODED order (never through a map), so a hostile frame
// decodes to the same bytes here as in every other port.
//
// DECOMPRESSION-AMPLIFICATION BOUNDS — every one tied to the FRAME BYTES that arrived:
//   declared  <= min(MAX_LENGTH, LENGTH_K x frameBytes)          (stored: == body length)
//   arena     in [ARENA_FIXED, min(MAX_ARENA, ARENA_FIXED + ARENA_K x frameBytes)]
//   work      <= min(WORK_BASE + WORK_PER_BYTE x declared, WORK_BASE + WORK_K x frameBytes), a running
//                total of coded bits + output bytes produced + bytes copied
//   the range decoder may not read past the frame and must consume it exactly.
// The constants must equal src/columnar-entropy.ts (vectors.json carries them; the test checks).
//
// Known limitation (recorded, not changed — the wire is frozen): integrity is a 24-bit FNV-1a checksum
// plus the exact length, weaker than CRC-32 (a random corruption that also keeps the length and decodes
// to well-formed output passes with probability ~2^-24).
#pragma once

#include <cstddef>
#include <cstdint>
#include <cstring>
#include <stdexcept>
#include <string>
#include <vector>

#include "micro.hpp"

namespace boom {
namespace columnar_entropy {

constexpr uint8_t HDR_CODED = 0xC1;
constexpr uint8_t HDR_STORED = 0xC9;

constexpr uint64_t MAX_LENGTH = 1ull << 26;
constexpr uint64_t MAX_ARENA = 1ull << 22;
constexpr uint64_t LENGTH_K = 256;
constexpr uint64_t ARENA_K = 1024;
constexpr uint64_t WORK_K = 4096;
constexpr uint64_t WORK_BASE = 4096;
constexpr uint64_t WORK_PER_BYTE = 512;

/** Damaged frame (FFI -1). */
class IntegrityError : public std::runtime_error {
public:
    explicit IntegrityError(const std::string& m) : std::runtime_error(m) {}
};
/** A declared limit / input-tied bound / work budget exceeded (FFI -3). */
class LimitError : public std::runtime_error {
public:
    explicit LimitError(const std::string& m) : std::runtime_error(m) {}
};
/** Not a Columnar-E v1 frame (FFI -2). */
class FormatError : public std::runtime_error {
public:
    explicit FormatError(const std::string& m) : std::runtime_error(m) {}
};

namespace detail {

constexpr uint32_t UINT_CTX = 63;
constexpr uint32_t INT_CTX = 1 + 4 * UINT_CTX;
constexpr uint32_t STR_POS_BUCKETS = 32;
constexpr uint32_t STR_O1_BUCKETS = 64;
constexpr uint32_t STR_CTX_POS = 3 * UINT_CTX + STR_POS_BUCKETS * 256;
constexpr uint32_t STR_CTX_O1 = 2 + 3 * UINT_CTX + STR_O1_BUCKETS * 256;
constexpr uint32_t MAX_DEPTH_CTX = 8;
constexpr int64_t MAX_SAFE_INT_CODED = 0x3fffffff;
constexpr uint32_t ENUM_MAX_DISTINCT = 256;
constexpr int MAX_SCALE = 9;
constexpr size_t NUMSTR_MAX = 32;
/** Value nesting guard (COLE_MAX_DEPTH): deeper than real JSON, shallow enough for a 512 KB thread stack. */
constexpr int MAX_DEPTH = 256;

enum Sym { S_NULL = 0, S_FALSE = 1, S_TRUE = 2, S_INT = 3, S_NUMSTR = 4, S_STRING = 5, S_ARRAY = 6, S_OBJECT = 7, S_COLGROUP = 8 };
enum Coding { C_CONST = 0, C_BOOL = 1, C_ENUM = 2, C_INT = 3, C_DEC = 4, C_STR = 5, C_GEN = 6 };

}  // namespace detail

constexpr uint64_t ARENA_FIXED = detail::MAX_DEPTH_CTX * 16 + detail::UINT_CTX + detail::UINT_CTX +
                                 detail::MAX_DEPTH_CTX + detail::UINT_CTX + 2 * detail::STR_CTX_O1 +
                                 detail::INT_CTX + detail::UINT_CTX + detail::UINT_CTX + 16 * 16;

inline uint64_t lengthLimit(uint64_t frameBytes) {
    const uint64_t t = LENGTH_K * frameBytes;
    return t < MAX_LENGTH ? t : MAX_LENGTH;
}
inline uint64_t arenaLimit(uint64_t frameBytes) {
    const uint64_t t = ARENA_FIXED + ARENA_K * frameBytes;
    return t < MAX_ARENA ? t : MAX_ARENA;
}
inline uint64_t workBudget(uint64_t declared, uint64_t frameBytes) {
    const uint64_t a = WORK_BASE + WORK_PER_BYTE * declared;
    const uint64_t b = WORK_BASE + WORK_K * frameBytes;
    return a < b ? a : b;
}

namespace detail {

/** Unicode Table 3-7 well-formedness (no overlongs, surrogates, or > U+10FFFF). */
inline bool wellFormedUtf8(const uint8_t* b, size_t n) {
    size_t i = 0;
    while (i < n) {
        const uint8_t c = b[i];
        if (c < 0x80) { i++; continue; }
        size_t need;
        uint8_t lo = 0x80, hi = 0xbf;
        if (c >= 0xc2 && c <= 0xdf) need = 1;
        else if (c == 0xe0) { need = 2; lo = 0xa0; }
        else if (c >= 0xe1 && c <= 0xec) need = 2;
        else if (c == 0xed) { need = 2; hi = 0x9f; }
        else if (c >= 0xee && c <= 0xef) need = 2;
        else if (c == 0xf0) { need = 3; lo = 0x90; }
        else if (c >= 0xf1 && c <= 0xf3) need = 3;
        else if (c == 0xf4) { need = 3; hi = 0x8f; }
        else return false;
        if (i + need >= n) return false;
        if (b[i + 1] < lo || b[i + 1] > hi) return false;
        for (size_t k = 2; k <= need; k++)
            if (b[i + k] < 0x80 || b[i + k] > 0xbf) return false;
        i += need + 1;
    }
    return true;
}

inline size_t escapedLength(const std::vector<uint8_t>& raw) {
    size_t n = 2;
    for (uint8_t c : raw) {
        if (c == 0x22 || c == 0x5c || c == 0x08 || c == 0x09 || c == 0x0a || c == 0x0c || c == 0x0d) n += 2;
        else if (c < 0x20) n += 6;
        else n += 1;
    }
    return n;
}

inline void writeEscaped(std::vector<uint8_t>& w, const std::vector<uint8_t>& raw) {
    static const char HEX[] = "0123456789abcdef";
    w.push_back(0x22);
    for (uint8_t c : raw) {
        switch (c) {
            case 0x22: w.push_back(0x5c); w.push_back(0x22); break;
            case 0x5c: w.push_back(0x5c); w.push_back(0x5c); break;
            case 0x08: w.push_back(0x5c); w.push_back('b'); break;
            case 0x09: w.push_back(0x5c); w.push_back('t'); break;
            case 0x0a: w.push_back(0x5c); w.push_back('n'); break;
            case 0x0c: w.push_back(0x5c); w.push_back('f'); break;
            case 0x0d: w.push_back(0x5c); w.push_back('r'); break;
            default:
                if (c < 0x20) {
                    const char e[6] = {'\\', 'u', '0', '0', HEX[c >> 4], HEX[c & 15]};
                    w.insert(w.end(), e, e + 6);
                } else {
                    w.push_back(c);
                }
        }
    }
    w.push_back(0x22);
}

/** 2^1024 - 2^970: the smallest magnitude that rounds to Infinity (round-half-even). 309 digits. */
inline const char* overflowThreshold() {
    return "17976931348623158079372897140530341507993413271003782693617377898044496829276475094664901797758"
           "72070963302864166928879109465555478519404026306574886715058206819089020007083836762738548458177"
           "11531764475730270069855571366959622842914819860834936475292719074168444365510704342711559699508"
           "093042880177904174497792";
}

/**
 * The NUMSTR rule (identical in every port): s is EXACTLY what ECMA-262 Number::toString prints for
 * some finite number — the grammar
 *   0 | -?0.[0-9]*[1-9] | -?[1-9][0-9]*(.[0-9]*[1-9])? | -?[1-9](.[0-9]*[1-9])?e[+-][1-9][0-9]*
 * at most 32 characters — and its value does not round to Infinity. Decided from the DIGITS (no
 * floating point, no locale): the token's magnitude is compared with 2^1024 - 2^970.
 */
inline bool canonicalNumberToken(const std::string& s) {
    const size_t n = s.size();
    if (n == 0 || n > NUMSTR_MAX) return false;
    if (s == "0") return true;
    size_t i = 0;
    if (s[i] == '-') i++;
    if (i >= n) return false;
    std::string digits;  // significant digits of the mantissa, as written
    long pointExp = 0;   // value = 0.digits... handled below via intLen
    long intLen = 0;     // digits before the point
    auto isD = [](char c) { return c >= '0' && c <= '9'; };
    if (s[i] == '0') {
        // 0.[0-9]*[1-9]
        if (i + 1 >= n || s[i + 1] != '.') return false;
        size_t j = i + 2;
        if (j >= n) return false;
        for (size_t k = j; k < n; k++) if (!isD(s[k])) return false;
        if (s[n - 1] == '0') return false;
        return true;  // < 1: always finite
    }
    if (s[i] < '1' || s[i] > '9') return false;
    size_t j = i;
    while (j < n && isD(s[j])) { digits.push_back(s[j]); j++; }
    intLen = static_cast<long>(digits.size());
    bool hasFrac = false;
    if (j < n && s[j] == '.') {
        hasFrac = true;
        j++;
        const size_t fs = j;
        while (j < n && isD(s[j])) { digits.push_back(s[j]); j++; }
        if (j == fs || s[j - 1] == '0') return false;
    }
    long exp10 = 0;
    if (j < n) {
        if (s[j] != 'e') return false;
        if (intLen != 1) return false;  // exponent form: exactly one digit before the point
        j++;
        if (j >= n || (s[j] != '+' && s[j] != '-')) return false;
        const bool negE = s[j] == '-';
        j++;
        if (j >= n || s[j] < '1' || s[j] > '9') return false;
        long e = 0;
        bool huge = false;
        for (; j < n; j++) {
            if (!isD(s[j])) return false;
            if (e < 100000) e = e * 10 + (s[j] - '0');
            else huge = true;
        }
        if (negE) return true;  // |value| < 10: an underflow is still finite (it rounds toward 0)
        if (huge) return false;
        exp10 = e;
    }
    (void)hasFrac;
    (void)pointExp;
    // Magnitude = 0.D x 10^(intLen + exp10). Overflow iff >= threshold (309-digit integer).
    const long mag = intLen + exp10;  // number of integer digits of the value
    if (mag < 309) return true;
    if (mag > 309) return false;
    const char* t = overflowThreshold();
    // strip trailing zeros of D (none in the fraction by grammar, but integer part may have them)
    std::string d = digits;
    while (d.size() > 1 && d.back() == '0') d.pop_back();
    for (size_t k = 0; k < 309; k++) {
        const char dc = k < d.size() ? d[k] : '0';
        if (dc != t[k]) return dc < t[k];
    }
    return false;  // equal to the threshold: rounds to Infinity
}

/** ECMA-262 Number::toString(abs / 10^scale) from the integers (|abs| <= 2^30 - 1, scale <= 9). */
inline std::string formatScaledDecimal(int64_t abs, int scale) {
    if (abs == 0) return "0";
    const bool neg = abs < 0;
    std::string digits = std::to_string(neg ? -abs : abs);
    int s = scale;
    while (s > 0 && digits.back() == '0') { digits.pop_back(); s--; }
    const long k = static_cast<long>(digits.size());
    const long n = k - s;
    std::string r;
    if (s == 0) r = digits;
    else if (n > 0) r = digits.substr(0, n) + "." + digits.substr(n);
    else if (n > -6) r = "0." + std::string(static_cast<size_t>(-n), '0') + digits;
    else {
        const long e = n - 1;
        r = digits.substr(0, 1);
        if (k > 1) r += "." + digits.substr(1);
        r += "e";
        r += e < 0 ? "-" : "+";
        r += std::to_string(e < 0 ? -e : e);
    }
    return neg ? "-" + r : r;
}

inline uint32_t zigzag(int64_t n) { return static_cast<uint32_t>(n < 0 ? -2 * n - 1 : 2 * n); }
inline int64_t unzigzag(uint32_t n) { return (n & 1u) ? -(static_cast<int64_t>(n) + 1) / 2 : static_cast<int64_t>(n) / 2; }
inline int intBucket(uint64_t prevZig) {
    if (prevZig < 4) return 0;
    if (prevZig < 64) return 1;
    if (prevZig < 4096) return 2;
    return 3;
}

struct StrModel {
    uint32_t base;
    bool order1;
    std::vector<uint8_t> prev;
};

class Decoder {
public:
    Decoder(const uint8_t* data, size_t frameBytes, size_t bodyStart, uint64_t declared, uint64_t arenaSize)
        : probs_(static_cast<size_t>(arenaSize), static_cast<uint16_t>(micro::PROB_INIT)),
          rd_(probs_, data, frameBytes, bodyStart),
          frameBytes_(frameBytes),
          limit_(declared),
          cap_(declared > 16 ? declared : 16) {
        const uint64_t budget = workBudget(declared, frameBytes);
        left_ = static_cast<int64_t>(budget);
        typeCtx_ = alloc(MAX_DEPTH_CTX * 16);
        arrLenCtx_ = alloc(UINT_CTX);
        objLenCtx_ = alloc(UINT_CTX);
        keyKnownCtx_ = alloc(MAX_DEPTH_CTX);
        keyIdxCtx_ = alloc(UINT_CTX);
        keyStr_ = StrModel{alloc(STR_CTX_O1), true, {}};
        valStr_ = StrModel{alloc(STR_CTX_O1), true, {}};
        genIntCtx_ = alloc(INT_CTX);
        rowsCtx_ = alloc(UINT_CTX);
        colsCtx_ = alloc(UINT_CTX);
        codingCtx_ = alloc(16 * 16);
    }

    std::vector<uint8_t> run() {
        value(0);
        if (rd_.consumed() != frameBytes_) {
            throw IntegrityError("columnar-e: the range-coded body ends before the frame does (trailing bytes)");
        }
        return std::move(w_);
    }

private:
    // -- bit IO, budgeted ---------------------------------------------------------------------
    [[noreturn]] void exhausted() { throw LimitError("columnar-e: work budget exhausted"); }
    int bit(uint32_t ctx) {
        if (--left_ < 0) exhausted();
        if (ctx >= probs_.size()) throw IntegrityError("columnar-e: model context past the declared arena");
        const int b = rd_.bit(ctx, 0);
        if (rd_.consumed() > frameBytes_) {
            throw IntegrityError("columnar-e: the range-coded body reads past the end of the frame");
        }
        return b;
    }
    void charge(uint64_t n) {
        left_ -= static_cast<int64_t>(n);
        if (left_ < 0) exhausted();
    }
    int tree(uint32_t base, int nbits) {
        uint32_t m = 1;
        for (int i = nbits - 1; i >= 0; i--) m = (m << 1) | static_cast<uint32_t>(bit(base + m));
        return static_cast<int>(m - (1u << nbits));
    }
    uint32_t codeUint(uint32_t base) {
        const int k = tree(base, 5);
        if (k == 0) return 0;
        uint32_t v = 1;
        for (int i = k - 2; i >= 0; i--) v = (v << 1) | static_cast<uint32_t>(bit(base + 32 + static_cast<uint32_t>(i)));
        return v;
    }
    int64_t codeInt(uint32_t base, uint64_t prevZig) {
        const int b = intBucket(prevZig);
        return unzigzag(codeUint(base + 1 + static_cast<uint32_t>(b) * UINT_CTX));
    }
    uint32_t alloc(uint32_t n) {
        const uint64_t base = used_;
        used_ += n;
        if (used_ > probs_.size()) {
            throw IntegrityError("columnar-e: model arena needs more probabilities than the frame declared");
        }
        return static_cast<uint32_t>(base);
    }

    // -- output -------------------------------------------------------------------------------
    void produce(uint64_t n) {
        produced_ += n;
        if (produced_ > limit_) throw IntegrityError("columnar-e: decoded output passes the declared length");
        charge(n);
    }
    void outAscii(const std::string& s) {
        produce(s.size());
        w_.insert(w_.end(), s.begin(), s.end());
    }
    void outByte(uint8_t b) {
        produce(1);
        w_.push_back(b);
    }
    void outString(const std::vector<uint8_t>& raw) {
        if (!wellFormedUtf8(raw.data(), raw.size())) throw IntegrityError("columnar-e: a string is not well-formed UTF-8");
        produce(escapedLength(raw));
        writeEscaped(w_, raw);
    }
    void checkInt(int64_t v) {
        if (v > MAX_SAFE_INT_CODED || v < -MAX_SAFE_INT_CODED) {
            throw IntegrityError("columnar-e: integer outside the range an encoder codes");
        }
    }

    // -- strings ------------------------------------------------------------------------------
    std::vector<uint8_t> codeStr(StrModel& m) {
        const std::vector<uint8_t>& prev = m.prev;
        const uint32_t gate = m.base;
        const uint64_t plen = bit(gate) == 0 ? 0 : codeUint(m.base + 2);
        if (plen > prev.size() || plen > cap_) throw IntegrityError("columnar-e: front-coded prefix exceeds the previous string");
        const uint64_t slen = bit(gate + 1) == 0 ? 0 : codeUint(m.base + 2 + UINT_CTX);
        if (plen + slen > prev.size() || slen > cap_) throw IntegrityError("columnar-e: front-coded prefix+suffix exceeds the previous string");
        const uint64_t midLen = codeUint(m.base + 2 + 2 * UINT_CTX);
        if (midLen > cap_ || plen + midLen + slen > cap_) throw IntegrityError("columnar-e: string body exceeds the declared length");
        charge(plen + midLen + slen);  // before the buffer exists (copies + the allocation)
        const uint32_t byteBase = m.base + 2 + 3 * UINT_CTX;
        std::vector<uint8_t> out(static_cast<size_t>(plen + midLen + slen));
        if (plen) std::memcpy(out.data(), prev.data(), static_cast<size_t>(plen));
        uint32_t last = plen > 0 ? prev[static_cast<size_t>(plen - 1)] : 0;
        for (uint64_t i = 0; i < midLen; i++) {
            const uint32_t slot = m.order1 ? (last >> 2) : static_cast<uint32_t>(i < STR_POS_BUCKETS - 1 ? i : STR_POS_BUCKETS - 1);
            const int b = tree(byteBase + slot * 256, 8);
            out[static_cast<size_t>(plen + i)] = static_cast<uint8_t>(b);
            last = static_cast<uint32_t>(b);
        }
        if (slen) std::memcpy(out.data() + plen + midLen, prev.data() + prev.size() - slen, static_cast<size_t>(slen));
        m.prev = out;
        return out;
    }

    std::vector<uint8_t> escapedFrag(const std::vector<uint8_t>& raw, const char* what, bool colon) {
        if (!wellFormedUtf8(raw.data(), raw.size())) throw IntegrityError(std::string("columnar-e: ") + what + " is not well-formed UTF-8");
        std::vector<uint8_t> f;
        writeEscaped(f, raw);
        if (colon) f.push_back(0x3a);
        charge(f.size());
        return f;
    }

    uint32_t dictKey(uint32_t d) {
        const int known = bit(keyKnownCtx_ + d);
        if (known == 1) {
            const uint32_t idx = codeUint(keyIdxCtx_);
            if (idx >= keyFrags_.size()) throw IntegrityError("columnar-e: key index past the keys seen");
            return idx;
        }
        const std::vector<uint8_t> raw = codeStr(keyStr_);
        keyFrags_.push_back(escapedFrag(raw, "a key", true));
        return static_cast<uint32_t>(keyFrags_.size() - 1);
    }

    // -- values -------------------------------------------------------------------------------
    void value(int depth) {
        if (depth > MAX_DEPTH) throw IntegrityError("columnar-e: nesting deeper than any conformant document");
        const uint32_t d = static_cast<uint32_t>(depth < static_cast<int>(MAX_DEPTH_CTX) - 1 ? depth : MAX_DEPTH_CTX - 1);
        const int sym = tree(typeCtx_ + d * 16, 4);
        switch (sym) {
            case S_NULL: outAscii("null"); return;
            case S_FALSE: outAscii("false"); return;
            case S_TRUE: outAscii("true"); return;
            case S_INT: {
                const int64_t v = codeInt(genIntCtx_, 0);
                checkInt(v);
                outAscii(std::to_string(v));
                return;
            }
            case S_NUMSTR: {
                const std::vector<uint8_t> raw = codeStr(valStr_);
                const std::string s(raw.begin(), raw.end());
                if (!canonicalNumberToken(s)) throw IntegrityError("columnar-e: not a canonical finite number token");
                outAscii(s);
                return;
            }
            case S_STRING: outString(codeStr(valStr_)); return;
            case S_ARRAY: {
                const uint32_t n = codeUint(arrLenCtx_);
                if (n > cap_) throw IntegrityError("columnar-e: array longer than the declared length");
                outByte('[');
                for (uint32_t i = 0; i < n; i++) {
                    if (i > 0) outByte(',');
                    value(depth + 1);
                }
                outByte(']');
                return;
            }
            case S_OBJECT: {
                const uint32_t n = codeUint(objLenCtx_);
                if (n > cap_) throw IntegrityError("columnar-e: object larger than the declared length");
                outByte('{');
                for (uint32_t i = 0; i < n; i++) {
                    if (i > 0) outByte(',');
                    const uint32_t k = dictKey(d);
                    const std::vector<uint8_t>& f = keyFrags_[k];
                    produce(f.size());
                    w_.insert(w_.end(), f.begin(), f.end());
                    value(depth + 1);
                }
                outByte('}');
                return;
            }
            case S_COLGROUP: columnGroup(depth); return;
            default: throw IntegrityError("columnar-e: unknown value symbol");
        }
    }

    void columnGroup(int depth) {
        const uint64_t nRows = codeUint(rowsCtx_);
        if (nRows > cap_) throw IntegrityError("columnar-e: column group rows exceed the declared length");
        const uint64_t nCols = codeUint(colsCtx_);
        if (nCols > cap_) throw IntegrityError("columnar-e: column group columns exceed the declared length");
        const uint32_t d = static_cast<uint32_t>(depth < static_cast<int>(MAX_DEPTH_CTX) - 1 ? depth : MAX_DEPTH_CTX - 1);
        // CHARGE BEFORE ALLOCATE (security review 2026-11-22), in the reference's order:
        // brackets/commas produced; nRows x nCols x 4 (every cell prints >= `"":x`) must fit what is
        // left of the declared length (-3 before a key is read); nCols charged, then the key index
        // GROWN; 2 x nRows x nCols charged, then the u32 span table allocated.
        produce(2 + (nRows > 0 ? nRows - 1 : 0));
        if (nRows > 0 && 4 * nCols > (limit_ - produced_) / nRows) {
            throw LimitError("columnar-e: a column group cannot fit the declared length (every cell prints >= 4 B)");
        }
        charge(nCols);
        std::vector<uint32_t> keyIdx;
        for (uint64_t c = 0; c < nCols; c++) keyIdx.push_back(dictKey(d));

        uint64_t perRow = 2 + (nCols > 0 ? nCols - 1 : 0);
        for (uint64_t c = 0; c < nCols; c++) perRow += keyFrags_[keyIdx[static_cast<size_t>(c)]].size();
        if (nRows > 0 && perRow > (limit_ - produced_) / nRows) {
            throw LimitError("columnar-e: a column group passes the declared length");
        }
        produce(nRows * perRow);
        charge(2 * nRows * nCols);
        std::vector<uint32_t> spans(static_cast<size_t>(2 * nRows * nCols));
        const size_t groupStart = w_.size();

        for (uint64_t c = 0; c < nCols; c++) {
            const uint32_t cctx = codingCtx_ + static_cast<uint32_t>(c < 15 ? c : 15) * 16;
            const int coding = tree(cctx, 4);
            column(coding, nRows, depth, spans, static_cast<size_t>(c * nRows * 2));
        }

        std::vector<uint8_t> rows;
        rows.push_back('[');
        for (uint64_t r = 0; r < nRows; r++) {
            if (r > 0) rows.push_back(',');
            rows.push_back('{');
            for (uint64_t c = 0; c < nCols; c++) {
                if (c > 0) rows.push_back(',');
                const std::vector<uint8_t>& f = keyFrags_[keyIdx[static_cast<size_t>(c)]];
                rows.insert(rows.end(), f.begin(), f.end());
                const size_t o = static_cast<size_t>((c * nRows + r) * 2);
                rows.insert(rows.end(), w_.begin() + static_cast<std::ptrdiff_t>(spans[o]), w_.begin() + static_cast<std::ptrdiff_t>(spans[o + 1]));
            }
            rows.push_back('}');
        }
        rows.push_back(']');
        w_.resize(groupStart);
        w_.insert(w_.end(), rows.begin(), rows.end());
        charge(2 * static_cast<uint64_t>(rows.size()));
    }

    void column(int coding, uint64_t nRows, int depth, std::vector<uint32_t>& spans, size_t so) {
        auto span = [&](uint64_t r, size_t start) {
            spans[so + 2 * static_cast<size_t>(r)] = static_cast<uint32_t>(start);
            spans[so + 2 * static_cast<size_t>(r) + 1] = static_cast<uint32_t>(w_.size());
        };
        switch (coding) {
            case C_CONST: {
                const size_t start = w_.size();
                value(depth + 1);
                const uint64_t len = w_.size() - start;
                if (nRows == 0) {
                    w_.resize(start);
                    produced_ -= len;
                } else {
                    if (len > 0 && nRows - 1 > (limit_ - produced_) / len) {
                        throw IntegrityError("columnar-e: a constant column passes the declared length");
                    }
                    produce((nRows - 1) * len);
                    for (uint64_t r = 0; r < nRows; r++) {
                        spans[so + 2 * static_cast<size_t>(r)] = static_cast<uint32_t>(start);
                        spans[so + 2 * static_cast<size_t>(r) + 1] = static_cast<uint32_t>(start + len);
                    }
                }
                return;
            }
            case C_BOOL: {
                const uint32_t base = alloc(2);
                uint32_t prev = 0;
                for (uint64_t r = 0; r < nRows; r++) {
                    prev = static_cast<uint32_t>(bit(base + prev));
                    const size_t start = w_.size();
                    outAscii(prev == 1 ? "true" : "false");
                    span(r, start);
                }
                return;
            }
            case C_ENUM: {
                StrModel dm{alloc(STR_CTX_POS), false, {}};
                const uint32_t countCtx = alloc(UINT_CTX);
                const uint32_t nDict = codeUint(countCtx);
                if (nDict == 0 || nDict > ENUM_MAX_DISTINCT) throw IntegrityError("columnar-e: enum dictionary size outside 1..256");
                std::vector<std::vector<uint8_t>> frags(nDict);
                for (uint32_t i = 0; i < nDict; i++) frags[i] = escapedFrag(codeStr(dm), "an enum entry", false);
                const uint32_t x = nDict - 1 ? nDict - 1 : 1;
                int nbits = 0;
                while ((x >> nbits) != 0) nbits++;
                if (nbits < 1) nbits = 1;
                const uint32_t idxBase = alloc(8 * 256);
                uint32_t prevIdx = 0;
                for (uint64_t r = 0; r < nRows; r++) {
                    const uint32_t idx = static_cast<uint32_t>(tree(idxBase + (prevIdx & 7u) * 256, nbits));
                    if (idx >= nDict) throw IntegrityError("columnar-e: enum index past the dictionary");
                    const size_t start = w_.size();
                    produce(frags[idx].size());
                    w_.insert(w_.end(), frags[idx].begin(), frags[idx].end());
                    span(r, start);
                    prevIdx = idx;
                }
                return;
            }
            case C_INT:
            case C_DEC: {
                const uint32_t base = alloc(INT_CTX);
                const uint32_t scaleCtx = alloc(16);
                const int scale = coding == C_DEC ? tree(scaleCtx, 4) : 0;
                if (scale > MAX_SCALE) throw IntegrityError("columnar-e: decimal scale past 9");
                const bool delta = bit(base) == 1;
                int64_t prev = 0;
                uint64_t prevZig = 0;
                for (uint64_t r = 0; r < nRows; r++) {
                    const int64_t got = codeInt(base, prevZig);
                    const int64_t abs = delta ? got + prev : got;
                    prev = abs;
                    prevZig = zigzag(got);
                    checkInt(abs);
                    const size_t start = w_.size();
                    outAscii(scale == 0 ? std::to_string(abs) : formatScaledDecimal(abs, scale));
                    span(r, start);
                }
                return;
            }
            case C_STR: {
                StrModel m{alloc(STR_CTX_POS), false, {}};
                for (uint64_t r = 0; r < nRows; r++) {
                    const std::vector<uint8_t> raw = codeStr(m);
                    const size_t start = w_.size();
                    outString(raw);
                    span(r, start);
                }
                return;
            }
            case C_GEN: {
                for (uint64_t r = 0; r < nRows; r++) {
                    const size_t start = w_.size();
                    value(depth + 1);
                    span(r, start);
                }
                return;
            }
            default: throw IntegrityError("columnar-e: unknown column coding");
        }
    }

    std::vector<uint16_t> probs_;
    micro::RangeDecoder rd_;
    size_t frameBytes_;
    uint64_t limit_;
    uint64_t cap_;
    int64_t left_ = 0;
    uint64_t used_ = 0;
    uint64_t produced_ = 0;
    std::vector<uint8_t> w_;
    std::vector<std::vector<uint8_t>> keyFrags_;
    uint32_t typeCtx_ = 0, arrLenCtx_ = 0, objLenCtx_ = 0, keyKnownCtx_ = 0, keyIdxCtx_ = 0;
    StrModel keyStr_{0, true, {}}, valStr_{0, true, {}};
    uint32_t genIntCtx_ = 0, rowsCtx_ = 0, colsCtx_ = 0, codingCtx_ = 0;
};

}  // namespace detail

/** Does `data` begin with a header this build decodes? (A sniff; decode() is the proof.) */
inline bool isColumnarEntropyFrame(const uint8_t* data, size_t n) {
    return n >= 1 && (data[0] == HDR_CODED || data[0] == HDR_STORED);
}

/**
 * Decode a Columnar-E frame to its minified JSON bytes. Throws FormatError (not v1 Columnar-E),
 * LimitError (a bound) or IntegrityError (damaged); never returns partial output.
 */
inline std::vector<uint8_t> decode(const uint8_t* data, size_t n) {
    if (n < 1) throw IntegrityError("columnar-e: empty input");
    const uint8_t hdr = data[0];
    if (hdr != HDR_CODED && hdr != HDR_STORED) throw FormatError("columnar-e: not a Columnar-E v1 header byte");
    size_t p = 1;
    auto varint = [&](const char* what) -> uint64_t {
        uint64_t v = 0, scale = 1;
        for (;;) {
            if (p >= n) throw IntegrityError(std::string("columnar-e: truncated ") + what + " field");
            const uint8_t b = data[p++];
            v += static_cast<uint64_t>(b & 0x7f) * scale;
            if (!(b & 0x80)) return v;
            scale *= 128;
            if (scale > 0x10000000ull) throw IntegrityError(std::string("columnar-e: ") + what + " field overflows");
        }
    };
    const uint64_t declared = varint("length");
    const uint64_t arenaSize = varint("arena size");
    if (declared > MAX_LENGTH) throw LimitError("columnar-e: declared length past COLE_MAX_LENGTH");
    if (arenaSize > MAX_ARENA) throw LimitError("columnar-e: declared arena past COLE_MAX_ARENA");
    if (p + 3 > n) throw IntegrityError("columnar-e: truncated checksum field");
    const uint32_t wantCk = static_cast<uint32_t>(data[p]) | (static_cast<uint32_t>(data[p + 1]) << 8) |
                            (static_cast<uint32_t>(data[p + 2]) << 16);
    p += 3;

    std::vector<uint8_t> out;
    if (hdr == HDR_STORED) {
        if (declared != n - p) throw IntegrityError("columnar-e: stored frame length mismatch");
        if (arenaSize != 0) throw IntegrityError("columnar-e: stored frame with a non-zero arena");
        out.assign(data + p, data + n);
    } else {
        if (declared > lengthLimit(n)) throw LimitError("columnar-e: declared length past COLE_LENGTH_K x frame bytes");
        if (arenaSize > arenaLimit(n)) throw LimitError("columnar-e: declared arena past COLE_ARENA_K x frame bytes");
        if (arenaSize < ARENA_FIXED) throw IntegrityError("columnar-e: declared arena below the fixed model size");
        detail::Decoder dec(data, n, p, declared, arenaSize);
        out = dec.run();
    }
    if (out.size() != declared) throw IntegrityError("columnar-e: length mismatch");
    if (micro::checksum24(out.data(), out.size(), static_cast<uint32_t>(out.size())) != wantCk) {
        throw IntegrityError("columnar-e: checksum mismatch");
    }
    return out;
}

}  // namespace columnar_entropy
}  // namespace boom
