/* boom_ppmd7.h -- BOOM's thin C decode driver over the vendored Ppmd7 codec.
 *
 * Written for BOOM (not from the LZMA SDK). Keeps ALL interaction with the
 * public-domain Ppmd7 (PPMd var.H) model in one C translation unit, so the C++
 * FFI (boom_lz_ffi.cpp) only has to do BOOM framing + capacity policy.
 *
 * Unlike Ppmd8 var.I, the 7-Zip Ppmd7 stream has NO EndMarker: the BOOM frame
 * carries the uncompressed length, and the decoder decodes exactly that many
 * symbols.
 */

#ifndef BOOM_PPMD7_H
#define BOOM_PPMD7_H

#include <stddef.h>

#ifdef __cplusplus
extern "C" {
#endif

/*
 * Decode a raw Ppmd7 var.H stream (NO BOOM header, NO length prefix) to exactly
 * `out_length` bytes, as produced by pyppmd / 7-Zip LZMA SDK Ppmd7 encode+flush.
 *
 *   order      : model order, 2..64 (PPMD7_MIN_ORDER..PPMD7_MAX_ORDER)
 *   mem_size   : model arena in BYTES
 *   in/in_len  : the raw Ppmd7 stream
 *   out_length : the declared uncompressed length (symbols to decode)
 *   out        : on success *out is a malloc'd buffer the caller must release
 *                with ppmd7_free(); *out_len is its length (== out_length)
 *   budget_cap : DECOMPRESSION-AMPLIFICATION ceiling in bytes. out_length MUST
 *                already be <= budget_cap (the caller validates the declared
 *                length against min(hard_cap, in_len*K) BEFORE calling); this
 *                driver additionally refuses to allocate or write past it.
 *
 * Returns 0 on success; -1 on a data error / bad parameters / init failure;
 * -3 when out_length exceeds budget_cap. On any non-zero return *out is NULL
 * and *out_len is 0.
 */
int ppmd7_decode_alloc(unsigned order, unsigned mem_size,
                       const unsigned char *in, size_t in_len,
                       size_t out_length,
                       unsigned char **out, size_t *out_len,
                       size_t budget_cap);

/*
 * Encode `in_len` raw bytes into a Ppmd7 var.H stream (NO BOOM header, NO length
 * prefix — the caller adds the BOOM 0x1B envelope and the LEB128 length). The
 * stream has NO EndMarker: exactly `in_len` symbols are encoded, then the range
 * coder is flushed (5 bytes), matching what pyppmd / 7-Zip Ppmd7 encode produces
 * and what ppmd7_decode_alloc / the JS reference (src/ppmd7.ts) consume.
 *
 *   order      : model order, 2..64 (PPMD7_MIN_ORDER..PPMD7_MAX_ORDER)
 *   mem_size   : model arena in BYTES
 *   in/in_len  : the raw bytes to compress
 *   out        : on success *out is a malloc'd buffer the caller must release
 *                with ppmd7_free(); *out_len is its length
 *   max_out    : ABORT-EARLY ceiling in bytes (0 = unbounded). The encoder stops
 *                and returns -1 the moment the output stream would reach max_out,
 *                so a pathological body cannot run the optimal-parse model to
 *                completion for a result that would be discarded. Servers pass
 *                the current best candidate length (the store guard); a general
 *                library caller passes 0.
 *
 * Returns 0 on success; -1 on a data error / bad parameters / allocation
 * failure / the max_out ceiling being reached. On any non-zero return *out is
 * NULL and *out_len is 0.
 */
int ppmd7_encode_alloc(unsigned order, unsigned mem_size,
                       const unsigned char *in, size_t in_len,
                       unsigned char **out, size_t *out_len, size_t max_out);

/* Release a buffer returned through *out by ppmd7_decode_alloc /
 * ppmd7_encode_alloc. */
void ppmd7_free(unsigned char *p);

#ifdef __cplusplus
}
#endif

#endif /* BOOM_PPMD7_H */
