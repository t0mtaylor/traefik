// ppt_server_glue.hpp - the ONE implementation of boom/ppt_server_c.h (flag 0x28 primed PPMd
// text for C server modules, through libboom_lz). Include from exactly ONE C++ translation unit
// of a module that links -lboom_lz (nginx and Apache: their boom_lz_wrapper.cpp). Moved here
// from the nginx wrapper on 2026-11-17 so the Apache module runs the same code, not a copy.
//
// Also pulls in boom/ppt_dicts_loader.hpp, which defines boom_ppt_load_dicts().

#ifndef BOOM_PPT_SERVER_GLUE_HPP
#define BOOM_PPT_SERVER_GLUE_HPP

#include "boom/ppt_server_c.h"
#include "boom/ppt_dicts_loader.hpp"

#include <chrono>
#include <climits>
#include <cstdio>
#include <cstdlib>
#include <cstring>
#include <memory>
#include <new>
#include <string>

/* libboom_lz (linked -lboom_lz): flag 0x28 primed PPMd text encode/decode. */
extern "C" int boom_primed_text_encode_ex(const unsigned char* in, int in_len, int content_type, int mode,
                                          unsigned char* out, int out_capacity, int* out_len);
extern "C" int boom_primed_text_prime(unsigned int type_mask);
extern "C" int boom_primed_text_warm_thread(unsigned int type_mask);
extern "C" long long boom_primed_text_release_thread(void);
extern "C" long long boom_primed_text_prefault(unsigned int type_mask);
extern "C" int boom_primed_text_decode(const unsigned char* frame, int frame_len,
                                       char* out, int out_capacity, int* out_len);
extern "C" int boom_ffi_version(void);
/* libboom_lz: the primed-model memory cap (ffi >= 13500 / 13600 for the two-class helper). */
extern "C" unsigned long long boom_primed_text_set_memory_cap(unsigned long long bytes);
extern "C" int boom_primed_text_budget_stats(unsigned long long* resident, unsigned long long* cap,
                                             unsigned int* models);
extern "C" unsigned long long boom_primed_server_cap_bytes(unsigned int type_mask, unsigned int threads_per_process,
                                                           unsigned long long max_stream_bytes);
extern "C" unsigned long long boom_primed_server_cap_bytes2(unsigned int type_mask, unsigned int heavy_threads,
                                                            unsigned long long heavy_max_stream,
                                                            unsigned int light_threads,
                                                            unsigned long long light_max_stream);
/* libboom_lz: flag 0x1B PPMd Text (the web-text fallback). Identical to the declarations the
 * modules' wrappers already carry, so a second declaration in the same TU is harmless. */
extern "C" int boom_ppmd_text_encode_bounded(int method, int order, int memCode,
                                             const unsigned char* in, int in_len, int max_stream,
                                             unsigned char* out, int out_capacity, int* out_len);
extern "C" int boom_ppmd_text_decode_frame(const unsigned char* data, int data_len,
                                           char* out, int out_capacity, int* out_len);
extern "C" int boom_ppmd_memcode_for(int len);
extern "C" int boom_ppmd_gate_try_acquire(void);
extern "C" void boom_ppmd_gate_release(void);

extern "C" {

int boom_ppt_encode(const uint8_t* input, size_t input_len, int ppt_type, int mode,
                    uint8_t* output, size_t* output_len)
{
    if (!input || !output || !output_len || input_len == 0 || input_len > 0x7fffffff
        || *output_len > 0x7fffffff) {
        return -1;
    }
    int out_len = 0;
    const int rc = boom_primed_text_encode_ex(input, (int)input_len, ppt_type, mode,
                                              output, (int)*output_len, &out_len);
    if (rc != 0) {
        /* -1 with out_len > capacity is "frame does not fit": the caller sized the buffer
         * to the body, so such a frame would lose to the store guard anyway. */
        return -1;
    }
    *output_len = (size_t)out_len;
    return 0;
}

int boom_ppt_prime(unsigned type_mask)
{
    return boom_primed_text_prime(type_mask);
}

int boom_ppt_warm_thread(unsigned type_mask)
{
    return boom_primed_text_warm_thread(type_mask);
}

long long boom_ppt_release_thread(void)
{
    return boom_primed_text_release_thread();
}

long long boom_ppt_prefault(unsigned type_mask)
{
    return boom_primed_text_prefault(type_mask);
}

int boom_ppt_verify(const uint8_t* frame, size_t frame_len, const uint8_t* original, size_t original_len)
{
    if (!frame || !original || frame_len > 0x7fffffff || original_len > 0x7fffffff) return -1;
    std::unique_ptr<char[]> buf(new (std::nothrow) char[original_len ? original_len : 1]);
    if (!buf) return -1;
    int out_len = 0;
    const int rc = boom_primed_text_decode(frame, (int)frame_len, buf.get(), (int)original_len, &out_len);
    if (rc != 0 || (size_t)out_len != original_len) return rc != 0 ? rc : -1;
    return std::memcmp(buf.get(), original, original_len) == 0 ? 0 : -1;
}

int boom_ppt_verify_timed(const uint8_t* frame, size_t frame_len, const uint8_t* original,
                          size_t original_len, int reps, long long stop_us, long long* min_us)
{
    if (!frame || !original || !min_us || reps < 1 || frame_len > 0x7fffffff || original_len > 0x7fffffff) return -1;
    std::unique_ptr<char[]> buf(new (std::nothrow) char[original_len ? original_len : 1]);
    if (!buf) return -1;
    long long best = LLONG_MAX;
    for (int i = 0; i < reps; i++) {
        int out_len = 0;
        const auto t0 = std::chrono::steady_clock::now();
        const int rc = boom_primed_text_decode(frame, (int)frame_len, buf.get(), (int)original_len, &out_len);
        const long long us = std::chrono::duration_cast<std::chrono::microseconds>(
            std::chrono::steady_clock::now() - t0).count();
        if (rc != 0 || (size_t)out_len != original_len) return rc != 0 ? rc : -1;
        if (std::memcmp(buf.get(), original, original_len) != 0) return -1;
        if (us < best) best = us;
        if (stop_us >= 0 && best <= stop_us) break;
    }
    *min_us = best;
    return 0;
}

int boom_ppt_cache_epoch(char* out, size_t out_len)
{
    if (!out) return -1;
    const int n = std::snprintf(out, out_len, "reg=%s|ffi=%d", BOOM_PPT_REGISTRY_SHA256, boom_ffi_version());
    return (n < 0 || (size_t)n >= out_len) ? -1 : n;
}

int boom_sha256_hex(const uint8_t* data, size_t len, char* out_hex)
{
    if (!out_hex || (!data && len != 0)) return -1;
    static const unsigned char empty = 0;
    const std::string hex = boom::ppt_loader::sha256_hex(data ? data : &empty, len);
    if (hex.size() != 64) return -1;
    std::memcpy(out_hex, hex.data(), 64);
    out_hex[64] = '\0';
    return 0;
}

int boom_ppmd_fallback_encode(const uint8_t* in, size_t len, size_t ppmd_max, size_t ceiling,
                              uint8_t* out, size_t out_cap, size_t* out_len)
{
    if (!out_len) return BOOM_PPMD_FB_ERROR;
    *out_len = 0;
    if (!in || !out) return BOOM_PPMD_FB_ERROR;
    /* ppmd_max 0 (0x1B off) is the `len > ppmd_max` case. */
    if (len < BOOM_PPMD_FB_MIN_BYTES || len > ppmd_max) return BOOM_PPMD_FB_NOT_TRIED;
    if (len > (size_t)INT_MAX || out_cap > (size_t)INT_MAX) return BOOM_PPMD_FB_ERROR;
    if (ceiling > len) ceiling = len;                  /* never a frame >= the body */
    if (out_cap < ceiling) return BOOM_PPMD_FB_ERROR;
    /* Frame = "BOOM" 0x02 0x1B, method, params (8 B) + LEB128(len) + the raw stream: the stream
     * must stay below ceiling - header for the FRAME to be smaller than the ceiling. */
    size_t hdr = 8;
    for (size_t v = len; ; v >>= 7) { hdr++; if (v < 0x80) break; }
    if (ceiling <= hdr + 1) return BOOM_PPMD_FB_DECLINED;
    if (!boom_ppmd_gate_try_acquire()) return BOOM_PPMD_FB_BUSY;
    int n = 0;
    const int rc = boom_ppmd_text_encode_bounded(0x02, 32, boom_ppmd_memcode_for((int)len),
                                                 in, (int)len, (int)(ceiling - hdr),
                                                 out, (int)out_cap, &n);
    if (rc != 0 || n <= 0 || (size_t)n >= ceiling) {
        boom_ppmd_gate_release();
        return (rc == 0 || rc == -1) ? BOOM_PPMD_FB_DECLINED : BOOM_PPMD_FB_ERROR;
    }
    /* Verify-on-selection, inside the gate (the decode builds the same model arena). */
    std::unique_ptr<char[]> back(new (std::nothrow) char[len]);
    int bl = 0;
    const int drc = back ? boom_ppmd_text_decode_frame(out, n, back.get(), (int)len, &bl) : -1;
    boom_ppmd_gate_release();
    if (drc != 0 || (size_t)bl != len || std::memcmp(back.get(), in, len) != 0) {
        return BOOM_PPMD_FB_ERROR;
    }
    *out_len = (size_t)n;
    return BOOM_PPMD_FB_WON;
}

const char* boom_ppmd_fallback_name(int rc)
{
    switch (rc) {
    case BOOM_PPMD_FB_WON:       return "0x1b-won";
    case BOOM_PPMD_FB_NOT_TRIED: return "not-tried";
    case BOOM_PPMD_FB_DECLINED:  return "0x1b-declined";
    case BOOM_PPMD_FB_BUSY:      return "0x1b-busy";
    default:                     return "0x1b-error";
    }
}

int boom_ppt_set_server_cap(unsigned type_mask, unsigned heavy_threads, unsigned long long heavy_max_stream,
                            unsigned light_threads, unsigned long long light_max_stream,
                            unsigned long long override_bytes, boom_ppt_cap_report_t* out)
{
    boom_ppt_cap_report_t r;
    r.ffi = boom_ffi_version();
    r.computed = 0;
    r.previous = 0;
    r.cap = 0;
    r.source = "no-cap-api";
    if (r.ffi < 13500) {               /* this library charges nothing: there is nothing to size */
        if (out) *out = r;
        return 0;
    }
    const char* env = std::getenv("BOOM_PRIMED_MODEL_BUDGET_MIB");
    unsigned long long cap = 0;
    if (override_bytes > 0) {
        cap = override_bytes;
        r.source = "directive";
    } else if (env != nullptr && env[0] != '\0') {
        r.source = "env";              /* setter > env in the library: not calling it lets the env apply */
    } else if (r.ffi >= 13600) {
        cap = r.computed = boom_primed_server_cap_bytes2(type_mask, heavy_threads, heavy_max_stream,
                                                         light_threads, light_max_stream);
        r.source = "cap2";
    } else {
        cap = r.computed = boom_primed_server_cap_bytes(type_mask, heavy_threads + light_threads,
            heavy_max_stream > light_max_stream ? heavy_max_stream : light_max_stream);
        r.source = "cap1";
    }
    if (cap > 0) {
        r.previous = boom_primed_text_set_memory_cap(cap);
    }
    unsigned long long now = 0;
    const int rc = boom_primed_text_budget_stats(nullptr, &now, nullptr);
    r.cap = now;
    if (out) *out = r;
    return (rc == 0 && (cap == 0 || now == cap)) ? 0 : -1;
}

int boom_ppt_budget_stats(unsigned long long* resident, unsigned long long* cap, unsigned* models)
{
    if (boom_ffi_version() < 13500) return -1;
    unsigned int m = 0;
    const int rc = boom_primed_text_budget_stats(resident, cap, &m);
    if (models) *models = m;
    return rc;
}

}  // extern "C"

#endif  // BOOM_PPT_SERVER_GLUE_HPP
