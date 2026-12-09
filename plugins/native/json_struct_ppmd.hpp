// json_struct_ppmd.hpp — DECODE side of the BOOM structural PPMd large-JSON frame
// (wire flag 0x29, FLAG_JSON_STRUCT_PPMD). Spec:
// docs/plans/JSON-STRUCTURAL-PPMD-FRAME-2026-11-14.md. JS reference (encoder +
// decoder): src/json-struct-ppmd.ts. This header is the C++ port of the frame
// header parse and the two inverse transforms; the PPMd stage is the shared
// dict-primed Ppmd7 engine (ppmd7_decode_primed) already compiled into libboom_lz
// for flag 0x27. Exported through boom_json_struct_ppmd_decode in boom_lz_ffi.cpp
// so the eleven FFI languages inherit it exactly as they inherit 0x27.
//
// SECURITY (written WITH the decoder). Every byte any stage writes is charged
// against its budget BEFORE it is written (Out::room, marked AMP-BOUND). The
// DEDUP inverse's budget is the declared original length, itself already checked
// <= W = min(256 MiB, 1024 * payload bytes); so a back-reference bomb — N refs to
// a huge subtree, or refs that double per nesting level — returns -3 after at
// most origLen bytes of work instead of expanding. All loops are linear in
// (input + budget): paths are interned incrementally, never re-joined per value.
#ifndef BOOM_JSON_STRUCT_PPMD_HPP
#define BOOM_JSON_STRUCT_PPMD_HPP

#include <cstddef>
#include <cstdint>
#include <algorithm>
#include <cstdio>
#include <cstring>
#include <string>
#include <unordered_map>
#include <utility>
#include <vector>

#include "boom/micro.hpp"   // the INTLANE lane coder (byte-identical to src/micro/rangecoder.ts)

namespace boom { namespace jsp {

enum : int { OK = 0, ERR = -1, NOT_FORMAT = -2, LIMIT = -3 };
constexpr uint8_t FLAG = 0x29, LAYOUT_V1 = 0x01;
constexpr uint8_t T_DEDUP = 0x01, T_SPLIT_STR = 0x02, T_SPLIT_NUM = 0x04, T_TOKPACK = 0x08,
                  T_TOKREF = 0x10, T_INTLANE = 0x20, T_KNOWN = 0x3F;
// INTLANE (bit 5, spec §4.5): per-array floor/ceiling and the value budget
// V = min(2^24, 16 x (payload + sideLen + laneLen)), charged before each array is allocated.
constexpr size_t IL_MIN = 32, IL_MAX = 65536, IL_VALUE_CAP = static_cast<size_t>(1) << 24, IL_VALUE_K = 16;
constexpr size_t HARD_CAP = static_cast<size_t>(256u) * 1024u * 1024u;
constexpr size_t K = 1024u;
constexpr size_t MAX_REF_DIGITS = 10;

constexpr uint8_t QUOTE = 0x22, BSLASH = 0x5c, LBRACE = 0x7b, RBRACE = 0x7d, LBRACK = 0x5b,
                  RBRACK = 0x5d, COLON = 0x3a, COMMA = 0x2c, NL = 0x0a, REF = 0x01, REG = 0x02,
                  TOK = 0x03;

/** TOKPACK alphabets — WIRE CONTRACT, identical to JSP_TOK_ALPHABETS in src/json-struct-ppmd.ts.
 *  Class byte 'a'+i selects TOK_ALPHABETS[i]; a symbol is a character's index in that string. */
constexpr const char* TOK_ALPHABETS[] = {
    "0123456789abcdef",
    "0123456789ABCDEF",
    "ABCDEFGHIJKLMNOPQRSTUVWXYZ234567",
    "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZ",
    "0123456789abcdefghijklmnopqrstuvwxyz",
    "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789",
    "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/",
    "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_",
};
constexpr size_t TOK_CLASSES = sizeof(TOK_ALPHABETS) / sizeof(TOK_ALPHABETS[0]);

inline uint32_t crc32(const uint8_t* d, size_t n) {
    static uint32_t table[256];
    static bool init = false;
    if (!init) {
        for (uint32_t i = 0; i < 256; ++i) {
            uint32_t c = i;
            for (int k = 0; k < 8; ++k) c = (c & 1) ? 0xEDB88320u ^ (c >> 1) : (c >> 1);
            table[i] = c;
        }
        init = true;
    }
    uint32_t c = 0xFFFFFFFFu;
    for (size_t i = 0; i < n; ++i) c = table[(c ^ d[i]) & 0xFF] ^ (c >> 8);
    return c ^ 0xFFFFFFFFu;
}

/** Output with a hard byte budget. room() is the amplification charge. */
struct Out {
    std::vector<uint8_t> v;
    size_t cap;
    explicit Out(size_t c) : cap(c) {}
    bool room(size_t n) const { return n <= cap - v.size(); } /*AMP-BOUND*/
    int byte(uint8_t b) { if (!room(1)) return LIMIT; v.push_back(b); return OK; }
    int bytes(const uint8_t* s, size_t n) { if (!room(n)) return LIMIT; v.insert(v.end(), s, s + n); return OK; }
    int self(size_t s, size_t e) {
        const size_t n = e - s;
        if (!room(n)) return LIMIT;
        const size_t at = v.size();
        v.resize(at + n);                       // may reallocate: copy by index after resizing
        std::memmove(v.data() + at, v.data() + s, n);
        return OK;
    }
};
#define BOOM_JSP_TRY(x) do { const int r_ = (x); if (r_ != OK) return r_; } while (0)

struct Header {
    uint8_t transforms = 0;
    uint64_t dictId = 0, origLen = 0, interLen = 0, skelLen = 0, sideLen = 0, laneCount = 0, laneLen = 0;
    uint32_t crc = 0;
    size_t sideOffset = 0;       // TOKPACK side region [sideOffset, sideOffset + sideLen)
    size_t laneOffset = 0;       // INTLANE lane [laneOffset, laneOffset + laneLen), after the side region
    size_t payloadOffset = 0;    // PPMd payload = after the side and lane regions
    const uint8_t* side = nullptr;
    const uint8_t* lane = nullptr;
};

inline int readVarint(const uint8_t* f, size_t n, size_t& p, uint64_t& v) {
    v = 0;
    for (int k = 0, shift = 0;; ++k, shift += 7) {
        if (p >= n) return ERR;                 // truncated
        if (k >= 8) return ERR;                 // over-long (JS caps at 8 bytes too)
        const uint8_t b = f[p++];
        v |= static_cast<uint64_t>(b & 0x7F) << shift;
        if ((b & 0x80) == 0) break;
    }
    if (v > 9007199254740991ull) return ERR;    // JS Number.MAX_SAFE_INTEGER parity
    return OK;
}

inline int checkTransforms(uint8_t t) {
    if (t & ~T_KNOWN) return NOT_FORMAT;        // reserved bits: a future layout
    if ((t & T_SPLIT_NUM) && !(t & T_SPLIT_STR)) return ERR;
    if ((t & T_TOKPACK) && (t & T_TOKREF)) return ERR;   // mutually exclusive (spec §4.4)
    return OK;
}

inline int parseHeader(const uint8_t* f, size_t n, Header& h) {
    if (n < 8 || f[0] != 0x42 || f[1] != 0x4F || f[2] != 0x4F || f[3] != 0x4D) return NOT_FORMAT;
    if (f[4] != 0x02 || f[5] != FLAG) return NOT_FORMAT;
    if (f[6] != LAYOUT_V1) return NOT_FORMAT;
    h.transforms = f[7];
    BOOM_JSP_TRY(checkTransforms(h.transforms));
    size_t p = 8;
    BOOM_JSP_TRY(readVarint(f, n, p, h.dictId));
    BOOM_JSP_TRY(readVarint(f, n, p, h.origLen));
    BOOM_JSP_TRY(readVarint(f, n, p, h.interLen));
    if (h.transforms & T_SPLIT_STR) BOOM_JSP_TRY(readVarint(f, n, p, h.skelLen));
    if (h.transforms & (T_TOKPACK | T_TOKREF)) BOOM_JSP_TRY(readVarint(f, n, p, h.sideLen));
    if (h.transforms & T_INTLANE) {
        BOOM_JSP_TRY(readVarint(f, n, p, h.laneCount));
        BOOM_JSP_TRY(readVarint(f, n, p, h.laneLen));
        if (h.laneCount == 0 || h.laneLen < 4) return ERR;
    }
    if (p + 4 > n) return ERR;
    h.crc = static_cast<uint32_t>(f[p]) | (static_cast<uint32_t>(f[p + 1]) << 8) |
            (static_cast<uint32_t>(f[p + 2]) << 16) | (static_cast<uint32_t>(f[p + 3]) << 24);
    p += 4;
    if (h.sideLen > n - p) return ERR;           // side region runs past the frame
    if (h.laneLen > n - p - static_cast<size_t>(h.sideLen)) return ERR;   // lane runs past the frame
    h.sideOffset = p;
    h.side = f + p;
    h.laneOffset = p + static_cast<size_t>(h.sideLen);
    h.lane = f + h.laneOffset;
    h.payloadOffset = h.laneOffset + static_cast<size_t>(h.laneLen);
    return OK;
}

/** W = min(256 MiB, 1024 * payload bytes) — the input-tied work budget. */
inline size_t budgetFor(size_t payloadLen) {
    return payloadLen > HARD_CAP / K ? HARD_CAP : payloadLen * K;
}

/** The bytes that legitimately expand: PPMd payload + TOKPACK/TOKREF side + INTLANE lane. */
inline size_t bodyBytes(const Header& h, size_t frameLen) {
    return (frameLen - h.payloadOffset) + static_cast<size_t>(h.sideLen) + static_cast<size_t>(h.laneLen);
}
/** INTLANE value budget V = min(2^24, 16 * body bytes). */
inline size_t valueBudgetFor(size_t body) {
    return body > IL_VALUE_CAP / IL_VALUE_K ? IL_VALUE_CAP : body * IL_VALUE_K;
}
/** Up-front INTLANE check (before the PPMd stage): every lane array holds >= IL_MIN/8 values. */
inline int checkLaneBudget(const Header& h, size_t valueBudget) {
    if (!(h.transforms & T_INTLANE)) return OK;
    if (h.laneCount > valueBudget / (IL_MIN / 8)) return LIMIT;
    return OK;
}

// ---- DEDUP inverse ---------------------------------------------------------
inline bool isDigit(uint8_t c) { return c >= 0x30 && c <= 0x39; }

inline int dedupInverse(const uint8_t* d, size_t n, size_t cap, std::vector<uint8_t>& result) {
    Out out(cap);
    out.v.reserve(n * 2 < cap ? n * 2 : cap);
    std::vector<std::pair<size_t, size_t>> table;
    std::vector<std::pair<size_t, size_t>> pend;   // (depth, start offset)
    size_t depth = 0;
    bool inS = false;
    for (size_t i = 0; i < n; ++i) {
        const uint8_t c = d[i];
        if (inS) {
            BOOM_JSP_TRY(out.byte(c));
            if (c == BSLASH) { if (++i >= n) return ERR; BOOM_JSP_TRY(out.byte(d[i])); }
            else if (c == QUOTE) inS = false;
            continue;
        }
        if (c == QUOTE) { inS = true; BOOM_JSP_TRY(out.byte(c)); continue; }
        if (c == REG) {
            if (i + 1 >= n || (d[i + 1] != LBRACE && d[i + 1] != LBRACK)) return ERR;
            pend.emplace_back(depth, out.v.size());
            continue;
        }
        if (c == REF) {
            size_t j = i + 1;
            uint64_t id = 0;
            while (j < n && isDigit(d[j]) && j - (i + 1) < MAX_REF_DIGITS + 1) { id = id * 10 + (d[j] - 0x30); ++j; }
            const size_t digits = j - (i + 1);
            if (digits < 1 || digits > MAX_REF_DIGITS || j >= n || d[j] != REF) return ERR;
            if (id >= table.size()) return ERR;    // unregistered id
            BOOM_JSP_TRY(out.self(table[id].first, table[id].second));
            i = j;
            continue;
        }
        BOOM_JSP_TRY(out.byte(c));
        if (c == LBRACE || c == LBRACK) ++depth;
        else if (c == RBRACE || c == RBRACK) {
            if (depth == 0) return ERR;
            --depth;
            while (!pend.empty() && pend.back().first == depth) {
                table.emplace_back(pend.back().second, out.v.size());
                pend.pop_back();
            }
        }
    }
    if (inS || !pend.empty()) return ERR;
    result.swap(out.v);
    return OK;
}

// ---- SPLIT inverse ---------------------------------------------------------
inline bool isNumByte(uint8_t c) {
    return isDigit(c) || c == 0x2d || c == 0x2b || c == 0x2e || c == 0x65 || c == 0x45;
}

struct PathInterner {
    std::unordered_map<std::string, uint32_t> ids;
    uint32_t get(const std::string& k) {
        auto it = ids.find(k);
        if (it != ids.end()) return it->second;
        const uint32_t v = static_cast<uint32_t>(ids.size() + 1);
        ids.emplace(k, v);
        return v;
    }
};

/** Same walk as src/json-struct-ppmd.ts `walk` — both sides must derive identical stream ids. */
template <class OnValue>
inline int walk(const uint8_t* t, size_t n, bool numbers, OnValue&& onValue) {
    struct Frame { bool obj; bool expectKey; uint32_t prefix; uint32_t cur; };
    PathInterner in;
    std::vector<Frame> stack;
    std::string key;
    size_t i = 0;
    while (i < n) {
        const uint8_t c = t[i];
        Frame* f = stack.empty() ? nullptr : &stack.back();
        if (c == LBRACE || c == LBRACK) {
            const uint32_t prefix = f ? f->cur : 0;
            const bool obj = c == LBRACE;
            const uint32_t cur = in.get(std::to_string(prefix) + (obj ? "." : "["));
            stack.push_back(Frame{obj, obj, prefix, cur});
            ++i;
        } else if (c == RBRACE || c == RBRACK) { if (!stack.empty()) stack.pop_back(); ++i; }
        else if (c == COLON) { if (f) f->expectKey = false; ++i; }
        else if (c == COMMA) { if (f && f->obj) f->expectKey = true; ++i; }
        else if (c == QUOTE) {
            size_t j = i + 1;
            while (j < n && t[j] != QUOTE) j += (t[j] == BSLASH) ? 2 : 1;
            if (j >= n) return ERR;
            if (f && f->obj && f->expectKey) {
                key.assign(std::to_string(f->prefix)).push_back('.');
                key.append(reinterpret_cast<const char*>(t + i + 1), j - i - 1);
                f->cur = in.get(key);
            } else {
                BOOM_JSP_TRY(onValue(i, j + 1, in.get(std::to_string(f ? f->cur : 0) + "S"), true));
            }
            i = j + 1;
        } else if (c == REF) {
            const void* q = std::memchr(t + i + 1, REF, n - i - 1);
            if (!q) return ERR;
            i = static_cast<size_t>(static_cast<const uint8_t*>(q) - t) + 1;
        } else if (numbers && (c == 0x2d || isDigit(c))) {
            size_t j = i;
            while (j < n && isNumByte(t[j])) ++j;
            BOOM_JSP_TRY(onValue(i, j, in.get(std::to_string(f ? f->cur : 0) + "N"), false));
            i = j;
        } else ++i;
    }
    return OK;
}

inline int splitInverse(const uint8_t* inter, size_t n, size_t skelLen, bool numbers, size_t cap,
                        std::vector<uint8_t>& result) {
    if (skelLen > n) return ERR;
    const uint8_t* skel = inter;
    struct Ph { size_t at, len; uint32_t stream; bool str; };
    std::vector<Ph> ph;
    std::vector<uint32_t> order;
    std::unordered_map<uint32_t, size_t> counts;
    BOOM_JSP_TRY(walk(skel, skelLen, numbers, [&](size_t s, size_t e, uint32_t stream, bool str) -> int {
        if (str ? (e - s != 2) : (e - s != 1 || skel[s] != 0x30)) return ERR;   // placeholder must be empty
        ph.push_back(Ph{s, e - s, stream, str});
        auto it = counts.find(stream);
        if (it == counts.end()) { counts.emplace(stream, 1); order.push_back(stream); } else ++it->second;
        return OK;
    }));
    std::unordered_map<uint32_t, std::vector<std::pair<size_t, size_t>>> ranges;
    size_t p = skelLen;
    for (uint32_t s : order) {
        const size_t k = counts[s];
        auto& r = ranges[s];
        r.reserve(k);
        for (size_t v = 0; v < k; ++v) {
            const void* q = p < n ? std::memchr(inter + p, NL, n - p) : nullptr;
            if (!q) return ERR;                                  // stream truncated
            const size_t e = static_cast<size_t>(static_cast<const uint8_t*>(q) - inter);
            r.emplace_back(p, e);
            p = e + 1;
        }
    }
    if (p != n) return ERR;                                      // trailing bytes
    Out out(cap);
    out.v.reserve(n + ph.size() * 2 < cap ? n + ph.size() * 2 : cap);
    std::unordered_map<uint32_t, size_t> cursor;
    size_t last = 0;
    for (const Ph& h : ph) {
        BOOM_JSP_TRY(out.bytes(skel + last, h.at - last));
        const size_t idx = cursor[h.stream]++;
        const auto& rg = ranges[h.stream][idx];
        if (h.str) BOOM_JSP_TRY(out.byte(QUOTE));
        BOOM_JSP_TRY(out.bytes(inter + rg.first, rg.second - rg.first));
        if (h.str) BOOM_JSP_TRY(out.byte(QUOTE));
        last = h.at + h.len;
    }
    BOOM_JSP_TRY(out.bytes(skel + last, skelLen - last));
    result.swap(out.v);
    return OK;
}

// ---- TOKPACK inverse -------------------------------------------------------
/** Uniform-symbol range DECODER (LZMA rc semantics). Strict: side[0] == 0, consumed exactly. */
struct UniformRangeDecoder {
    const uint8_t* s; size_t n; size_t pos = 0;
    uint64_t code = 0, range = 0xFFFFFFFFu;
    int init(const uint8_t* side, size_t len) {
        s = side; n = len;
        if (n < 5 || s[0] != 0) return ERR;
        for (size_t i = 1; i < 5; ++i) code = (code << 8) | s[i];
        pos = 5;
        return OK;
    }
    int decode(uint32_t total, uint32_t& sym) {
        const uint64_t r = range / total;
        const uint64_t q = code / r;
        if (q >= total) return ERR;
        code -= q * r;
        range = r;
        while (range < (1u << 24)) {
            if (pos >= n) return ERR;            // side stream truncated
            code = (code << 8) | s[pos++];
            range <<= 8;
        }
        sym = static_cast<uint32_t>(q);
        return OK;
    }
};

/** Inverse TOKPACK. Output capped at `cap` (= origLen); each run is charged BEFORE decoding. */
inline int tokpackInverse(const uint8_t* tp, size_t n, const uint8_t* side, size_t sideLen, size_t cap,
                          std::vector<uint8_t>& result) {
    Out out(cap);
    out.v.reserve(n * 2 < cap ? n * 2 : cap);
    UniformRangeDecoder rc;
    BOOM_JSP_TRY(rc.init(side, sideLen));
    for (size_t i = 0; i < n; ++i) {
        const uint8_t c = tp[i];
        if (c != TOK) { BOOM_JSP_TRY(out.byte(c)); continue; }
        if (i + 1 >= n) return ERR;
        const int cls = static_cast<int>(tp[i + 1]) - 0x61;
        if (cls < 0 || static_cast<size_t>(cls) >= TOK_CLASSES) return ERR;   // unknown class
        size_t j = i + 2;
        uint64_t len = 0;
        while (j < n && isDigit(tp[j]) && j - (i + 2) <= MAX_REF_DIGITS) { len = len * 10 + (tp[j] - 0x30); ++j; }
        const size_t digits = j - (i + 2);
        if (digits < 1 || digits > MAX_REF_DIGITS || tp[i + 2] == 0x30 || j >= n || tp[j] != TOK) return ERR;
        if (!out.room(static_cast<size_t>(len)) || len > cap) return LIMIT;  /*AMP-BOUND tokpack*/
        const char* alpha = TOK_ALPHABETS[cls];
        const uint32_t total = static_cast<uint32_t>(std::strlen(alpha));
        for (uint64_t k = 0; k < len; ++k) {
            uint32_t sym = 0;
            BOOM_JSP_TRY(rc.decode(total, sym));
            out.v.push_back(static_cast<uint8_t>(alpha[sym]));   // room() charged for the whole run
        }
        i = j;
    }
    if (rc.pos != sideLen) return ERR;           // side stream not consumed exactly
    result.swap(out.v);
    return OK;
}

// ---- TOKREF inverse (bit 4, spec §4.4) --------------------------------------
/** Parse a decimal field of a token marker: 1..10 digits, no leading zero. */
inline int tokNum(const uint8_t* tp, size_t n, size_t j, uint64_t& v, size_t& next) {
    v = 0;
    size_t k = j;
    while (k < n && isDigit(tp[k]) && k - j <= MAX_REF_DIGITS) { v = v * 10 + (tp[k] - 0x30); ++k; }
    if (k - j < 1 || k - j > MAX_REF_DIGITS || tp[j] == 0x30) return ERR;
    next = k;
    return OK;
}

/** Inverse TOKREF: literal runs as TOKPACK, plus `0x03 'r' d [+o] 0x03` back-references to the
 *  d-th most recent token. Output capped at `cap` (= origLen); a run's length and a reference's
 *  copy length are charged BEFORE decoding or copying. */
inline int tokrefInverse(const uint8_t* tp, size_t n, const uint8_t* side, size_t sideLen, size_t cap,
                         std::vector<uint8_t>& result) {
    Out out(cap);
    out.v.reserve(n * 2 < cap ? n * 2 : cap);
    UniformRangeDecoder rc;
    bool rcInit = false;
    std::vector<std::pair<size_t, size_t>> hist;
    for (size_t i = 0; i < n; ++i) {
        const uint8_t c = tp[i];
        if (c != TOK) { BOOM_JSP_TRY(out.byte(c)); continue; }
        if (i + 1 >= n) return ERR;
        const uint8_t kind = tp[i + 1];
        if (kind == 0x72) {                                   // 'r' back-reference
            uint64_t d = 0, off = 0;
            size_t j = 0;
            BOOM_JSP_TRY(tokNum(tp, n, i + 2, d, j));
            if (j < n && tp[j] == 0x2B) BOOM_JSP_TRY(tokNum(tp, n, j + 1, off, j));
            if (j >= n || tp[j] != TOK) return ERR;
            if (d < 1 || d > hist.size()) return ERR;
            const auto ent = hist[hist.size() - static_cast<size_t>(d)];
            if (off >= ent.second - ent.first) return ERR;
            const size_t copyLen = ent.second - ent.first - static_cast<size_t>(off);
            if (!out.room(copyLen)) return LIMIT;             /*AMP-BOUND tokref*/
            const size_t at = out.v.size();
            BOOM_JSP_TRY(out.self(ent.first + static_cast<size_t>(off), ent.second));
            hist.emplace_back(at, out.v.size());
            i = j;
            continue;
        }
        const int cls = static_cast<int>(kind) - 0x61;
        if (cls < 0 || static_cast<size_t>(cls) >= TOK_CLASSES) return ERR;   // unknown class
        uint64_t len = 0;
        size_t j = 0;
        BOOM_JSP_TRY(tokNum(tp, n, i + 2, len, j));
        if (j >= n || tp[j] != TOK) return ERR;
        if (!out.room(static_cast<size_t>(len)) || len > cap) return LIMIT;  /*AMP-BOUND tokref*/
        if (!rcInit) { BOOM_JSP_TRY(rc.init(side, sideLen)); rcInit = true; }
        const char* alpha = TOK_ALPHABETS[cls];
        const uint32_t total = static_cast<uint32_t>(std::strlen(alpha));
        const size_t at = out.v.size();
        for (uint64_t k = 0; k < len; ++k) {
            uint32_t sym = 0;
            BOOM_JSP_TRY(rc.decode(total, sym));
            out.v.push_back(static_cast<uint8_t>(alpha[sym]));   // room() charged for the whole run
        }
        hist.emplace_back(at, out.v.size());
        i = j;
    }
    if (rcInit ? rc.pos != sideLen : sideLen != 0) return ERR;   // side not consumed exactly
    result.swap(out.v);
    return OK;
}

// ---- INTLANE inverse (bit 5, spec §4.5) -------------------------------------
// Lane contexts: disjoint LZMA bit trees. Layout is internal; which context codes which bit is the contract.
constexpr uint32_t IL_MODE = 0, IL_LEN = 4, IL_I8 = IL_LEN + 65536, IL_U8 = IL_I8 + 256, IL_RES = IL_U8 + 256,
                   IL_NCTX = IL_RES + 1;
constexpr int IL_INT8 = 0, IL_UINT8 = 1, IL_SIGNBITS = 2;

/** Inverse INTLANE: `t` holds `[ 0x00 ]` placeholders; render each lane array into it. */
inline int intlaneInverse(const uint8_t* t, size_t n, const uint8_t* lane, size_t laneLen, uint64_t count,
                          size_t origLen, size_t valueBudget, std::vector<uint8_t>& out) {
    uint64_t holes = 0;
    for (size_t i = 0; i < n; ++i) if (t[i] == 0) {
        if (i == 0 || i + 1 >= n || t[i - 1] != LBRACK || t[i + 1] != RBRACK) return ERR;   // stray 0x00
        ++holes;
    }
    if (holes != count) return ERR;              // checked BEFORE the lane is read
    std::vector<uint16_t> probs(IL_NCTX, boom::micro::PROB_INIT);
    boom::micro::RangeDecoder io(probs, lane, laneLen, 0);
    std::vector<std::vector<int16_t>> arrays;
    std::vector<int> modes;
    arrays.reserve(static_cast<size_t>(count));
    size_t spent = 0;
    for (uint64_t a = 0; a < count; ++a) {
        const int mode = boom::micro::codeTree(io, IL_MODE, 2, 0);
        std::vector<int16_t> v;
        if (mode == IL_SIGNBITS) {
            if (a == 0 || modes.back() != IL_INT8 || arrays.back().size() % 8 != 0) return ERR;
            const std::vector<int16_t>& pv = arrays.back();
            const size_t m = pv.size() / 8;
            spent += m; if (spent > valueBudget) return LIMIT;   /*AMP-BOUND intlane*/
            v.resize(m);
            for (size_t i = 0; i < m; ++i) {
                int x = 0;
                for (int b = 0; b < 8; ++b) {
                    const int16_t q = pv[i * 8 + static_cast<size_t>(b)];
                    x = (x << 1) | (q == -1 ? io.bit(IL_RES, 0) : (q >= 0 ? 1 : 0));
                }
                v[i] = static_cast<int16_t>(x);
            }
        } else if (mode == IL_INT8 || mode == IL_UINT8) {
            const size_t len = static_cast<size_t>(boom::micro::codeTree(io, IL_LEN, 16, 0)) + 1;
            if (len < IL_MIN) return ERR;
            spent += len; if (spent > valueBudget) return LIMIT;  /*AMP-BOUND intlane*/
            v.resize(len);
            const uint32_t base = mode == IL_INT8 ? IL_I8 : IL_U8;
            for (size_t i = 0; i < len; ++i) {
                const int b = boom::micro::codeTree(io, base, 8, 0);
                v[i] = static_cast<int16_t>(mode == IL_INT8 ? static_cast<int8_t>(static_cast<uint8_t>(b)) : b);
            }
        } else {
            return ERR;                          // reserved mode 3
        }
        arrays.push_back(std::move(v));
        modes.push_back(mode);
    }
    if (io.consumed() != laneLen) return ERR;    // the lane is consumed exactly
    Out o(origLen);
    o.v.reserve(std::min(origLen, n + 4 * spent + 16));
    size_t k = 0, s = 0;
    char buf[8];
    for (size_t i = 0; i < n; ++i) if (t[i] == 0) {
        BOOM_JSP_TRY(o.bytes(t + s, i - s));
        const std::vector<int16_t>& v = arrays[k++];
        for (size_t j = 0; j < v.size(); ++j) {
            if (j) BOOM_JSP_TRY(o.byte(COMMA));
            const int len = std::snprintf(buf, sizeof buf, "%d", static_cast<int>(v[j]));
            BOOM_JSP_TRY(o.bytes(reinterpret_cast<const uint8_t*>(buf), static_cast<size_t>(len)));
        }
        s = i + 1;
    }
    BOOM_JSP_TRY(o.bytes(t + s, n - s));
    out.swap(o.v);
    return OK;
}

/** Inverse chain on the PPMd-decoded intermediate. origLen <= budget already checked.
 *  `valueBudget` is the INTLANE value ceiling (valueBudgetFor(bodyBytes)). */
inline int reconstruct(const uint8_t* inter, size_t n, const Header& h, size_t budget,
                       std::vector<uint8_t>& finalOut, size_t valueBudget = IL_VALUE_CAP) {
    // INTLANE is inverted LAST: the chain below writes the placeholder text into `pre`.
    std::vector<uint8_t> pre;
    std::vector<uint8_t>& out = (h.transforms & T_INTLANE) ? pre : finalOut;
    std::vector<uint8_t> d;
    const uint8_t* dp = inter;
    size_t dn = n;
    if (h.transforms & T_SPLIT_STR) {
        BOOM_JSP_TRY(splitInverse(inter, n, static_cast<size_t>(h.skelLen),
                                  (h.transforms & T_SPLIT_NUM) != 0, budget, d));
        dp = d.data(); dn = d.size();
    } else if (h.skelLen != 0) return ERR;
    // TOKREF sits between SPLIT and DEDUP; its output (the DEDUP text) is never longer than
    // the original, so origLen caps it.
    std::vector<uint8_t> tr;
    if (h.transforms & T_TOKREF) {
        if (dn > h.origLen) return ERR;
        BOOM_JSP_TRY(tokrefInverse(dp, dn, h.side, static_cast<size_t>(h.sideLen),
                                   static_cast<size_t>(h.origLen), tr));
        dp = tr.data(); dn = tr.size();
    }
    // The TOKPACK text is never longer than the original, so origLen caps DEDUP either way.
    if (h.transforms & T_TOKPACK) {
        std::vector<uint8_t> tp;
        if (h.transforms & T_DEDUP) {
            BOOM_JSP_TRY(dedupInverse(dp, dn, static_cast<size_t>(h.origLen), tp));
        } else {
            if (dn > h.origLen) return ERR;
            tp.assign(dp, dp + dn);
        }
        BOOM_JSP_TRY(tokpackInverse(tp.data(), tp.size(), h.side, static_cast<size_t>(h.sideLen),
                                    static_cast<size_t>(h.origLen), out));
    } else if (h.sideLen != 0 && !(h.transforms & T_TOKREF)) {
        return ERR;
    } else if (h.transforms & T_DEDUP) {
        BOOM_JSP_TRY(dedupInverse(dp, dn, static_cast<size_t>(h.origLen), out));
    } else {
        out.assign(dp, dp + dn);
    }
    if (h.transforms & T_INTLANE) {
        // the placeholder text is never longer than the original (3 bytes per >= 32-value array)
        if (pre.size() > h.origLen) return ERR;
        BOOM_JSP_TRY(intlaneInverse(pre.data(), pre.size(), h.lane, static_cast<size_t>(h.laneLen), h.laneCount,
                                    static_cast<size_t>(h.origLen), valueBudget, finalOut));
    } else if (h.laneLen != 0) {
        return ERR;
    }
    if (finalOut.size() != h.origLen) return ERR;
    if (crc32(finalOut.data(), finalOut.size()) != h.crc) return ERR;
    return OK;
}

}}  // namespace boom::jsp

#endif  // BOOM_JSON_STRUCT_PPMD_HPP
