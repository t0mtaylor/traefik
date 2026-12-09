// BOOM routing brain — header-only C++17 port of src/routing.
//
// WHY C++ FIRST. plugins/native/libboom_lz.* is how ELEVEN languages inherit
// behaviour (Go/CGO, Java + OpenJ9/JNA, Kotlin/JNA, .NET/P-Invoke,
// Swift/C-interop, Julia/ccall, Ruby/Fiddle, ruby-ext, php-ext, PHP/ext-ffi).
// A routing decision made here is a routing decision made in all of them, so
// this is the single highest-leverage port of the sixteen.
//
// The TABLE is not here. It lives in src/routing/routing-table.json and is
// GENERATED into routing_table.hpp by scripts/generate-routing-table.mjs.
// `node scripts/generate-routing-table.mjs --check` proves this header's data
// still matches the JSON, so a threshold cannot drift between languages the way
// the Micro ceiling did (`<` in four languages, `<=` in twelve, for two years).
//
// CONSTEXPR THROUGHOUT, deliberately. Every function below is usable in a
// constant expression, which means the `static_assert`s at the bottom of this
// file evaluate the real router AT COMPILE TIME. A band gap, an unreachable
// row or a row that forgets to price a profile is then a BUILD ERROR rather
// than a runtime surprise — the same three-layer discipline the LZ window
// ceilings got on 2026-10-10 after they were found silently clamping.
//
// NO THIRD-PARTY COMPRESSOR anywhere in this file or anything it selects.
// brotli / gzip / zlib / zstd / deflate are the benchmark BOOM exists to beat.
// When nothing survives, the body passes through UNCOMPRESSED.

#ifndef BOOM_ROUTING_HPP
#define BOOM_ROUTING_HPP

#include <cstddef>
#include <cstdint>
#include <string_view>

#include "routing_table.hpp"

namespace boom::routing {

// ---------------------------------------------------------------------------
// Vocabulary
// ---------------------------------------------------------------------------

enum class Exactness : std::uint8_t {
    // The consumer requires the ORIGINAL octets. The HTTP answer, and the
    // default. A document-kind engine is admitted only for an already-minified
    // body AND is then verified by BYTE comparison, so the gate proves itself.
    ByteExact,
    // A declared non-HTTP context where JSON normalisation is acceptable.
    ValueExact,
};

enum class CompareShape : std::uint8_t { Bytes, Value };

// Four codes, each naming a DIFFERENT knob: CodecUnavailable is a build problem,
// NotByteExact is the exactness gate working correctly, OverBudget is a CPU
// trade that raising `max_candidates` WOULD undo, and ProfileExcluded is the
// engine declaring it is not for this profile at all -- which no budget can
// override. Conflating the last two points a reader at a number that cannot
// help them.
enum class GateCode : std::uint8_t { CodecUnavailable, NotByteExact, OverBudget, ProfileExcluded, NeedsWholeBody };

enum class Decline : std::uint8_t {
    None,
    NotCompressible,
    BelowMinLength,
    NoEligibleEngine,
    CodecUnavailable,
};

/** Stable wire names for the codes, so logs and the conformance vectors agree. */
constexpr std::string_view gate_code_name(GateCode c) noexcept {
    switch (c) {
        case GateCode::CodecUnavailable: return "codec-unavailable";
        case GateCode::NotByteExact:     return "not-byte-exact";
        case GateCode::OverBudget:       return "over-budget";
        case GateCode::ProfileExcluded:  return "profile-excluded";
        case GateCode::NeedsWholeBody:   return "needs-whole-body";
    }
    return "";
}

constexpr std::string_view decline_name(Decline d) noexcept {
    switch (d) {
        case Decline::None:             return "";
        case Decline::NotCompressible:  return "not-compressible";
        case Decline::BelowMinLength:   return "below-min-length";
        case Decline::NoEligibleEngine: return "no-eligible-engine";
        case Decline::CodecUnavailable: return "codec-unavailable";
    }
    return "";
}

constexpr std::string_view engine_name(Engine e) noexcept {
    switch (e) {
        case Engine::micro:         return "micro";
        case Engine::binary_object: return "binary-object";
        case Engine::json_lz_turbo: return "json-lz-turbo";
        case Engine::quantum_json:  return "quantum-json";
        case Engine::columnar_entropy: return "columnar-entropy";
        case Engine::text_lz:       return "text-lz";
        case Engine::streaming_lz:  return "streaming-lz";
        case Engine::quantum_boom:  return "quantum-boom";
        case Engine::json_struct_ppmd:  return "json-struct-ppmd";
        case Engine::ppt28_interactive: return "ppt28-interactive";
        case Engine::ppt28_batch:       return "ppt28-batch";
        case Engine::ppmd_text:         return "ppmd-text";
        case Engine::json_ppmd_dict:    return "json-ppmd-dict";
    }
    return "";
}

/**
 * Everything the brain may look at.
 *
 * `size` is a plain integer and never an "unknown" sentinel. A chunked response
 * with no Content-Length is the NORMAL shape of a proxied API response and is
 * exactly where the nginx size-vs-content-type ordering bug hid for two years
 * (-73.2% on real chunked JSON). The caller must therefore buffer and pass a
 * TRUE size; there is no representation here for not knowing.
 */
struct Features {
    std::int64_t size = 0;
    Shape shape = Shape::Opaque;
    Exactness exactness = Exactness::ByteExact;
    /**
     * No insignificant whitespace outside string literals. NECESSARY but NOT
     * SUFFICIENT for "equals the canonical re-serialisation" — `{"a":1.0}`
     * passes this and still re-serialises differently. The byte comparison at
     * verify-on-selection is the authority; this is the cheap pre-filter that
     * stops an obviously pretty-printed body wasting an encode.
     */
    bool looks_minified = false;
    /**
     * The encoder will NOT be handed the whole body (a chunked path that has
     * committed to emitting frames before the body ends). False, the default,
     * means the whole body is in memory -- what every caller meant before the
     * field existed. True gates every engine not declared `streamable`.
     */
    bool streamed_body = false;
};

/** A bitset of the engines this BUILD can both encode and verify. */
struct Available {
    std::uint32_t bits = 0;

    constexpr bool has(Engine e) const noexcept {
        return (bits & (1u << static_cast<unsigned>(e))) != 0;
    }
    constexpr Available& add(Engine e) noexcept {
        bits |= (1u << static_cast<unsigned>(e));
        return *this;
    }
    static constexpr Available all() noexcept {
        Available a{};
        for (std::size_t i = 0; i < ENGINE_COUNT; i++) a.bits |= (1u << i);
        return a;
    }
    static constexpr Available none() noexcept { return Available{}; }
};

struct Candidate {
    Engine engine = Engine::micro;
    CompareShape compare = CompareShape::Bytes;
    int quality = -1;  // -1 when the engine has none
};

struct GatedEngine {
    Engine engine = Engine::micro;
    GateCode code = GateCode::CodecUnavailable;
};

/** The decision. `candidate_count == 0` exactly when `decline != None`. */
struct Decision {
    std::string_view band;
    std::string_view row;  // empty when the band had no row for this shape
    Decline decline = Decline::None;
    std::size_t candidate_count = 0;
    std::array<Candidate, MAX_ROW_CANDIDATES> candidates{};
    std::size_t gated_count = 0;
    std::array<GatedEngine, MAX_ROW_CANDIDATES> gated{};
};

// ---------------------------------------------------------------------------
// Table access
// ---------------------------------------------------------------------------

/** The band for a size. Binary search, so the cost stays O(log B). */
constexpr const Band& band_for(std::int64_t size) noexcept {
    std::size_t lo = 0;
    std::size_t hi = BANDS.size() - 1;
    while (lo < hi) {
        const std::size_t mid = (lo + hi + 1) / 2;
        if (BANDS[mid].min_size <= size) lo = mid;
        else hi = mid - 1;
    }
    return BANDS[lo];
}

constexpr const EngineSpec& spec_for(Engine e) noexcept {
    return ENGINE_SPECS[static_cast<std::size_t>(e)];
}

/**
 * The comparison a candidate earns.
 *
 * An octets engine is always byte-compared. A DOCUMENT engine under ByteExact
 * is ALSO byte-compared, and that upgrade is the load-bearing half of the gate:
 * if the normalisation was not a no-op the comparison fails and the candidate
 * is dropped. It also makes the integer blind spot vanish —
 * 12345678901234567890 re-serialises as ...567000, the bytes differ, done.
 */
constexpr CompareShape compare_for(EngineKind kind, Exactness ex) noexcept {
    if (kind == EngineKind::Octets) return CompareShape::Bytes;
    return ex == Exactness::ByteExact ? CompareShape::Bytes : CompareShape::Value;
}

/**
 * True when some band ABOVE this size carries a row for this shape, i.e. the
 * body is merely too small rather than a shape we never compress. Keeps
 * `below-min-length` and `not-compressible` from being confused in a log.
 */
constexpr bool shape_appears_above(Shape shape, std::int64_t size) noexcept {
    for (const Band& b : BANDS) {
        if (b.min_size <= size) continue;
        if (b.rows[static_cast<std::size_t>(shape)].present) return true;
    }
    return false;
}

// ---------------------------------------------------------------------------
// The decision
// ---------------------------------------------------------------------------

/**
 * Choose the candidates for one body.
 *
 * SIZE FIRST, structurally: the band is selected before any row exists to ask
 * about, so the content-type-before-size mistake is unrepresentable here
 * rather than merely discouraged.
 *
 * The candidate loop asks AVAILABILITY, then the EXACTNESS GATE, then the
 * engine's declared PROFILES (and the row's per-candidate restriction), then
 * WHOLE-BODY (a streamed body admits only `streamable` engines), then the
 * BUDGET, in that order. The chosen set is
 * identical whichever order the eligibility rules run in, but asking
 * affordability first makes a gated engine report as `over-budget`, which sends
 * a reader to the CPU knob when the real answer is that the engine was never
 * allowed to serve this body. The profile rule in particular MUST precede the
 * budget: a batch-only engine would otherwise consume an interactive slot.
 */
constexpr Decision route(const Features& f, Available available,
                         Profile profile = Profile::Interactive) noexcept {
    Decision d{};
    const Band& band = band_for(f.size);
    d.band = band.id;

    if (f.shape == Shape::Opaque) {
        d.decline = Decline::NotCompressible;
        return d;
    }

    const Row& row = band.rows[static_cast<std::size_t>(f.shape)];
    if (!row.present) {
        d.decline = shape_appears_above(f.shape, f.size) ? Decline::BelowMinLength
                                                         : Decline::NotCompressible;
        return d;
    }
    d.row = row.id;

    if (f.size < row.min_size) {
        d.decline = Decline::BelowMinLength;
        return d;
    }

    const std::size_t budget = row.max_candidates[static_cast<std::size_t>(profile)];
    bool only_unavailable = true;

    for (std::size_t i = 0; i < row.candidate_count; i++) {
        const Engine e = row.candidates[i];
        const EngineSpec& spec = spec_for(e);

        if (!available.has(e)) {
            d.gated[d.gated_count++] = {e, GateCode::CodecUnavailable};
            continue;
        }
        if (spec.kind == EngineKind::Document && f.exactness == Exactness::ByteExact &&
            !f.looks_minified) {
            d.gated[d.gated_count++] = {e, GateCode::NotByteExact};
            only_unavailable = false;
            continue;
        }
        if (!spec.profiles[static_cast<std::size_t>(profile)] ||
            !row.candidate_profiles[i][static_cast<std::size_t>(profile)]) {
            d.gated[d.gated_count++] = {e, GateCode::ProfileExcluded};
            only_unavailable = false;
            continue;
        }
        if (f.streamed_body && !spec.streamable) {
            d.gated[d.gated_count++] = {e, GateCode::NeedsWholeBody};
            only_unavailable = false;
            continue;
        }
        if (d.candidate_count >= budget) {
            d.gated[d.gated_count++] = {e, GateCode::OverBudget};
            only_unavailable = false;
            continue;
        }
        d.candidates[d.candidate_count++] = {e, compare_for(spec.kind, f.exactness), row.quality};
    }

    if (d.candidate_count == 0) {
        // "Nothing is built in" is a build problem; "the gate took everything"
        // is the gate working. Conflating them in a log makes a success look
        // like a defect.
        d.decline = only_unavailable ? Decline::CodecUnavailable : Decline::NoEligibleEngine;
    }
    return d;
}

// ---------------------------------------------------------------------------
// Probes — one pass, no allocation
// ---------------------------------------------------------------------------

constexpr bool is_space(unsigned char b) noexcept {
    return b == 0x20 || b == 0x09 || b == 0x0a || b == 0x0d;
}

/** First non-whitespace byte, or -1 for an empty / all-whitespace body. */
constexpr int first_non_space_byte(const unsigned char* body, std::size_t len) noexcept {
    for (std::size_t i = 0; i < len; i++) {
        if (!is_space(body[i])) return static_cast<int>(body[i]);
    }
    return -1;
}

constexpr bool has_boom_magic(const unsigned char* body, std::size_t len) noexcept {
    return len >= 4 && body[0] == 0x42 && body[1] == 0x4f && body[2] == 0x4f && body[3] == 0x4d;
}

/**
 * No insignificant whitespace outside string literals.
 *
 * The gate's pre-filter. Pretty-printed JSON is the overwhelmingly common
 * failing case and this catches all of it in one pass: 42 of the 156 real
 * payloads in benchmarks/micro-json/corpus and all six pact/fixtures bodies are
 * pretty-printed on disk.
 */
constexpr bool looks_minified(const unsigned char* body, std::size_t len) noexcept {
    bool in_string = false;
    bool escaped = false;
    for (std::size_t i = 0; i < len; i++) {
        const unsigned char b = body[i];
        if (in_string) {
            if (escaped) escaped = false;
            else if (b == 0x5c) escaped = true;
            else if (b == 0x22) in_string = false;
            continue;
        }
        if (b == 0x22) {
            in_string = true;
            continue;
        }
        if (is_space(b)) return false;
    }
    return true;
}

/** Lower-case a byte without a locale. */
constexpr unsigned char lower(unsigned char c) noexcept {
    return (c >= 'A' && c <= 'Z') ? static_cast<unsigned char>(c - 'A' + 'a') : c;
}

/** Strip parameters and case-fold a Content-Type into a comparable view. */
inline std::string_view bare_content_type(std::string_view ct, char* buf,
                                          std::size_t buf_len) noexcept {
    const std::size_t semi = ct.find(';');
    std::string_view head = semi == std::string_view::npos ? ct : ct.substr(0, semi);
    while (!head.empty() && is_space(static_cast<unsigned char>(head.front()))) head.remove_prefix(1);
    while (!head.empty() && is_space(static_cast<unsigned char>(head.back()))) head.remove_suffix(1);
    const std::size_t n = head.size() < buf_len ? head.size() : buf_len;
    for (std::size_t i = 0; i < n; i++) buf[i] = static_cast<char>(lower(static_cast<unsigned char>(head[i])));
    return std::string_view(buf, n);
}

constexpr bool ends_with(std::string_view s, std::string_view suffix) noexcept {
    return s.size() >= suffix.size() && s.substr(s.size() - suffix.size()) == suffix;
}

constexpr bool claims_json(std::string_view bare) noexcept {
    return bare == "application/json" || bare == "text/json" || ends_with(bare, "+json");
}

/** Content types eligible for the `text` shape. JSON is handled separately. */
inline constexpr std::array<std::string_view, 9> DEFAULT_TEXT_TYPES{{
    "application/javascript", "application/xhtml+xml", "application/xml",
    "image/svg+xml", "text/css", "text/html", "text/javascript",
    "text/plain", "text/xml",
}};

constexpr bool claims_text(std::string_view bare) noexcept {
    for (std::string_view t : DEFAULT_TEXT_TYPES) {
        if (bare == t) return true;
    }
    return ends_with(bare, "+xml");
}

/** True when `first` can begin a JSON document: { [ " - 0-9 t f n. */
constexpr bool is_json_start(int first) noexcept {
    return first == '{' || first == '[' || first == '"' || first == '-' ||
           (first >= '0' && first <= '9') || first == 't' || first == 'f' || first == 'n';
}

/** True when the body starts with the UTF-8 byte-order mark EF BB BF. */
constexpr bool has_utf8_bom(const unsigned char* body, std::size_t len) noexcept {
    return len >= 3 && body[0] == 0xef && body[1] == 0xbb && body[2] == 0xbf;
}

/**
 * Strict, linear UTF-8 validation (Unicode Table 3-7): rejects overlong forms,
 * UTF-16 surrogates encoded as UTF-8 (CESU-8), code points above U+10FFFF, stray
 * continuation bytes and truncated sequences. A byte-for-byte port of
 * isValidUtf8 in src/routing/probe.ts; the shared classify vectors pin that the
 * JS, Go and C++ ports agree.
 */
constexpr bool valid_utf8(const unsigned char* b, std::size_t n) noexcept {
    std::size_t i = 0;
    while (i < n) {
        const unsigned c = b[i];
        if (c < 0x80) {
            i++;
        } else if (c >= 0xc2 && c <= 0xdf) {
            if (i + 1 >= n || (b[i + 1] & 0xc0) != 0x80) return false;
            i += 2;
        } else if (c >= 0xe0 && c <= 0xef) {
            if (i + 2 >= n) return false;
            const unsigned lo = c == 0xe0 ? 0xa0 : 0x80;  // no overlongs
            const unsigned hi = c == 0xed ? 0x9f : 0xbf;  // no surrogates
            if (b[i + 1] < lo || b[i + 1] > hi || (b[i + 2] & 0xc0) != 0x80) return false;
            i += 3;
        } else if (c >= 0xf0 && c <= 0xf4) {
            if (i + 3 >= n) return false;
            const unsigned lo = c == 0xf0 ? 0x90 : 0x80;  // no overlongs
            const unsigned hi = c == 0xf4 ? 0x8f : 0xbf;  // nothing above U+10FFFF
            if (b[i + 1] < lo || b[i + 1] > hi || (b[i + 2] & 0xc0) != 0x80 || (b[i + 3] & 0xc0) != 0x80) {
                return false;
            }
            i += 4;
        } else {
            return false;  // 80..C1 as a lead byte, or F5..FF
        }
    }
    return true;
}

/**
 * Classify the body.
 *
 * A Content-Type is a CLAIM; the first byte is EVIDENCE, and where they
 * disagree the evidence wins — `application/json` whose first non-space byte is
 * `<` is not JSON, and routing it to a JSON engine buys a guaranteed-failed
 * encode. The reverse is NOT symmetric: JSON mislabelled `text/plain` stays
 * `text`, because Content-Type is what the client dispatches on and a shape the
 * client cannot guess is not a shape we may encode to.
 *
 * ORDER OF CHECKS (identical to classifyShape in src/routing/probe.ts, which
 * states the reasons; pinned by the shared classify vectors): BOOM magic ->
 * BoomBinary; no Content-Type -> Opaque; Content-Type claims JSON: skip ONE
 * leading UTF-8 BOM, a first non-space byte (after it) that is not a JSON start
 * -> Text, a BOM -> JsonOctets, a body that is not valid UTF-8 -> JsonOctets,
 * otherwise Json; Content-Type claims text -> Text; otherwise Opaque.
 */
inline Shape classify_shape(const unsigned char* body, std::size_t len,
                            std::string_view content_type) noexcept {
    if (has_boom_magic(body, len)) return Shape::BoomBinary;
    char buf[128];
    const std::string_view bare = bare_content_type(content_type, buf, sizeof(buf));
    if (bare.empty()) return Shape::Opaque;
    if (claims_json(bare)) {
        const bool bom = has_utf8_bom(body, len);
        const std::size_t skip = bom ? 3 : 0;
        if (!is_json_start(first_non_space_byte(body + skip, len - skip))) return Shape::Text;
        if (bom || !valid_utf8(body, len)) return Shape::JsonOctets;
        return Shape::Json;
    }
    if (claims_text(bare)) return Shape::Text;
    return Shape::Opaque;
}

/**
 * Compute every feature the brain reads.
 *
 * `exactness` is a CALLER DECLARATION, never inferred, and defaults to the safe
 * one so a caller who has thought about none of this still gets correct
 * behaviour.
 */
inline Features probe(const unsigned char* body, std::size_t len, std::string_view content_type,
                      Exactness exactness = Exactness::ByteExact) noexcept {
    Features f{};
    f.size = static_cast<std::int64_t>(len);
    f.shape = classify_shape(body, len, content_type);
    f.exactness = exactness;
    f.looks_minified = f.shape == Shape::Json && looks_minified(body, len);
    return f;
}

// ---------------------------------------------------------------------------
// Compile-time validation of the GENERATED table
// ---------------------------------------------------------------------------
//
// The TypeScript reference validates the table at module load. Here the same
// proofs run in the COMPILER, so a malformed table cannot be built at all. That
// is the strongest form available and it is the shape CLAUDE.md asks for after
// the LZ window clamps: "Raising a window past its table is now a BUILD ERROR."

namespace detail {

constexpr bool bands_are_total() noexcept {
    if (BANDS.empty()) return false;
    std::int64_t expected = 0;
    for (std::size_t i = 0; i < BANDS.size(); i++) {
        if (BANDS[i].min_size != expected) return false;
        const bool last = i + 1 == BANDS.size();
        if (last) {
            if (BANDS[i].max_size != -1) return false;
        } else {
            if (BANDS[i].max_size <= BANDS[i].min_size) return false;
            expected = BANDS[i].max_size;
        }
    }
    return true;
}

constexpr bool rows_are_well_formed() noexcept {
    for (const Band& b : BANDS) {
        for (std::size_t s = 0; s < b.rows.size(); s++) {
            const Row& r = b.rows[s];
            if (!r.present) continue;
            if (r.candidate_count == 0 || r.candidate_count > MAX_ROW_CANDIDATES) return false;
            if (r.min_size < b.min_size) return false;
            if (b.max_size != -1 && r.min_size >= b.max_size) return false;
            for (std::size_t p = 0; p < PROFILE_COUNT; p++) {
                if (r.max_candidates[p] < 1 || r.max_candidates[p] > r.candidate_count) return false;
                // every profile needs at least one admitted candidate
                bool reachable = false;
                for (std::size_t i = 0; i < r.candidate_count; i++) {
                    if (spec_for(r.candidates[i]).profiles[p] && r.candidate_profiles[i][p]) reachable = true;
                }
                if (!reachable) return false;
            }
            for (std::size_t i = 0; i < r.candidate_count; i++) {
                const Engine e = r.candidates[i];
                if (static_cast<std::size_t>(e) >= ENGINE_COUNT) return false;
                if (!spec_for(e).shapes[s]) return false;  // engine rejects this shape
                for (std::size_t j = 0; j < i; j++) {
                    if (r.candidates[j] == e) return false;  // duplicate
                }
            }
        }
    }
    return true;
}

/** Every engine's spec must sit at its own enum index, or spec_for() lies. */
constexpr bool specs_are_indexed() noexcept {
    for (std::size_t i = 0; i < ENGINE_COUNT; i++) {
        if (static_cast<std::size_t>(ENGINE_SPECS[i].id) != i) return false;
    }
    return true;
}

}  // namespace detail

static_assert(TABLE_SCHEMA == 1, "routing_table.hpp was generated from a different schema");
static_assert(detail::specs_are_indexed(), "ENGINE_SPECS is not indexed by Engine");
static_assert(detail::bands_are_total(),
              "routing table bands must be contiguous from 0 with the last unbounded");
static_assert(detail::rows_are_well_formed(),
              "a routing row is malformed: empty, mispriced, out of its band, duplicated, "
              "names an engine that rejects its shape, or leaves a profile with no candidate");
static_assert(route(Features{65536, Shape::Text, Exactness::ByteExact, false, true}, Available::all())
                      .candidate_count == 1 &&
                  route(Features{65536, Shape::Text, Exactness::ByteExact, false, true}, Available::all())
                          .candidates[0]
                          .engine == Engine::streaming_lz,
              "a STREAMED body must admit only streamable engines");

// Spot-check the router itself at compile time, so the three invariants this
// component exists for are proved by the BUILD and not only by a test run.
static_assert(route(Features{15, Shape::Json, Exactness::ByteExact, true}, Available::all())
                  .decline == Decline::BelowMinLength,
              "the JSON floor must be exclusive below 16");
static_assert(route(Features{16, Shape::Json, Exactness::ByteExact, true}, Available::all())
                  .candidate_count > 0,
              "the JSON floor must be INCLUSIVE at 16");
static_assert(route(Features{1000, Shape::Json, Exactness::ByteExact, false}, Available::all())
                      .candidates[0]
                      .engine == Engine::micro,
              "a non-minified JSON body must still get a byte-exact candidate");
static_assert(route(Features{1000, Shape::Json, Exactness::ByteExact, false}, Available::all())
                  .gated[0].code == GateCode::NotByteExact,
              "a document engine must be gated out of a non-minified byte-exact body");
static_assert(compare_for(EngineKind::Document, Exactness::ByteExact) == CompareShape::Bytes,
              "a document engine admitted under byte-exact must be BYTE compared");
static_assert(compare_for(EngineKind::Document, Exactness::ValueExact) == CompareShape::Value,
              "a document engine under value-exact is value compared");

}  // namespace boom::routing

#endif  // BOOM_ROUTING_HPP
