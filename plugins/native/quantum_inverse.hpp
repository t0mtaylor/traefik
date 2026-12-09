/**
 * Quantum strategy-marker INVERSION (header-only).
 *
 * WHERE THIS FILE LIVES, AND WHY IT IS NOT IN plugins/cpp/include/boom/
 * ---------------------------------------------------------------------
 * The sync workflow copies plugins/cpp/include/boom wholesale into the PUBLIC
 * boom-format repo (.github/workflows/_sync-boom-format.yml: `cp -r
 * source/plugins/cpp/include/boom boom-format/cpp/include/`), so a header there is
 * published as SOURCE. Every strategy name below is `public: false` in the registry and
 * several are exactly what CLAUDE.md's leak check greps for. This file therefore lives
 * in plugins/native/ beside bcn_shuffle.hpp, which is private for the same reason: this
 * directory's source stays private and is distributed only as the compiled
 * libboom_lz.{so,dylib}. That is the shape CLAUDE.md describes for Quantum - the
 * compiled decoder ships as machine code, the source does not ship at all. Do not move
 * it into plugins/cpp/include/.
 *
 * WHY THIS FILE EXISTS
 * --------------------
 * CLAUDE.md's SCOPE RULE makes Quantum flags 0x25 / 0x26 decode-required in all 16
 * implementations. Eleven of them (go, java, java-openj9, kotlin, dotnet, swift, julia,
 * ruby, ruby-ext, php, php-ext) have no Quantum code of their own: they reach it through
 * libboom_lz's FFI, exactly as they reached BOOM Micro. Until now that FFI inverted ONE
 * strategy marker (0x51, raw + zstd) and refused every other with -2, so eleven
 * languages could read only the simplest payload the format allows.
 *
 * This header ports the INVERSE transforms. It is a DECODER. The encoder source stays
 * in the private sibling repo (`feedback_quantum_private` restricts the encoder SOURCE,
 * not decode capability) and nothing here can compress.
 *
 * AUTHORITY FOR THE NUMBERING is docs/plans/quantum-marker-registry.json, which is
 * generated-checked against the shipping encoder's own enums. The prose spec DRIFTS
 * (it disagreed on 0x03, 0x09 and 0x0A); a decoder built from it would invert the wrong
 * transform and corrupt silently. Do not "fix" a constant here against a doc table.
 *
 * THE MARKER BYTE is at offset 6, immediately after the 6-byte BOOM envelope.
 * `0x10` is a WHOLE byte and must be tested BEFORE the nibble split; everything else is
 * high nibble = strategy, low nibble = compressor. Compressor 0x00 is reserved and must
 * never be assigned - that absence is the only reason 0x10 is unambiguous.
 *
 * THERE IS NO INTEGRITY CHECK IN THIS FORMAT, so the validation below is the only thing
 * between a corrupted frame and silently wrong data. Measured 2026-11-09 on the
 * committed fixtures: the zstd content-checksum flag is CLEAR on all of them, and of 81
 * single-byte flips in one real frame, 57 were refused and 24 DECODED TO WRONG OUTPUT
 * WITH NO ERROR. Nothing downstream will catch that. Prefer Corrupt over output that
 * merely looks plausible, and never widen a bound to make a frame decode.
 *
 * FAIL-CLOSED IS THE CONTRACT. Anything this file does not invert returns Unsupported
 * and writes nothing. It never emits partial or guessed output. These bytes are
 * attacker-influenced: libboom_lz ships publicly through boom-format releases and every
 * server and proxy module calls it on untrusted network bodies. Every length and index
 * is validated BEFORE use, every allocation is bounded, and no declared size is trusted.
 *
 * DELIBERATE DIVERGENCES FROM THE JS REFERENCE DECODER, all in the same direction -
 * the reference SILENTLY MISREADS where this refuses:
 *   - a block-sort payload shorter than its 4-byte primary index: reference returns an EMPTY
 *     buffer, here Corrupt;
 *   - a block-sort primary index >= n: reference indexes past the end and produces NUL bytes,
 *     here Corrupt;
 *   - a value-interning token index past the table: reference DROPS the token and
 *     returns short output, here Corrupt;
 *   - a varint longer than 5 bytes: JS `<<` masks the shift to 31 and wraps, here
 *     Corrupt;
 *   - malformed UTF-8 under the URL transform: the reference round-trips through
 *     TextDecoder/TextEncoder and replaces bad sequences with U+FFFD (lossy); this
 *     works on bytes and is lossless.
 * A silent misread is a failure, not a pass (CLAUDE.md), so refusing is correct. None
 * of these paths is reachable from a well-formed payload, and all 578 oracle-verified
 * vectors agree byte-for-byte.
 */

#pragma once

#include <cstdint>
#include <cstring>
#include <climits>
#include <string>
#include <vector>

#include <zstd.h>

namespace boom {
namespace quantum {

// ── ABI-aligned status codes ────────────────────────────────────────────────
// These are the libboom_lz FFI return codes, so the wrapper can forward them
// without a translation table that could drift.
enum class InvStatus : int {
    Ok          =  0,
    Corrupt     = -1,   // a damaged frame: write nothing
    Unsupported = -2,   // not a marker/compressor/sub-marker we invert
    LimitExceeded = -3  // a declared limit was breached
};

// ── Bounds ──────────────────────────────────────────────────────────────────
// The FFI reports sizes as `int`, so anything past INT_MAX is unrepresentable
// and must be refused rather than truncated (cf. boom_ffi_fits).
constexpr size_t kMaxPlaintext = static_cast<size_t>(INT_MAX);
// A rule table whose expansions compound can grow exponentially in the number
// of rules. Cap the TOTAL expansion bytes, not the rule count.
constexpr size_t kMaxRuleTableBytes = 64u * 1024u * 1024u;
// Mirrors the reference's own ceiling on a declared element count.
constexpr uint32_t kMaxIntArrayCount = 100000000u;
// The packed integer-series container decompresses to a frame that can be
// LARGER than the plaintext it yields (4 bytes per element in, as little as 2
// out), so the caller's budget is not DIRECTLY a bound on the intermediate.
// But it is not an UNBOUNDED relationship either, and the difference matters:
// the intermediate must be capped PROPORTIONALLY to the caller's budget, not at
// a fixed 64 MB, or a tiny hostile frame forces a 64 MB allocation before the
// output-size gate ever runs. The proof: the minimum output per element is one
// digit plus one separator, so plaintext >= 2*count + 1, hence
// count <= (plaintext-1)/2; the frame is 18 + count*width with width <= 4, so
// intermediate <= 18 + 2*(plaintext-1) = 2*plaintext + 16. A valid payload's
// intermediate is therefore always <= 2*max_output + 16, and this absolute
// value stays only as the backstop when max_output itself is enormous.
constexpr size_t kMaxIntSeriesFrame = 64u * 1024u * 1024u;
// The rule-pair grammar frame = [RP01][2B count][count x 3B rules][body]. The
// rule table is at most 65535*3 bytes and is NOT part of the plaintext; the
// body is, because every body byte expands to >= 1 output byte, so
// bodyLen <= plaintext. Hence intermediate <= 6 + 3*65535 + plaintext, i.e.
// <= max_output + kRulePairMaxHeader for any valid frame. Same lesson as above:
// the cap must track the caller's budget plus this fixed header, not sit at a
// flat 64 MB that a 40-byte frame can drive an allocation up to. The absolute
// value is the backstop for a huge max_output.
constexpr size_t kMaxRulePairFrame = 64u * 1024u * 1024u;
constexpr size_t kRulePairMaxHeader = 6u + 3u * 65535u;
// The block-sort payload is the plaintext plus a 4-byte primary-index prologue,
// so its intermediate is EXACTLY 4 bytes larger than the output. Capping it at
// the caller's budget alone would spuriously refuse a buffer sized exactly to
// the plaintext, so the prologue is added to the cap rather than guessed at.
constexpr size_t kBlockSortPrologue = 4;

// min(absolute, factor*max_output + addend), overflow-safe on every target.
//
// THE INTERMEDIATE, NOT THE OUTPUT. The two-pass transforms bound the final
// output against the caller's budget, but the zstd stage that FEEDS them
// allocates its own buffer first, and for two containers that intermediate can
// legitimately exceed the plaintext (see kMaxIntSeriesFrame / kMaxRulePairFrame
// above for the exact ratios). Capping that inflate at a flat 64 MB let a tiny
// frame force a 64 MB allocation before any output gate ran - the same bomb the
// output fix closed, one stage upstream. This keeps the inflate proportional to
// what the caller agreed to, with the 64 MB value demoted to a backstop.
//
// size_t is 32 bits on wasm32, which we ship, so factor*max_output can wrap;
// when it would, fall back to the absolute backstop, which is always safe.
inline size_t inflateCapFor(size_t max_output, size_t factor, size_t addend,
                            size_t absolute) {
    if (factor != 0 && max_output > (SIZE_MAX - addend) / factor) return absolute;
    const size_t v = max_output * factor + addend;
    return v < absolute ? v : absolute;
}

/**
 * The caller's capacity, threaded through the decode so an oversized frame is
 * refused BEFORE a buffer is allocated for it rather than after.
 *
 * `needed` carries the capacity contract this ABI already uses: when a declared
 * size exceeds `max_output`, the decode returns Corrupt and sets `needed` to
 * the size the caller must provide. That is the same shape as boom_ffi_fits, so
 * a binding that already handles "-1 with a needed size" needs no new code.
 */
struct InvLimits {
    size_t max_output = kMaxPlaintext;
    size_t needed     = 0;
};

// ── Strategy / compressor codes (registry-aligned) ──────────────────────────
enum : uint8_t {
    kStrategyDefault       = 0x00,
    kStrategyColumnarKeyed = 0x01,
    kStrategyKeyed         = 0x02,
    kStrategyColumnar      = 0x03,
    kStrategyCompact       = 0x04,
    kStrategyRaw           = 0x05,
    kStrategyUrl           = 0x06,
    kStrategySchema        = 0x07,
    kStrategyValueDedup    = 0x08,
    kStrategyNullStripped  = 0x09,
    kStrategyUltraTiny     = 0x0A,
    kStrategySideDictA = 0x0B,
    kStrategySideDictB    = 0x0C,
    kStrategyEngine        = 0x0D,
    kStrategyPatternDict   = 0x0E,
    kStrategyBlockSort     = 0x0F
};
enum : uint8_t {
    kCompressorReserved = 0x00,   // NEVER assign: disambiguates combined byte 0x10
    kCompressorZstd     = 0x01,
    kCompressorBrotli   = 0x02,   // decode-only in the format; refused here (see below)
    kCompressorZstdHtml = 0x03,
    kCompressorIntArray = 0x05
};
// Combined whole-byte marker, tested before the nibble split.
constexpr uint8_t kCombinedBcnShuffle = 0x10;

// Engine sub-markers that carry their OWN wire format, so the generic
// "engine payload is already valid after zstd" rule does NOT hold for them.
// 0x30/0x31 are inverted below. The rest are refused.
enum : uint8_t {
    kEngineRulePair       = 0x30,
    kEngineRulePairValues = 0x31,
    kEngineSelfFramedA    = 0x40,   // own container; not ported -> Unsupported
    kEngineSelfFramedB    = 0x50    // own container; not ported -> Unsupported
};
// NOT in that list, deliberately: 0x70 (the standalone DDS engine, which inside a
// Quantum envelope is reached through boom_bc7_decode_lossless) and 0x80 (reserved,
// TESTED DEAD 2026-08-27, never emitted).
//
// THE INVARIANT (all implementations, as of 2026-11-09): an UNASSIGNED /
// unrecognised 0x0D engine sub-marker returns -2 (Unsupported). It used to pass
// through as identity, matching a reference decoder that also failed open; the
// reference (TS fallback + Rust) was changed to refuse, so C++ refuses too and
// byte-identity is preserved - this is the coordinated move, not a unilateral
// one. The ASSIGNED set may legitimately differ by capability (a decoder that
// cannot invert a given engine refuses THAT one as well), but a sub-marker no
// one assigned must never be handed back as plausible output.

// ── Dictionary provider ─────────────────────────────────────────────────────
// Two strategies and one compressor compress against a TRAINED side dictionary
// that the payload does not carry. That set is large and is distributed
// separately, so this header does not know how to find it: the host registers a
// provider. With no provider those markers return Unsupported, which is exactly
// the behaviour before this file existed - capability is added, never removed.
enum : int { kDictSideA = 0, kDictSideB = 1 };
using DictProviderFn = int (*)(int kind, int index,
                               const unsigned char** out_dict, int* out_dict_len,
                               void* user_data);
struct DictProvider {
    DictProviderFn fn = nullptr;
    void* user_data   = nullptr;
};

namespace detail {

/**
 * Decide whether an EXACT, already-computed output size may be produced.
 *
 * THIS IS THE AMPLIFICATION GATE, and the reason every transform below is two
 * pass. Growing a buffer and checking as you go means a tiny hostile frame has
 * already driven a large allocation by the time anything refuses - the
 * decompression-bomb class. Computing the exact size FIRST, in 64-bit
 * arithmetic that allocates nothing, and refusing before the single reserve, is
 * what makes a 40-byte frame unable to cost more than the caller agreed to.
 *
 * TWO DIFFERENT REFUSALS, and conflating them breaks callers:
 *   - past INT_MAX the size is not representable in this ABI at all, so it is a
 *     hard limit (LimitExceeded) and no buffer would help;
 *   - past the CALLER'S budget it is the ordinary capacity case (Corrupt with
 *     the needed size), which is the contract boom_ffi_fits already defines and
 *     every binding already retries on. Returning a hard limit here would stop
 *     a binding growing its buffer for a perfectly legitimate large payload.
 */
inline InvStatus sizeAllowed(uint64_t total, size_t cap, size_t* needed) {
    if (total > static_cast<uint64_t>(kMaxPlaintext)) return InvStatus::LimitExceeded;
    if (total > static_cast<uint64_t>(cap)) {
        if (needed) {
            *needed = static_cast<size_t>(total);
            return InvStatus::Corrupt;      // capacity contract: -1 + needed size
        }
        return InvStatus::LimitExceeded;
    }
    return InvStatus::Ok;
}

// ── Key-token restore ───────────────────────────────────────────────────────
// 0xFE + id (0x01..0x0A) stands for one of ten common JSON key tokens. Ids from
// 0x80 up belong to a different token space and must pass through untouched, so
// the id range is tested, not just the marker byte.
constexpr uint8_t kKeyTokenMarker = 0xFE;
inline const char* keyToken(uint8_t id) {
    switch (id) {
        case 0x01: return "\"id\":";
        case 0x02: return "\"name\":";
        case 0x03: return "\"type\":";
        case 0x04: return "\"value\":";
        case 0x05: return "\"data\":";
        case 0x06: return "\"status\":";
        case 0x07: return "\"message\":";
        case 0x08: return "\"error\":";
        case 0x09: return "\"created_at\":";
        case 0x0A: return "\"updated_at\":";
        default:   return nullptr;
    }
}

inline InvStatus keyTokenRestore(const uint8_t* in, size_t n,
                                 size_t cap, size_t* needed,
                                 std::vector<uint8_t>& out) {
    // Pass 1: the exact output size. A 2-byte token becomes up to 13 bytes, so
    // this transform amplifies 6.5x and must be sized before it is run.
    uint64_t total = 0;
    for (size_t i = 0; i < n; ) {
        if (in[i] == kKeyTokenMarker && i + 1 < n) {
            const char* rep = keyToken(in[i + 1]);
            if (rep) { total += std::strlen(rep); i += 2; continue; }
        }
        total += 1;
        ++i;
    }
    if (const InvStatus st = sizeAllowed(total, cap, needed); st != InvStatus::Ok) return st;

    // Pass 2: write it.
    out.clear();
    out.reserve(static_cast<size_t>(total));
    for (size_t i = 0; i < n; ) {
        if (in[i] == kKeyTokenMarker && i + 1 < n) {
            const char* rep = keyToken(in[i + 1]);
            if (rep) {
                out.insert(out.end(), rep, rep + std::strlen(rep));
                i += 2;
                continue;
            }
        }
        out.push_back(in[i]);
        ++i;
    }
    return (out.size() == static_cast<size_t>(total)) ? InvStatus::Ok : InvStatus::Corrupt;
}

// ── Prefix-template restore ─────────────────────────────────────────────────
// A short delimited template stands for a long repeated URL prefix. The
// delimiter is U+00A7, i.e. the two bytes C2 A7 in UTF-8; this works on bytes,
// so it is not sensitive to how the payload decodes as text.
//
// ORDER IS LOAD-BEARING. The forward pass substitutes templates in table order,
// so the inverse must expand them in REVERSE table order: an expansion
// reintroduces literal text that an earlier-indexed template would otherwise
// match a second time.
struct PrefixTemplate { const char* tmpl; const char* expansion; };
inline const PrefixTemplate* prefixTemplates(size_t& count) {
    // THESE ARE WIRE BYTES, NOT NAMES. The forward pass writes these exact
    // template strings into the payload, so a "tidier" spelling would make this
    // decoder unable to read anything the encoder produces. Do not rename them.
    static const PrefixTemplate kTable[] = {
        {"\xC2\xA7gh-api-user\xC2\xA7",    "https://api.github.com/users/"},
        {"\xC2\xA7gh-api-repo\xC2\xA7",    "https://api.github.com/repos/"},
        {"\xC2\xA7gh-api-org\xC2\xA7",     "https://api.github.com/orgs/"},
        {"\xC2\xA7gh-avatar\xC2\xA7",      "https://avatars.githubusercontent.com/"},
        {"\xC2\xA7gh-raw\xC2\xA7",         "https://raw.githubusercontent.com/"},
        {"\xC2\xA7gh-gist\xC2\xA7",        "https://gist.github.com/"},
        {"\xC2\xA7gh-api\xC2\xA7",         "https://api.github.com/"},
        {"\xC2\xA7gh-repo\xC2\xA7",        "https://github.com/"},
        {"\xC2\xA7gh-codeload\xC2\xA7",    "https://codeload.github.com/"},
        {"\xC2\xA7gh-pages\xC2\xA7",       ".github.io/"},
        {"\xC2\xA7gh-objects\xC2\xA7",     "https://github.githubassets.com/"},
        {"\xC2\xA7gh-cloud\xC2\xA7",       "https://cloud.githubusercontent.com/"},
        {"\xC2\xA7gh-uploads\xC2\xA7",     "https://uploads.github.com/"},
        {"\xC2\xA7gh-education\xC2\xA7",   "https://education.github.com/"},
        {"\xC2\xA7gh-docs\xC2\xA7",        "https://docs.github.com/"},
        {"\xC2\xA7gh-community\xC2\xA7",   "https://github.community/"},
        {"\xC2\xA7gh-marketplace\xC2\xA7", "https://github.com/marketplace/"},
        {"\xC2\xA7https\xC2\xA7",          "https://"},
        {"\xC2\xA7http\xC2\xA7",           "http://"},
        {"\xC2\xA7www\xC2\xA7",            "www."},
        {"\xC2\xA7mailto\xC2\xA7",         "mailto:"}
    };
    count = sizeof(kTable) / sizeof(kTable[0]);
    return kTable;
}

/**
 * Match the longest template at `pos`, or return -1.
 *
 * ORDER DOES NOT MATTER HERE, and that is a checked property rather than an
 * assumption. The template set is PREFIX-FREE - no template is a prefix of any
 * other - so at most ONE can match at any position. And no expansion contains
 * the delimiter byte pair at all, so expanding one template can never
 * manufacture another. Together those two facts make a single left-to-right
 * pass exactly equivalent to the reference's 21 sequential global replaces in
 * any order, which is what lets the exact output size be computed in one scan.
 * Verified over the committed table on 2026-11-09; re-verify if a row is added.
 */
inline int matchPrefixTemplate(const uint8_t* in, size_t n, size_t pos) {
    size_t count = 0;
    const PrefixTemplate* table = prefixTemplates(count);
    // A template always starts with the two-byte delimiter, so one byte rules
    // out the overwhelming majority of positions before any memcmp.
    if (in[pos] != 0xC2) return -1;
    for (size_t i = 0; i < count; ++i) {
        const size_t tlen = std::strlen(table[i].tmpl);
        if (pos + tlen <= n &&
            std::memcmp(in + pos, table[i].tmpl, tlen) == 0) {
            return static_cast<int>(i);
        }
    }
    return -1;
}

inline InvStatus prefixTemplateRestore(const uint8_t* in, size_t n,
                                       size_t cap, size_t* needed,
                                       std::vector<uint8_t>& out) {
    size_t count = 0;
    const PrefixTemplate* table = prefixTemplates(count);

    // Pass 1: the exact output size. This transform amplifies heavily - a
    // 13-byte template becomes a 38-byte URL - so it is sized before it runs.
    uint64_t total = 0;
    for (size_t i = 0; i < n; ) {
        const int m = matchPrefixTemplate(in, n, i);
        if (m >= 0) {
            total += std::strlen(table[m].expansion);
            i += std::strlen(table[m].tmpl);
        } else {
            total += 1;
            ++i;
        }
    }
    if (const InvStatus st = sizeAllowed(total, cap, needed); st != InvStatus::Ok) return st;

    // Pass 2: write it.
    out.clear();
    out.reserve(static_cast<size_t>(total));
    for (size_t i = 0; i < n; ) {
        const int m = matchPrefixTemplate(in, n, i);
        if (m >= 0) {
            const char* e = table[m].expansion;
            out.insert(out.end(), e, e + std::strlen(e));
            i += std::strlen(table[m].tmpl);
        } else {
            out.push_back(in[i]);
            ++i;
        }
    }
    return (out.size() == static_cast<size_t>(total)) ? InvStatus::Ok : InvStatus::Corrupt;
}

// ── Markup-pattern restore ──────────────────────────────────────────────────
// Control bytes 0x01..0x07 stand for seven long repeated markup fragments.
inline const char* const* markupPatterns() {
    static const char* const kPatterns[7] = {
        "<h3><a href=\"https://oceanofpdf.com/category/authors/",
        "https://oceanofpdf.com/category/authors/",
        "https://oceanofpdf.com/",
        "</a>  (",
        ")</h3>",
        "<h3><a href=\"",
        "\">"
    };
    return kPatterns;
}

inline InvStatus markupPatternRestore(const uint8_t* in, size_t n,
                                      size_t cap, size_t* needed,
                                      std::vector<uint8_t>& out) {
    const char* const* pats = markupPatterns();

    // Pass 1: the exact output size. ONE control byte becomes up to 54, so this
    // is the worst amplifier here - 54x - and the blind reserve(n * 2) it
    // replaces was both wrong and unbounded.
    uint64_t total = 0;
    for (size_t i = 0; i < n; ++i) {
        const uint8_t b = in[i];
        total += (b >= 0x01 && b <= 0x07) ? std::strlen(pats[b - 1]) : 1;
        if (total > static_cast<uint64_t>(kMaxPlaintext)) return InvStatus::LimitExceeded;
    }
    if (const InvStatus st = sizeAllowed(total, cap, needed); st != InvStatus::Ok) return st;

    // Pass 2: write it.
    out.clear();
    out.reserve(static_cast<size_t>(total));
    for (size_t i = 0; i < n; ++i) {
        const uint8_t b = in[i];
        if (b >= 0x01 && b <= 0x07) {
            const char* e = pats[b - 1];
            out.insert(out.end(), e, e + std::strlen(e));
        } else {
            out.push_back(b);
        }
    }
    return (out.size() == static_cast<size_t>(total)) ? InvStatus::Ok : InvStatus::Corrupt;
}

// ── Block-sort inverse ──────────────────────────────────────────────────────
// Layout: [4-byte LE primary index][recency-coded block-sorted bytes].
// The reference returns an EMPTY buffer for a short payload and reads past the
// end for an out-of-range primary index. Both are refused here.
inline InvStatus blockSortDecode(const uint8_t* in, size_t n,
                                 size_t cap, size_t* needed,
                                 std::vector<uint8_t>& out) {
    if (n < 4) return InvStatus::Corrupt;
    const uint32_t primary = static_cast<uint32_t>(in[0]) |
                             (static_cast<uint32_t>(in[1]) << 8) |
                             (static_cast<uint32_t>(in[2]) << 16) |
                             (static_cast<uint32_t>(in[3]) << 24);
    const size_t len = n - 4;
    if (len == 0) {
        if (primary != 0) return InvStatus::Corrupt;
        out.clear();
        return InvStatus::Ok;
    }
    if (primary >= len) return InvStatus::Corrupt;   // reference reads OOB here
    // This transform does not amplify - output length == len - but it still
    // allocates three buffers of that size, so the caller's budget gates it
    // before any of them exist.
    if (const InvStatus st = sizeAllowed(len, cap, needed); st != InvStatus::Ok) return st;

    // Undo the recency (move-to-front) coding.
    std::vector<uint8_t> sorted(len);
    {
        uint8_t list[256];
        for (int i = 0; i < 256; ++i) list[i] = static_cast<uint8_t>(i);
        for (size_t i = 0; i < len; ++i) {
            const uint8_t idx = in[4 + i];             // a byte: always < 256
            const uint8_t val = list[idx];
            sorted[i] = val;
            if (idx) {
                std::memmove(list + 1, list, idx);
                list[0] = val;
            }
        }
    }

    // Inverse block sort by last-to-first mapping.
    std::vector<uint32_t> counts(256, 0);
    for (size_t i = 0; i < len; ++i) ++counts[sorted[i]];
    std::vector<uint32_t> start(256, 0);
    uint32_t running = 0;
    for (int c = 0; c < 256; ++c) { start[c] = running; running += counts[c]; }

    std::vector<uint32_t> lf(len);
    for (size_t i = 0; i < len; ++i) lf[i] = start[sorted[i]]++;

    out.assign(len, 0);
    uint32_t idx = primary;
    for (size_t i = len; i-- > 0; ) {
        if (idx >= len) return InvStatus::Corrupt;   // unreachable for a valid frame
        out[i] = sorted[idx];
        idx = lf[idx];
    }
    return InvStatus::Ok;
}

// ── Varint ──────────────────────────────────────────────────────────────────
// Bounded to five bytes / 32 bits. JS masks the shift to 31 and wraps past
// that; wrapping silently is not an option here.
inline bool readVarint32(const uint8_t* in, size_t n, size_t& pos, uint32_t& out) {
    uint64_t result = 0;
    int shift = 0;
    while (pos < n) {
        const uint8_t b = in[pos++];
        result |= static_cast<uint64_t>(b & 0x7F) << shift;
        if ((b & 0x80) == 0) {
            if (result > 0xFFFFFFFFull) return false;
            out = static_cast<uint32_t>(result);
            return true;
        }
        shift += 7;
        if (shift > 28) return false;     // a 6th continuation byte cannot fit in 32 bits
    }
    return false;                          // truncated
}

// ── Value-interning restore ─────────────────────────────────────────────────
// Layout: 0x02 [varint count] ([varint len][bytes])* 0x03 [body with 0x01+varint refs]
// A payload that does not start with 0x02 was never interned and passes through
// unchanged - that is a format signal, not an error. A payload that DOES start
// with 0x02 and is then malformed is corrupt; the reference silently returns the
// input, and an out-of-range reference silently DROPS the token.
inline InvStatus valueInterningRestore(const uint8_t* in, size_t n,
                                       size_t cap, size_t* needed,
                                       std::vector<uint8_t>& out) {
    if (n == 0 || in[0] != 0x02) {
        // Not interned: a format signal, not an error. Still gated, because the
        // copy itself is an allocation the caller has to be able to hold.
        if (const InvStatus st = sizeAllowed(n, cap, needed); st != InvStatus::Ok) return st;
        out.assign(in, in + n);
        return InvStatus::Ok;
    }
    size_t pos = 1;
    uint32_t count = 0;
    if (!readVarint32(in, n, pos, count)) return InvStatus::Corrupt;

    struct Span { size_t off; size_t len; };
    std::vector<Span> table;
    if (count > n) return InvStatus::Corrupt;   // each entry costs >= 1 byte of frame
    table.reserve(count);
    for (uint32_t i = 0; i < count; ++i) {
        uint32_t len = 0;
        if (!readVarint32(in, n, pos, len)) return InvStatus::Corrupt;
        if (static_cast<size_t>(len) > n - pos) return InvStatus::Corrupt;
        table.push_back(Span{pos, static_cast<size_t>(len)});
        pos += len;
    }
    if (pos >= n || in[pos] != 0x03) return InvStatus::Corrupt;
    ++pos;

    // Pass 1: the exact output size. A 2-byte reference token can expand to a
    // whole table entry, and an entry may be referenced any number of times, so
    // this is the transform with the highest achievable amplification ratio:
    // a frame carrying one long entry and a body of nothing but references to
    // it expands by roughly entry_len / 2 per byte. The blind reserve(n * 2) it
    // replaces was not a bound on that at all.
    const size_t bodyStart = pos;
    uint64_t total = 0;
    while (pos < n) {
        if (in[pos] == 0x01) {
            ++pos;
            uint32_t idx = 0;
            if (!readVarint32(in, n, pos, idx)) return InvStatus::Corrupt;
            if (idx >= table.size()) return InvStatus::Corrupt;  // reference drops it
            total += table[idx].len;
            if (total > static_cast<uint64_t>(kMaxPlaintext)) return InvStatus::LimitExceeded;
        } else {
            total += 1;
            ++pos;
        }
    }
    if (const InvStatus st = sizeAllowed(total, cap, needed); st != InvStatus::Ok) return st;

    // Pass 2: write it.
    pos = bodyStart;
    out.clear();
    out.reserve(static_cast<size_t>(total));
    while (pos < n) {
        if (in[pos] == 0x01) {
            ++pos;
            uint32_t idx = 0;
            if (!readVarint32(in, n, pos, idx)) return InvStatus::Corrupt;
            if (idx >= table.size()) return InvStatus::Corrupt;
            out.insert(out.end(), in + table[idx].off,
                       in + table[idx].off + table[idx].len);
        } else {
            out.push_back(in[pos]);
            ++pos;
        }
    }
    return (out.size() == static_cast<size_t>(total)) ? InvStatus::Ok : InvStatus::Corrupt;
}

// ── Rule-pair expansion ─────────────────────────────────────────────────────
// Layout: ["RP01"][2-byte LE rule count][count x (symbol, left, right)][body]
// Each symbol expands to a byte sequence; a rule may reference a symbol an
// EARLIER rule defined, so expansions compound and the table size is
// exponential in the rule count. Both the table and the projected output are
// bounded before anything is allocated for them.
inline InvStatus rulePairDecode(const uint8_t* in, size_t n,
                                size_t cap, size_t* needed,
                                std::vector<uint8_t>& out) {
    if (n < 6) return InvStatus::Corrupt;
    if (in[0] != 0x52 || in[1] != 0x50 || in[2] != 0x30 || in[3] != 0x31) {
        return InvStatus::Corrupt;
    }
    const size_t numRules = static_cast<size_t>(in[4]) |
                            (static_cast<size_t>(in[5]) << 8);
    const size_t headerSize = 6 + numRules * 3;     // <= 6 + 65535*3, no overflow
    if (headerSize > n) return InvStatus::Corrupt;

    std::vector<std::vector<uint8_t>> expansion(256);
    for (int s = 0; s < 256; ++s) expansion[s].assign(1, static_cast<uint8_t>(s));

    size_t tableBytes = 256;
    for (size_t i = 0; i < numRules; ++i) {
        const size_t off = 6 + i * 3;
        const uint8_t sym   = in[off];
        const uint8_t left  = in[off + 1];
        const uint8_t right = in[off + 2];
        const size_t grow = expansion[left].size() + expansion[right].size();
        if (grow > kMaxRuleTableBytes) return InvStatus::LimitExceeded;
        tableBytes += grow;
        if (tableBytes > kMaxRuleTableBytes) return InvStatus::LimitExceeded;
        std::vector<uint8_t> combined;
        combined.reserve(grow);
        combined.insert(combined.end(), expansion[left].begin(), expansion[left].end());
        combined.insert(combined.end(), expansion[right].begin(), expansion[right].end());
        // tableBytes accounting assumed the OLD size of this symbol stays; it is
        // replaced, so give the difference back rather than over-counting.
        tableBytes -= expansion[sym].size();
        expansion[sym].swap(combined);
    }

    const uint8_t* body = in + headerSize;
    const size_t bodyLen = n - headerSize;
    uint64_t total = 0;
    for (size_t i = 0; i < bodyLen; ++i) {
        total += expansion[body[i]].size();
        // Checked INSIDE the loop, not after: one body byte can reference a
        // symbol whose expansion is already megabytes, so the running sum is
        // what has to be bounded, and it is bounded by the CALLER'S budget.
        if (total > static_cast<uint64_t>(kMaxPlaintext)) return InvStatus::LimitExceeded;
        if (total > static_cast<uint64_t>(cap)) {
            // Keep scanning only to report an exact needed size; nothing is
            // allocated for it. Bail if even the count would overflow.
            for (size_t j = i + 1; j < bodyLen; ++j) {
                total += expansion[body[j]].size();
                if (total > static_cast<uint64_t>(kMaxPlaintext)) {
                    return InvStatus::LimitExceeded;
                }
            }
            return sizeAllowed(total, cap, needed);
        }
    }
    if (const InvStatus st = sizeAllowed(total, cap, needed); st != InvStatus::Ok) return st;
    out.clear();
    out.reserve(static_cast<size_t>(total));
    for (size_t i = 0; i < bodyLen; ++i) {
        const std::vector<uint8_t>& e = expansion[body[i]];
        out.insert(out.end(), e.begin(), e.end());
    }
    return InvStatus::Ok;
}

// ── Packed integer-series decoders ──────────────────────────────────────────
// The sum base + delta is computed in 128 bits: base is a signed 64-bit value
// and delta is up to 2^32, so int64 arithmetic alone could overflow, and the
// reference uses arbitrary precision.
/** Decimal width of a value, so a series' exact output size is knowable up front. */
inline size_t int128Width(__int128 v) {
    size_t w = (v < 0) ? 1 : 0;
    unsigned __int128 u = (v < 0) ? static_cast<unsigned __int128>(-v)
                                  : static_cast<unsigned __int128>(v);
    do { ++w; u /= 10; } while (u > 0);
    return w;
}

inline void appendInt128(std::vector<uint8_t>& out, __int128 v) {
    char buf[48];
    int i = static_cast<int>(sizeof(buf));
    const bool neg = v < 0;
    unsigned __int128 u = neg ? static_cast<unsigned __int128>(-v)
                              : static_cast<unsigned __int128>(v);
    if (u == 0) buf[--i] = '0';
    while (u > 0) { buf[--i] = static_cast<char>('0' + static_cast<int>(u % 10)); u /= 10; }
    if (neg) buf[--i] = '-';
    out.insert(out.end(), buf + i, buf + sizeof(buf));
}

/**
 * ["IAP1"][width][4B LE count][8B LE signed base][separator style][packed deltas]
 *
 * The output size is computed EXACTLY before anything is written, so an oversized
 * series is refused through the capacity contract instead of being built and then
 * rejected. This container is the one shape whose frame size says nothing about
 * its plaintext length, so without this pass a 64 MiB frame could be expanded to
 * well over a gigabyte regardless of what the caller asked for.
 */
inline InvStatus packedIntSeriesDecode(const uint8_t* in, size_t n,
                                       size_t cap, size_t* needed,
                                       std::vector<uint8_t>& out) {
    if (n < 18) return InvStatus::Corrupt;
    if (in[0] != 0x49 || in[1] != 0x41 || in[2] != 0x50 || in[3] != 0x31) {
        return InvStatus::Corrupt;
    }
    const uint8_t width = in[4];
    if (width != 1 && width != 2 && width != 4) return InvStatus::Corrupt;
    const uint32_t count = static_cast<uint32_t>(in[5]) |
                           (static_cast<uint32_t>(in[6]) << 8) |
                           (static_cast<uint32_t>(in[7]) << 16) |
                           (static_cast<uint32_t>(in[8]) << 24);
    int64_t base = 0;
    for (int i = 7; i >= 0; --i) {
        base = static_cast<int64_t>((static_cast<uint64_t>(base) << 8) |
                                    static_cast<uint64_t>(in[9 + i]));
    }
    const uint8_t sepStyle = in[17];

    // 64-bit so a large count cannot wrap the bound it is being checked against.
    const uint64_t need = 18ull + static_cast<uint64_t>(count) * width;
    if (need > static_cast<uint64_t>(n)) return InvStatus::Corrupt;

    const char* sep = (sepStyle == 1) ? ",\n" : ",";
    const size_t sepLen = std::strlen(sep);

    auto deltaAt = [&](uint32_t i) -> uint32_t {
        const size_t off = 18 + static_cast<size_t>(i) * width;
        if (width == 1) return in[off];
        if (width == 2) {
            return static_cast<uint32_t>(in[off]) |
                   (static_cast<uint32_t>(in[off + 1]) << 8);
        }
        return static_cast<uint32_t>(in[off]) |
               (static_cast<uint32_t>(in[off + 1]) << 8) |
               (static_cast<uint32_t>(in[off + 2]) << 16) |
               (static_cast<uint32_t>(in[off + 3]) << 24);
    };

    // Pass 1: the exact output size, in 64 bits so it cannot wrap the check.
    uint64_t total = 2;                                   // the two brackets
    if (count > 0) total += static_cast<uint64_t>(count - 1) * sepLen;
    for (uint32_t i = 0; i < count; ++i) {
        total += int128Width(static_cast<__int128>(base) + static_cast<__int128>(deltaAt(i)));
        if (total > static_cast<uint64_t>(kMaxPlaintext)) return InvStatus::LimitExceeded;
    }
    if (const InvStatus st = sizeAllowed(total, cap, needed); st != InvStatus::Ok) return st;

    // Pass 2: write it.
    out.clear();
    out.reserve(static_cast<size_t>(total));
    out.push_back('[');
    for (uint32_t i = 0; i < count; ++i) {
        if (i) out.insert(out.end(), sep, sep + sepLen);
        appendInt128(out, static_cast<__int128>(base) + static_cast<__int128>(deltaAt(i)));
    }
    out.push_back(']');
    return (out.size() == static_cast<size_t>(total)) ? InvStatus::Ok : InvStatus::Corrupt;
}

/**
 * ["IAP2"][varint count][separator style][varint values]
 *
 * Uncompressed on the wire. Same two-pass shape as the packed form and for the
 * same reason: the exact output size is established before a byte is written.
 */
inline InvStatus varintIntSeriesDecode(const uint8_t* in, size_t n,
                                       size_t cap, size_t* needed,
                                       std::vector<uint8_t>& out) {
    if (n < 6) return InvStatus::Corrupt;
    if (in[0] != 0x49 || in[1] != 0x41 || in[2] != 0x50 || in[3] != 0x32) {
        return InvStatus::Corrupt;
    }
    size_t pos = 4;
    uint32_t count = 0;
    if (!readVarint32(in, n, pos, count)) return InvStatus::Corrupt;
    if (count == 0 || count > kMaxIntArrayCount || pos >= n) return InvStatus::Corrupt;

    const uint8_t sepStyle = in[pos++];
    const char* sep = (sepStyle == 0) ? ", " : (sepStyle == 1) ? ",\n" : ",";
    const size_t sepLen = std::strlen(sep);
    const size_t valuesStart = pos;

    // Pass 1: decode the series once to establish the exact output size.
    uint64_t total = 2;
    if (count > 0) total += static_cast<uint64_t>(count - 1) * sepLen;
    for (uint32_t i = 0; i < count; ++i) {
        if (pos >= n) return InvStatus::Corrupt;
        uint32_t v = 0;
        if (!readVarint32(in, n, pos, v)) return InvStatus::Corrupt;
        total += int128Width(static_cast<__int128>(v));
        if (total > static_cast<uint64_t>(kMaxPlaintext)) return InvStatus::LimitExceeded;
    }
    if (const InvStatus st = sizeAllowed(total, cap, needed); st != InvStatus::Ok) return st;

    // Pass 2: write it.
    pos = valuesStart;
    out.clear();
    out.reserve(static_cast<size_t>(total));
    out.push_back('[');
    for (uint32_t i = 0; i < count; ++i) {
        uint32_t v = 0;
        if (!readVarint32(in, n, pos, v)) return InvStatus::Corrupt;
        if (i) out.insert(out.end(), sep, sep + sepLen);
        appendInt128(out, static_cast<__int128>(v));
    }
    out.push_back(']');
    return (out.size() == static_cast<size_t>(total)) ? InvStatus::Ok : InvStatus::Corrupt;
}

// ── zstd helpers ────────────────────────────────────────────────────────────
// A frame DECLARES its content size, so an oversized one is refused BEFORE a
// buffer is allocated for it. An unknown or erroneous declared size is refused
// outright rather than streamed - this decoder has no streaming caller, and
// guessing a growth factor is how a decompression bomb gets through.
//
// `cap` is the largest declared size this call may allocate for. Every transform
// below is NON-SHRINKING (each input byte yields at least one output byte), so
// for those the caller's own capacity is a sound bound and exceeding it is
// reported through the ordinary capacity contract: Corrupt with `needed` set.
// The packed integer-series container is the exception and passes its own
// absolute cap with `report_needed = false`, because its frame size says
// nothing about the plaintext length and reporting it as a needed capacity
// would send the caller back with a wrong number.
// `hard_ceiling` is the largest declared size a RETRY at this site could ever
// be given room for. For the six sites whose cap is the caller's budget it is
// kMaxPlaintext, because a retry can grow max_output up to INT_MAX. For the two
// sites whose cap is min(backstop, proportional) it is the BACKSTOP, because a
// retry is capped there and can never go higher. Past it, setting `needed`
// would invite a retry toward a target the cap can never admit - the binding
// would grow its buffer to a huge unreachable size, allocate it, and fail
// anyway - so the refusal is hard (LimitExceeded) with `needed` cleared to 0.
inline InvStatus zstdInflate(const uint8_t* in, size_t n,
                             std::vector<uint8_t>& out,
                             size_t cap, size_t* needed,
                             const uint8_t* dict = nullptr, size_t dict_len = 0,
                             size_t hard_ceiling = kMaxPlaintext) {
    if (n == 0) return InvStatus::Corrupt;
    const unsigned long long declared = ZSTD_getFrameContentSize(in, n);
    if (declared == ZSTD_CONTENTSIZE_ERROR || declared == ZSTD_CONTENTSIZE_UNKNOWN) {
        return InvStatus::Corrupt;
    }
    // Unsatisfiable at this site: a retry cannot be given room for it, so do
    // NOT report a needed size. `hard_ceiling <= kMaxPlaintext` always, so this
    // also subsumes the old `> INT_MAX` refusal.
    if (declared > static_cast<unsigned long long>(hard_ceiling)) {
        if (needed) *needed = 0;
        return InvStatus::LimitExceeded;
    }
    if (declared > static_cast<unsigned long long>(cap)) {
        if (needed) {
            // Retryable: declared <= hard_ceiling, so a retry at this size WILL
            // be admitted (the cap is >= the budget it is recomputed from).
            *needed = static_cast<size_t>(declared);
            return InvStatus::Corrupt;      // capacity contract: -1 + needed size
        }
        return InvStatus::LimitExceeded;    // an absolute work bound, not a capacity
    }
    const size_t want = static_cast<size_t>(declared);
    ZSTD_DCtx* dctx = ZSTD_createDCtx();
    if (!dctx) return InvStatus::Corrupt;
    // The encoder uses windowLog 27 with long-distance matching.
    ZSTD_DCtx_setParameter(dctx, ZSTD_d_windowLogMax, 31);
    out.assign(want, 0);
    size_t got;
    if (dict && dict_len > 0) {
        got = ZSTD_decompress_usingDict(dctx, out.data(), want, in, n, dict, dict_len);
    } else {
        got = ZSTD_decompressDCtx(dctx, out.data(), want, in, n);
    }
    ZSTD_freeDCtx(dctx);
    if (ZSTD_isError(got) || got != want) { out.clear(); return InvStatus::Corrupt; }
    return InvStatus::Ok;
}

} // namespace detail

// ── Parsed marker ───────────────────────────────────────────────────────────
struct Marker {
    uint8_t  strategy   = 0;
    uint8_t  compressor = 0;
    bool     combined   = false;   // the whole-byte 0x10 case
    bool     hasExtra   = false;
    uint8_t  extra      = 0;
    const uint8_t* embeddedDict = nullptr;
    size_t   embeddedDictLen    = 0;
    size_t   payloadOffset      = 0;   // relative to the marker byte
};

/**
 * Parse the marker byte and any strategy-specific prologue. `in` points AT the
 * marker byte (i.e. offset 6 of the BOOM frame), `n` is the bytes remaining.
 */
inline InvStatus parseMarker(const uint8_t* in, size_t n, Marker& m) {
    if (n < 2) return InvStatus::Corrupt;   // marker + at least one payload byte

    if (in[0] == kCombinedBcnShuffle) {
        // Whole-byte marker, tested before the nibble split. Not inverted here.
        m.combined = true;
        return InvStatus::Unsupported;
    }

    m.strategy   = static_cast<uint8_t>((in[0] >> 4) & 0x0F);
    m.compressor = static_cast<uint8_t>(in[0] & 0x0F);
    if (m.compressor == kCompressorReserved) return InvStatus::Unsupported;

    switch (m.strategy) {
        case kStrategySideDictA:
        case kStrategySideDictB:
        case kStrategyEngine:
        case kStrategyBlockSort:
            if (n < 3) return InvStatus::Corrupt;
            m.hasExtra = true;
            m.extra = in[1];
            m.payloadOffset = 2;
            break;

        case kStrategyPatternDict: {
            if (n < 6) return InvStatus::Corrupt;
            const uint64_t dictSize = static_cast<uint64_t>(in[1]) |
                                      (static_cast<uint64_t>(in[2]) << 8) |
                                      (static_cast<uint64_t>(in[3]) << 16) |
                                      (static_cast<uint64_t>(in[4]) << 24);
            // 64-bit: 5 + dictSize + 1 cannot wrap, and n is the real bound.
            if (dictSize + 6 > static_cast<uint64_t>(n)) return InvStatus::Corrupt;
            m.embeddedDict    = in + 5;
            m.embeddedDictLen = static_cast<size_t>(dictSize);
            m.payloadOffset   = 5 + static_cast<size_t>(dictSize);
            break;
        }

        default:
            m.payloadOffset = 1;
            break;
    }
    if (m.payloadOffset >= n) return InvStatus::Corrupt;
    return InvStatus::Ok;
}

namespace detail {

/** The post-decompression transform for the strategies that have one. */
inline InvStatus reverseTransform(const uint8_t* in, size_t n, uint8_t strategy,
                                  uint8_t extra, size_t cap, size_t* needed,
                                  std::vector<uint8_t>& out) {
    switch (strategy) {
        case kStrategyColumnarKeyed:
        case kStrategyKeyed:
            return keyTokenRestore(in, n, cap, needed, out);

        case kStrategyUrl:
            return prefixTemplateRestore(in, n, cap, needed, out);

        case kStrategySchema: {
            // Forward order was prefix-template then key-token, so unwind
            // key-token FIRST and prefix-template second.
            std::vector<uint8_t> mid;
            // THE INTERMEDIATE IS BUDGETED TOO. Both stages amplify, so the
            // caller's cap goes to the FIRST stage as well - otherwise a small
            // frame could build a huge middle buffer before the second stage is
            // even asked to grow it. Sound because both stages are
            // non-shrinking, so the intermediate never legitimately exceeds the
            // final output.
            const InvStatus s = keyTokenRestore(in, n, cap, needed, mid);
            if (s != InvStatus::Ok) return s;
            return prefixTemplateRestore(mid.data(), mid.size(), cap, needed, out);
        }

        case kStrategyBlockSort: {
            std::vector<uint8_t> mid;
            const InvStatus s = blockSortDecode(in, n, cap, needed, mid);
            if (s != InvStatus::Ok) return s;
            if (extra == 0x02) {
                return keyTokenRestore(mid.data(), mid.size(), cap, needed, out);
            }
            out.swap(mid);
            return InvStatus::Ok;
        }

        case kStrategySideDictA: {
            switch (extra & 0xF0) {
                case 0x10: return keyTokenRestore(in, n, cap, needed, out);
                case 0x20: return prefixTemplateRestore(in, n, cap, needed, out);
                case 0x40: return valueInterningRestore(in, n, cap, needed, out);
                default:
                    if (const InvStatus st = sizeAllowed(n, cap, needed);
                        st != InvStatus::Ok) return st;
                    out.assign(in, in + n);
                    return InvStatus::Ok;
            }
        }

        // 0x08 value interning, and 0x09 = value interning over a key-token (JSONH)
        // body: unwind VI first, then the key tokens - the reference order
        // (bindings/rust decompress.rs NULL_STRIPPED). These were IDENTITY here, so a
        // real interned frame came back as its STX/table/SOH bytes with rc 0 - a
        // silent misread, measured on pact/quantum-vectors/value-interning/. The
        // intermediate gets the caller's cap, as kStrategySchema's does: both stages
        // are non-shrinking, so it never legitimately exceeds the final output.
        case kStrategyValueDedup:
            return valueInterningRestore(in, n, cap, needed, out);
        case kStrategyNullStripped: {
            std::vector<uint8_t> mid;
            const InvStatus s = valueInterningRestore(in, n, cap, needed, mid);
            if (s != InvStatus::Ok) return s;
            return keyTokenRestore(mid.data(), mid.size(), cap, needed, out);
        }

        // REFUSED BY NAME (registry strategies.0x03 reservedRefused, 0x0a
        // refusedByReferences). No portable decoder inverts either; returning them as
        // identity was the fleet-wide misread 57febef6 closed. Unsupported (-2), never
        // a partial output.
        case kStrategyColumnar:
        case kStrategyUltraTiny:
            return InvStatus::Unsupported;

        // Identity after decompression.
        case kStrategyDefault:
        case kStrategyCompact:
        case kStrategyRaw:
        case kStrategyEngine:
            // Still gated: the copy is an allocation, and the zstd stage was
            // budgeted against the same cap, so this can only refuse when the
            // caller's buffer genuinely cannot hold the plaintext.
            if (const InvStatus st = sizeAllowed(n, cap, needed);
                st != InvStatus::Ok) return st;
            out.assign(in, in + n);
            return InvStatus::Ok;

        default:
            return InvStatus::Unsupported;
    }
}

/** Resolve a trained side dictionary, or Unsupported when none is reachable. */
inline InvStatus resolveDict(const DictProvider& dp, int kind, int index,
                             const unsigned char*& data, int& len) {
    if (!dp.fn) return InvStatus::Unsupported;
    data = nullptr;
    len = 0;
    if (dp.fn(kind, index, &data, &len, dp.user_data) != 0) return InvStatus::Unsupported;
    if (!data || len <= 0) return InvStatus::Unsupported;
    return InvStatus::Ok;
}

} // namespace detail

/**
 * Invert a Quantum payload body. `in` points AT the marker byte (offset 6 of the
 * BOOM frame); the caller has already validated the envelope and the flag.
 *
 * Returns Ok with `out` holding the plaintext, Unsupported for a marker this
 * build does not invert (nothing written), Corrupt for a damaged frame, or
 * LimitExceeded when a declared size or a work bound was breached.
 */
inline InvStatus inverseDecodeBody(const uint8_t* in, size_t n,
                                   const DictProvider& dict,
                                   InvLimits& limits,
                                   std::vector<uint8_t>& out) {
    out.clear();
    Marker m;
    const InvStatus ps = parseMarker(in, n, m);
    if (ps != InvStatus::Ok) return ps;

    const uint8_t* payload = in + m.payloadOffset;
    const size_t payload_len = n - m.payloadOffset;

    // ── compressor dispatch ────────────────────────────────────────────────
    // Packed integer series: the sub-marker selects the container, and the
    // varint form is NOT compressed at all.
    if (m.compressor == kCompressorIntArray) {
        if (!m.hasExtra) return InvStatus::Unsupported;
        if (m.extra == 0xAA) {
            // Intermediate <= 2*plaintext + 16 (see kMaxIntSeriesFrame), so a
            // valid frame never needs more than ~2*max_output. The cap can still
            // be exceeded by a VALID frame when the caller's buffer is simply
            // smaller than the plaintext, so this is the retryable capacity case
            // (-1 + needed), NOT a hard refusal: &limits.needed reports the
            // declared intermediate, the caller sizes up, and packedIntSeriesDecode
            // then reports the exact plaintext. The security property is intact
            // either way - nothing is allocated past the cap.
            const size_t cap = inflateCapFor(limits.max_output, 2, 32,
                                             kMaxIntSeriesFrame);
            std::vector<uint8_t> raw;
            const InvStatus s = detail::zstdInflate(payload, payload_len, raw,
                                                    cap, &limits.needed,
                                                    nullptr, 0, kMaxIntSeriesFrame);
            if (s != InvStatus::Ok) return s;
            return detail::packedIntSeriesDecode(raw.data(), raw.size(),
                                                 limits.max_output, &limits.needed,
                                                 out);
        }
        if (m.extra == 0xAB) {
            return detail::varintIntSeriesDecode(payload, payload_len,
                                                 limits.max_output, &limits.needed,
                                                 out);
        }
        return InvStatus::Unsupported;
    }

    // Markup-pattern dedup compresses against a trained side dictionary.
    if (m.compressor == kCompressorZstdHtml) {
        const unsigned char* d = nullptr;
        int dlen = 0;
        const int index = m.hasExtra ? static_cast<int>(m.extra) : 0;
        const InvStatus ds = detail::resolveDict(dict, kDictSideB, index, d, dlen);
        if (ds != InvStatus::Ok) return ds;
        std::vector<uint8_t> raw;
        const InvStatus s = detail::zstdInflate(payload, payload_len, raw,
                                                limits.max_output, &limits.needed,
                                                d, static_cast<size_t>(dlen));
        if (s != InvStatus::Ok) return s;
        return detail::markupPatternRestore(raw.data(), raw.size(),
                                            limits.max_output, &limits.needed, out);
    }

    // Anything else must be plain zstd. Compressor 0x02 is refused: the
    // reference decoder refuses it too, and brotli is BOOM's benchmark, never a
    // component (feedback_brotli_is_the_target_not_a_component).
    if (m.compressor != kCompressorZstd) return InvStatus::Unsupported;

    // ── strategy dispatch ──────────────────────────────────────────────────
    switch (m.strategy) {
        case kStrategySideDictA: {
            const unsigned char* d = nullptr;
            int dlen = 0;
            const InvStatus ds = detail::resolveDict(dict, kDictSideA,
                                                     m.extra & 0x0F, d, dlen);
            if (ds != InvStatus::Ok) return ds;
            std::vector<uint8_t> raw;
            const InvStatus s = detail::zstdInflate(payload, payload_len, raw,
                                                    limits.max_output, &limits.needed,
                                                    d, static_cast<size_t>(dlen));
            if (s != InvStatus::Ok) return s;
            return detail::reverseTransform(raw.data(), raw.size(), m.strategy,
                                            m.extra, limits.max_output,
                                            &limits.needed, out);
        }

        case kStrategySideDictB: {
            const unsigned char* d = nullptr;
            int dlen = 0;
            const InvStatus ds = detail::resolveDict(dict, kDictSideB,
                                                     m.extra & 0x7F, d, dlen);
            if (ds != InvStatus::Ok) return ds;
            // The block-sort bit adds a 4-byte prologue to the intermediate;
            // see kBlockSortPrologue.
            size_t stage_cap = limits.max_output;
            if ((m.extra & 0x80) && stage_cap <= kMaxPlaintext - kBlockSortPrologue) {
                stage_cap += kBlockSortPrologue;
            }
            std::vector<uint8_t> raw;
            const InvStatus s = detail::zstdInflate(payload, payload_len, raw,
                                                    stage_cap, &limits.needed,
                                                    d, static_cast<size_t>(dlen));
            if (s != InvStatus::Ok) return s;
            if (m.extra & 0x80) {
                return detail::blockSortDecode(raw.data(), raw.size(),
                                               limits.max_output, &limits.needed, out);
            }
            out.swap(raw);
            return InvStatus::Ok;
        }

        case kStrategyPatternDict: {
            // Self-contained: the dictionary travels in the frame, so this
            // needs no provider.
            if (!m.embeddedDict || m.embeddedDictLen == 0) return InvStatus::Corrupt;
            return detail::zstdInflate(payload, payload_len, out,
                                       limits.max_output, &limits.needed,
                                       m.embeddedDict, m.embeddedDictLen);
        }

        case kStrategyEngine: {
            // An engine sub-marker may carry its own container, in which case
            // the generic "valid after decompression" rule does NOT hold and
            // treating it as identity would hand back transformed bytes.
            switch (m.extra) {
                case kEngineRulePair:
                case kEngineRulePairValues: {
                    // The grammar frame's rule table is at most kRulePairMaxHeader
                    // bytes and is not part of the plaintext; its body is, so
                    // intermediate <= max_output + kRulePairMaxHeader for any
                    // valid frame (see kMaxRulePairFrame). Capping here rather
                    // than at a flat 64 MB is what stops a tiny frame forcing a
                    // 64 MB allocation before rulePairDecode's expansion gate
                    // runs. As with the packed series, a valid frame can exceed
                    // the cap when the caller's buffer is smaller than the
                    // plaintext, so this is the retryable capacity case: &needed
                    // lets the caller size up, and rulePairDecode then reports the
                    // exact expanded size.
                    const size_t cap = inflateCapFor(limits.max_output, 1,
                                                     kRulePairMaxHeader,
                                                     kMaxRulePairFrame);
                    std::vector<uint8_t> raw;
                    const InvStatus s = detail::zstdInflate(payload, payload_len, raw,
                                                            cap, &limits.needed,
                                                            nullptr, 0, kMaxRulePairFrame);
                    if (s != InvStatus::Ok) return s;
                    std::vector<uint8_t> expanded;
                    const InvStatus r = detail::rulePairDecode(raw.data(), raw.size(),
                                                               limits.max_output,
                                                               &limits.needed,
                                                               expanded);
                    if (r != InvStatus::Ok) return r;
                    if (m.extra == kEngineRulePairValues) {
                        return detail::valueInterningRestore(expanded.data(),
                                                             expanded.size(),
                                                             limits.max_output,
                                                             &limits.needed, out);
                    }
                    out.swap(expanded);
                    return InvStatus::Ok;
                }
                case kEngineSelfFramedA:
                case kEngineSelfFramedB:
                    // These two DISPATCH to their own containers in the reference,
                    // so identity would hand back transformed bytes. Not ported:
                    // refuse rather than corrupt.
                    return InvStatus::Unsupported;
                default:
                    // An UNASSIGNED / unrecognised engine sub-marker is REFUSED.
                    // The format defines no inverse for it, so returning the
                    // decompressed bytes as-is would hand back something that was
                    // transformed by an engine this build does not know - a
                    // silent misread. The reference decoders (TS fallback + Rust)
                    // were changed on 2026-11-09 to refuse it too, so this is
                    // byte-identical to them, not a unilateral divergence. The
                    // ASSIGNED set may differ by capability - a decoder that
                    // cannot invert a given engine refuses THAT one as well (see
                    // 0x40/0x50 above) - but a sub-marker no one assigned must
                    // never pass through.
                    return InvStatus::Unsupported;
            }
        }

        default: {
            // The zstd stage is capped at the caller's budget because every
            // transform reached from here is NON-SHRINKING: its intermediate is
            // never larger than the plaintext, so the budget is a sound bound on
            // it. Block-sort is the one exception - its payload carries a 4-byte
            // prologue, making the intermediate exactly 4 bytes bigger than the
            // output - so that 4 bytes is added rather than letting an
            // exactly-sized buffer be refused.
            size_t stage_cap = limits.max_output;
            if (m.strategy == kStrategyBlockSort &&
                stage_cap <= kMaxPlaintext - kBlockSortPrologue) {
                stage_cap += kBlockSortPrologue;
            }
            std::vector<uint8_t> raw;
            const InvStatus s = detail::zstdInflate(payload, payload_len, raw,
                                                    stage_cap, &limits.needed);
            if (s != InvStatus::Ok) return s;
            return detail::reverseTransform(raw.data(), raw.size(), m.strategy,
                                            m.extra, limits.max_output,
                                            &limits.needed, out);
        }
    }
}

} // namespace quantum
} // namespace boom
