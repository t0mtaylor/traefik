/*
 * ppt_server_c.h - the C interface every C server module (nginx, Apache, lighttpd) uses for flag
 * 0x28 (primed PPMd text) and the 0x1B web-text fallback through libboom_lz. Plain C, no server API.
 *
 * Implemented ONCE, in boom/ppt_server_glue.hpp, which exactly one C++ translation unit of
 * the module includes (the module's boom_lz_wrapper.cpp) and which links -lboom_lz. Before
 * 2026-11-17 these prototypes and their bodies lived in the nginx wrapper only; they moved
 * here so the Apache module calls the SAME code rather than a copy.
 */
#ifndef BOOM_PPT_SERVER_C_H
#define BOOM_PPT_SERVER_C_H

#include <stddef.h>
#include <stdint.h>

#ifdef __cplusplus
extern "C" {
#endif

/** 0x28 web-text types (boom_primed_text_encode_ex content_type; also the registry type mask). */
#define BOOM_PPT_TYPE_CSS  1
#define BOOM_PPT_TYPE_JS   2
#define BOOM_PPT_TYPE_HTML 4
#define BOOM_PPT_TYPE_XML  8
/** Encoder modes (never on the wire): 0 batch (CM at any size), 1 interactive (CM only <= 8 KiB). */
#define BOOM_PPT_MODE_BATCH       0
#define BOOM_PPT_MODE_INTERACTIVE 1
/* Interactive on the per-REQUEST path (libboom_lz ffi >= 12500): a body of at least
 * BOOM_ENGINE_PPT28_INTERACTIVE_REQUEST_PRUNE_MIN_BYTES (boom/routing_c.h, generated from
 * routing-table.json) runs the pruned "cascade" tournament; identical to 1 below it. */
#define BOOM_PPT_MODE_REQUEST     2

/**
 * Load + sha256-verify the registered 0x28 dictionaries in `dir` and register them into
 * libboom_lz (boom/ppt_dicts_loader.hpp). Returns the number of registry entries
 * registered; `report` gets a one-line summary naming every refused blob.
 */
int boom_ppt_load_dicts(const char* dir, unsigned type_filter, char* report, size_t report_len);

/** Build the registered 0x28 snapshots for `type_mask` now (libboom_lz
 * boom_primed_text_prime, ffi >= 12100): call in the parent process before fork. Returns the
 * number built, -1 on failure. */
int boom_ppt_prime(unsigned type_mask);

/** Per-thread 0x28 working memory (libboom_lz ffi >= 12400). boom_ppt_warm_thread builds
 * the CALLING thread's PPMd arena and primed-CM workspaces for `type_mask` now (the first
 * small encode on a thread otherwise copies ~100 MiB per primed-CM dict); returns the entries
 * warmed, -1 on failure. boom_ppt_release_thread frees them; returns the bytes released. */
int boom_ppt_warm_thread(unsigned type_mask);
long long boom_ppt_release_thread(void);

/** Read-touch the parent-built 0x28 snapshots for `type_mask` in this process (libboom_lz
 * boom_primed_text_prefault, ffi >= 12600): maps their shared pages without copying them.
 * Call in a child before it takes traffic. Returns the pages touched, -1 on failure. */
long long boom_ppt_prefault(unsigned type_mask);

/** Encode a 0x28 frame. 0 ok (*output_len = frame size); -1 when the encoder declined. */
int boom_ppt_encode(const uint8_t* input, size_t input_len, int ppt_type, int mode,
                    uint8_t* output, size_t* output_len);

/** Decode `frame` and compare with `original`: 0 when byte-identical (verify-on-selection). */
int boom_ppt_verify(const uint8_t* frame, size_t frame_len, const uint8_t* original, size_t original_len);

/** The largest body for which the batch (0) and interactive (1/2) modes emit IDENTICAL frames
 * by construction (plugins/native/primed_ppmd_text.hpp INTERACTIVE_CM_MAX: CM competes in
 * interactive only when the whole input is <= this). The cache fill skips bodies at or below
 * it, because B == R there; it is a codec fact, not a tuned size band. */
#define BOOM_PPT_INTERACTIVE_CM_MAX 8192

/**
 * Decode `frame` up to `reps` times, memcmp EVERY decode against `original`, and report the
 * fastest decode in microseconds in *min_us (the encode-once cache-fill rule, routing-table.json
 * ppt28-batch.cacheFill). Stops early once a decode took <= stop_us (pass -1 to never stop):
 * the rule only asks whether the minimum is within a budget, so a decode already within it
 * settles the decision. Returns 0 when every decode run was byte-identical, else non-zero
 * (*min_us is then undefined). Timing is the CALLING thread's wall clock, on purpose: the rule
 * is host-dependent by design.
 */
int boom_ppt_verify_timed(const uint8_t* frame, size_t frame_len, const uint8_t* original,
                          size_t original_len, int reps, long long stop_us, long long* min_us);

/** What the 0x28 encoder's output depends on besides the body, for the encode-once cache key:
 * "reg=<dictionary-registry sha256>|ffi=<libboom_lz boom_ffi_version()>" + NUL into `out`.
 * Returns the length written (without the NUL), or -1 when `out_len` is too small. */
int boom_ppt_cache_epoch(char* out, size_t out_len);

/** SHA-256 of `data` as 64 lowercase hex digits + NUL into `out_hex` (>= 65 bytes), for the
 * module's 0x28 encode-once cache key (boom::ppt_loader::sha256_hex, FIPS 180-4).
 * Returns 0, or -1 on a NULL argument. */
int boom_sha256_hex(const uint8_t* data, size_t len, char* out_hex);

/*
 * PPMd Text (flag 0x1B) as the web-text FALLBACK (lead decision 2026-11-17), the same rule as the
 * Go core (integrations/proxies/shared/webtext.go tryPPMd): when 0x28 is busy, declined or off,
 * a web-text body in [BOOM_PPMD_FB_MIN_BYTES, ppmd_max] is offered to 0x1B BEFORE the counted
 * 0x01 / 0x81 fallback is sent. ppmd_max is the module's boom_filter_ppmd_max_size /
 * BoomPpmdMaxSize (BOOM_SERVER_POLICY_PPMD_MAX_BYTES; 0 = 0x1B off).
 *
 * The encode runs under libboom_lz's per-process PPMd gate (boom_ppmd_gate_try_acquire: a full
 * gate is BOOM_PPMD_FB_BUSY, never a wait) with the ABORT-EARLY ceiling: the frame must be
 * STRICTLY smaller than `ceiling` (the fallback frame's size, or the body size when there is
 * none), else BOOM_PPMD_FB_DECLINED. A frame that completes is DECODED and memcmp'd against the
 * body before it may win (BOOM_PPMD_FB_ERROR otherwise). `out_cap` must be >= ceiling.
 * *out_len is the frame size on BOOM_PPMD_FB_WON and 0 otherwise.
 */
#define BOOM_PPMD_FB_WON        0   /* a verified 0x1B frame < ceiling is in out */
#define BOOM_PPMD_FB_NOT_TRIED  1   /* ppmd_max 0, or the body outside [MIN_BYTES, ppmd_max] */
#define BOOM_PPMD_FB_DECLINED   2   /* no 0x1B frame below the ceiling (store guard / abort early) */
#define BOOM_PPMD_FB_BUSY       3   /* the per-process PPMd gate was full */
#define BOOM_PPMD_FB_ERROR     (-1) /* bad arguments, encoder failure or a frame that failed verify */
/* The streamed band's floor (BOOM_STREAMING_THRESHOLD): the Go core offers 0x1B only from here. */
#define BOOM_PPMD_FB_MIN_BYTES  10240

int boom_ppmd_fallback_encode(const uint8_t* in, size_t len, size_t ppmd_max, size_t ceiling,
                              uint8_t* out, size_t out_cap, size_t* out_len);

/** Static name of a boom_ppmd_fallback_encode result, as the Go core counts them:
 * "0x1b-won", "not-tried", "0x1b-declined", "0x1b-busy", "0x1b-error". */
const char* boom_ppmd_fallback_name(int rc);

/*
 * The 0x28 primed-model MEMORY CAP for a server process (libboom_lz ffi >= 13500; enforced). libboom_lz
 * charges every primed snapshot against one process-wide cap BEFORE building it and refuses one that would
 * pass it (-3 by name); the library default is 384 MiB, a CLIENT figure, which refuses a server's own models
 * (an all-types prime is ~891 MiB before threads). So a server must set its cap BEFORE boom_ppt_prime, in the
 * process that primes (the master, or each worker when it builds lazily).
 *
 * boom_ppt_set_server_cap computes the cap from the server's own configuration and sets it:
 *   override_bytes > 0         -> that value (a server directive)                    source "directive"
 *   else env BOOM_PRIMED_MODEL_BUDGET_MIB set -> NOT set here: the library's own env value applies    "env"
 *   else ffi >= 13600          -> boom_primed_server_cap_bytes2(mask, heavy, heavy_max, light, light_max)  "cap2"
 *   else ffi >= 13500          -> boom_primed_server_cap_bytes(mask, heavy + light, max(heavy_max, light_max)) "cap1"
 *   else                       -> nothing (no cap in this library)                    "no-cap-api"
 * heavy = threads of THIS process that may run a 0x28 encode / decode on streams up to heavy_max (thread-pool /
 * encode lanes, background fills: the collection ceiling); light = threads that only run inline-sized ones
 * (light_max). Fills *out (any field may be read; *out may be NULL). Returns 0, or -1 when the library refused.
 */
typedef struct {
    unsigned long long  cap;        /* the cap in force after the call (bytes) */
    unsigned long long  computed;   /* what the helper computed (0 when not computed) */
    unsigned long long  previous;   /* the cap before the call */
    const char         *source;     /* static: "directive", "env", "cap2", "cap1", "no-cap-api" */
    int                 ffi;        /* boom_ffi_version() */
} boom_ppt_cap_report_t;

int boom_ppt_set_server_cap(unsigned type_mask, unsigned heavy_threads, unsigned long long heavy_max_stream,
                            unsigned light_threads, unsigned long long light_max_stream,
                            unsigned long long override_bytes, boom_ppt_cap_report_t* out);

/** libboom_lz boom_primed_text_budget_stats behind the version gate: 0 ok, -1 when the library has no cap. */
int boom_ppt_budget_stats(unsigned long long* resident, unsigned long long* cap, unsigned* models);

#ifdef __cplusplus
}
#endif

#endif /* BOOM_PPT_SERVER_C_H */
