// GENERATED FILE - DO NOT EDIT.
// Source: src/routing/routing-table.json
// Regenerate: node scripts/generate-routing-table.mjs
// Verify:     node scripts/generate-routing-table.mjs --check


#ifndef BOOM_ROUTING_TABLE_HPP
#define BOOM_ROUTING_TABLE_HPP

#include <array>
#include <cstdint>
#include <string_view>

namespace boom::routing {

inline constexpr int TABLE_SCHEMA = 1;

enum class Engine : std::uint8_t {
    micro,
    binary_object,
    json_lz_turbo,
    columnar_entropy,
    quantum_json,
    json_struct_ppmd,
    text_lz,
    ppt28_interactive,
    ppt28_batch,
    streaming_lz,
    ppmd_text,
    quantum_boom,
    json_ppmd_dict,
};
inline constexpr std::size_t ENGINE_COUNT = 13;

enum class EngineKind : std::uint8_t { Octets, Document };
enum class Shape : std::uint8_t { Json, Text, BoomBinary, Opaque, JsonOctets };
inline constexpr std::size_t SHAPE_COUNT = 5;
enum class Profile : std::uint8_t { Interactive, Batch };
inline constexpr std::size_t PROFILE_COUNT = 2;

struct EngineSpec {
    Engine id;
    EngineKind kind;
    std::string_view wire;
    std::array<bool, SHAPE_COUNT> shapes;  // indexed by Shape
    // CPU profiles this engine may be CHOSEN in, indexed by Profile.
    // A `profiles` absent from the JSON emits all-true here: the
    // artifact never encodes "unspecified", so no reader has to
    // decide whether that means none or all.
    std::array<bool, PROFILE_COUNT> profiles;
    // Emits frames from a STREAMED body in bounded memory. False means it
    // needs the whole body and is gated NeedsWholeBody on a streamed path.
    bool streamable;
};

inline constexpr std::array<EngineSpec, 13> ENGINE_SPECS{{
    {Engine::micro, EngineKind::Octets, "self-framed 0xB1 coded / 0xB9 stored", {true, false, false, false, false}, {true, true}, false},
    {Engine::binary_object, EngineKind::Document, "BOOM v1 flag 0x00, or 0x01 with the shared dictionary", {true, false, false, false, false}, {true, true}, false},
    {Engine::json_lz_turbo, EngineKind::Document, "BOOM v2 flag 0x16", {true, false, false, false, false}, {false, true}, false},
    {Engine::columnar_entropy, EngineKind::Document, "self-framed 0xC1 coded / 0xC9 stored", {true, false, false, false, false}, {true, true}, false},
    {Engine::quantum_json, EngineKind::Octets, "BOOM v2 flag 0x25, Quantum JSON (RAW+ZSTD strategy 0x51 via libboom_lz)", {true, false, false, false, true}, {false, true}, false},
    {Engine::json_struct_ppmd, EngineKind::Octets, "BOOM v2 flag 0x29, structural PPMd JSON (DEDUP / SPLIT / TOKPACK / TOKREF)", {true, false, false, false, false}, {true, true}, false},
    {Engine::text_lz, EngineKind::Octets, "BOOM v2 flag 0x01, store guard emits 0x06", {true, true, false, false, true}, {true, true}, false},
    {Engine::ppt28_interactive, EngineKind::Octets, "BOOM v2 flag 0x28, primed PPMd text, encoder mode interactive", {true, true, false, false, true}, {true, true}, false},
    {Engine::ppt28_batch, EngineKind::Octets, "BOOM v2 flag 0x28, primed PPMd text, encoder mode batch (CM at any size)", {true, true, false, false, true}, {false, true}, false},
    {Engine::streaming_lz, EngineKind::Octets, "BOOM v2 flag 0x81", {true, true, false, false, true}, {true, true}, true},
    {Engine::ppmd_text, EngineKind::Octets, "BOOM v2 flag 0x1B (two methods: var.H 0x02 length-prefixed, var.I 0x01 EndMarker)", {false, true, false, false, false}, {false, true}, false},
    {Engine::quantum_boom, EngineKind::Octets, "BOOM v2 flag 0x26", {false, false, true, false, false}, {true, true}, false},
    {Engine::json_ppmd_dict, EngineKind::Octets, "BOOM v2 flag 0x27, dict-primed PPMd over the exact bytes", {false, false, false, false, true}, {false, true}, false},
}};

inline constexpr std::size_t MAX_ROW_CANDIDATES = 9;

struct Row {
    bool present;
    std::string_view id;
    std::int64_t min_size;
    int quality;  // -1 when the engine has none
    std::size_t candidate_count;
    std::array<Engine, MAX_ROW_CANDIDATES> candidates;
    std::array<std::size_t, PROFILE_COUNT> max_candidates;  // indexed by Profile
    // Row-level profile restriction per candidate (indexed like `candidates`,
    // then by Profile), ANDed with the engine spec. All-true = unrestricted.
    std::array<std::array<bool, PROFILE_COUNT>, MAX_ROW_CANDIDATES> candidate_profiles;
};

struct Band {
    std::string_view id;
    std::int64_t min_size;
    std::int64_t max_size;  // -1 means unbounded
    std::array<Row, SHAPE_COUNT> rows;  // indexed by Shape
};

inline constexpr std::array<Band, 3> BANDS{{
    {
      "sub-rans", 0, 2048,
      {{
        {true, "sub-rans-json", 16, -1, 4, {Engine::micro, Engine::binary_object, Engine::ppt28_interactive, Engine::columnar_entropy, Engine::micro, Engine::micro, Engine::micro, Engine::micro, Engine::micro}, {3, 4}, {{{true, true}, {true, true}, {true, true}, {true, true}, {true, true}, {true, true}, {true, true}, {true, true}, {true, true}}}},
        {true, "sub-rans-text", 256, -1, 1, {Engine::ppt28_interactive, Engine::ppt28_interactive, Engine::ppt28_interactive, Engine::ppt28_interactive, Engine::ppt28_interactive, Engine::ppt28_interactive, Engine::ppt28_interactive, Engine::ppt28_interactive, Engine::ppt28_interactive}, {1, 1}, {{{true, true}, {true, true}, {true, true}, {true, true}, {true, true}, {true, true}, {true, true}, {true, true}, {true, true}}}},
        {true, "sub-rans-boom", 50, -1, 1, {Engine::quantum_boom, Engine::quantum_boom, Engine::quantum_boom, Engine::quantum_boom, Engine::quantum_boom, Engine::quantum_boom, Engine::quantum_boom, Engine::quantum_boom, Engine::quantum_boom}, {1, 1}, {{{true, true}, {true, true}, {true, true}, {true, true}, {true, true}, {true, true}, {true, true}, {true, true}, {true, true}}}},
        {false, "", 0, -1, 0, {}, {0, 0}, {}},
        {true, "sub-rans-json-octets", 16, 6, 4, {Engine::json_ppmd_dict, Engine::text_lz, Engine::ppt28_interactive, Engine::quantum_json, Engine::json_ppmd_dict, Engine::json_ppmd_dict, Engine::json_ppmd_dict, Engine::json_ppmd_dict, Engine::json_ppmd_dict}, {2, 4}, {{{true, true}, {true, true}, {true, true}, {true, true}, {true, true}, {true, true}, {true, true}, {true, true}, {true, true}}}},
      }},
    },
    {
      "buffered", 2048, 10240,
      {{
        {true, "buffered-json", 2048, 6, 6, {Engine::micro, Engine::binary_object, Engine::text_lz, Engine::ppt28_interactive, Engine::ppt28_batch, Engine::columnar_entropy, Engine::micro, Engine::micro, Engine::micro}, {4, 6}, {{{true, true}, {true, true}, {true, true}, {true, true}, {true, true}, {true, true}, {true, true}, {true, true}, {true, true}}}},
        {true, "buffered-text", 2048, 6, 4, {Engine::ppt28_interactive, Engine::text_lz, Engine::ppt28_batch, Engine::ppmd_text, Engine::ppt28_interactive, Engine::ppt28_interactive, Engine::ppt28_interactive, Engine::ppt28_interactive, Engine::ppt28_interactive}, {2, 4}, {{{true, true}, {true, true}, {true, true}, {true, true}, {true, true}, {true, true}, {true, true}, {true, true}, {true, true}}}},
        {true, "buffered-boom", 2048, -1, 1, {Engine::quantum_boom, Engine::quantum_boom, Engine::quantum_boom, Engine::quantum_boom, Engine::quantum_boom, Engine::quantum_boom, Engine::quantum_boom, Engine::quantum_boom, Engine::quantum_boom}, {1, 1}, {{{true, true}, {true, true}, {true, true}, {true, true}, {true, true}, {true, true}, {true, true}, {true, true}, {true, true}}}},
        {false, "", 0, -1, 0, {}, {0, 0}, {}},
        {false, "", 0, -1, 0, {}, {0, 0}, {}},
      }},
    },
    {
      "streamed", 10240, -1,
      {{
        {true, "streamed-json", 10240, 6, 9, {Engine::streaming_lz, Engine::columnar_entropy, Engine::micro, Engine::text_lz, Engine::json_struct_ppmd, Engine::ppt28_interactive, Engine::quantum_json, Engine::json_lz_turbo, Engine::ppt28_batch}, {6, 9}, {{{true, true}, {true, true}, {true, true}, {true, true}, {true, true}, {true, true}, {true, true}, {true, true}, {true, true}}}},
        {true, "streamed-text", 10240, 6, 5, {Engine::streaming_lz, Engine::ppt28_batch, Engine::ppmd_text, Engine::text_lz, Engine::ppt28_interactive, Engine::streaming_lz, Engine::streaming_lz, Engine::streaming_lz, Engine::streaming_lz}, {2, 4}, {{{true, true}, {true, true}, {true, true}, {false, true}, {true, true}, {true, true}, {true, true}, {true, true}, {true, true}}}},
        {true, "streamed-boom", 10240, -1, 1, {Engine::quantum_boom, Engine::quantum_boom, Engine::quantum_boom, Engine::quantum_boom, Engine::quantum_boom, Engine::quantum_boom, Engine::quantum_boom, Engine::quantum_boom, Engine::quantum_boom}, {1, 1}, {{{true, true}, {true, true}, {true, true}, {true, true}, {true, true}, {true, true}, {true, true}, {true, true}, {true, true}}}},
        {false, "", 0, -1, 0, {}, {0, 0}, {}},
        {true, "streamed-json-octets", 10240, 6, 5, {Engine::streaming_lz, Engine::ppt28_interactive, Engine::json_ppmd_dict, Engine::quantum_json, Engine::ppt28_batch, Engine::streaming_lz, Engine::streaming_lz, Engine::streaming_lz, Engine::streaming_lz}, {2, 5}, {{{true, true}, {true, true}, {true, true}, {true, true}, {true, true}, {true, true}, {true, true}, {true, true}, {true, true}}}},
      }},
    },
}};

}  // namespace boom::routing

#endif  // BOOM_ROUTING_TABLE_HPP
