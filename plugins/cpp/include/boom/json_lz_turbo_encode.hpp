// JSON LZ Turbo (flag 0x16) ENCODER - header-only C++ port of the DIRECT modes of
// src/json-lz-turbo.ts jsonLZTurboEncode().
//
// WHY THIS EXISTS. The SCOPE RULE makes 0x16 encode-required in all 16 languages, and
// until 2026-11-16 the only encoder was JavaScript, so the per-format interop matrix
// (pact/docker-matrix-test.js, format json_lz_turbo) had 15 SKIPPED encode rows. This
// header is linked into libboom_lz as boom_json_lz_turbo_encode(), so every FFI language
// (and the cpp image) inherits a 0x16 encoder through one implementation, exactly as
// BOOM Micro and the Quantum 0x51 baseline are shared.
//
// WHAT IT EMITS. The two DIRECT sub-modes, which are the ones the reference encoder
// itself picks on most real JSON (wire byte 0x76 on 15 of 18 real 2-8 KB bodies, 0x56
// on the other 3 - CLAUDE.md "BYTE 5 IS NOT 0x16 ON REAL DATA"):
//   0x60  direct, no patterns    -> inner Text LZ of the minified text
//   0x40  direct, value patterns -> inner Text LZ of applyValuePatterns(minified)
// Both are decoded by every 0x16 decoder in the fleet (they are the baseline sub-modes,
// ported everywhere before columnar / string-extraction). The structural sub-modes
// (columnar 0x00, string-extraction 0x80, numeric 0xA0/0xC0, static 0x20/0xE0) are NOT
// emitted: they are JS-exact re-serialisations, and columnar/0x80 frames are not
// decodable by every implementation. So this encoder is NOT byte-identical to the JS
// reference (like boom_css_micro_encode) and makes no size promise against it; it is a
// correct, interoperable 0x16 producer.
//
// CONTRACT (same as JS, CLAUDE.md "TURBO DROPPED NULL-VALUED KEYS - FIXED"): Turbo is a
// MINIFYING codec. decode(encode(x)) == x with insignificant whitespace removed, every
// token verbatim (lexical minify, never a parse-and-reserialise, so `-0`, `1.0`, escape
// spellings and key order survive). Input that is not strict JSON is carried verbatim.
// ENFORCED, not hoped for: every candidate is decoded with the C++ decoder before it may
// win, and one that does not reproduce the minified text exactly is discarded. 0x60 is a
// plain Text LZ round trip, so a verified candidate always exists for any input the
// inner Text LZ can carry.
//
// OUTER LENGTH. The frame's varint at offset 6 is the source length in UTF-16 UNITS
// (the JS encoder writes `json.length`), not bytes. Decoders use it only as a
// cross-check (inner declared <= 4 x outer) and as the empty-document sentinel, so it is
// computed here from the UTF-8 input the way a UTF-16 decoder would count it.
#ifndef BOOM_JSON_LZ_TURBO_ENCODE_HPP
#define BOOM_JSON_LZ_TURBO_ENCODE_HPP

#include <cstdint>
#include <cstddef>
#include <string>
#include <vector>
#include "boom/boom_lz.hpp"
#include "boom/json_lz_turbo.hpp"

namespace boom {
namespace json_turbo {

namespace enc_detail {

// Strict RFC 8259 validator over UTF-8 bytes (structure only; string contents are not
// UTF-8-validated, matching the byte-oriented inner Text LZ). Depth-bounded iteratively
// by an explicit counter so hostile nesting cannot overflow the stack.
struct Validator {
    const uint8_t* p; size_t n; size_t i = 0;
    static constexpr int MAX_DEPTH = 512;
    void ws() { while (i < n && (p[i] == 0x20 || p[i] == 0x09 || p[i] == 0x0A || p[i] == 0x0D)) ++i; }
    bool lit(const char* s) {
        size_t k = 0; while (s[k]) { if (i + k >= n || p[i + k] != static_cast<uint8_t>(s[k])) return false; ++k; }
        i += k; return true;
    }
    bool str() {
        if (i >= n || p[i] != '"') return false;
        ++i;
        while (i < n) {
            uint8_t c = p[i];
            if (c == '"') { ++i; return true; }
            if (c < 0x20) return false;
            if (c == '\\') {
                if (++i >= n) return false;
                uint8_t e = p[i];
                if (e == 'u') {
                    for (int k = 1; k <= 4; ++k) {
                        if (i + k >= n) return false;
                        uint8_t h = p[i + k];
                        bool hex = (h >= '0' && h <= '9') || (h >= 'a' && h <= 'f') || (h >= 'A' && h <= 'F');
                        if (!hex) return false;
                    }
                    i += 5;
                    continue;
                }
                if (e != '"' && e != '\\' && e != '/' && e != 'b' && e != 'f' && e != 'n' && e != 'r' && e != 't') return false;
                ++i;
                continue;
            }
            ++i;
        }
        return false;
    }
    bool num() {
        size_t s = i;
        if (i < n && p[i] == '-') ++i;
        if (i >= n) return false;
        if (p[i] == '0') ++i;
        else if (p[i] >= '1' && p[i] <= '9') { while (i < n && p[i] >= '0' && p[i] <= '9') ++i; }
        else return false;
        if (i < n && p[i] == '.') { ++i; size_t d = i; while (i < n && p[i] >= '0' && p[i] <= '9') ++i; if (i == d) return false; }
        if (i < n && (p[i] == 'e' || p[i] == 'E')) {
            ++i; if (i < n && (p[i] == '+' || p[i] == '-')) ++i;
            size_t d = i; while (i < n && p[i] >= '0' && p[i] <= '9') ++i; if (i == d) return false;
        }
        return i > s;
    }
    // Iterative value parser: a stack of container kinds ('{' / '[') with a state flag.
    bool value() {
        std::vector<uint8_t> stack;
        for (;;) {
            ws();
            if (i >= n) return false;
            uint8_t c = p[i];
            bool scalarDone = false;
            if (c == '{' || c == '[') {
                if (static_cast<int>(stack.size()) >= MAX_DEPTH) return false;
                ++i; ws();
                if (i < n && p[i] == (c == '{' ? '}' : ']')) { ++i; scalarDone = true; }
                else {
                    stack.push_back(c);
                    if (c == '{') { if (!str()) return false; ws(); if (i >= n || p[i] != ':') return false; ++i; }
                    continue;
                }
            } else if (c == '"') { if (!str()) return false; scalarDone = true; }
            else if (c == 't') { if (!lit("true")) return false; scalarDone = true; }
            else if (c == 'f') { if (!lit("false")) return false; scalarDone = true; }
            else if (c == 'n') { if (!lit("null")) return false; scalarDone = true; }
            else { if (!num()) return false; scalarDone = true; }
            // after a complete value: close containers / take the next element
            while (scalarDone) {
                if (stack.empty()) return true;
                ws();
                if (i >= n) return false;
                uint8_t top = stack.back();
                if (p[i] == ',') {
                    ++i;
                    if (top == '{') { ws(); if (!str()) return false; ws(); if (i >= n || p[i] != ':') return false; ++i; }
                    scalarDone = false;
                } else if (p[i] == (top == '{' ? '}' : ']')) {
                    ++i; stack.pop_back();
                } else return false;
            }
        }
    }
    bool document() { ws(); if (!value()) return false; ws(); return i == n; }
};

inline bool isStrictJson(const std::string& s) {
    Validator v{reinterpret_cast<const uint8_t*>(s.data()), s.size()};
    return v.document();
}

// Byte-for-byte port of lexicalMinify(): drop JSON whitespace outside string literals,
// copy everything else verbatim (honouring backslash escapes inside strings).
inline std::string lexicalMinify(const std::string& json) {
    std::string out;
    out.reserve(json.size());
    const size_t n = json.size();
    size_t i = 0;
    while (i < n) {
        char c = json[i];
        if (c == '"') {
            size_t start = i++;
            while (i < n) {
                char d = json[i];
                if (d == '\\') i += 2;
                else if (d == '"') { ++i; break; }
                else ++i;
            }
            if (i > n) i = n;
            out.append(json, start, i - start);
        } else if (c == ' ' || c == '\t' || c == '\n' || c == '\r') {
            ++i;
        } else {
            out.push_back(c);
            ++i;
        }
    }
    return out;
}

// Port of applyValuePatterns(): replace each pattern with its 1-byte marker, in index
// order (the decoder restores in reverse index order).
inline std::string applyValuePatterns(const std::string& text) {
    const auto& pats = valuePatterns();
    std::string result = text;
    for (size_t k = 0; k < pats.size(); ++k)
        result = replaceAll(result, pats[k], std::string(1, markerChar(static_cast<int>(k))));
    return result;
}

// UTF-16 length of a UTF-8 byte string, as JS `string.length` would report it after a
// UTF-8 decode: 1 unit per code point below U+10000, 2 above. A malformed byte counts
// as 1 unit (a decoder emits U+FFFD for it), so the value never under-counts.
inline uint64_t utf16Length(const std::string& s) {
    uint64_t units = 0;
    const size_t n = s.size();
    size_t i = 0;
    while (i < n) {
        uint8_t b = static_cast<uint8_t>(s[i]);
        size_t len = b < 0x80 ? 1 : (b >> 5) == 0x6 ? 2 : (b >> 4) == 0xE ? 3 : (b >> 3) == 0x1E ? 4 : 0;
        bool ok = len != 0 && i + len <= n;
        for (size_t k = 1; ok && k < len; ++k) ok = (static_cast<uint8_t>(s[i + k]) & 0xC0) == 0x80;
        if (!ok) { ++units; ++i; continue; }
        units += (len == 4) ? 2 : 1;
        i += len;
    }
    return units;
}

inline std::vector<uint8_t> frame(uint64_t originalLength, const std::vector<uint8_t>& payload, uint8_t modeFlag) {
    std::vector<uint8_t> out = {0x42, 0x4F, 0x4F, 0x4D, 0x02, static_cast<uint8_t>(FLAG_JSON_LZ_TURBO | modeFlag)};
    uint64_t v = originalLength;
    while (v >= 0x80) { out.push_back(static_cast<uint8_t>((v & 0x7F) | 0x80)); v >>= 7; }
    out.push_back(static_cast<uint8_t>(v));
    out.insert(out.end(), payload.begin(), payload.end());
    return out;
}

} // namespace enc_detail

/**
 * Encode JSON text as a JSON LZ Turbo (0x16) frame using the direct sub-modes.
 * Tries {0x40 patterns, 0x60 plain} at `quality` and at 11 (like the reference, which
 * always also tries Q11), keeps the smallest candidate that the C++ decoder turns back
 * into the minified text exactly. Throws std::runtime_error only if no candidate
 * verifies, which would be a Text LZ defect, never a silent misread.
 */
inline std::vector<uint8_t> encode(const std::string& json, int quality = 11) {
    using namespace enc_detail;
    if (json.empty()) return {0x42, 0x4F, 0x4F, 0x4D, 0x02, static_cast<uint8_t>(FLAG_JSON_LZ_TURBO), 0x00};
    if (quality < 1) quality = 1;
    if (quality > 11) quality = 11;

    const std::string minified = isStrictJson(json) ? lexicalMinify(json) : json;
    const uint64_t originalLength = utf16Length(json);
    const std::string withPatterns = applyValuePatterns(minified);

    std::vector<uint8_t> best;
    auto consider = [&](const std::string& payloadText, uint8_t mode, int q) {
        std::vector<uint8_t> f = frame(originalLength, boom::lz::textEncode(payloadText, q), mode);
        if (!best.empty() && f.size() >= best.size()) return;
        try {
            if (decode(f) == minified) best = std::move(f);
        } catch (...) {
            // a candidate the decoder refuses never wins
        }
    };
    std::vector<int> qualities = {11};
    if (quality < 11) qualities.insert(qualities.begin(), quality);
    for (int q : qualities) {
        consider(withPatterns, 0x40, q);
        consider(minified, 0x60, q);
    }
    if (best.empty()) throw std::runtime_error("turbo encode: no candidate round-trips");
    return best;
}

} // namespace json_turbo
} // namespace boom

#endif // BOOM_JSON_LZ_TURBO_ENCODE_HPP
