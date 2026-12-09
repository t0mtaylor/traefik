/* boom_ppmd8.h -- BOOM's thin C decode driver over the vendored Ppmd8 codec.
 *
 * Written for BOOM (not from the LZMA SDK). Keeps ALL interaction with the
 * public-domain Ppmd8 model in one C translation unit, so the C++ FFI
 * (boom_lz_ffi.cpp) only has to do BOOM framing + capacity policy.
 */

#ifndef BOOM_PPMD8_H
#define BOOM_PPMD8_H

#include <stddef.h>

#ifdef __cplusplus
extern "C" {
#endif

/*
 * Decode a raw Ppmd8 var.I stream (NO BOOM header) that terminates with the
 * codec's EndMarker, as produced by pyppmd / 7-Zip LZMA SDK Ppmd8 encode+flush.
 *
 *   order     : model order, 2..16 (PPMD8_MIN_ORDER..PPMD8_MAX_ORDER)
 *   mem_size  : model arena in BYTES
 *   in/in_len : the raw Ppmd8 stream
 *   out       : on success *out is a malloc'd buffer the caller must release
 *               with ppmd8_free(); *out_len is its length
 *   budget_cap: DECOMPRESSION-AMPLIFICATION ceiling in bytes. Output is grown
 *               only up to this cap; the moment a decode would exceed it the
 *               call fails -3 and frees everything. The caller sets this to
 *               min(hard_cap, in_len * K) so a tiny frame can never expand to
 *               an unbounded allocation.
 *
 * Returns 0 on success; -1 on a data error / bad parameters / init failure;
 * -3 when budget_cap was reached (a declared/attempted output over the bound).
 * On any non-zero return *out is NULL and *out_len is 0.
 */
int ppmd8_decode_alloc(unsigned order, unsigned mem_size,
                            const unsigned char *in, size_t in_len,
                            unsigned char **out, size_t *out_len,
                            size_t budget_cap);

/* Release a buffer returned through *out by ppmd8_decode_alloc. */
void ppmd8_free(unsigned char *p);

#ifdef __cplusplus
}
#endif

#endif /* BOOM_PPMD8_H */
