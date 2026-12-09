// json_struct_ppmd_encode.hpp — ENCODE side of the BOOM structural PPMd large-JSON frame
// (wire flag 0x29, FLAG_JSON_STRUCT_PPMD). Spec: docs/plans/JSON-STRUCTURAL-PPMD-FRAME-2026-11-14.md.
//
// A BYTE-IDENTICAL port of the JS reference encoder in src/json-struct-ppmd.ts:
//   dedupForward / splitForward / tokpackForward (tokPlan) / tokrefForward (tokrefPlan) /
//   jspForward / isJspEligible / jsonStructPpmdEncode / jsonStructPpmdBest.
// Every encoder POLICY constant, every tie-break and every iteration order below mirrors the
// JS line it ports, because the frame bytes depend on them (which containers dedup, which
// token runs pack, which stream a value lands in, which chain wins a tie). The PPMd stage is
// the same shared Ppmd7 var.H engine the JS reference drives through ppmd7dict_cli
// (ppmd7_encode_primed, order 16, 256 MiB), so equal intermediates give equal payloads.
// Proof: scripts/check-jsp-encode-identity.mjs (byte-compare against the JS reference on the
// real JSON corpora and every committed 0x29 vector).
//
// The inverse transforms and the frame parser live in json_struct_ppmd.hpp (the decoder);
// this header reuses its walk() so both directions derive identical stream ids.
//
// RULES KEPT FROM THE JS REFERENCE (and one added):
//  * transform self-check: a candidate is emitted only if reconstruct(forward(t)) == t;
//  * amplification: a candidate whose original or intermediate length exceeds
//    W = min(256 MiB, 1024 * (payload + side)) is NOT emittable (the decoder would refuse it);
//  * DECODE-BEFORE-EMIT (added; JS does not do it): the winning frame is decoded by the real
//    frame decoder and byte-compared with the input before it is returned. It changes no
//    bytes when the encoder is correct; a mismatch is an error, never an emitted frame.
#ifndef BOOM_JSON_STRUCT_PPMD_ENCODE_HPP
#define BOOM_JSON_STRUCT_PPMD_ENCODE_HPP

#include "json_struct_ppmd.hpp"
#include "ppmd_dict_snapshot_cache.hpp"  // the 0x27/0x29 primed PPMd stage, charged to the primed-model budget

#include <algorithm>
#include <cstdlib>
#include <string>
#include <unordered_map>
#include <vector>

extern "C" int ppmd7_encode_primed(unsigned order, unsigned mem_size, const unsigned char* dict, size_t dict_len,
                                   const unsigned char* in, size_t in_len, unsigned char** out, size_t* out_len,
                                   size_t max_out);
extern "C" int ppmd7_decode_primed(unsigned, unsigned, const unsigned char*, size_t, const unsigned char*, size_t,
                                   size_t, unsigned char**, size_t*, size_t);

namespace boom { namespace jsp { namespace enc {

constexpr unsigned PPMD_ORDER = 16;
constexpr unsigned PPMD_MEM = 256u * 1024u * 1024u;
constexpr size_t DEDUP_MIN = 64;        // JSP_DEDUP_MIN (encoder policy)
constexpr size_t TOK_MIN_LEN = 16;      // JSP_TOK_MIN_LEN (encoder policy)
// JSP_TOKREF_POLICY
constexpr size_t TOKREF_MIN_LEN = 16, TOKREF_MAX_M = 4, TOKREF_NGRAM = 6, TOKREF_MAX_OFF = 16;
constexpr double TOKREF_TH = 0.9;
// JSP_DEFAULT_CHAINS = base chains, then base | TOKPACK; JSP_TOKREF_CHAINS.
constexpr uint8_t DEFAULT_CHAINS[] = {0x07, 0x06, 0x01, 0x03, 0x0F, 0x0E, 0x09, 0x0B};
constexpr uint8_t TOKREF_CHAINS[] = {0x11, 0x17};
// The DEFAULT tournament (FFI chains NULL, CLI `all`): JSP_DEFAULT_CHAINS then JSP_TOKREF_CHAINS.
// TOKREF joined the default on 2026-11-17 (json-losers lead decision 1); JS + Rust carry the same list.
constexpr uint8_t TOURNAMENT_CHAINS[] = {0x07, 0x06, 0x01, 0x03, 0x0F, 0x0E, 0x09, 0x0B, 0x11, 0x17};
constexpr size_t DEFAULT_TOK_MIN_LENS[] = {16, 24};

using Bytes = std::vector<uint8_t>;

inline void putDecimal(Bytes& out, uint64_t v) {
    char buf[24];
    int k = 0;
    do { buf[k++] = static_cast<char>('0' + v % 10); v /= 10; } while (v);
    while (k) out.push_back(static_cast<uint8_t>(buf[--k]));
}
inline void putVarint(Bytes& out, uint64_t v) {
    do { uint8_t b = v & 0x7F; v >>= 7; if (v) b |= 0x80; out.push_back(b); } while (v);
}

// ---- eligibility (isJspEligible) ---------------------------------------------------------
// JS: no 0x01/0x02/0x03 byte, `new TextDecoder('utf-8', {fatal:true}).decode(t)` succeeds and
// `JSON.parse` accepts the text. TextDecoder strips ONE leading UTF-8 BOM (ignoreBOM: false), so
// the JSON check starts after it. JSON.parse is V8's iterative parser (no nesting limit), so this
// validator has none either (an explicit heap stack, never recursion).
inline bool validUtf8(const uint8_t* p, size_t n) {
    size_t i = 0;
    while (i < n) {
        const uint8_t c = p[i];
        if (c < 0x80) { ++i; continue; }
        size_t len; uint32_t cp, minCp;
        if ((c & 0xE0) == 0xC0) { len = 2; cp = c & 0x1F; minCp = 0x80; }
        else if ((c & 0xF0) == 0xE0) { len = 3; cp = c & 0x0F; minCp = 0x800; }
        else if ((c & 0xF8) == 0xF0) { len = 4; cp = c & 0x07; minCp = 0x10000; }
        else return false;
        if (i + len > n) return false;
        for (size_t k = 1; k < len; ++k) {
            if ((p[i + k] & 0xC0) != 0x80) return false;
            cp = (cp << 6) | (p[i + k] & 0x3F);
        }
        if (cp < minCp || cp > 0x10FFFF || (cp >= 0xD800 && cp <= 0xDFFF)) return false;
        i += len;
    }
    return true;
}

inline bool strictJson(const uint8_t* p, size_t n) {
    size_t i = 0;
    auto ws = [&] { while (i < n && (p[i] == 0x20 || p[i] == 0x09 || p[i] == 0x0A || p[i] == 0x0D)) ++i; };
    auto lit = [&](const char* s) {
        size_t k = 0;
        while (s[k]) { if (i + k >= n || p[i + k] != static_cast<uint8_t>(s[k])) return false; ++k; }
        i += k; return true;
    };
    auto str = [&]() -> bool {
        if (i >= n || p[i] != '"') return false;
        ++i;
        while (i < n) {
            const uint8_t c = p[i];
            if (c == '"') { ++i; return true; }
            if (c < 0x20) return false;
            if (c == '\\') {
                if (++i >= n) return false;
                const uint8_t e = p[i];
                if (e == 'u') {
                    for (int k = 1; k <= 4; ++k) {
                        if (i + k >= n) return false;
                        const uint8_t h = p[i + k];
                        if (!((h >= '0' && h <= '9') || (h >= 'a' && h <= 'f') || (h >= 'A' && h <= 'F'))) return false;
                    }
                    i += 5; continue;
                }
                if (e != '"' && e != '\\' && e != '/' && e != 'b' && e != 'f' && e != 'n' && e != 'r' && e != 't') return false;
                ++i; continue;
            }
            ++i;
        }
        return false;
    };
    auto num = [&]() -> bool {
        if (i < n && p[i] == '-') ++i;
        if (i >= n) return false;
        if (p[i] == '0') ++i;
        else if (p[i] >= '1' && p[i] <= '9') { while (i < n && p[i] >= '0' && p[i] <= '9') ++i; }
        else return false;
        if (i < n && p[i] == '.') { ++i; const size_t d = i; while (i < n && p[i] >= '0' && p[i] <= '9') ++i; if (i == d) return false; }
        if (i < n && (p[i] == 'e' || p[i] == 'E')) {
            ++i; if (i < n && (p[i] == '+' || p[i] == '-')) ++i;
            const size_t d = i; while (i < n && p[i] >= '0' && p[i] <= '9') ++i; if (i == d) return false;
        }
        return true;
    };
    std::vector<uint8_t> stack;
    ws();
    for (;;) {
        ws();
        if (i >= n) return false;
        const uint8_t c = p[i];
        bool done = false;
        if (c == '{' || c == '[') {
            ++i; ws();
            if (i < n && p[i] == (c == '{' ? '}' : ']')) { ++i; done = true; }
            else {
                stack.push_back(c);
                if (c == '{') { if (!str()) return false; ws(); if (i >= n || p[i] != ':') return false; ++i; }
                continue;
            }
        } else if (c == '"') { if (!str()) return false; done = true; }
        else if (c == 't') { if (!lit("true")) return false; done = true; }
        else if (c == 'f') { if (!lit("false")) return false; done = true; }
        else if (c == 'n') { if (!lit("null")) return false; done = true; }
        else { if (!num()) return false; done = true; }
        while (done) {
            if (stack.empty()) { ws(); return i == n; }
            ws();
            if (i >= n) return false;
            const uint8_t top = stack.back();
            if (p[i] == ',') {
                ++i;
                if (top == '{') { ws(); if (!str()) return false; ws(); if (i >= n || p[i] != ':') return false; ++i; }
                done = false;
            } else if (p[i] == (top == '{' ? '}' : ']')) { ++i; stack.pop_back(); }
            else return false;
        }
    }
}

inline bool eligible(const uint8_t* t, size_t n) {
    for (size_t i = 0; i < n; ++i) if (t[i] == REF || t[i] == REG || t[i] == TOK) return false;
    if (!validUtf8(t, n)) return false;
    size_t s = (n >= 3 && t[0] == 0xEF && t[1] == 0xBB && t[2] == 0xBF) ? 3 : 0;
    return strictJson(t + s, n - s);
}

// ---- DEDUP forward (dedupForward) ---------------------------------------------------------
inline void containerEnds(const uint8_t* t, size_t n, std::vector<int64_t>& ends) {
    ends.assign(n, -1);
    std::vector<size_t> st;
    bool inS = false;
    for (size_t i = 0; i < n; ++i) {
        const uint8_t c = t[i];
        if (inS) { if (c == BSLASH) ++i; else if (c == QUOTE) inS = false; continue; }
        if (c == QUOTE) inS = true;
        else if (c == LBRACE || c == LBRACK) st.push_back(i);
        else if (c == RBRACE || c == RBRACK) { if (!st.empty()) { ends[st.back()] = static_cast<int64_t>(i); st.pop_back(); } }
    }
}

inline Bytes dedupForward(const uint8_t* t, size_t n) {
    std::vector<int64_t> ends;
    containerEnds(t, n, ends);
    // Polynomial prefix hashes (the JS bases). Grouping is by EXACT content (confirmed
    // byte-for-byte), so the hash only buckets; the output does not depend on it.
    std::vector<uint32_t> h1(n + 1, 0), h2(n + 1, 0), p1(n + 1, 1), p2(n + 1, 1);
    for (size_t i = 0; i < n; ++i) {
        h1[i + 1] = h1[i] * 0x01000193u + t[i] + 1u;
        h2[i + 1] = h2[i] * 0x5bd1e995u + t[i] + 7u;
        p1[i + 1] = p1[i] * 0x01000193u;
        p2[i + 1] = p2[i] * 0x5bd1e995u;
    }
    struct Group { size_t first; size_t count; int64_t id; };
    std::vector<Group> groups;
    std::unordered_map<uint64_t, std::vector<size_t>> buckets;   // key: (len, a, b) mixed
    std::vector<int64_t> groupAt(n, -1);
    for (size_t s = 0; s < n; ++s) {
        const int64_t e = ends[s];
        if (e < 0 || static_cast<size_t>(e) - s + 1 < DEDUP_MIN) continue;
        const size_t len = static_cast<size_t>(e) - s + 1, end = static_cast<size_t>(e) + 1;
        const uint32_t a = h1[end] - h1[s] * p1[len];
        const uint32_t b = h2[end] - h2[s] * p2[len];
        const uint64_t key = ((static_cast<uint64_t>(a) << 32) | b) ^ (static_cast<uint64_t>(len) * 0x9E3779B97F4A7C15ull);
        auto& list = buckets[key];
        int64_t gi = -1;
        for (size_t x : list) {
            const Group& g = groups[x];
            const size_t glen = static_cast<size_t>(ends[g.first]) - g.first + 1;
            if (glen == len && std::memcmp(t + g.first, t + s, len) == 0) { gi = static_cast<int64_t>(x); break; }
        }
        if (gi < 0) { gi = static_cast<int64_t>(groups.size()); groups.push_back(Group{s, 0, -1}); list.push_back(static_cast<size_t>(gi)); }
        groups[static_cast<size_t>(gi)].count++;
        groupAt[s] = gi;
    }
    Bytes out;
    out.reserve(n);
    std::vector<std::pair<size_t, size_t>> pend;   // (close offset, group)
    int64_t nextId = 0;
    bool inS = false;
    for (size_t i = 0; i < n; ++i) {
        const uint8_t c = t[i];
        if (inS) {
            out.push_back(c);
            if (c == BSLASH) { if (i + 1 < n) out.push_back(t[++i]); else ++i; }
            else if (c == QUOTE) inS = false;
            continue;
        }
        if (c == QUOTE) { inS = true; out.push_back(c); continue; }
        if (c == LBRACE || c == LBRACK) {
            const int64_t gi = groupAt[i];
            if (gi >= 0) {
                Group& g = groups[static_cast<size_t>(gi)];
                if (g.id >= 0) {
                    out.push_back(REF); putDecimal(out, static_cast<uint64_t>(g.id)); out.push_back(REF);
                    i = static_cast<size_t>(ends[i]);
                    continue;
                }
                if (g.count > 1) { out.push_back(REG); pend.emplace_back(static_cast<size_t>(ends[i]), static_cast<size_t>(gi)); }
            }
        }
        out.push_back(c);
        while (!pend.empty() && pend.back().first == i) { groups[pend.back().second].id = nextId++; pend.pop_back(); }
    }
    return out;
}

// ---- SPLIT forward (splitForward) --------------------------------------------------------
inline int splitForward(const uint8_t* d, size_t n, bool numbers, Bytes& inter, size_t& skelLen) {
    Bytes skel;
    skel.reserve(n);
    std::vector<uint32_t> order;
    std::unordered_map<uint32_t, std::vector<std::pair<size_t, size_t>>> streams;
    size_t last = 0;
    const int r = walk(d, n, numbers, [&](size_t s, size_t e, uint32_t stream, bool str) -> int {
        skel.insert(skel.end(), d + last, d + s);
        if (str) { skel.push_back(QUOTE); skel.push_back(QUOTE); ++s; --e; } else skel.push_back(0x30);
        auto it = streams.find(stream);
        if (it == streams.end()) { order.push_back(stream); it = streams.emplace(stream, std::vector<std::pair<size_t, size_t>>{}).first; }
        it->second.emplace_back(s, e);
        last = str ? e + 1 : e;
        return OK;
    });
    if (r != OK) return r;
    skel.insert(skel.end(), d + last, d + n);
    skelLen = skel.size();
    inter.swap(skel);
    for (uint32_t s : order)
        for (const auto& v : streams[s]) { inter.insert(inter.end(), d + v.first, d + v.second); inter.push_back(NL); }
    return OK;
}

// ---- uniform range encoder (UniformRangeEncoder) -----------------------------------------
struct UniformRangeEncoder {
    uint64_t low = 0; uint32_t range = 0xFFFFFFFFu; uint8_t cache = 0; uint64_t cacheSize = 1;
    Bytes out;
    void shiftLow() {
        if (low < 0xFF000000ull || low >= 0x100000000ull) {
            const uint8_t carry = low >= 0x100000000ull ? 1 : 0;
            uint8_t temp = cache;
            do { out.push_back(static_cast<uint8_t>(temp + carry)); temp = 0xFF; } while (--cacheSize != 0);
            cache = static_cast<uint8_t>((low >> 24) & 0xFF);
        }
        cacheSize++;
        low = (low & 0x00FFFFFFull) << 8;
    }
    void encode(uint32_t sym, uint32_t total) {
        const uint32_t r = range / total;
        low += static_cast<uint64_t>(sym) * r;
        range = r;
        while (range < (1u << 24)) { range <<= 8; shiftLow(); }
    }
    Bytes finish() { for (int i = 0; i < 5; ++i) shiftLow(); return out; }
};

// TOK_IDX: index of byte c in alphabet a, or -1.
struct TokIdx {
    int16_t m[TOK_CLASSES][256];
    size_t len[TOK_CLASSES];
    TokIdx() {
        for (size_t a = 0; a < TOK_CLASSES; ++a) {
            for (int c = 0; c < 256; ++c) m[a][c] = -1;
            len[a] = std::strlen(TOK_ALPHABETS[a]);
            for (size_t i = 0; i < len[a]; ++i) m[a][static_cast<uint8_t>(TOK_ALPHABETS[a][i])] = static_cast<int16_t>(i);
        }
    }
};
inline const TokIdx& tokIdx() { static const TokIdx t; return t; }

inline bool isLetter(uint8_t c) { return (c >= 0x41 && c <= 0x5a) || (c >= 0x61 && c <= 0x7a); }
inline bool isTokChar(uint8_t c) { return isLetter(c) || isDigit(c) || c == 0x2b || c == 0x2f || c == 0x2d || c == 0x5f; }
inline bool isTokSep(uint8_t c) { return c == 0x2d || c == 0x5f; }

struct Run { size_t s, e; size_t cls; };

// ---- TOKPACK forward (tokPlan + tokpackForward) ------------------------------------------
inline std::vector<Run> tokPlan(const uint8_t* t, size_t n, size_t minLen) {
    const TokIdx& X = tokIdx();
    std::vector<Run> runs;
    auto wordSeg = [&](size_t a, size_t b) {
        if (b < a + 1 || b - a > 12) return false;
        for (size_t k = a; k < b; ++k) if (!isLetter(t[k])) return false;
        return true;
    };
    bool inS = false;
    for (size_t i = 0; i < n; ++i) {
        const uint8_t c = t[i];
        if (!inS) { if (c == QUOTE) inS = true; continue; }
        if (c == BSLASH) { i += (i + 1 < n && t[i + 1] == 0x75) ? 5 : 1; continue; }
        if (c == QUOTE) { inS = false; continue; }
        if (!isTokChar(c)) continue;
        size_t j = i;
        while (j < n && isTokChar(t[j])) ++j;
        size_t s0 = i, e0 = j;
        for (;;) { size_t k = s0; while (k < e0 && !isTokSep(t[k])) ++k; if (k < e0 && wordSeg(s0, k)) s0 = k + 1; else break; }
        for (;;) {
            // JS: k = e0 - 1; while (k >= s0 && !isTokSep(t[k])) k--; (signed index)
            int64_t k = static_cast<int64_t>(e0) - 1;
            while (k >= static_cast<int64_t>(s0) && !isTokSep(t[static_cast<size_t>(k)])) --k;
            if (k >= static_cast<int64_t>(s0) && wordSeg(static_cast<size_t>(k) + 1, e0)) e0 = static_cast<size_t>(k); else break;
        }
        if (e0 >= s0 && e0 - s0 >= minLen) {
            bool dig = false, let = false;
            for (size_t k = s0; k < e0; ++k) { if (isDigit(t[k])) dig = true; else if (isLetter(t[k])) let = true; }
            if (dig && let) {
                int64_t best = -1;
                for (size_t a = 0; a < TOK_CLASSES; ++a) {
                    bool ok = true;
                    for (size_t k = s0; k < e0 && ok; ++k) if (X.m[a][t[k]] < 0) ok = false;
                    if (ok && (best < 0 || X.len[a] < X.len[static_cast<size_t>(best)])) best = static_cast<int64_t>(a);
                }
                if (best >= 0) runs.push_back(Run{s0, e0, static_cast<size_t>(best)});
            }
        }
        i = j - 1;
    }
    return runs;
}

inline void emitLiteral(Bytes& out, UniformRangeEncoder& rc, const uint8_t* t, const Run& r) {
    const TokIdx& X = tokIdx();
    out.push_back(TOK); out.push_back(static_cast<uint8_t>(0x61 + r.cls));
    putDecimal(out, r.e - r.s);
    out.push_back(TOK);
    const uint32_t total = static_cast<uint32_t>(X.len[r.cls]);
    for (size_t k = r.s; k < r.e; ++k) rc.encode(static_cast<uint32_t>(X.m[r.cls][t[k]]), total);
}

struct TokResult { Bytes tp; Bytes side; size_t runs = 0; size_t refs = 0; };

inline TokResult tokpackForward(const uint8_t* t, size_t n, size_t minLen) {
    TokResult R;
    const std::vector<Run> runs = tokPlan(t, n, minLen);
    UniformRangeEncoder rc;
    size_t last = 0;
    for (const Run& r : runs) {
        R.tp.insert(R.tp.end(), t + last, t + r.s);
        emitLiteral(R.tp, rc, t, r);
        last = r.e;
    }
    R.tp.insert(R.tp.end(), t + last, t + n);
    R.side = rc.finish();
    R.runs = runs.size();
    return R;
}

// ---- TOKREF forward (tokrefPlan + tokrefForward) -----------------------------------------
inline std::vector<Run> tokrefPlan(const uint8_t* t, size_t n, size_t minLen, double th, size_t maxM, size_t N) {
    const TokIdx& X = tokIdx();
    std::vector<std::pair<size_t, size_t>> uruns;
    bool inS = false;
    for (size_t i = 0; i < n; ++i) {
        const uint8_t c = t[i];
        if (!inS) { if (c == QUOTE) inS = true; continue; }
        if (c == BSLASH) { i += (i + 1 < n && t[i + 1] == 0x75) ? 5 : 1; continue; }
        if (c == QUOTE) { inS = false; continue; }
        if (!isTokChar(c)) continue;
        size_t j = i;
        while (j < n && isTokChar(t[j])) ++j;
        if (j - i >= minLen) uruns.emplace_back(i, j);
        i = j - 1;
    }
    // N-gram occurrence counts over every token-character position (JS: Math.imul(h, FNV) ^ byte).
    std::unordered_map<uint32_t, uint32_t> cnt;
    std::vector<uint32_t> hashAt(n, 0);
    for (const auto& u : uruns)
        for (size_t k = u.first; k + N <= u.second; ++k) {
            uint32_t h = 0;
            for (size_t q = 0; q < N; ++q) h = (h * 0x01000193u) ^ t[k + q];
            hashAt[k] = h;
            cnt[h]++;
        }
    std::vector<Run> cands;
    for (const auto& u : uruns)
        for (size_t a = 0; a < TOK_CLASSES; ++a) {
            size_t k = u.first;
            while (k < u.second) {
                if (X.m[a][t[k]] < 0) { ++k; continue; }
                size_t j = k;
                while (j < u.second && X.m[a][t[j]] >= 0) ++j;
                if (j - k >= minLen) {
                    bool dig = false, let = false;
                    for (size_t q = k; q < j; ++q) { if (isDigit(t[q])) dig = true; else if (isLetter(t[q])) let = true; }
                    if (dig && let) cands.push_back(Run{k, j, a});
                }
                k = j;
            }
        }
    // JS Array.prototype.sort is stable: longest first, then smaller radix, then position.
    std::stable_sort(cands.begin(), cands.end(), [&](const Run& x, const Run& y) {
        const size_t lx = x.e - x.s, ly = y.e - y.s;
        if (lx != ly) return lx > ly;
        if (X.len[x.cls] != X.len[y.cls]) return X.len[x.cls] < X.len[y.cls];
        return x.s < y.s;
    });
    std::vector<uint8_t> taken(n, 0);
    std::vector<Run> acc;
    for (const Run& c : cands) {
        bool ov = false;
        for (size_t q = c.s; q < c.e; ++q) if (taken[q]) { ov = true; break; }
        if (ov) continue;
        size_t u = 0, tot = 0;
        for (size_t q = c.s; q + N <= c.e; ++q) { tot++; if (cnt[hashAt[q]] <= maxM) u++; }
        if (tot == 0 || static_cast<double>(u) / static_cast<double>(tot) < th) continue;
        std::fill(taken.begin() + static_cast<std::ptrdiff_t>(c.s), taken.begin() + static_cast<std::ptrdiff_t>(c.e), 1);
        acc.push_back(c);
    }
    std::sort(acc.begin(), acc.end(), [](const Run& x, const Run& y) { return x.s < y.s; });
    return acc;
}

inline TokResult tokrefForward(const uint8_t* t, size_t n, size_t minLen) {
    TokResult R;
    const std::vector<Run> runs = tokrefPlan(t, n, minLen, TOKREF_TH, TOKREF_MAX_M, TOKREF_NGRAM);
    UniformRangeEncoder rc;
    std::unordered_map<std::string, size_t> full;                       // token -> latest history index
    std::unordered_map<std::string, std::pair<size_t, size_t>> suf;     // suffix -> (history index, offset)
    size_t last = 0, hist = 0, lits = 0;
    for (const Run& r : runs) {
        R.tp.insert(R.tp.end(), t + last, t + r.s);
        const std::string str(reinterpret_cast<const char*>(t + r.s), r.e - r.s);
        const auto f = full.find(str);
        const auto sf = f == full.end() ? suf.find(str) : suf.end();
        if (f != full.end()) {
            R.tp.push_back(TOK); R.tp.push_back('r'); putDecimal(R.tp, hist - f->second); R.tp.push_back(TOK);
            R.refs++;
        } else if (sf != suf.end()) {
            R.tp.push_back(TOK); R.tp.push_back('r'); putDecimal(R.tp, hist - sf->second.first);
            R.tp.push_back('+'); putDecimal(R.tp, sf->second.second); R.tp.push_back(TOK);
            R.refs++;
        } else {
            emitLiteral(R.tp, rc, t, r);
            lits++;
        }
        full[str] = hist;
        for (size_t o = 1; o <= TOKREF_MAX_OFF && o <= str.size() && str.size() - o >= minLen; ++o) suf[str.substr(o)] = {hist, o};
        hist++;
        last = r.e;
    }
    R.tp.insert(R.tp.end(), t + last, t + n);
    if (lits) R.side = rc.finish();
    R.runs = runs.size();
    return R;
}

// ---- INTLANE forward (bit 5, spec §4.5; intlaneForward in src/json-struct-ppmd.ts) -----------
struct LaneArr { int mode; std::vector<int16_t> vals; };

/** Parse a canonical small-int array at t[i] == '['; false if not eligible (then `end`/`vals` unused). */
inline bool intArrayAt(const uint8_t* t, size_t n, size_t i, size_t& end, std::vector<int16_t>& vals) {
    vals.clear();
    size_t j = i + 1;
    for (;;) {
        const bool neg = j < n && t[j] == 0x2d; if (neg) ++j;
        if (j >= n || !isDigit(t[j])) return false;
        int v = 0;
        if (t[j] == 0x30) { ++j; if (j < n && isDigit(t[j])) return false; if (neg) return false; }
        else { int k = 0; while (j < n && isDigit(t[j])) { if (++k > 3) return false; v = v * 10 + (t[j++] - 0x30); } }
        if (neg) v = -v;
        if (v < -128 || v > 255) return false;
        vals.push_back(static_cast<int16_t>(v));
        if (vals.size() > IL_MAX) return false;
        if (j < n && t[j] == COMMA) { ++j; continue; }
        if (j < n && t[j] == RBRACK) break;
        return false;
    }
    if (vals.size() < IL_MIN) return false;
    bool i8 = true, u8 = true;
    for (int16_t v : vals) { if (v > 127) i8 = false; if (v < 0) u8 = false; }
    if (!i8 && !u8) return false;
    end = j + 1;
    return true;
}

inline bool signbitsOk(const LaneArr* prev, const std::vector<int16_t>& vals) {
    if (!prev || prev->mode != IL_INT8 || prev->vals.size() != vals.size() * 8) return false;
    for (size_t i = 0; i < vals.size(); ++i) {
        const int x = vals[i]; if (x < 0 || x > 255) return false;
        for (int b = 0; b < 8; ++b) {
            const int16_t q = prev->vals[i * 8 + static_cast<size_t>(b)];
            const int bit = (x >> (7 - b)) & 1;
            if (q != -1 && bit != (q >= 0 ? 1 : 0)) return false;
        }
    }
    return true;
}

/** Code `arrays` into a lane region (intlaneEncodeArrays). */
inline Bytes intlaneEncodeArrays(const std::vector<LaneArr>& arrays) {
    std::vector<uint16_t> probs(IL_NCTX, boom::micro::PROB_INIT);
    boom::micro::RangeEncoder io(probs);
    for (size_t a = 0; a < arrays.size(); ++a) {
        const LaneArr& A = arrays[a];
        boom::micro::codeTree(io, IL_MODE, 2, A.mode);
        if (A.mode == IL_SIGNBITS) {
            if (a == 0) continue;
            const std::vector<int16_t>& pv = arrays[a - 1].vals;
            for (size_t i = 0; i < A.vals.size(); ++i)
                for (int b = 0; b < 8; ++b)
                    if (pv[i * 8 + static_cast<size_t>(b)] == -1) io.bit(IL_RES, (A.vals[i] >> (7 - b)) & 1);
        } else {
            boom::micro::codeTree(io, IL_LEN, 16, static_cast<int>(A.vals.size()) - 1);
            const uint32_t base = A.mode == IL_INT8 ? IL_I8 : IL_U8;
            for (int16_t v : A.vals) boom::micro::codeTree(io, base, 8, v & 255);
        }
    }
    return io.finish();
}

struct LaneResult { Bytes text; Bytes lane; size_t count = 0; size_t values = 0; };

/** Cut eligible arrays out of `t` (outside strings) into a lane. count == 0: nothing eligible. */
inline LaneResult intlaneForward(const uint8_t* t, size_t n) {
    LaneResult R;
    std::vector<LaneArr> arrays;
    std::vector<int16_t> vals;
    bool inStr = false;
    R.text.reserve(n);
    for (size_t i = 0; i < n; ++i) {
        const uint8_t c = t[i];
        if (inStr) {
            R.text.push_back(c);
            if (c == BSLASH) { if (i + 1 < n) R.text.push_back(t[++i]); }
            else if (c == QUOTE) inStr = false;
            continue;
        }
        if (c == QUOTE) { inStr = true; R.text.push_back(c); continue; }
        size_t end = 0;
        if (c == LBRACK && intArrayAt(t, n, i, end, vals)) {
            const LaneArr* prev = arrays.empty() ? nullptr : &arrays.back();
            bool i8 = true; for (int16_t v : vals) if (v > 127) { i8 = false; break; }
            const int mode = signbitsOk(prev, vals) ? IL_SIGNBITS : (i8 ? IL_INT8 : IL_UINT8);
            R.values += vals.size();
            arrays.push_back(LaneArr{mode, vals});
            R.text.push_back(LBRACK); R.text.push_back(0); R.text.push_back(RBRACK);
            i = end - 1;
            continue;
        }
        R.text.push_back(c);
    }
    R.count = arrays.size();
    if (R.count) R.lane = intlaneEncodeArrays(arrays);
    return R;
}

/** Values INTLANE would cut out (0 = the input has no eligible array). */
inline size_t intlaneValues(const uint8_t* t, size_t n) {
    size_t v = 0; bool inStr = false; std::vector<int16_t> vals;
    for (size_t i = 0; i < n; ++i) {
        const uint8_t c = t[i];
        if (inStr) { if (c == BSLASH) ++i; else if (c == QUOTE) inStr = false; continue; }
        if (c == QUOTE) { inStr = true; continue; }
        size_t end = 0;
        if (c == LBRACK && intArrayAt(t, n, i, end, vals)) { v += vals.size(); i = end - 1; }
    }
    return v;
}

/** The default tournament: the 10 base chains, then (only when the input carries an eligible
 *  integer array) every base chain | INTLANE, appended in the same order (JS jsonStructPpmdBest). */
inline std::vector<uint8_t> defaultChains(const uint8_t* t, size_t n) {
    std::vector<uint8_t> c(TOURNAMENT_CHAINS, TOURNAMENT_CHAINS + sizeof(TOURNAMENT_CHAINS));
    if (intlaneValues(t, n) > 0) for (uint8_t x : TOURNAMENT_CHAINS) c.push_back(static_cast<uint8_t>(x | T_INTLANE));
    return c;
}

// ---- transform chain (jspForward) ---------------------------------------------------------
struct Forward { Bytes inter; size_t skelLen = 0; Bytes side; size_t tokRuns = 0; Bytes lane; size_t laneCount = 0; size_t laneValues = 0; };

// tokMinLen == 0 means "undefined" (the JS default per transform).
inline int forward(const uint8_t* t, size_t n, uint8_t tr, size_t tokMinLen, Forward& F) {
    BOOM_JSP_TRY(checkTransforms(tr));
    Bytes t1;
    if (tr & T_INTLANE) {                     // INTLANE runs FIRST, on the original bytes
        LaneResult L = intlaneForward(t, n);
        if (!L.count) return ERR;             // JS throws: no eligible integer array
        t1.swap(L.text); F.lane.swap(L.lane); F.laneCount = L.count; F.laneValues = L.values;
        t = t1.data(); n = t1.size();
    }
    Bytes x(t, t + n);
    if (tr & T_TOKPACK) {
        TokResult r = tokpackForward(t, n, tokMinLen ? tokMinLen : TOK_MIN_LEN);
        x.swap(r.tp); F.side.swap(r.side); F.tokRuns = r.runs;
    }
    Bytes d = (tr & T_DEDUP) ? dedupForward(x.data(), x.size()) : x;
    if (tr & T_TOKREF) {
        TokResult r = tokrefForward(d.data(), d.size(), tokMinLen ? tokMinLen : TOKREF_MIN_LEN);
        d.swap(r.tp); F.side.swap(r.side); F.tokRuns = r.runs;
    }
    if (tr & T_SPLIT_STR) return splitForward(d.data(), d.size(), (tr & T_SPLIT_NUM) != 0, F.inter, F.skelLen);
    F.inter.swap(d);
    F.skelLen = 0;
    return OK;
}

// ---- frame (jsonStructPpmdEncode) --------------------------------------------------------
// Returns OK, NOT_FORMAT (-2: input not eligible), LIMIT (-3: not emittable under the decoder's
// amplification budget) or ERR (-1: self-check / coder failure). Does NOT decode the frame:
// encodeBest() does that once, for the winner.
inline int encodeFrame(const uint8_t* t, size_t n, uint8_t tr, uint32_t dictId, const uint8_t* dict, size_t dictLen,
                       size_t tokMinLen, Bytes& frame, bool checkEligible = true) {
    if (n == 0) return NOT_FORMAT;
    if (checkEligible && !eligible(t, n)) return NOT_FORMAT;
    if (tokMinLen && tokMinLen < 6) return ERR;          // a marker must be shorter than its run
    Forward F;
    BOOM_JSP_TRY(forward(t, n, tr, tokMinLen, F));
    // Encoder self-check: the transform inverse must be exact (JS jspReconstruct, budget unbounded).
    {
        Header h;
        h.transforms = tr; h.origLen = n; h.interLen = F.inter.size(); h.skelLen = F.skelLen;
        h.sideLen = F.side.size(); h.side = F.side.data(); h.crc = crc32(t, n);
        h.laneCount = F.laneCount; h.laneLen = F.lane.size(); h.lane = F.lane.data();
        std::vector<uint8_t> back;
        if (reconstruct(F.inter.data(), F.inter.size(), h, SIZE_MAX, back) != OK) return ERR;
        if (back.size() != n || std::memcmp(back.data(), t, n) != 0) return ERR;
    }
    // through the cached snapshot (ppmd_dict_snapshot_cache.hpp), charged + enforced by the primed-model
    // budget (ffi 13900); byte-identical to ppmd7_encode_primed. Refused by the cap: LIMIT (the candidate is skipped).
    std::vector<uint8_t> P;
    {
        const int e = boom::ppmdcache::encodePrimed(PPMD_ORDER, PPMD_MEM, dict, dictLen, F.inter.data(), F.inter.size(), P);
        if (e != 0) return e == -3 ? LIMIT : ERR;
    }
    const uint8_t* pay = P.data(); const size_t payLen = P.size();
    const size_t body = payLen + F.side.size() + F.lane.size();
    const size_t w = budgetFor(body);
    if (n > w || F.inter.size() > w) return LIMIT;
    // Primed-payload floor (ffi 13200; the 0x27/0x28 rule): never emit a dict-primed frame under 8 B of payload.
    if (dictId != 0 && payLen < 8) return LIMIT;
    if ((tr & T_INTLANE) && F.laneValues > valueBudgetFor(body)) return LIMIT;
    frame.clear();
    frame.reserve(32 + F.side.size() + F.lane.size() + payLen);
    const uint8_t head[8] = {0x42, 0x4F, 0x4F, 0x4D, 0x02, FLAG, LAYOUT_V1, tr};
    frame.insert(frame.end(), head, head + 8);
    putVarint(frame, dictId);
    putVarint(frame, n);
    putVarint(frame, F.inter.size());
    if (tr & T_SPLIT_STR) putVarint(frame, F.skelLen);
    if (tr & (T_TOKPACK | T_TOKREF)) putVarint(frame, F.side.size());
    if (tr & T_INTLANE) { putVarint(frame, F.laneCount); putVarint(frame, F.lane.size()); }
    const uint32_t crc = crc32(t, n);
    for (int k = 0; k < 4; ++k) frame.push_back(static_cast<uint8_t>(crc >> (8 * k)));
    frame.insert(frame.end(), F.side.begin(), F.side.end());
    frame.insert(frame.end(), F.lane.begin(), F.lane.end());
    frame.insert(frame.end(), pay, pay + payLen);
    return OK;
}

// Decode a finished frame with the real decoder path (parse, W, PPMd, inverse chain, CRC) and
// compare it with the input. The decode-before-emit gate.
inline bool decodesBack(const Bytes& frame, const uint8_t* dict, size_t dictLen, const uint8_t* t, size_t n) {
    Header h;
    if (parseHeader(frame.data(), frame.size(), h) != OK) return false;
    const size_t payLen = frame.size() - h.payloadOffset;
    if (payLen < 5 || h.origLen == 0 || h.interLen == 0) return false;
    if (h.dictId != 0 && payLen < 8) return false;   // primed-payload floor, as the decoder
    const size_t body = bodyBytes(h, frame.size());
    const size_t W = budgetFor(body), V = valueBudgetFor(body);
    if (h.origLen > W || h.interLen > W || h.skelLen > h.interLen) return false;
    if (checkLaneBudget(h, V) != OK) return false;
    std::vector<uint8_t> inter;
    if (boom::ppmdcache::decodePrimed(PPMD_ORDER, PPMD_MEM, dict, dictLen, frame.data() + h.payloadOffset, payLen,
                                      static_cast<size_t>(h.interLen), inter) != 0) return false;
    std::vector<uint8_t> back;
    const int r = reconstruct(inter.data(), inter.size(), h, W, back, V);
    return r == OK && back.size() == n && std::memcmp(back.data(), t, n) == 0;
}

struct Dict { uint32_t id; const uint8_t* bytes; size_t len; };
struct BestInfo { uint8_t transforms = 0; uint32_t dictId = 0; size_t tokMinLen = 0; };

// jsonStructPpmdBest: every (chain, tokMinLen for TOKPACK chains, dictId) candidate, iteration
// order chain -> tokMinLen -> dict, the FIRST strictly smallest frame wins. A TOKPACK threshold
// is tried only if it packs at least one run and selects a run set (runs, tp length) no earlier
// threshold selected. Returns OK, NOT_FORMAT (ineligible), or ERR (no candidate / the winner
// failed decode-before-emit).
inline int encodeBest(const uint8_t* t, size_t n, const uint8_t* chains, size_t nChains, const Dict* dicts,
                      size_t nDicts, const size_t* tokMinLens, size_t nTok, Bytes& frame, BestInfo* info = nullptr) {
    if (n == 0 || !eligible(t, n)) return NOT_FORMAT;
    std::vector<size_t> tokLens;
    std::vector<std::pair<size_t, size_t>> seen;
    for (size_t k = 0; k < nTok; ++k) {
        if (tokMinLens[k] < 6) continue;   // JS throws inside the tournament's try -> skipped
        const TokResult r = tokpackForward(t, n, tokMinLens[k]);
        const std::pair<size_t, size_t> key{r.runs, r.tp.size()};
        if (r.runs > 0 && std::find(seen.begin(), seen.end(), key) == seen.end()) { seen.push_back(key); tokLens.push_back(tokMinLens[k]); }
    }
    bool have = false;
    BestInfo bi;
    const Dict* bestDict = nullptr;
    Bytes f;
    for (size_t c = 0; c < nChains; ++c) {
        const uint8_t tr = chains[c];
        const std::vector<size_t> ms = (tr & T_TOKPACK) ? tokLens : std::vector<size_t>{0};
        for (size_t m : ms)
            for (size_t di = 0; di < nDicts; ++di) {
                if (encodeFrame(t, n, tr, dicts[di].id, dicts[di].bytes, dicts[di].len, m, f, false) != OK) continue;
                if (!have || f.size() < frame.size()) {
                    frame.swap(f); have = true; bestDict = &dicts[di];
                    bi.transforms = tr; bi.dictId = dicts[di].id; bi.tokMinLen = m;
                }
            }
    }
    if (!have) return ERR;
    if (!decodesBack(frame, bestDict->bytes, bestDict->len, t, n)) return ERR;   // decode-before-emit
    if (info) *info = bi;
    return OK;
}

}}}  // namespace boom::jsp::enc

#endif  // BOOM_JSON_STRUCT_PPMD_ENCODE_HPP
