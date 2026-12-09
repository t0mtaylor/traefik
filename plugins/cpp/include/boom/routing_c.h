/* GENERATED FILE - DO NOT EDIT.
 * Source: src/routing/routing-table.json
 * Regenerate: node scripts/generate-server-codec-tables.mjs
 * Verify:     node scripts/generate-server-codec-tables.mjs --check */

#ifndef BOOM_ROUTING_C_H
#define BOOM_ROUTING_C_H

#include <stdint.h>

#ifdef __cplusplus
extern "C" {
#endif

/* sha256 of the routing-table.json this header was generated from, for logs. */
#define BOOM_ROUTING_TABLE_SHA256 "7b188e86a02f41cb5ff5ed8370e9ba5f1bb333d0e3ce9b1dc50299bc663a5866"

/* X(ENUM_SUFFIX, value, "engine-id"): the impl static_asserts each name against the C++ router. */
#define BOOM_ROUTING_ENGINES(X) \
    X(MICRO, 0, "micro") \
    X(BINARY_OBJECT, 1, "binary-object") \
    X(JSON_LZ_TURBO, 2, "json-lz-turbo") \
    X(COLUMNAR_ENTROPY, 3, "columnar-entropy") \
    X(QUANTUM_JSON, 4, "quantum-json") \
    X(JSON_STRUCT_PPMD, 5, "json-struct-ppmd") \
    X(TEXT_LZ, 6, "text-lz") \
    X(PPT28_INTERACTIVE, 7, "ppt28-interactive") \
    X(PPT28_BATCH, 8, "ppt28-batch") \
    X(STREAMING_LZ, 9, "streaming-lz") \
    X(PPMD_TEXT, 10, "ppmd-text") \
    X(QUANTUM_BOOM, 11, "quantum-boom") \
    X(JSON_PPMD_DICT, 12, "json-ppmd-dict")

typedef enum boom_engine {
    BOOM_ENGINE_MICRO = 0,  /* self-framed 0xB1 coded / 0xB9 stored */
    BOOM_ENGINE_BINARY_OBJECT = 1,  /* BOOM v1 flag 0x00, or 0x01 with the shared dictionary */
    BOOM_ENGINE_JSON_LZ_TURBO = 2,  /* BOOM v2 flag 0x16 */
    BOOM_ENGINE_COLUMNAR_ENTROPY = 3,  /* self-framed 0xC1 coded / 0xC9 stored */
    BOOM_ENGINE_QUANTUM_JSON = 4,  /* BOOM v2 flag 0x25, Quantum JSON (RAW+ZSTD strategy 0x51 via libboom_lz) */
    BOOM_ENGINE_JSON_STRUCT_PPMD = 5,  /* BOOM v2 flag 0x29, structural PPMd JSON (DEDUP / SPLIT / TOKPACK / TOKREF) */
    BOOM_ENGINE_TEXT_LZ = 6,  /* BOOM v2 flag 0x01, store guard emits 0x06 */
    BOOM_ENGINE_PPT28_INTERACTIVE = 7,  /* BOOM v2 flag 0x28, primed PPMd text, encoder mode interactive */
    BOOM_ENGINE_PPT28_BATCH = 8,  /* BOOM v2 flag 0x28, primed PPMd text, encoder mode batch (CM at any size) */
    BOOM_ENGINE_STREAMING_LZ = 9,  /* BOOM v2 flag 0x81 */
    BOOM_ENGINE_PPMD_TEXT = 10,  /* BOOM v2 flag 0x1B (two methods: var.H 0x02 length-prefixed, var.I 0x01 EndMarker) */
    BOOM_ENGINE_QUANTUM_BOOM = 11,  /* BOOM v2 flag 0x26 */
    BOOM_ENGINE_JSON_PPMD_DICT = 12,  /* BOOM v2 flag 0x27, dict-primed PPMd over the exact bytes */
} boom_engine;
#define BOOM_ENGINE_COUNT 13
#define BOOM_ENGINE_BIT(e) (1u << (unsigned)(e))

typedef enum boom_shape {
    BOOM_SHAPE_JSON = 0,
    BOOM_SHAPE_TEXT = 1,
    BOOM_SHAPE_BOOM_BINARY = 2,
    BOOM_SHAPE_OPAQUE = 3,
    BOOM_SHAPE_JSON_OCTETS = 4,
} boom_shape;
#define BOOM_SHAPE_COUNT 5

typedef enum boom_profile {
    BOOM_PROFILE_INTERACTIVE = 0,
    BOOM_PROFILE_BATCH = 1,
} boom_profile;

typedef enum boom_route_decline {
    BOOM_DECLINE_NONE = 0,
    BOOM_DECLINE_NOT_COMPRESSIBLE = 1,
    BOOM_DECLINE_BELOW_MIN_LENGTH = 2,
    BOOM_DECLINE_NO_ELIGIBLE_ENGINE = 3,
    BOOM_DECLINE_CODEC_UNAVAILABLE = 4,
} boom_route_decline;

typedef enum boom_route_gate {
    BOOM_GATE_CODEC_UNAVAILABLE = 0,
    BOOM_GATE_NOT_BYTE_EXACT = 1,
    BOOM_GATE_OVER_BUDGET = 2,
    BOOM_GATE_PROFILE_EXCLUDED = 3,
    BOOM_GATE_NEEDS_WHOLE_BODY = 4,
} boom_route_gate;

/* Request-path encoder pruning (engine `requestPath`, never wire): codec mode values, then each
 * engine's knobs. An engine without `requestPath` gets no define. */
#define BOOM_PPT_PRUNE_CASCADE 1
#define BOOM_PPT_PRUNE_NO_LRD 2
#define BOOM_PPT_PRUNE_CASCADE_NO_LRD 3
#define BOOM_PPT_PRUNE_TF0 4
#define BOOM_ENGINE_PPT28_INTERACTIVE_REQUEST_PRUNE_MIN_BYTES 10240
#define BOOM_ENGINE_PPT28_INTERACTIVE_REQUEST_PRUNE BOOM_PPT_PRUNE_CASCADE  /* "cascade" */

/* Encode-once CACHE FILL rule (engine `cacheFill`, never wire, never the per-request path): store
 * the batch frame B over the request frame R only if size(B) < size(R) AND the min of DECODE_REPS
 * measured decodes of B on the serving host is <= MARGIN x max(n / DECODE_BYTES_PER_SEC,
 * DECODE_FLOOR_MS). Timing-based on purpose (host-dependent by design), never a size band. */
#define BOOM_ENGINE_PPT28_BATCH_FILL_DECODE_BYTES_PER_SEC 3000000LL
#define BOOM_ENGINE_PPT28_BATCH_FILL_DECODE_FLOOR_MS 5.000
#define BOOM_ENGINE_PPT28_BATCH_FILL_MARGIN 0.900
#define BOOM_ENGINE_PPT28_BATCH_FILL_DECODE_REPS 3

/* SERVER POLICY (routing-table.json `serverPolicy`, never wire): each value's default and the
 * bounds a directive may move it within, at SERVER level only (never per directory / location).
 * 0 is never "unlimited": where _MIN > 0, a configured 0 means _DEFAULT. */
#define BOOM_SERVER_POLICY_INLINE_MAX_BYTES_DEFAULT 65536  /* bytes */
#define BOOM_SERVER_POLICY_INLINE_MAX_BYTES_MIN 1
#define BOOM_SERVER_POLICY_INLINE_MAX_BYTES_MAX 65536
#define BOOM_SERVER_POLICY_SYNC_MAX_BYTES_DEFAULT 8388608  /* bytes */
#define BOOM_SERVER_POLICY_SYNC_MAX_BYTES_MIN 1
#define BOOM_SERVER_POLICY_SYNC_MAX_BYTES_MAX 2147483647
#define BOOM_SERVER_POLICY_COLLECT_MAX_BYTES_DEFAULT 16777216  /* bytes */
#define BOOM_SERVER_POLICY_COLLECT_MAX_BYTES_MIN 1
#define BOOM_SERVER_POLICY_COLLECT_MAX_BYTES_MAX 2147483647
#define BOOM_SERVER_POLICY_ENCODE_SLOTS_DEFAULT 2  /* count */
#define BOOM_SERVER_POLICY_ENCODE_SLOTS_MIN 1
#define BOOM_SERVER_POLICY_ENCODE_SLOTS_MAX 64
#define BOOM_SERVER_POLICY_BUSY_WAIT_MS_DEFAULT 1000  /* ms */
#define BOOM_SERVER_POLICY_BUSY_WAIT_MS_MIN 0
#define BOOM_SERVER_POLICY_BUSY_WAIT_MS_MAX 60000
#define BOOM_SERVER_POLICY_CACHE_SIZE_BYTES_DEFAULT 67108864  /* bytes */
#define BOOM_SERVER_POLICY_CACHE_SIZE_BYTES_MIN 0
#define BOOM_SERVER_POLICY_CACHE_SIZE_BYTES_MAX 2147483647
#define BOOM_SERVER_POLICY_RELEASE_SIZE_BYTES_DEFAULT 65536  /* bytes */
#define BOOM_SERVER_POLICY_RELEASE_SIZE_BYTES_MIN 0
#define BOOM_SERVER_POLICY_RELEASE_SIZE_BYTES_MAX 2147483647
#define BOOM_SERVER_POLICY_ASYNC_MAX_INFLIGHT_DEFAULT 2  /* count */
#define BOOM_SERVER_POLICY_ASYNC_MAX_INFLIGHT_MIN 2
#define BOOM_SERVER_POLICY_ASYNC_MAX_INFLIGHT_MAX 2
#define BOOM_SERVER_POLICY_PPMD_MAX_BYTES_DEFAULT 262144  /* bytes */
#define BOOM_SERVER_POLICY_PPMD_MAX_BYTES_MIN 0
#define BOOM_SERVER_POLICY_PPMD_MAX_BYTES_MAX 2147483647
#define BOOM_SERVER_POLICY_PRIMED_MODEL_CACHE_MIB_DEFAULT 512  /* MiB */
#define BOOM_SERVER_POLICY_PRIMED_MODEL_CACHE_MIB_MIN 16
#define BOOM_SERVER_POLICY_PRIMED_MODEL_CACHE_MIB_MAX 4096

/* The longest candidate list of any row: size every out-array with it. */
#define BOOM_ROUTING_MAX_CANDIDATES 9

typedef struct boom_route_result {
    int count;                                   /* candidates to encode, in table order */
    boom_engine engines[BOOM_ROUTING_MAX_CANDIDATES];
    int quality;                                 /* row quality, -1 when the row has none */
    boom_route_decline decline;                  /* BOOM_DECLINE_NONE exactly when count > 0 */
    int gated_count;
    boom_engine gated[BOOM_ROUTING_MAX_CANDIDATES];
    boom_route_gate gated_code[BOOM_ROUTING_MAX_CANDIDATES];
    const char *band;                            /* static strings, never freed */
    const char *row;                             /* "" when the band had no row */
} boom_route_result;

/**
 * The routing decision for one body, from the GENERATED table (boom::routing::route).
 * available: BOOM_ENGINE_BIT() of every engine THIS module can encode right now.
 * byte_exact: 1 for an HTTP content coding (always, for a server). streamed_body: 1 on a
 * chunked path whose encoder will not be handed the whole body. Returns result->count.
 */
int boom_route_c(int64_t size, boom_shape shape, int byte_exact, int looks_minified,
                 int streamed_body, uint32_t available, boom_profile profile,
                 boom_route_result *result);

/** Stable names, for logs and X-Boom headers. */
const char *boom_route_engine_name(boom_engine e);
const char *boom_route_gate_name(boom_route_gate g);
const char *boom_route_decline_name(boom_route_decline d);

#ifdef __cplusplus
}
#endif

#endif /* BOOM_ROUTING_C_H */
